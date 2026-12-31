package tguser

// proxy.go：MTProto 连接的代理支持（复用全局 net.proxy 配置）。
//
// 为什么必须有：自托管服务器（NAS 等）普遍不能直连 Telegram DC，
// 不走代理时 gotd 会在连接层无限重试，扫码二维码永远生成不了，
// 前端只看到干等。扫码/下载前先做一次连通性预检，失败立刻按
// 「代理问题 / 直连不通」分类报错，并指到填代理的地方。
//
// 方案：gotd 官方推荐的 dcs.Plain + 自定义 Dial（见 gotd
// telegram/dcs ExampleDialFunc_dialer）；socks5 用 golang.org/x/net/proxy，
// http/https 代理用标准 CONNECT 隧道。

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/proxy"

	"github.com/gotd/td/telegram/dcs"
)

// ProxyFunc 返回当前代理配置：全局 net.proxy 原始值 +「使用代理」开关。
// 每次建连接时现读，开关/代理变更下一次扫码/下载立即生效，不用重启。
type ProxyFunc func() (raw string, useProxy bool)

// preflightAddr 连通性预检目标：Telegram 生产 DC2（149.154.167.50:443）。
const preflightAddr = "149.154.167.50:443"

const dialTimeout = 15 * time.Second

// displayProxy 代理的脱敏展示：scheme://host:port，不带账号密码。
// 空配置返回 ""（前端显示「直连」）；解析不了也返回 "" 并由预检报错。
func displayProxy(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Scheme) + "://" + u.Host
}

// proxyDialer 按代理配置构造 MTProto 的 Dial 函数与脱敏展示名。
// raw 为空 = 直连。配置非法时返回明确错误（不静默降级直连，
// 否则用户以为走了代理、实际直连失败还查不出原因）。
func proxyDialer(raw string) (dcs.DialFunc, string, error) {
	raw = strings.TrimSpace(raw)
	direct := (&net.Dialer{Timeout: dialTimeout}).DialContext
	if raw == "" {
		return direct, "", nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, "", fmt.Errorf("代理地址解析失败（%s）：请在设置里的「网络代理」修正", err)
	}
	scheme := strings.ToLower(u.Scheme)
	host := u.Host
	if host == "" {
		return nil, "", fmt.Errorf("代理地址缺少主机和端口（如 socks5://127.0.0.1:7890）：请在设置里的「网络代理」修正")
	}
	display := scheme + "://" + host
	switch scheme {
	case "socks5", "socks5h":
		var auth *proxy.Auth
		if u.User != nil {
			pw, _ := u.User.Password()
			auth = &proxy.Auth{User: u.User.Username(), Password: pw}
		}
		d, err := proxy.SOCKS5("tcp", host, auth, &net.Dialer{Timeout: dialTimeout})
		if err != nil {
			return nil, "", fmt.Errorf("代理配置无效（%s）：%w", display, err)
		}
		cd, ok := d.(proxy.ContextDialer)
		if !ok {
			return nil, "", fmt.Errorf("代理配置无效（%s）：不支持上下文拨号", display)
		}
		return cd.DialContext, display, nil
	case "http", "https":
		return httpConnectDialer(u), display, nil
	default:
		return nil, "", fmt.Errorf("代理协议 %q 不支持（需 http:// / https:// / socks5:// / socks5h:// 开头）：请在设置里的「网络代理」修正", scheme)
	}
}

// httpConnectDialer 经 HTTP(S) 代理的 CONNECT 隧道拨号（带可选 Basic 认证）。
func httpConnectDialer(u *url.URL) dcs.DialFunc {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		d := &net.Dialer{Timeout: dialTimeout}
		conn, err := d.DialContext(ctx, "tcp", u.Host)
		if err != nil {
			return nil, fmt.Errorf("连接代理 %s 失败: %w", u.Host, err)
		}
		if strings.EqualFold(u.Scheme, "https") {
			tconn := tls.Client(conn, &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12})
			if err := tconn.HandshakeContext(ctx); err != nil {
				_ = conn.Close()
				return nil, fmt.Errorf("与代理 %s 的 TLS 握手失败: %w", u.Host, err)
			}
			conn = tconn
		}
		// CONNECT 请求的读写也要有期限，防代理假死把扫码挂住。
		deadline := time.Now().Add(dialTimeout)
		if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
			deadline = dl
		}
		_ = conn.SetDeadline(deadline)
		req := &http.Request{
			Method: http.MethodConnect,
			URL:    &url.URL{Opaque: addr},
			Host:   addr,
			Header: make(http.Header),
		}
		if u.User != nil {
			pw, _ := u.User.Password()
			cred := base64.StdEncoding.EncodeToString([]byte(u.User.Username() + ":" + pw))
			req.Header.Set("Proxy-Authorization", "Basic "+cred)
		}
		if err := req.Write(conn); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("向代理 %s 发送 CONNECT 失败: %w", u.Host, err)
		}
		br := bufio.NewReader(conn)
		resp, err := http.ReadResponse(br, req)
		if err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("读取代理 %s 的 CONNECT 响应失败: %w", u.Host, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			_ = conn.Close()
			return nil, fmt.Errorf("代理 %s 拒绝 CONNECT 到 %s（HTTP %d）", u.Host, addr, resp.StatusCode)
		}
		_ = conn.SetDeadline(time.Time{})
		if br.Buffered() > 0 {
			return &bufferedConn{Conn: conn, r: br}, nil
		}
		return conn, nil
	}
}

type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// classifyConnError 把连接失败翻成用户能照着修的话：
// 走了代理就说是代理问题，没走就说是直连不通并指到填代理处。
func classifyConnError(display string, err error) string {
	if display != "" {
		return fmt.Sprintf("经代理 %s 连接 Telegram 服务器失败：%v。请检查设置里的「网络代理」是否可用、地址端口是否填对，改完重新扫码即可，不用重启；也可以在卡片上关掉「使用代理」开关改直连。", display, err)
	}
	return fmt.Sprintf("直连 Telegram 服务器失败：%v。当前「使用代理」开关是关的——若这台服务器不能直连 Telegram，请打开卡片上的「使用代理」开关（代理地址用设置里的「网络代理」）后重新扫码，不用重启。", err)
}

// preflight 扫码/下载前先拨一次 Telegram DC，失败立刻分类报错，
// 不让 gotd 在连接层无限重试把二维码生成挂死。
func preflight(ctx context.Context, dial dcs.DialFunc, display string) error {
	pctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	conn, err := dial(pctx, "tcp", preflightAddr)
	if err != nil {
		return fmt.Errorf("%s", classifyConnError(display, err))
	}
	_ = conn.Close()
	return nil
}
