package tguser

import (
	"bufio"
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// echoServer 起一个 TCP echo 服务，返回地址。
func echoServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(c, c); _ = c.Close() }()
		}
	}()
	return ln.Addr().String()
}

func roundTrip(t *testing.T, conn net.Conn) {
	t.Helper()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(conn, buf); err != nil {
		t.Fatal(err)
	}
	if string(buf) != "ping" {
		t.Fatalf("echo = %q", buf)
	}
}

// fakeSocks5 最小 SOCKS5 服务（无认证 + 用户名密码两种），记录请求目标。
func fakeSocks5(t *testing.T, wantUser, wantPass string) (addr string, gotTarget chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	gotTarget = make(chan string, 1)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				br := bufio.NewReader(c)
				head := make([]byte, 2)
				if _, err := io.ReadFull(br, head); err != nil {
					return
				}
				methods := make([]byte, int(head[1]))
				if _, err := io.ReadFull(br, methods); err != nil {
					return
				}
				method := byte(0x00)
				if wantUser != "" {
					method = 0x02
				}
				_, _ = c.Write([]byte{0x05, method})
				if method == 0x02 {
					v := make([]byte, 1)
					if _, err := io.ReadFull(br, v); err != nil {
						return
					}
					ulen := make([]byte, 1)
					_, _ = io.ReadFull(br, ulen)
					user := make([]byte, int(ulen[0]))
					_, _ = io.ReadFull(br, user)
					plen := make([]byte, 1)
					_, _ = io.ReadFull(br, plen)
					pass := make([]byte, int(plen[0]))
					_, _ = io.ReadFull(br, pass)
					if string(user) != wantUser || string(pass) != wantPass {
						_, _ = c.Write([]byte{0x01, 0x01})
						return
					}
					_, _ = c.Write([]byte{0x01, 0x00})
				}
				req := make([]byte, 4)
				if _, err := io.ReadFull(br, req); err != nil {
					return
				}
				var host string
				switch req[3] {
				case 0x01:
					ip := make([]byte, 4)
					_, _ = io.ReadFull(br, ip)
					host = net.IP(ip).String()
				case 0x03:
					l := make([]byte, 1)
					_, _ = io.ReadFull(br, l)
					name := make([]byte, int(l[0]))
					_, _ = io.ReadFull(br, name)
					host = string(name)
				default:
					return
				}
				portB := make([]byte, 2)
				_, _ = io.ReadFull(br, portB)
				target := net.JoinHostPort(host, itoa(int(binary.BigEndian.Uint16(portB))))
				gotTarget <- target
				up, err := net.Dial("tcp", target)
				if err != nil {
					_, _ = c.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
					return
				}
				defer func() { _ = up.Close() }()
				_, _ = c.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0})
				go func() { _, _ = io.Copy(up, br) }()
				_, _ = io.Copy(c, up)
			}(c)
		}
	}()
	return ln.Addr().String(), gotTarget
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func TestProxyDialerSocks5(t *testing.T) {
	echo := echoServer(t)
	proxyAddr, got := fakeSocks5(t, "", "")
	dial, display, err := proxyDialer("socks5://" + proxyAddr)
	if err != nil {
		t.Fatal(err)
	}
	if display != "socks5://"+proxyAddr {
		t.Fatalf("display = %q", display)
	}
	conn, err := dial(context.Background(), "tcp", echo)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	select {
	case target := <-got:
		if target != echo {
			t.Fatalf("代理收到目标 %q，期望 %q（连接没经代理？）", target, echo)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("代理没收到连接请求")
	}
	roundTrip(t, conn)
}

func TestProxyDialerSocks5Auth(t *testing.T) {
	echo := echoServer(t)
	proxyAddr, _ := fakeSocks5(t, "alice", "s3cret")
	dial, display, err := proxyDialer("socks5://alice:s3cret@" + proxyAddr)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(display, "alice") || strings.Contains(display, "s3cret") {
		t.Fatalf("display 泄露凭据: %q", display)
	}
	conn, err := dial(context.Background(), "tcp", echo)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	roundTrip(t, conn)
}

func TestProxyDialerHTTPConnect(t *testing.T) {
	echo := echoServer(t)
	got := make(chan string, 1)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				br := bufio.NewReader(c)
				req, err := http.ReadRequest(br)
				if err != nil || req.Method != http.MethodConnect {
					return
				}
				got <- req.Host
				up, err := net.Dial("tcp", req.Host)
				if err != nil {
					_, _ = c.Write([]byte("HTTP/1.1 502 Bad Gateway\r\n\r\n"))
					return
				}
				defer func() { _ = up.Close() }()
				_, _ = c.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
				go func() { _, _ = io.Copy(up, br) }()
				_, _ = io.Copy(c, up)
			}(c)
		}
	}()
	dial, display, err := proxyDialer("http://user:pass@" + ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(display, "pass") {
		t.Fatalf("display 泄露凭据: %q", display)
	}
	conn, err := dial(context.Background(), "tcp", echo)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	select {
	case target := <-got:
		if target != echo {
			t.Fatalf("CONNECT 目标 %q，期望 %q", target, echo)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("代理没收到 CONNECT")
	}
	roundTrip(t, conn)
}

func TestProxyDialerInvalid(t *testing.T) {
	for _, raw := range []string{"ftp://127.0.0.1:21", "socks5://", "://bad"} {
		if _, _, err := proxyDialer(raw); err == nil {
			t.Fatalf("proxyDialer(%q) 应报错", raw)
		} else if !strings.Contains(err.Error(), "网络代理") {
			t.Fatalf("proxyDialer(%q) 错误没指到填代理处: %v", raw, err)
		}
	}
	dial, display, err := proxyDialer("")
	if err != nil || dial == nil || display != "" {
		t.Fatalf("直连构造异常: display=%q err=%v", display, err)
	}
}

func TestDisplayProxyMasked(t *testing.T) {
	if got := displayProxy("socks5://alice:s3cret@127.0.0.1:7890"); got != "socks5://127.0.0.1:7890" {
		t.Fatalf("displayProxy = %q", got)
	}
	if got := displayProxy(""); got != "" {
		t.Fatalf("displayProxy 空 = %q", got)
	}
}

func TestClassifyConnError(t *testing.T) {
	proxyMsg := classifyConnError("socks5://127.0.0.1:7890", errFake{})
	if !strings.Contains(proxyMsg, "经代理 socks5://127.0.0.1:7890") || !strings.Contains(proxyMsg, "网络代理") {
		t.Fatalf("代理错误文案不清: %s", proxyMsg)
	}
	directMsg := classifyConnError("", errFake{})
	if !strings.Contains(directMsg, "直连") || !strings.Contains(directMsg, "使用代理") {
		t.Fatalf("直连错误文案不清: %s", directMsg)
	}
}

type errFake struct{}

func (errFake) Error() string { return "connection refused" }

// StartQR 预检失败（代理指向关闭端口）应立即进 error 态并说清是代理问题，
// 不挂在 waiting 干等二维码。
func TestStartQRBadProxyFailsFast(t *testing.T) {
	m := New(t.TempDir(), nil, func() (string, bool) { return "socks5://127.0.0.1:1", true })
	if err := m.StartQR(); err != nil {
		t.Fatal(err)
	}
	st := m.Status()
	if st.State != StateError {
		t.Fatalf("state = %q，期望 error", st.State)
	}
	if !strings.Contains(st.Error, "经代理 socks5://127.0.0.1:1") {
		t.Fatalf("error 没说清代理问题: %s", st.Error)
	}
	if st.Proxy != "socks5://127.0.0.1:1" {
		t.Fatalf("status.proxy = %q", st.Proxy)
	}
}

// 代理配置变更下一次扫码立即生效：先坏代理报错，改成好代理再 StartQR 不再报代理错
// （预检目标是真实 DC，这里只验证错误分类随配置走——好代理指向本地假 socks5，
// 它会尝试连真实 DC，离线环境可能失败，但文案必须带新代理地址）。
func TestProxyChangeTakesEffectNextStart(t *testing.T) {
	proxyAddr, _ := fakeSocks5(t, "", "")
	current := "socks5://127.0.0.1:1"
	m := New(t.TempDir(), nil, func() (string, bool) { return current, true })
	_ = m.StartQR()
	if !strings.Contains(m.Status().Error, "127.0.0.1:1") {
		t.Fatalf("首次应报旧代理: %s", m.Status().Error)
	}
	current = "socks5://" + proxyAddr
	_ = m.StartQR()
	st := m.Status()
	if st.Proxy != "socks5://"+proxyAddr {
		t.Fatalf("status.proxy 没跟上新配置: %q", st.Proxy)
	}
	if strings.Contains(st.Error, "127.0.0.1:1") {
		t.Fatalf("仍在报旧代理，配置变更没生效: %s", st.Error)
	}
	if st.State == StateWaiting && m.cancel != nil {
		m.cancel()
	}
}

// 开关开但全局代理为空：明示未配置，不静默直连。
func TestStartQRUseProxyButUnconfigured(t *testing.T) {
	m := New(t.TempDir(), nil, func() (string, bool) { return "", true })
	_ = m.StartQR()
	st := m.Status()
	if st.State != StateError || !strings.Contains(st.Error, "全局代理未配置") {
		t.Fatalf("state=%q error=%q", st.State, st.Error)
	}
	if !st.UseProxy {
		t.Fatal("status.use_proxy 应为 true")
	}
}

// 开关关：即使全局代理填了坏地址也直连，不报代理错（预检直连真实 DC，
// 离线时报直连错——断言不含代理地址即可）。
func TestStartQRProxySwitchOff(t *testing.T) {
	m := New(t.TempDir(), nil, func() (string, bool) { return "socks5://127.0.0.1:1", false })
	_ = m.StartQR()
	st := m.Status()
	if st.UseProxy {
		t.Fatal("status.use_proxy 应为 false")
	}
	if strings.Contains(st.Error, "经代理") {
		t.Fatalf("开关关却走了代理: %s", st.Error)
	}
	if st.State == StateWaiting && m.cancel != nil {
		m.cancel()
	}
}
