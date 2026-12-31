package engine

// webpage_cdp.go：最小 Chrome DevTools Protocol 客户端（网页存档渲染路）。
//
// 为什么不用 chromedp：它拖一串依赖且版本与 Go 1.21 工具链的兼容要逐个核；
// 我们需要的 CDP 面很小（建 target、注入 Cookie、导航、evaluate、截图），
// nhooyr.io/websocket 已是间接依赖（gotd 带的），升为直接依赖即可。
//
// 进程管理：chrome 以进程组启动，ctx 取消杀整组（与 proc.go 引擎契约一致）；
// user-data-dir 用临时目录，任务结束删除——登录态只靠凭据中心 Cookie 注入，
// 不在磁盘留浏览器 profile。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"nhooyr.io/websocket"
)

type cdpClient struct {
	ws        *websocket.Conn
	mu        sync.Mutex
	nextID    int64
	pending   map[int64]chan cdpResponse
	sessionID string
	proxyUser string // 代理认证（CDP Fetch.authRequired 应答；--proxy-server 不支持带认证）
	proxyPass string
	cmd       *exec.Cmd
	profile   string
	done      chan struct{}
	exited    chan struct{} // 浏览器进程退出信号（启动期早退快速失败，不等满 20s）
}

type cdpResponse struct {
	ID        int64           `json:"id"`
	SessionID string          `json:"sessionId"`
	Result    json.RawMessage `json:"result"`
	Error     *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// launchChrome 启动 headless Chrome 并连上 browser 级 CDP。
// proxy 为空=直连。chromeBin 由调用方探测（chrome-headless-shell 优先）。
func launchChrome(ctx context.Context, chromeBin, proxy string) (*cdpClient, error) {
	profile, err := os.MkdirTemp("", "raccoon-webpage-profile-*")
	if err != nil {
		return nil, err
	}
	args := []string{
		"--no-sandbox",
		"--disable-gpu",
		"--disable-dev-shm-usage",
		"--disable-extensions",
		"--no-first-run",
		"--mute-audio",
		"--lang=zh-CN",
		"--window-size=1280,900",
		"--remote-debugging-port=0",
		"--user-data-dir=" + profile,
	}
	// headless-shell 本身就是 headless，再传 --headless 在部分版本会报错；
	// 完整版 Chrome 需要 --headless=new。
	if !strings.Contains(filepath.Base(chromeBin), "headless-shell") {
		args = append([]string{"--headless=new"}, args...)
	}
	proxyUser, proxyPass := "", ""
	if proxy != "" {
		if p := chromeProxyArg(proxy); p != "" {
			args = append(args, "--proxy-server="+p)
		}
		if u, err := url.Parse(proxy); err == nil && u.User != nil {
			proxyUser = u.User.Username()
			proxyPass, _ = u.User.Password()
		}
	}
	args = append(args, "about:blank")
	cmd := exec.Command(chromeBin, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var stderrBuf bytes.Buffer
	cmd.Stdout = nil
	cmd.Stderr = &stderrBuf
	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(profile)
		return nil, fmt.Errorf("启动浏览器失败: %w", err)
	}
	c := &cdpClient{
		proxyUser: proxyUser,
		proxyPass: proxyPass,
		pending:   map[int64]chan cdpResponse{},
		cmd:       cmd,
		profile:   profile,
		done:      make(chan struct{}),
		exited:    make(chan struct{}),
	}
	go func() {
		_ = cmd.Wait()
		close(c.exited)
	}()
	// ctx 取消杀进程组（用户取消/停机中断时不留孤儿浏览器）。
	go func() {
		select {
		case <-ctx.Done():
			c.kill()
		case <-c.done:
		}
	}()

	portFile := filepath.Join(profile, "DevToolsActivePort")
	deadline := time.Now().Add(20 * time.Second)
	var wsURL string
	for time.Now().Before(deadline) {
		select {
		case <-c.exited:
			detail := strings.TrimSpace(stderrBuf.String())
			if len(detail) > 400 {
				detail = detail[len(detail)-400:]
			}
			c.Close()
			return nil, fmt.Errorf("浏览器进程启动后退出: %s", detail)
		default:
		}
		if ctx.Err() != nil {
			c.Close()
			return nil, ctx.Err()
		}
		data, err := os.ReadFile(portFile)
		if err == nil {
			lines := strings.Split(strings.TrimSpace(string(data)), "\n")
			if len(lines) >= 2 {
				port, perr := strconv.Atoi(strings.TrimSpace(lines[0]))
				if perr == nil && port > 0 {
					wsURL = fmt.Sprintf("ws://127.0.0.1:%d%s", port, strings.TrimSpace(lines[1]))
					break
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if wsURL == "" {
		detail := strings.TrimSpace(stderrBuf.String())
		if len(detail) > 400 {
			detail = detail[len(detail)-400:]
		}
		c.Close()
		return nil, fmt.Errorf("浏览器启动超时（未生成 DevToolsActivePort）: %s", detail)
	}
	dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(dialCtx, wsURL, nil)
	if err != nil {
		c.Close()
		return nil, fmt.Errorf("连接浏览器 CDP 失败: %w", err)
	}
	ws.SetReadLimit(64 << 20) // DOM/截图 base64 可达数十 MB
	c.ws = ws
	go c.readLoop()
	return c, nil
}

// chromeProxyArg 把 net.proxy 转成 --proxy-server 参数。
// Chrome 不支持 flag 里带代理认证（userinfo 会被忽略/报错），剥掉；
// 需要认证的代理在渲染路会连不上，静态路（monolith 环境变量）仍可用——
// 调用方据此在事件里明示。
func chromeProxyArg(proxy string) string {
	p := strings.TrimSpace(proxy)
	if p == "" {
		return ""
	}
	if i := strings.Index(p, "://"); i >= 0 {
		scheme, rest := p[:i], p[i+3:]
		if j := strings.LastIndex(rest, "@"); j >= 0 {
			rest = rest[j+1:]
		}
		return scheme + "://" + rest
	}
	return p
}

func (c *cdpClient) readLoop() {
	for {
		_, data, err := c.ws.Read(context.Background())
		if err != nil {
			c.mu.Lock()
			for id, ch := range c.pending {
				ch <- cdpResponse{ID: id, Error: &struct {
					Code    int    `json:"code"`
					Message string `json:"message"`
				}{Code: -1, Message: "CDP 连接断开: " + err.Error()}}
				delete(c.pending, id)
			}
			c.mu.Unlock()
			return
		}
		var resp cdpResponse
		if err := json.Unmarshal(data, &resp); err != nil {
			continue
		}
		if resp.ID == 0 {
			go c.handleEvent(data) // 必须异步：call 等的响应要靠本 readLoop 读，同步会死锁
			continue
		}
		c.mu.Lock()
		ch, ok := c.pending[resp.ID]
		if ok {
			delete(c.pending, resp.ID)
		}
		c.mu.Unlock()
		if ok {
			ch <- resp
		}
	}
}

// call 发一条 CDP 命令并等响应。session=true 时带 target sessionId。
func (c *cdpClient) call(ctx context.Context, session bool, method string, params any) (json.RawMessage, error) {
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	ch := make(chan cdpResponse, 1)
	c.pending[id] = ch
	c.mu.Unlock()

	msg := map[string]any{"id": id, "method": method}
	if params != nil {
		msg["params"] = params
	}
	if session && c.sessionID != "" {
		msg["sessionId"] = c.sessionID
	}
	data, err := json.Marshal(msg)
	if err != nil {
		return nil, err
	}
	if err := c.ws.Write(ctx, websocket.MessageText, data); err != nil {
		return nil, fmt.Errorf("CDP 发送 %s 失败: %w", method, err)
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case resp := <-ch:
		if resp.Error != nil {
			return nil, fmt.Errorf("CDP %s 错误 %d: %s", method, resp.Error.Code, resp.Error.Message)
		}
		return resp.Result, nil
	}
}

// attach 建 target 并 attach（flatten 模式），之后命令走 session。
func (c *cdpClient) attach(ctx context.Context) error {
	raw, err := c.call(ctx, false, "Target.createTarget", map[string]any{"url": "about:blank"})
	if err != nil {
		return err
	}
	var created struct {
		TargetID string `json:"targetId"`
	}
	if err := json.Unmarshal(raw, &created); err != nil || created.TargetID == "" {
		return fmt.Errorf("创建浏览器 target 失败")
	}
	raw, err = c.call(ctx, false, "Target.attachToTarget", map[string]any{
		"targetId": created.TargetID, "flatten": true,
	})
	if err != nil {
		return err
	}
	var attached struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(raw, &attached); err != nil || attached.SessionID == "" {
		return fmt.Errorf("attach 浏览器 target 失败")
	}
	c.sessionID = attached.SessionID
	if c.proxyUser != "" {
		// 代理认证：--proxy-server 带不了 userinfo，靠 Fetch.authRequired 应答。
		if _, err := c.call(ctx, true, "Fetch.enable", map[string]any{
			"handleAuthRequests": true,
		}); err != nil {
			return err
		}
	}
	for _, m := range []string{"Page.enable", "Network.enable", "Runtime.enable"} {
		if _, err := c.call(ctx, true, m, nil); err != nil {
			return err
		}
	}
	return nil
}

// evaluate 在页面里执行 JS 并按值返回（awaitPromise）。
func (c *cdpClient) evaluate(ctx context.Context, expr string) (json.RawMessage, error) {
	raw, err := c.call(ctx, true, "Runtime.evaluate", map[string]any{
		"expression":    expr,
		"returnByValue": true,
		"awaitPromise":  true,
	})
	if err != nil {
		return nil, err
	}
	var out struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	if out.ExceptionDetails != nil {
		return nil, fmt.Errorf("页面脚本执行失败: %s", out.ExceptionDetails.Text)
	}
	return out.Result.Value, nil
}

func (c *cdpClient) kill() {
	if c.cmd != nil && c.cmd.Process != nil {
		_ = syscall.Kill(-c.cmd.Process.Pid, syscall.SIGKILL)
	}
}

func (c *cdpClient) Close() {
	select {
	case <-c.done:
	default:
		close(c.done)
	}
	if c.ws != nil {
		_ = c.ws.Close(websocket.StatusNormalClosure, "")
	}
	c.kill()
	if c.exited != nil {
		<-c.exited // Wait 已由启动期 goroutine 收尸，这里等它结束
	}
	if c.profile != "" {
		_ = os.RemoveAll(c.profile)
	}
}

// handleEvent 处理 Fetch 域事件：代理认证应答 + 暂停请求放行。
func (c *cdpClient) handleEvent(data []byte) {
	var ev struct {
		Method string `json:"method"`
		Params struct {
			RequestID     string `json:"requestId"`
			AuthChallenge struct {
				Source string `json:"source"`
			} `json:"authChallenge"`
		} `json:"params"`
	}
	if json.Unmarshal(data, &ev) != nil || ev.Params.RequestID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	switch ev.Method {
	case "Fetch.authRequired":
		if ev.Params.AuthChallenge.Source == "Proxy" && c.proxyUser != "" {
			_, _ = c.call(ctx, true, "Fetch.continueWithAuth", map[string]any{
				"requestId": ev.Params.RequestID,
				"authChallengeResponse": map[string]any{
					"response": "ProvideCredentials",
					"username": c.proxyUser,
					"password": c.proxyPass,
				},
			})
		} else {
			_, _ = c.call(ctx, true, "Fetch.continueWithAuth", map[string]any{
				"requestId":             ev.Params.RequestID,
				"authChallengeResponse": map[string]any{"response": "Default"},
			})
		}
	case "Fetch.requestPaused":
		_, _ = c.call(ctx, true, "Fetch.continueRequest", map[string]any{
			"requestId": ev.Params.RequestID,
		})
	}
}
