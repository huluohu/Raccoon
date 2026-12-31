// Package tguser：Telegram 账号扫码登录 + MTProto 帖子媒体下载。
//
// 为什么需要：频道被 Telegram 网页端限制展示（违规封禁/私有）时，
// embed 公开页拿不到媒体（2026-12-30 实测 pppp1993）；用户在 App 里
// 能看的帖子，用他自己的登录会话经 MTProto 可拉取。登录走官方 QR
// 流程（auth.exportLoginToken，tg://login?token=...），用户用
// Telegram App 扫码确认，本服务不接触手机号/验证码/密码。
//
// 会话文件落数据目录 telegram/ 子目录（目录 0700、文件 0600，
// gotd FileStorage 本身以 0600 写）；二维码 token 与会话内容不进日志。
package tguser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/dcs"
	"github.com/gotd/td/telegram/downloader"
	"github.com/gotd/td/tg"
)

// 公开客户端 api_id/api_hash（Telegram Desktop）。自托管工具普遍内置
// 公开值开箱即用；风险：Telegram 条款上 api_id 应自有，滥用公开值
// 理论上有被限/封号风险。设置里填自有 telegram.api_id/api_hash
// （my.telegram.org 申请）即覆盖默认，推荐长期使用自有值。
const (
	defaultAPIID   = 2040
	defaultAPIHash = "b18441a1ff607e10a989891a5462e627"
)

// State 扫码登录状态机。
type State string

const (
	StateIdle       State = "idle"
	StateWaiting    State = "waiting"    // 二维码已生成，等扫码确认
	StateConfirming State = "confirming" // 已扫码确认，正在完成登录（导入会话）
	StateAuthorized State = "authorized" // 已登录
	StateError      State = "error"
)

// User 已登录账号（展示用）。
type User struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Username string `json:"username,omitempty"`
}

// Status 对外状态快照（不含任何 token/会话内容）。
type Status struct {
	LoggedIn  bool   `json:"logged_in"`
	State     State  `json:"state"`
	User      *User  `json:"user,omitempty"`
	QRURL     string `json:"url,omitempty"` // 仅 waiting 时给前端渲染二维码
	ExpiresIn int    `json:"expires_in,omitempty"`
	Error     string `json:"error,omitempty"`
	// Proxy 全局代理的脱敏展示（scheme://host:port，不带账号密码）；
	// 空 = 全局代理未配置。卡片只读明示，不在此填地址。
	Proxy string `json:"proxy,omitempty"`
	// UseProxy「使用代理」开关当前状态（开 = 走全局 net.proxy，关 = 直连）。
	UseProxy bool `json:"use_proxy"`
}

// CredsFunc 返回用户自填 api_id/api_hash（0/"" = 用内置公开值）。
type CredsFunc func() (apiID int, apiHash string)

// Manager 持有会话路径与扫码登录状态。并发安全。
type Manager struct {
	dir     string // <dataDir>/telegram
	creds   CredsFunc
	proxyFn ProxyFunc // 现读 net.proxy，变更下一次扫码/下载立即生效

	mu       sync.Mutex
	state    State
	qrURL    string
	qrExpiry time.Time
	user     *User
	errText  string
	cancel   context.CancelFunc // 进行中的扫码流程取消句柄

	// sessMu 会话文件互斥：每次 newClient 都指向同一个 session.json（gotd
	// FileStorage 各自 load/save），并发 Run=写覆盖丢 auth key=登录态损坏
	// 被登出。扫码登录/下载/登出全在这里串行（2026-12-31 功能审查修）。
	sessMu sync.Mutex
}

// New 构造；dataDir 为数据根目录。已存在会话时恢复已登录展示状态。
func New(dataDir string, creds CredsFunc, proxyFn ProxyFunc) *Manager {
	m := &Manager{dir: filepath.Join(dataDir, "telegram"), creds: creds, proxyFn: proxyFn, state: StateIdle}
	if u, err := m.loadAccount(); err == nil && u != nil && m.hasSession() {
		m.user = u
		m.state = StateAuthorized
	}
	return m
}

func (m *Manager) sessionPath() string { return filepath.Join(m.dir, "session.json") }
func (m *Manager) accountPath() string { return filepath.Join(m.dir, "account.json") }

func (m *Manager) hasSession() bool {
	st, err := os.Stat(m.sessionPath())
	return err == nil && st.Size() > 0
}

// LoggedIn 是否已有可用会话（下载回退判定用）。
func (m *Manager) LoggedIn() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state == StateAuthorized && m.hasSession()
}

func (m *Manager) apiCreds() (int, string) {
	if m.creds != nil {
		if id, hash := m.creds(); id > 0 && strings.TrimSpace(hash) != "" {
			return id, strings.TrimSpace(hash)
		}
	}
	return defaultAPIID, defaultAPIHash
}

// proxyConf 当前代理配置（全局地址 + 开关；无配置函数时直连）。
func (m *Manager) proxyConf() (raw string, useProxy bool) {
	if m.proxyFn == nil {
		return "", false
	}
	return m.proxyFn()
}

// effectiveProxy 实际生效的代理地址：开关关 = 直连（空）。
func (m *Manager) effectiveProxy() string {
	raw, use := m.proxyConf()
	if !use {
		return ""
	}
	return raw
}

// newClient 按当前代理配置建 MTProto 客户端；返回脱敏代理展示名
// （空 = 直连）。代理配置非法时报错，不静默降级直连。
func (m *Manager) newClient(dispatcher telegram.UpdateHandler) (*telegram.Client, string, error) {
	dial, display, err := proxyDialer(m.effectiveProxy())
	if err != nil {
		return nil, "", err
	}
	id, hash := m.apiCreds()
	opts := telegram.Options{
		SessionStorage: &session.FileStorage{Path: m.sessionPath()},
		Resolver:       dcs.Plain(dcs.PlainOptions{Dial: dial}),
	}
	if dispatcher != nil {
		opts.UpdateHandler = dispatcher
	}
	return telegram.NewClient(id, hash, opts), display, nil
}

// preflightConn 扫码/下载前连通性预检（代理或直连拨一次 Telegram DC）。
func (m *Manager) preflightConn(ctx context.Context) error {
	raw, use := m.proxyConf()
	if use && strings.TrimSpace(raw) == "" {
		return fmt.Errorf("全局代理未配置：「使用代理」开关开着，但设置里的「网络代理」是空的——去设置填网络代理，或在卡片上关掉开关改直连")
	}
	dial, display, err := proxyDialer(m.effectiveProxy())
	if err != nil {
		return err
	}
	return preflight(ctx, dial, display)
}

func (m *Manager) ensureDir() error {
	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		return err
	}
	return os.Chmod(m.dir, 0o700)
}

// Status 当前状态快照。
func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	raw, use := m.proxyConf()
	st := Status{State: m.state, User: m.user, Error: m.errText, Proxy: displayProxy(raw), UseProxy: use}
	st.LoggedIn = m.state == StateAuthorized && m.hasSession()
	if m.state == StateWaiting && m.qrURL != "" {
		st.QRURL = m.qrURL
		if d := time.Until(m.qrExpiry); d > 0 {
			st.ExpiresIn = int(d.Seconds())
		}
	}
	return st
}

// StartQR 启动扫码登录流程（异步）：生成二维码 → 等扫码 → 落会话。
// token 过期自动刷新二维码，直到成功/出错/5 分钟超时。
func (m *Manager) StartQR() error {
	m.mu.Lock()
	if m.state == StateAuthorized && m.hasSession() {
		m.mu.Unlock()
		return nil // 已登录，前端据状态直接关弹窗刷新卡片
	}
	if m.state == StateWaiting || m.state == StateConfirming {
		m.mu.Unlock()
		m.waitFirstQR(25 * time.Second)
		return nil // 已在等扫码，前端轮询拿当前二维码即可
	}
	if err := m.ensureDir(); err != nil {
		m.mu.Unlock()
		return fmt.Errorf("创建会话目录失败: %w", err)
	}
	// 先预检连通性：代理填错/直连不通立刻分类报错，不让二维码生成挂死。
	if err := m.preflightConn(context.Background()); err != nil {
		m.state = StateError
		m.qrURL = ""
		m.errText = err.Error()
		m.mu.Unlock()
		return nil // 状态里带错误文案，前端弹窗直接展示
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	m.cancel = cancel
	m.state = StateWaiting
	m.qrURL = ""
	m.errText = ""
	m.mu.Unlock()
	go m.runQR(ctx)
	// 等首个二维码生成再返回：此前 start 立即返回空 url，前端拿空 url
	// 渲染直接进错误态、轮询根本没启动（1.0.53「扫完页面没反应」一环）。
	m.waitFirstQR(25 * time.Second)
	return nil
}

// waitFirstQR 等二维码 url 就绪或状态离开 waiting（出错/已登录），带超时。
func (m *Manager) waitFirstQR(timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		m.mu.Lock()
		ready := m.qrURL != "" || m.state != StateWaiting
		m.mu.Unlock()
		if ready {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (m *Manager) runQR(ctx context.Context) {
	// 会话文件互斥：扫码登录会写 session.json，与下载/登出并发=写坏会话。
	m.sessMu.Lock()
	defer m.sessMu.Unlock()
	dispatcher := tg.NewUpdateDispatcher()
	// 登录信号必须缓冲：gotd 的 qrlogin.OnLoginToken 是无缓冲 channel +
	// select-default，update 到达瞬间若主循环正忙于刷新 token（Export），
	// 信号被直接丢弃，后端继续等下一张码——用户已确认、页面却毫无反应。
	loggedIn := make(chan struct{}, 1)
	dispatcher.OnLoginToken(func(ctx context.Context, e tg.Entities, update *tg.UpdateLoginToken) error {
		select {
		case loggedIn <- struct{}{}:
		default:
		}
		return nil
	})
	client, _, err := m.newClient(dispatcher)
	if err != nil {
		m.mu.Lock()
		m.state = StateError
		m.errText = err.Error()
		m.mu.Unlock()
		return
	}
	err = client.Run(ctx, func(ctx context.Context) error {
		for {
			token, err := client.QR().Export(ctx)
			if err != nil {
				return fmt.Errorf("生成登录二维码失败: %w", err)
			}
			m.mu.Lock()
			m.qrURL = token.URL()
			m.qrExpiry = token.Expires()
			m.mu.Unlock()
			wait := time.Until(token.Expires())
			if wait <= 0 {
				wait = 30 * time.Second
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(wait):
				continue // token 过期，刷新二维码
			case <-loggedIn:
			}
			m.mu.Lock()
			m.state = StateConfirming
			m.mu.Unlock()
			if _, err := client.QR().Import(ctx); err != nil {
				if strings.Contains(err.Error(), "SESSION_PASSWORD_NEEDED") {
					return fmt.Errorf("该账号开了两步验证，扫码后还需输入两步验证密码，当前版本暂不支持；可先在 Telegram 里关闭两步验证再扫码，或改用公开页能下的链接")
				}
				return fmt.Errorf("确认扫码登录失败: %w", err)
			}
			self, err := client.Self(ctx)
			if err != nil {
				return fmt.Errorf("读取已登录账号失败: %w", err)
			}
			u := userFromTG(self)
			if err := m.saveAccount(u); err != nil {
				return err
			}
			m.mu.Lock()
			m.user = u
			m.state = StateAuthorized
			m.qrURL = ""
			m.errText = ""
			m.mu.Unlock()
			return nil
		}
	})
	if err != nil {
		m.mu.Lock()
		if m.state == StateWaiting || m.state == StateConfirming {
			m.state = StateError
			m.qrURL = ""
			if errors.Is(err, context.DeadlineExceeded) {
				m.errText = "扫码超时，请重新生成二维码"
			} else {
				m.errText = err.Error()
			}
		}
		m.mu.Unlock()
	}
}

func userFromTG(u *tg.User) *User {
	name := strings.TrimSpace(u.FirstName + " " + u.LastName)
	if name == "" {
		name = u.Username
	}
	return &User{ID: u.ID, Name: name, Username: u.Username}
}

func (m *Manager) saveAccount(u *User) error {
	if err := m.ensureDir(); err != nil {
		return err
	}
	b, err := json.Marshal(u)
	if err != nil {
		return err
	}
	return os.WriteFile(m.accountPath(), b, 0o600)
}

func (m *Manager) loadAccount() (*User, error) {
	b, err := os.ReadFile(m.accountPath())
	if err != nil {
		return nil, err
	}
	var u User
	if err := json.Unmarshal(b, &u); err != nil {
		return nil, err
	}
	return &u, nil
}

// Logout 退出登录：尽量通知服务端注销会话，再删本地会话文件。
func (m *Manager) Logout(ctx context.Context) error {
	m.mu.Lock()
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	had := m.hasSession()
	m.state = StateIdle
	m.user = nil
	m.qrURL = ""
	m.errText = ""
	m.mu.Unlock()
	if had {
		// 会话文件互斥：AuthLogOut 与下载/扫码并发会写坏 session.json。
		m.sessMu.Lock()
		defer m.sessMu.Unlock()
		client, _, _ := m.newClient(nil)
		if client == nil {
			_ = os.Remove(m.sessionPath())
			_ = os.Remove(m.accountPath())
			return nil
		}
		cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		_ = client.Run(cctx, func(ctx context.Context) error {
			_, err := client.API().AuthLogOut(ctx)
			return err
		})
		cancel()
	}
	_ = os.Remove(m.sessionPath())
	_ = os.Remove(m.accountPath())
	return nil
}

// ErrNotLoggedIn 未扫码登录（错误文案引导去设置扫码）。
var ErrNotLoggedIn = errors.New("尚未扫码登录 Telegram 账号")

// PostMedia 一条帖子经 MTProto 拉到的媒体文件（已落盘）。
type PostMedia struct {
	Path  string
	Size  int64
	Title string
}

// DownloadPost 用登录会话下载频道帖子媒体（组图全下）到 destDir。
// nameFor 由调用方按现有命名规则给文件名（不含扩展名时用媒体自带扩展名补齐）。
// progress 回调已下载字节与总大小（总大小来自 Telegram 元数据，组图累加；
// 可为 nil）。
func (m *Manager) DownloadPost(ctx context.Context, channel string, postID int, destDir string,
	nameFor func(title string, index int, ext string) string,
	progress func(downloaded, total int64)) ([]PostMedia, error) {
	if !m.LoggedIn() {
		return nil, ErrNotLoggedIn
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return nil, err
	}
	if err := m.preflightConn(ctx); err != nil {
		return nil, err
	}
	// 会话文件互斥：下载与扫码登录/登出并发会写坏 session.json（丢 auth
	// key=登录态直接损坏），宁可排队。（2026-12-31 功能审查修）
	m.sessMu.Lock()
	defer m.sessMu.Unlock()
	client, _, err := m.newClient(nil)
	if err != nil {
		return nil, err
	}
	var out []PostMedia
	err = client.Run(ctx, func(ctx context.Context) error {
		api := client.API()
		resolved, err := api.ContactsResolveUsername(ctx, channel)
		if err != nil {
			return fmt.Errorf("解析频道 @%s 失败: %w", channel, err)
		}
		var ch *tg.Channel
		for _, c := range resolved.Chats {
			if cc, ok := c.(*tg.Channel); ok && strings.EqualFold(cc.Username, channel) {
				ch = cc
				break
			}
		}
		if ch == nil {
			// resolve 结果里可能带关联讨论组等其它 chat；按 peer 指向的
			// channel id 精确取，拿不到再退回第一个 channel。
			if peer, ok := resolved.Peer.(*tg.PeerChannel); ok {
				for _, c := range resolved.Chats {
					if cc, ok := c.(*tg.Channel); ok && cc.ID == peer.ChannelID {
						ch = cc
						break
					}
				}
			}
		}
		if ch == nil {
			for _, c := range resolved.Chats {
				if cc, ok := c.(*tg.Channel); ok {
					ch = cc
					break
				}
			}
		}
		if ch == nil {
			return fmt.Errorf("未找到频道 @%s（可能已改名或账号无权访问）", channel)
		}
		msgs, err := fetchPostMessages(ctx, api, ch, postID)
		if err != nil {
			return err
		}
		if len(msgs) == 0 {
			return fmt.Errorf("帖子 %s/%d 不存在或账号无权查看", channel, postID)
		}
		dl := downloader.NewDownloader()
		// 先把全部媒体分类：链接预览封面图不是帖子媒体本体。短剧类频道
		// 常见「封面图 + 外链观看」帖，旧逻辑把预览图下下来就报完成，
		// 用户拿到一张 jpg 还以为视频丢了（2026-12-31 实测两帖）。
		type item struct {
			msg  *tg.Message
			info mediaInfo
		}
		var items []item
		var previewURL string
		for _, msg := range msgs {
			for _, info := range mediaInfos(msg) {
				if info.preview {
					if previewURL == "" {
						previewURL = info.previewURL
					}
					continue
				}
				items = append(items, item{msg, info})
			}
		}
		if len(items) == 0 {
			if previewURL != "" {
				return fmt.Errorf("该帖子只有链接预览封面图，没有可下载的媒体本体；内容在外链 %s，请直接提交该链接下载", previewURL)
			}
			return fmt.Errorf("该帖子没有可下载的媒体（纯文本或媒体形态不支持）")
		}
		// 总大小上报：Telegram 元数据自带每个媒体的真实大小（组图累加），
		// 不报上去前端只能渲染「大小未知」的不确定动画进度条。
		var total int64
		for _, it := range items {
			total += it.info.size
		}
		var downloaded int64
		for i, it := range items {
			msg, info := it.msg, it.info
			loc, ext, size := info.loc, info.ext, info.size
			title := postTitle(msg, channel, postID)
			name := nameFor(title, i, ext)
			path := filepath.Join(destDir, name)
			w := &countWriter{path: path, onWrite: func(n int64) {
				downloaded += n
				if progress != nil {
					progress(downloaded, total)
				}
			}}
			if err := w.open(); err != nil {
				return err
			}
			_, derr := dl.Download(api, loc).WithThreads(4).Stream(ctx, w)
			cerr := w.close()
			if derr != nil {
				_ = os.Remove(path)
				return fmt.Errorf("下载帖子媒体失败: %w", derr)
			}
			if cerr != nil {
				return cerr
			}
			st, serr := os.Stat(path)
			if serr != nil {
				return serr
			}
			sz := st.Size()
			// 完整性校验：元数据给了真实大小，落盘字节对不上就是截断/
			// 拿错文件，不许标完成。旧逻辑无条件接受，短文件也报 done。
			if sz == 0 || (size > 0 && sz != size) {
				_ = os.Remove(path)
				return fmt.Errorf("下载不完整：%s 应为 %d 字节，实际 %d 字节，已删除残文件，请重试", name, size, sz)
			}
			out = append(out, PostMedia{Path: path, Size: sz, Title: title})
		}
		return nil
	})
	if err != nil {
		return out, err
	}
	return out, nil
}

// fetchPostMessages 取帖子消息；组图（grouped_id 相同）把同组一并取回。
func fetchPostMessages(ctx context.Context, api *tg.Client, ch *tg.Channel, postID int) ([]*tg.Message, error) {
	get := func(ids []int) ([]*tg.Message, error) {
		in := make([]tg.InputMessageClass, 0, len(ids))
		for _, id := range ids {
			if id > 0 {
				in = append(in, &tg.InputMessageID{ID: id})
			}
		}
		res, err := api.ChannelsGetMessages(ctx, &tg.ChannelsGetMessagesRequest{
			Channel: &tg.InputChannel{ChannelID: ch.ID, AccessHash: ch.AccessHash},
			ID:      in,
		})
		if err != nil {
			return nil, fmt.Errorf("读取帖子失败: %w", err)
		}
		var msgs []*tg.Message
		switch r := res.(type) {
		case *tg.MessagesChannelMessages:
			for _, mc := range r.Messages {
				if mm, ok := mc.(*tg.Message); ok {
					msgs = append(msgs, mm)
				}
			}
		case *tg.MessagesMessages:
			for _, mc := range r.Messages {
				if mm, ok := mc.(*tg.Message); ok {
					msgs = append(msgs, mm)
				}
			}
		}
		return msgs, nil
	}
	main, err := get([]int{postID})
	if err != nil || len(main) == 0 {
		return main, err
	}
	gid, ok := main[0].GetGroupedID()
	if !ok || gid == 0 {
		return main, nil
	}
	// 组图成员 ID 与主帖相邻：前后各探 10 条，筛同 grouped_id。
	var ids []int
	for d := -10; d <= 10; d++ {
		if d != 0 {
			ids = append(ids, postID+d)
		}
	}
	near, err := get(ids)
	if err != nil {
		// 相册扩展失败不能静默只下主帖：封面图在主帖、视频在同组时，
		// 只下主帖就是「完成但没视频」。明确失败让用户重试。
		return nil, fmt.Errorf("读取相册其余媒体失败（不完整下载已阻止，请重试）: %w", err)
	}
	all := main
	for _, mm := range near {
		if g, ok := mm.GetGroupedID(); ok && g == gid {
			all = append(all, mm)
		}
	}
	// 按 ID 升序（组图原始顺序）。
	for i := 0; i < len(all); i++ {
		for j := i + 1; j < len(all); j++ {
			if all[j].ID < all[i].ID {
				all[i], all[j] = all[j], all[i]
			}
		}
	}
	return all, nil
}

// mediaInfo 一条消息里的一个可下载媒体（或链接预览标记）。
type mediaInfo struct {
	loc        tg.InputFileLocationClass
	ext        string
	size       int64
	kind       string // video/image/audio/file
	preview    bool   // 链接预览封面图：不是媒体本体，不许冒充下载完成
	previewURL string // 预览指向的外链（报错引导用）
}

// mediaInfos 提取消息的全部媒体。相册每条消息各一份；动态照片
// （photo.video_sizes）图和视频都给；链接预览只有封面图时标 preview，
// 由调用方决定报错，绝不把封面图当成帖子媒体下完报 done。
func mediaInfos(msg *tg.Message) []mediaInfo {
	if wp, ok := msg.Media.(*tg.MessageMediaWebPage); ok {
		page, ok := wp.Webpage.(*tg.WebPage)
		if !ok {
			return nil
		}
		if page.Document != nil {
			// 预览里嵌的真实媒体文件（如外站视频的直达 document）。
			inner := &tg.Message{Media: &tg.MessageMediaDocument{Document: page.Document}}
			return mediaInfos(inner)
		}
		// 只有预览封面图/嵌入播放器：内容本体在外链，不在帖子里。
		url := page.URL
		if url == "" {
			url = page.EmbedURL
		}
		return []mediaInfo{{preview: true, previewURL: url, kind: "image"}}
	}
	switch media := msg.Media.(type) {
	case *tg.MessageMediaPhoto:
		photo, ok := media.Photo.(*tg.Photo)
		if !ok {
			return nil
		}
		best := ""
		bestSize := -1
		for _, s := range photo.Sizes {
			switch sz := s.(type) {
			case *tg.PhotoSize:
				if sz.Size > bestSize {
					best, bestSize = sz.Type, sz.Size
				}
			case *tg.PhotoSizeProgressive:
				if n := len(sz.Sizes); n > 0 && sz.Sizes[n-1] > bestSize {
					best, bestSize = sz.Type, sz.Sizes[n-1]
				}
			}
		}
		if best == "" {
			return nil
		}
		out := []mediaInfo{{
			loc: &tg.InputPhotoFileLocation{
				ID: photo.ID, AccessHash: photo.AccessHash,
				FileReference: photo.FileReference, ThumbSize: best,
			},
			ext: ".jpg", size: int64(bestSize), kind: "image",
		}}
		// 动态照片的视频部分：只下 jpg 等于把视频丢了。
		var vBest *tg.VideoSize
		for _, vs := range photo.VideoSizes {
			if v, ok := vs.(*tg.VideoSize); ok && (vBest == nil || v.Size > vBest.Size) {
				vBest = v
			}
		}
		if vBest != nil && vBest.Type != "" {
			out = append(out, mediaInfo{
				loc: &tg.InputPhotoFileLocation{
					ID: photo.ID, AccessHash: photo.AccessHash,
					FileReference: photo.FileReference, ThumbSize: vBest.Type,
				},
				ext: ".mp4", size: int64(vBest.Size), kind: "video",
			})
		}
		return out
	case *tg.MessageMediaDocument:
		doc, ok := media.Document.(*tg.Document)
		if !ok {
			return nil
		}
		ext := extFromMime(doc.MimeType)
		for _, a := range doc.Attributes {
			if fn, ok := a.(*tg.DocumentAttributeFilename); ok {
				if e := filepath.Ext(fn.FileName); e != "" {
					ext = e
				}
			}
		}
		if ext == "" {
			ext = ".bin"
		}
		kind := "file"
		switch {
		case strings.HasPrefix(doc.MimeType, "video/"):
			kind = "video"
		case strings.HasPrefix(doc.MimeType, "image/"):
			kind = "image"
		case strings.HasPrefix(doc.MimeType, "audio/"):
			kind = "audio"
		}
		return []mediaInfo{{
			loc: &tg.InputDocumentFileLocation{
				ID: doc.ID, AccessHash: doc.AccessHash,
				FileReference: doc.FileReference,
			},
			ext: ext, size: doc.Size, kind: kind,
		}}
	}
	return nil
}

func extFromMime(mime string) string {
	switch strings.ToLower(mime) {
	case "video/mp4":
		return ".mp4"
	case "video/quicktime":
		return ".mov"
	case "video/webm":
		return ".webm"
	case "image/jpeg":
		return ".jpg"
	case "image/png":
		return ".png"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	case "audio/mpeg":
		return ".mp3"
	case "audio/ogg":
		return ".ogg"
	}
	return ""
}

func postTitle(msg *tg.Message, channel string, postID int) string {
	text := strings.TrimSpace(msg.Message)
	if text == "" {
		return fmt.Sprintf("Telegram %s #%d", channel, postID)
	}
	r := []rune(text)
	if len(r) > 80 {
		r = r[:80]
	}
	return strings.TrimSpace(string(r))
}

type countWriter struct {
	path    string
	f       *os.File
	onWrite func(n int64)
}

func (w *countWriter) open() error {
	f, err := os.Create(w.path)
	if err != nil {
		return err
	}
	w.f = f
	return nil
}

func (w *countWriter) Write(p []byte) (int, error) {
	n, err := w.f.Write(p)
	if n > 0 && w.onWrite != nil {
		w.onWrite(int64(n))
	}
	return n, err
}

func (w *countWriter) close() error {
	if w.f == nil {
		return nil
	}
	return w.f.Close()
}
