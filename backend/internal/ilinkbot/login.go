package ilinkbot

// login.go：扫码授权登录的服务端状态机。
//
// 为什么会话挂在服务端：get_qrcode_status 是 35s 长轮询，浏览器侧轻轮询
// 2s 读一次缓存状态即可；过期自动重取码（≤3 次）、IDC 重定向换基址、
// 验证码喂入这些细节都留在服务端，前端只看状态字段。
//
// 状态全集（对齐官方 waitForWeixinLogin）：
//   wait → scaned → (need_verifycode → scaned)* → confirmed
//   分支：expired（重取码）/ verify_code_blocked（错太多次）/ binded_redirect
//   （该微信已绑过别的 Bot 服务）/ 超时失败。

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// 扫码有效期与刷新上限（对齐官方 ACTIVE_LOGIN_TTL_MS / MAX_QR_REFRESH_COUNT）。
const (
	loginTTL      = 5 * time.Minute
	maxQRRefresh  = 3
	loginDeadline = 8 * time.Minute
	purgeInterval = time.Minute
)

// LoginState 一次扫码会话对外可见的状态（前端轻轮询读的就是它）。
type LoginState struct {
	// Status: starting / wait / scaned / need_verifycode / expired /
	// verify_code_blocked / binded_redirect / connected / failed / timeout
	Status string `json:"status"`
	// QRContent 当前有效的二维码内容（编码成二维码图的 URL）；过期重取后更新。
	QRContent string `json:"qr_content,omitempty"`
	// Message 给用户看的一句话。
	Message string `json:"message,omitempty"`
	// Connected 以下字段仅在 connected 时有值。
	Connected bool   `json:"connected"`
	BotToken  string `json:"-"`
	BotID     string `json:"bot_id,omitempty"`
	UserID    string `json:"user_id,omitempty"`
	BaseURL   string `json:"-"`
}

// LoginResult 登录成功后的凭据（保存进配置中心并启动监控）。
type LoginResult struct {
	BotToken string
	BotID    string
	UserID   string
	BaseURL  string
}

// loginSession 服务端持有的一次扫码会话。
type loginSession struct {
	id         string
	qrcode     string
	qrContent  string
	pollBase   string // IDC 重定向后的轮询基址
	verifyCh   chan string
	verifyCode string
	startedAt  time.Time
	refreshes  int

	mu    sync.RWMutex
	state LoginState
}

func (s *loginSession) snapshot() LoginState {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cp := s.state
	return cp
}

func (s *loginSession) setState(st LoginState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state = st
}

// LoginManager 扫码会话集合。
type LoginManager struct {
	// Base 扫码接口基址（默认 FixedBaseURL；测试注入替身服务器）。
	Base string
	// OnConfirmed 登录成功回调（保存凭据、启动监控）。失败不影响登录流程本身。
	OnConfirmed func(LoginResult)

	mu       sync.Mutex
	sessions map[string]*loginSession
}

// NewLoginManager 构造并启动过期清理。
func NewLoginManager(base string, onConfirmed func(LoginResult)) *LoginManager {
	if base == "" {
		base = FixedBaseURL
	}
	m := &LoginManager{Base: base, OnConfirmed: onConfirmed, sessions: map[string]*loginSession{}}
	go m.purgeLoop()
	return m
}

// Start 发起一次扫码会话：取二维码并后台跑状态机。返回会话 ID 与二维码内容。
func (m *LoginManager) Start(ctx context.Context) (string, string, error) {
	client := NewClient(m.Base, "")
	qr, err := client.GetBotQRCode(ctx)
	if err != nil {
		return "", "", err
	}
	sess := &loginSession{
		id:        fmt.Sprintf("wxlogin-%d", time.Now().UnixNano()),
		qrcode:    qr.QRCode,
		qrContent: qr.QRContent,
		pollBase:  m.Base,
		verifyCh:  make(chan string, 1),
		startedAt: time.Now(),
	}
	sess.setState(LoginState{Status: "wait", QRContent: qr.QRContent, Message: "用手机微信扫码，按提示完成授权"})
	m.mu.Lock()
	m.sessions[sess.id] = sess
	m.mu.Unlock()
	go m.run(context.Background(), sess)
	return sess.id, qr.QRContent, nil
}

// Verify 喂入手机微信上显示的数字验证码。
func (m *LoginManager) Verify(sessionID, code string) {
	m.mu.Lock()
	sess := m.sessions[sessionID]
	m.mu.Unlock()
	if sess == nil {
		return
	}
	sess.mu.Lock()
	sess.verifyCode = code
	sess.mu.Unlock()
	select {
	case sess.verifyCh <- code:
	default:
	}
}

// State 读会话当前状态（前端轻轮询）。会话不存在返回 nil。
func (m *LoginManager) State(sessionID string) *LoginState {
	m.mu.Lock()
	sess := m.sessions[sessionID]
	m.mu.Unlock()
	if sess == nil {
		return nil
	}
	st := sess.snapshot()
	return &st
}

// run 登录状态机主循环（每会话一个 goroutine）。
func (m *LoginManager) run(ctx context.Context, sess *loginSession) {
	deadline := time.Now().Add(loginDeadline)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return
		}
		sess.mu.RLock()
		code := sess.verifyCode
		pollBase := sess.pollBase
		sess.mu.RUnlock()
		client := NewClient(pollBase, "")
		st := client.PollQRStatus(ctx, sess.qrcode, code)
		switch st.Status {
		case "wait":
			// 保持当前提示不变（初始态就是 wait；扫过码后偶回 wait 不回退文案）。
		case "scaned":
			if sess.snapshot().Status != "scaned" {
				sess.setState(LoginState{Status: "scaned", QRContent: sess.qrContent, Message: "已扫码，请在手机上确认"})
			}
		case "need_verifycode":
			sess.setState(LoginState{Status: "need_verifycode", QRContent: sess.qrContent,
				Message: "请输入手机微信上显示的数字，完成连接验证"})
			// 等用户喂码（有超时兜底，循环继续靠 deadline 收口）
			select {
			case c := <-sess.verifyCh:
				sess.mu.Lock()
				sess.verifyCode = c
				sess.mu.Unlock()
			case <-time.After(90 * time.Second):
			case <-ctx.Done():
				return
			}
		case "expired":
			sess.refreshes++
			if sess.refreshes > maxQRRefresh {
				sess.setState(LoginState{Status: "failed", Message: "二维码多次失效，请重新发起扫码"})
				m.remove(sess.id)
				return
			}
			qr, err := client.GetBotQRCode(ctx)
			if err != nil {
				sess.setState(LoginState{Status: "failed", Message: "刷新二维码失败：" + err.Error()})
				m.remove(sess.id)
				return
			}
			sess.mu.Lock()
			sess.qrcode = qr.QRCode
			sess.qrContent = qr.QRContent
			sess.verifyCode = ""
			sess.mu.Unlock()
			sess.setState(LoginState{Status: "wait", QRContent: qr.QRContent, Message: "二维码已更新，请重新扫码"})
		case "verify_code_blocked":
			sess.setState(LoginState{Status: "failed", Message: "验证码错误次数过多，请稍后再试"})
			m.remove(sess.id)
			return
		case "binded_redirect":
			sess.setState(LoginState{Status: "binded_redirect",
				Message: "该微信已绑定过其他机器人服务，请先在原服务里解绑后再扫码"})
			m.remove(sess.id)
			return
		case "scaned_but_redirect":
			if st.RedirectHost != "" {
				sess.mu.Lock()
				sess.pollBase = "https://" + st.RedirectHost
				sess.mu.Unlock()
			}
		case "confirmed":
			if st.BotToken == "" || st.BotID == "" {
				sess.setState(LoginState{Status: "failed", Message: "授权完成但服务端未返回凭据，请重试"})
				m.remove(sess.id)
				return
			}
			base := st.BaseURL
			if base == "" {
				base = FixedBaseURL
			}
			sess.setState(LoginState{
				Status: "connected", Connected: true,
				QRContent: "", Message: "已连接微信 ClawBot",
				BotToken: st.BotToken, BotID: st.BotID, UserID: st.UserID, BaseURL: base,
			})
			if m.OnConfirmed != nil {
				m.OnConfirmed(LoginResult{
					BotToken: st.BotToken, BotID: st.BotID, UserID: st.UserID, BaseURL: base,
				})
			}
			m.remove(sess.id)
			return
		default:
			// 未知状态按 wait 处理，不中断。
		}
		select {
		case <-time.After(time.Second):
		case <-ctx.Done():
			return
		}
	}
	sess.mu.Lock()
	if sess.snapshot().Status != "connected" {
		sess.setState(LoginState{Status: "timeout", Message: "扫码超时，请重新发起"})
	}
	sess.mu.Unlock()
	m.remove(sess.id)
}

func (m *LoginManager) remove(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	// connected 的会话保留一小会供前端读到最终态；由 purgeLoop 收尾。
	if s, ok := m.sessions[id]; ok && s.snapshot().Status != "connected" {
		delete(m.sessions, id)
	}
}

func (m *LoginManager) purgeLoop() {
	ticker := time.NewTicker(purgeInterval)
	for range ticker.C {
		m.mu.Lock()
		now := time.Now()
		for id, s := range m.sessions {
			if now.Sub(s.startedAt) > loginTTL*4 {
				delete(m.sessions, id)
			}
		}
		m.mu.Unlock()
	}
}
