package server

// clawbot_e2e_test.go：ClawBot（微信个人号官方 Bot，iLink 协议）通道的服务端
// 端到端验证。对端用 httptest 假 iLink 服务器，覆盖完整链路：
//
//	扫码授权（login/start → poll → confirmed 落库+拉起监控）
//	→ 长轮询收消息 → 白名单 → 抽链接 → SSRF → 同一任务队列
//	→ 带 context_token 回执到微信（sendmessage 被真的调到）
//	→ 无链接消息静默忽略（不回消息、不建任务）
//	→ 解除授权清凭据。
//
// 协议形状按官方插件 @tencent-weixin/openclaw-weixin 的线上行为锁定。

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/huluohu/raccoon/internal/ilinkbot"
	"github.com/huluohu/raccoon/internal/store"
)

// fakeIlink 假 iLink 服务器：可编程的扫码状态与消息队列。
type fakeIlink struct {
	t  *testing.T
	mu sync.Mutex
	// qrStatus 每次扫码轮询回的状态（confirmed 时带凭据）。
	qrStatus map[string]any
	// msgs 待投递消息（getupdates 逐批吐出）。
	msgsCh chan []map[string]any
	// sends 已发出的 sendmessage 请求体。
	sends []map[string]any
	srv   *httptest.Server
}

func newFakeIlink(t *testing.T) *fakeIlink {
	f := &fakeIlink{t: t, msgsCh: make(chan []map[string]any, 16), qrStatus: map[string]any{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/ilink/bot/get_bot_qrcode", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ret":0,"qrcode":"qc-1","qrcode_img_content":"https://liteapp.weixin.qq.com/q/abc?qrcode=qc-1"}`))
	})
	mux.HandleFunc("/ilink/bot/get_qrcode_status", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		body := f.qrStatus
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	})
	mux.HandleFunc("/ilink/bot/getupdates", func(w http.ResponseWriter, r *http.Request) {
		var batch []map[string]any
		select {
		case batch = <-f.msgsCh:
		case <-time.After(120 * time.Millisecond):
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ret": 0, "msgs": batch, "get_updates_buf": "buf-1", "longpolling_timeout_ms": 1000,
		})
	})
	mux.HandleFunc("/ilink/bot/sendmessage", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.sends = append(f.sends, body)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ret":0,"message_id":123456789}`))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// notifystart 等辅助端点一律 200 空对象。
		_, _ = w.Write([]byte(`{"ret":0}`))
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeIlink) base() string { return f.srv.URL }

func (f *fakeIlink) confirmed(baseurl string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.qrStatus = map[string]any{
		"status": "confirmed", "bot_token": "tk-1", "ilink_bot_id": "bot-1@im.bot",
		"ilink_user_id": "owner@im.wechat", "baseurl": baseurl,
	}
}

func (f *fakeIlink) pushText(from, text, ctxToken string) {
	f.msgsCh <- []map[string]any{{
		"from_user_id": from, "to_user_id": "bot-1@im.bot",
		"message_type": 1, "message_state": 2, "context_token": ctxToken,
		"item_list": []map[string]any{{"type": 1, "text_item": map[string]any{"text": text}}},
	}}
}

func (f *fakeIlink) sentTexts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []string{}
	for _, s := range f.sends {
		msg, _ := s["msg"].(map[string]any)
		items, _ := msg["item_list"].([]any)
		if len(items) == 0 {
			continue
		}
		item, _ := items[0].(map[string]any)
		textItem, _ := item["text_item"].(map[string]any)
		text, _ := textItem["text"].(string)
		out = append(out, text)
	}
	return out
}

// clawbotLogin 走真实 HTTP 完成一次扫码授权（session 通道 + CSRF）。
func clawbotLogin(t *testing.T, baseURL string, cookie *http.Cookie, csrf string) {
	t.Helper()
	_, raw, _ := secDoBody(t, http.MethodPost, baseURL+"/api/v1/integrations/clawbot/login/start", "{}",
		secOpts{cookie: cookie, csrf: csrf})
	var start struct {
		SessionID string `json:"session_id"`
		QRContent string `json:"qr_content"`
	}
	if err := json.Unmarshal([]byte(raw), &start); err != nil || start.SessionID == "" {
		t.Fatalf("login/start 应返回会话与二维码: %v（%s）", err, raw)
	}
	if start.QRContent == "" {
		t.Fatalf("login/start 应返回二维码内容（%s）", raw)
	}
	// 轻轮询直到 connected（服务端持有真正的微信长轮询）。
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		_, raw, _ = secDoBody(t, http.MethodPost, baseURL+"/api/v1/integrations/clawbot/login/poll",
			fmt.Sprintf(`{"session_id":%q}`, start.SessionID), secOpts{cookie: cookie, csrf: csrf})
		var out struct {
			State struct {
				Status    string `json:"status"`
				Connected bool   `json:"connected"`
			} `json:"state"`
		}
		if err := json.Unmarshal([]byte(raw), &out); err == nil && out.State.Connected {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("扫码授权未在期限内完成（最后应答 %s）", raw)
}

// clawbotWaitFor 等到条件成立（后台长轮询是异步的）。
func clawbotWaitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("等待 %s 超时", what)
}

// clawbotTaskCount 当前库里的任务数。
func clawbotTaskCount(t *testing.T, srv *Server) int {
	t.Helper()
	res, err := srv.store.ListTasks(store.TaskFilter{Limit: 100})
	if err != nil {
		t.Fatalf("查询任务失败: %v", err)
	}
	return len(res.Items)
}

// TestClawBot_扫码授权收链接回执全链路 主路径：授权 → 收消息 → 入队 → 回微信。
func TestClawBot_扫码授权收链接回执全链路(t *testing.T) {
	srv, baseURL, _, _ := newSecEnv(t)
	fake := newFakeIlink(t)
	cookie, csrf := secLoginSession(t, baseURL, "sectest", "Passw0rd-123")

	// 换上指向假服务器的登录会话管理器（回调仍走真实落库+拉起逻辑）。
	srv.clawbotLogins = ilinkbot.NewLoginManager(fake.base(), srv.onClawbotConfirmed)
	t.Cleanup(srv.stopClawbot)
	fake.confirmed(fake.base())

	clawbotLogin(t, baseURL, cookie, csrf)

	// 授权凭据落库 + 监控已拉起。
	clawbotWaitFor(t, "授权凭据落库", func() bool { return srv.clawbotAuthorized() })
	clawbotWaitFor(t, "监控运行", func() bool { return srv.clawbotBot != nil && srv.clawbotBot.Running() })

	// 微信发一条带链接的消息 → 建任务 + 回执到微信。
	fake.pushText("wxuser@im.wechat", "帮我下 https://www.bilibili.com/video/BV1xx411c7mD 谢谢", "ctx-1")
	clawbotWaitFor(t, "任务入库", func() bool {
		res, err := srv.store.ListTasks(store.TaskFilter{Limit: 100})
		if err != nil {
			return false
		}
		for _, it := range res.Items {
			if it.Source == "clawbot" && it.SourceRef == "clawbot:wxuser@im.wechat" &&
				strings.Contains(it.URL, "bilibili.com") {
				return true
			}
		}
		return false
	})
	clawbotWaitFor(t, "微信回执", func() bool {
		for _, s := range fake.sentTexts() {
			if strings.Contains(s, "已入队 1 个下载任务") {
				return true
			}
		}
		return false
	})

	// 纯聊天：无链接 → 静默忽略（不回消息、不建任务）。
	before := len(fake.sentTexts())
	tasksBefore := clawbotTaskCount(t, srv)
	fake.pushText("wxuser@im.wechat", "今天吃啥", "ctx-2")
	time.Sleep(700 * time.Millisecond)
	if len(fake.sentTexts()) != before {
		t.Fatalf("无链接消息不该回微信，实际回执 %+v", fake.sentTexts())
	}
	if clawbotTaskCount(t, srv) != tasksBefore {
		t.Fatalf("无链接消息不该建任务")
	}
}

// TestClawBot_白名单外静默 白名单配置后，名单外的消息不建任务也不回话。
func TestClawBot_白名单外静默(t *testing.T) {
	srv, baseURL, _, _ := newSecEnv(t)
	if err := srv.cfg.Set("clawbot.allowed_users", "boss@im.wechat"); err != nil {
		t.Fatalf("设置白名单失败: %v", err)
	}
	fake := newFakeIlink(t)
	cookie, csrf := secLoginSession(t, baseURL, "sectest", "Passw0rd-123")
	srv.clawbotLogins = ilinkbot.NewLoginManager(fake.base(), srv.onClawbotConfirmed)
	t.Cleanup(srv.stopClawbot)
	fake.confirmed(fake.base())
	clawbotLogin(t, baseURL, cookie, csrf)
	clawbotWaitFor(t, "监控运行", func() bool { return srv.clawbotBot != nil && srv.clawbotBot.Running() })

	fake.pushText("stranger@im.wechat", "https://www.bilibili.com/video/BV1xx411c7mD", "ctx-3")
	time.Sleep(700 * time.Millisecond)
	if clawbotTaskCount(t, srv) != 0 {
		t.Fatalf("白名单外的消息不该建任务")
	}
	if len(fake.sentTexts()) != 0 {
		t.Fatalf("白名单外不该回微信，实际 %+v", fake.sentTexts())
	}
}

// TestClawBot_状态与登出 状态接口要登录；登出清凭据停监控。
func TestClawBot_状态与登出(t *testing.T) {
	srv, baseURL, _, _ := newSecEnv(t)
	// 匿名读状态 401。
	code, _, _ := secDoBody(t, http.MethodGet, baseURL+"/api/v1/integrations/clawbot/status", "", secOpts{})
	if code != http.StatusUnauthorized {
		t.Fatalf("匿名读 ClawBot 状态应 401，实际 %d", code)
	}
	fake := newFakeIlink(t)
	cookie, csrf := secLoginSession(t, baseURL, "sectest", "Passw0rd-123")
	srv.clawbotLogins = ilinkbot.NewLoginManager(fake.base(), srv.onClawbotConfirmed)
	t.Cleanup(srv.stopClawbot)
	fake.confirmed(fake.base())
	clawbotLogin(t, baseURL, cookie, csrf)
	clawbotWaitFor(t, "监控运行", func() bool { return srv.clawbotBot != nil && srv.clawbotBot.Running() })

	// 登出：凭据清空、监控停止。
	code, raw, _ := secDoBody(t, http.MethodPost, baseURL+"/api/v1/integrations/clawbot/logout", "{}",
		secOpts{cookie: cookie, csrf: csrf})
	if code != http.StatusOK {
		t.Fatalf("登出应 200，实际 %d（%s）", code, raw)
	}
	if srv.clawbotAuthorized() {
		t.Fatalf("登出后凭据应清空")
	}
	time.Sleep(300 * time.Millisecond)
	if srv.clawbotBot != nil && srv.clawbotBot.Running() {
		t.Fatalf("登出后监控应停止")
	}
}
