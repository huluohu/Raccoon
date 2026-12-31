package task

// manager.go：任务系统总控（docs/05 §1 组件装配 + §3 调度循环 + §6 恢复）。
// 数据流：HTTP → Manager.Submit（落库 waiting）→ tick 领取（闸门）→ Worker 执行 → SSE 广播。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/huluohu/raccoon/internal/amule"
	"github.com/huluohu/raccoon/internal/config"
	"github.com/huluohu/raccoon/internal/engine"
	"github.com/huluohu/raccoon/internal/logx"
	"github.com/huluohu/raccoon/internal/sse"
	"github.com/huluohu/raccoon/internal/store"
)

// Manager 任务系统总控。
type Manager struct {
	st      *store.Store
	cfg     *config.Config
	engines *engine.Set
	hub     *sse.Hub
	log     *logx.Logger

	mu       sync.Mutex
	cancels  map[string]context.CancelFunc // taskID → 运行中 worker 的 cancel
	running  map[string]bool
	notifier Notifier           // 通知出口（server 注入；nil=不通知）
	creds    CredentialResolver // 凭据解析器（server 注入；nil=不取凭据）
	external *ExternalExecutor  // qB/115 外部通道执行器（server 注入；nil=不支持）

	// diskWarnShown 磁盘告警去重：只在水位翻转时广播一次（否则每 500ms
	// tick 都发 system.warn，SSE 被持续刷屏——2026-12-31 功能审查修）。
	diskWarnShown bool

	done     chan struct{}
	stopOnce sync.Once
	// shuttingDown 进程停机标志：Stop 一开始就置位。worker 因停机被
	// cancel 时据此与「用户取消」区分——停机中断回 waiting 续传，
	// 不终态化（此前一律 markCancelled，重启恢复扫描碰不到）。
	shuttingDown atomic.Bool
	startedAt    time.Time

	// workerCtx 是运行中 worker 的父上下文，与调度循环 ctx 解耦。
	//
	// 为什么必须解耦：调度循环的 ctx 在「让出重启」时被 cancel，若 worker 直接
	// 从它派生，cancel 会立刻中断所有下载 —— RunningCount() 瞬间归零，
	// docs/05 §6 的「等待运行中任务让出」变成永远 0 秒的空转，等待语义形同虚设
	// （实测踩过：提交任务后立刻重启，waited_sec 恒为 0）。
	// 解耦后 cancel 只停「领新任务」，worker 跑完当前文件自然结束，
	// Stop() 再等它们退出，最长 30s 兜底。
	workerCtx    context.Context
	workerCancel context.CancelFunc

	engineFor func(url string) engine.Engine // 引擎选择器（默认 eng.EngineFor，支持测试注入）
}

// NewManager 构造（不启动循环；Start 由 main 调用）。
func NewManager(st *store.Store, cfg *config.Config, eng *engine.Set, hub *sse.Hub, logger *logx.Logger) *Manager {
	wctx, wcancel := context.WithCancel(context.Background())
	m := &Manager{
		st: st, cfg: cfg, engines: eng, hub: hub, log: logger,
		cancels: map[string]context.CancelFunc{}, running: map[string]bool{},
		done: make(chan struct{}), startedAt: time.Now(),
		workerCtx: wctx, workerCancel: wcancel,
	}
	if eng != nil {
		m.engineFor = eng.EngineFor
	}
	return m
}

// SetEngineFor 注入自定义引擎选择器（测试桩用）。
func (m *Manager) SetEngineFor(fn func(url string) engine.Engine) { m.engineFor = fn }

// Start 启动调度循环（tick 500ms）+ 启动恢复扫描（docs/05 §3.1 仅首轮）。
func (m *Manager) Start(ctx context.Context) {
	go m.loop(ctx)
}

// Stop 优雅停机（docs/05 §6「意图重启」）：停领新任务 → 等待运行中 worker 让出 → 返回。
//
// 等待超时（ctx 到期）后会 cancel 所有 worker ctx 强制收尾——
// 否则一个卡住的下载会把停机拖到调用方超时，编排器迟迟拉不起新实例。
func (m *Manager) Stop(ctx context.Context) {
	m.shuttingDown.Store(true)
	m.stopOnce.Do(func() { close(m.done) })
	// 等待运行中 worker 自然退出（每 200ms 查一次，上限由 ctx 控制）。
	t := time.NewTicker(200 * time.Millisecond)
	defer t.Stop()
	for {
		m.mu.Lock()
		n := len(m.running)
		m.mu.Unlock()
		if n == 0 {
			return
		}
		select {
		case <-ctx.Done():
			m.log.Warn("让出超时，强制取消剩余任务", map[string]any{"running": n})
			m.workerCancel()
			return
		case <-t.C:
		}
	}
}

// loop 调度主循环。
func (m *Manager) loop(ctx context.Context) {
	m.recoverInterrupted()
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.done:
			return
		case <-t.C:
			m.tick(ctx)
		}
	}
}

// recoverInterrupted 启动恢复扫描（docs/05 §3.1）：parsing/downloading/post → 回 waiting
// + wait_reason='interrupted'，进度保留，重新领取后按引擎能力续传。
func (m *Manager) recoverInterrupted() {
	for _, from := range []string{"parsing", "downloading", "post"} {
		var ids []string
		rows, err := m.st.RO.Query(`SELECT id FROM tasks WHERE status=? AND deleted_at IS NULL`, from)
		if err != nil {
			m.log.Error("恢复扫描查询失败", map[string]any{"err": err.Error(), "status": from})
			continue
		}
		for rows.Next() {
			var id string
			_ = rows.Scan(&id)
			ids = append(ids, id)
		}
		rows.Close()
		for _, id := range ids {
			// 不经 CAS 也可：进程刚启动无并发。
			_ = m.st.UpdateTaskFields(id, map[string]any{
				"status":      "waiting",
				"wait_reason": "interrupted",
				"speed_bps":   0,
				// 进度不清零：.part/已落盘字节还在，续传后进度接着走，
				// 清零会让用户以为从头再来。
			}, from)
			_ = m.st.AppendEvent(id, "warn", "interrupted", "进程重启中断，已自动重新排队续传", "")
			m.hub.Broadcast("task.status", map[string]any{"task_id": id, "status": "waiting", "wait_reason": "interrupted"})
		}
		if len(ids) > 0 {
			m.log.Info("恢复扫描完成", map[string]any{"status": from, "count": len(ids)})
		}
	}
}

// isShuttingDown 进程是否正在停机（Stop 已调用）。
func (m *Manager) isShuttingDown() bool { return m.shuttingDown.Load() }

// interruptTask 停机中断收口：任务回 waiting+interrupted 等重启后续传，
// 不标 cancelled/failed、不递增 attempt、进度保留。用户主动取消不走这里。
func (m *Manager) interruptTask(taskID, from string) {
	cur, err := m.st.GetTask(taskID)
	if err == nil && (cur.Status == "cancelled" || cur.Status == "failed" || cur.Status == "done") {
		return
	}
	_ = m.st.UpdateTaskFields(taskID, map[string]any{
		"status": "waiting", "wait_reason": "interrupted", "speed_bps": 0,
		"scheduled_at": time.Now().UnixMilli(),
	}, from)
	_ = m.st.AppendEvent(taskID, "warn", "interrupted", "进程重启中断，已自动重新排队续传", "")
	m.hub.Broadcast("task.status", map[string]any{"task_id": taskID, "status": "waiting", "wait_reason": "interrupted"})
}

// tick 一次调度：领 due → 闸门 → CAS 领取 → 起 worker。
func (m *Manager) tick(ctx context.Context) {
	now := time.Now().UnixMilli()
	due, err := m.st.DueWaiting(now, 20)
	if err != nil {
		m.log.Warn("调度查询失败", map[string]any{"err": err.Error()})
		return
	}
	if len(due) == 0 {
		return
	}
	total, byPlatform, err := m.st.ActiveConcurrency()
	if err != nil {
		return
	}
	maxGlobal := m.cfg.GetInt("download.max_concurrent")
	if maxGlobal <= 0 {
		maxGlobal = 3
	}
	platformCap := m.cfg.GetInt("download.platform_cap")
	if platformCap <= 0 {
		platformCap = 2
	}
	diskOK, diskMsg := m.diskGate()
	// 磁盘告警只在状态翻转时广播一次（2026-12-31 功能审查修）。
	m.mu.Lock()
	alreadyWarned := m.diskWarnShown
	m.diskWarnShown = !diskOK
	m.mu.Unlock()
	if !diskOK && !alreadyWarned {
		m.hub.Broadcast("system.warn", map[string]any{"code": "DISK_LOW", "message": diskMsg})
	}
	for _, t := range due {
		if !diskOK {
			break // 磁盘水位不健康：本轮不领
		}
		if total >= maxGlobal {
			break // 全局并发满
		}
		p := t.Platform
		if p == "" {
			p = "web"
		}
		if byPlatform[p] >= platformCap {
			continue
		}
		claimed, err := m.st.ClaimWaiting(t.ID, "parsing")
		if err != nil {
			continue // 被抢/已转态
		}
		byPlatform[p]++
		total++
		if m.external != nil && m.external.Supports(claimed.Kind) {
			// qB/115 外部通道：不启动下载引擎 worker，改走外部执行器。
			// 但仍占全局并发额度（byPlatform/total 已自增）——种子下载同样吃带宽与磁盘。
			m.startExternal(ctx, claimed)
			continue
		}
		m.startWorker(ctx, claimed)
	}
}

// startExternal 启动 qB/115 外部任务执行器。
func (m *Manager) startExternal(ctx context.Context, t *store.Task) {
	wctx, cancel := context.WithCancel(m.workerCtx)
	m.mu.Lock()
	if m.running[t.ID] {
		m.mu.Unlock()
		cancel()
		return
	}
	m.cancels[t.ID] = cancel
	m.running[t.ID] = true
	m.mu.Unlock()
	go func() {
		defer func() {
			// panic 兜底（2026-12-31 功能审查补，与 worker 同级）：外部通道
			// 代码缺陷的 panic 此前直接杀死整个进程，全部在途下载陪葬。
			if rec := recover(); rec != nil {
				m.log.Error("外部通道 panic 已恢复", map[string]any{"task_id": t.ID, "panic": fmt.Sprint(rec)})
				_ = m.st.AppendEvent(t.ID, "error", "external_panic", fmt.Sprintf("外部通道内部错误已恢复: %v", rec), "")
				_ = m.st.UpdateTaskFields(t.ID, map[string]any{
					"status": "failed", "error_code": "EXTERNAL_PANIC",
					"error_message": fmt.Sprintf("外部通道内部错误: %v", rec),
					"finished_at":   time.Now().UnixMilli(),
				}, "")
				m.hub.Broadcast("task.failed", map[string]any{"task_id": t.ID, "status": "failed", "error_code": "EXTERNAL_PANIC"})
			}
			m.mu.Lock()
			delete(m.cancels, t.ID)
			delete(m.running, t.ID)
			m.mu.Unlock()
		}()
		m.external.Run(wctx, t)
	}()
}

// diskGate 磁盘水位闸门（docs/05 §3：剩余 <5% 或 <1GB 停领新任务）。
func (m *Manager) diskGate() (bool, string) {
	dir := m.cfg.GetString("storage.data_dir")
	free, total, err := statFree(dir)
	if err != nil {
		return true, "" // 探测失败不阻塞（waiting 侧如实失败）
	}
	warnPct := m.cfg.GetInt("storage.disk_warn_pct")
	if warnPct <= 0 {
		warnPct = 5
	}
	var usedPct int
	if total > 0 {
		usedPct = int((total - free) * 100 / total)
	}
	if 100-usedPct < warnPct || free < 1<<30 {
		return false, fmt.Sprintf("磁盘余量不足（剩余 %d%% / %d MB），已暂停领取新任务", 100-usedPct, free>>20)
	}
	return true, ""
}

func (m *Manager) startWorker(_ context.Context, t *store.Task) {
	// 父上下文取 m.workerCtx 而非调度循环 ctx：见 Manager.workerCtx 字段注释
	// （让出重启 cancel 调度循环时，运行中的下载不应被当场打断）。
	wctx, cancel := context.WithCancel(m.workerCtx)
	m.mu.Lock()
	if m.running[t.ID] {
		m.mu.Unlock()
		cancel()
		return
	}
	m.cancels[t.ID] = cancel
	m.running[t.ID] = true
	m.mu.Unlock()
	eng := m.engines.EngineForKind(t.Kind, t.URL)
	if m.engineFor != nil {
		eng = m.engineFor(t.URL)
	}
	w := &Worker{mgr: m, eng: eng}
	go func() {
		defer func() {
			m.mu.Lock()
			delete(m.cancels, t.ID)
			delete(m.running, t.ID)
			m.mu.Unlock()
		}()
		w.Run(wctx, t)
	}()
}

// Cancel 请求取消（幂等；终态任务直接 200——由 handler 判）。
func (m *Manager) Cancel(taskID string) error {
	t, err := m.st.GetTask(taskID)
	if err != nil {
		return err
	}
	if storeTaskTerminal(t.Status) {
		return nil // 幂等
	}
	if !t.CancelRequested {
		_ = m.st.UpdateTaskFields(taskID, map[string]any{"cancel_requested": true}, "")
	}
	m.mu.Lock()
	cancel, ok := m.cancels[taskID]
	m.mu.Unlock()
	if ok {
		cancel() // 杀进程组（engine 支持中断）
	}
	_ = m.st.AppendEvent(taskID, "info", "cancel_requested", "用户请求取消", "")
	return nil
}

// Retry 手动重试（保留原 config_version）：
//   - failed/cancelled → waiting，attempt+1，清错误三件套与 wait_reason；
//   - waiting+auto_retry → 跳过剩余退避，scheduled_at 提前到立即到期（不消耗 attempt，
//     次数在下次失败时由 worker 递增）。
func (m *Manager) Retry(taskID string) error {
	t, err := m.st.GetTask(taskID)
	if err != nil {
		return err
	}
	switch {
	case t.Status == "failed" || t.Status == "cancelled":
		if err := m.st.UpdateTaskFields(taskID, map[string]any{
			"status":           "waiting",
			"wait_reason":      "",
			"attempt":          t.Attempt + 1,
			"error_code":       nil,
			"error_message":    nil,
			"fix_hint":         nil,
			"cancel_requested": false,
			"scheduled_at":     nil,
			"finished_at":      nil, // 终态时间一并清掉，否则重试中的任务详情还挂着「完成」（实测踩过）
		}, t.Status); err != nil {
			return err
		}
		_ = m.st.AppendEvent(taskID, "info", "retry", fmt.Sprintf("手动重试（第 %d 次尝试）", t.Attempt+1), "")
		m.hub.Broadcast("task.status", map[string]any{"task_id": taskID, "status": "waiting", "wait_reason": ""})
	case t.Status == "waiting" && t.WaitReason == "auto_retry":
		now := time.Now().UnixMilli()
		if err := m.st.UpdateTaskFields(taskID, map[string]any{
			"scheduled_at": now,
		}, t.Status); err != nil {
			return err
		}
		_ = m.st.AppendEvent(taskID, "info", "retry", "已跳过退避等待，立即重试", "")
		m.hub.Broadcast("task.status", map[string]any{
			"task_id": taskID, "status": "waiting", "wait_reason": "auto_retry", "scheduled_at": now,
		})
	default:
		return &ErrRetryNotAllowed{Status: t.Status}
	}
	return nil
}

// SetPriority 置顶/取消置顶：只对 waiting 任务生效（运行中的任务改优先级
// 没有可观察效果，只会造成「点了没反应」的困惑）。
func (m *Manager) SetPriority(taskID string, priority int) error {
	if priority < 0 || priority > 100 {
		return fmt.Errorf("priority 需在 0–100 之间")
	}
	t, err := m.st.GetTask(taskID)
	if err != nil {
		return err
	}
	if t.Status != StatusWaiting {
		return &ErrRetryNotAllowed{Status: t.Status}
	}
	if err := m.st.UpdateTaskFields(taskID, map[string]any{"priority": priority}, t.Status); err != nil {
		return err
	}
	m.hub.Broadcast("task.status", map[string]any{"task_id": taskID, "status": t.Status, "priority": priority})
	return nil
}

// ErrChannelNotConfigured 换通道的目标未配置（如实拒绝，不假装受理）。
type ErrChannelNotConfigured struct{ Channel string }

func (e *ErrChannelNotConfigured) Error() string {
	return e.Channel + " 通道未配置，请先在「连接」页完成配置再换道"
}

// rerouteableKinds 允许手动换道的目标通道。当前仅 115 离线：
// 它的抓取发生在 115 云端（另一条网络路径），正是本地 NET_TIMEOUT 的出路；
// qB 只收磁力/种子，而本地下载任务都是直链，转 qB 无意义。
var rerouteableKinds = map[string]bool{KindN115: true}

// RetryVia 手动换通道重试：失败或退避中的任务改走指定通道重新入队。
// 状态门槛与 Retry 一致（failed / waiting+auto_retry）；115 未配置如实拒绝；
// 改 kind、route_path 追补换道痕迹、清错误三件套。attempt 语义与 Retry 相同：
// failed 起步 +1（终态重开），auto_retry 起步不变（退避期只是换路，不重开）。
func (m *Manager) RetryVia(taskID, kind string) error {
	if !rerouteableKinds[kind] {
		return fmt.Errorf("不支持换到 %s 通道", kind)
	}
	t, err := m.st.GetTask(taskID)
	if err != nil {
		return err
	}
	if t.Status != StatusFailed && !(t.Status == StatusWaiting && t.WaitReason == "auto_retry") {
		return &ErrRetryNotAllowed{Status: t.Status}
	}
	if t.Kind == kind {
		return fmt.Errorf("任务已经在该通道上，无需换道")
	}
	if m.external == nil || m.external.n115 == nil {
		return &ErrChannelNotConfigured{Channel: "115"}
	}
	updates := map[string]any{
		"kind":             kind,
		"status":           StatusWaiting,
		"wait_reason":      "",
		"error_code":       nil,
		"error_message":    nil,
		"fix_hint":         nil,
		"cancel_requested": false,
		"scheduled_at":     nil,
		"finished_at":      nil, // 同 Retry：终态时间不清会残留到重试中的任务详情
		"route_path":       AppendRoutePath(t.RoutePath, "本地下载失败 → 转 115"),
	}
	if t.Status == StatusFailed {
		updates["attempt"] = t.Attempt + 1
	}
	if err := m.st.UpdateTaskFields(taskID, updates, t.Status); err != nil {
		return err
	}
	_ = m.st.AppendEvent(taskID, "info", "retry", "手动换通道：本地下载失败，转 115 离线重新入队", "")
	m.hub.Broadcast("task.status", map[string]any{"task_id": taskID, "status": "waiting", "wait_reason": ""})
	return nil
}

// RetryWithProxy 手工切换代理重试（failed / auto_retry 等待期）。
// proxy 允许传具体代理地址（http://... 或 socks5://...），
// 传空串或 "default" 则使用系统配置的 net.proxy；若全局代理也未配置，返回明确错误。
func (m *Manager) RetryWithProxy(taskID, proxy string) error {
	t, err := m.st.GetTask(taskID)
	if err != nil {
		return err
	}
	if t.Status != StatusFailed && !(t.Status == StatusWaiting && t.WaitReason == "auto_retry") {
		return &ErrRetryNotAllowed{Status: t.Status}
	}
	targetProxy := strings.TrimSpace(proxy)
	if targetProxy == "" || targetProxy == "default" {
		targetProxy = strings.TrimSpace(m.cfg.GetString("net.proxy"))
	}
	if targetProxy == "" {
		return fmt.Errorf("系统未配置网络代理，请在「设置」页配置代理或输入具体代理地址")
	}
	updates := map[string]any{
		"status":           StatusWaiting,
		"wait_reason":      "",
		"proxy":            targetProxy,
		"error_code":       nil,
		"error_message":    nil,
		"fix_hint":         nil,
		"cancel_requested": false,
		"scheduled_at":     nil,
		"finished_at":      nil, // 同 Retry：终态时间不清会残留到重试中的任务详情
		"route_path":       AppendRoutePath(t.RoutePath, "手动切换代理重试"),
	}
	if t.Status == StatusFailed {
		updates["attempt"] = t.Attempt + 1
	}
	if err := m.st.UpdateTaskFields(taskID, updates, t.Status); err != nil {
		return err
	}
	_ = m.st.AppendEvent(taskID, "info", "retry", fmt.Sprintf("手动切换代理重试（代理: %s）", targetProxy), "")
	m.hub.Broadcast("task.status", map[string]any{"task_id": taskID, "status": "waiting", "wait_reason": ""})
	return nil
}

// RunningCount 当前运行中 worker 数（让出重启等待用）。
func (m *Manager) RunningCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.running)
}

// SubmitItem 创建入参（docs/04 §2.2 POST /tasks items[]）。
type SubmitItem struct {
	URL       string `json:"url"`
	Quality   string `json:"quality,omitempty"`
	SavePath  string `json:"save_path,omitempty"`
	ConvertTo string `json:"convert_to,omitempty"` // ""=源格式 / mp4 / mp3（post 阶段 ffmpeg 处理）
	Proxy     string `json:"proxy,omitempty"`      // 任务级独立代理（空=跟随系统策略）
	Kind      string `json:"kind,omitempty"`
	// PlaylistItems 合集/频道要下多少条（0 = 全部）。
	PlaylistItems int            `json:"playlist_items,omitempty"`
	Options       map[string]any `json:"options,omitempty"`
}

// taskOptionKeys 任务级选项白名单：只收布尔开关，防任意 JSON 落库。
// webpage_screenshot=存网页整页截图（提交时显式开/关，缺省跟设置项）；
// webpage_force_render=存网页跳过静态路直接浏览器渲染。
var taskOptionKeys = map[string]bool{
	"webpage_screenshot":   true,
	"webpage_force_render": true,
}

// SanitizeTaskOptions 过滤提交 options 到白名单布尔键，序列化落库（空=无选项）。
func SanitizeTaskOptions(in map[string]any) string {
	out := map[string]bool{}
	for k, v := range in {
		if !taskOptionKeys[k] {
			continue
		}
		if b, ok := v.(bool); ok {
			out[k] = b
		}
	}
	if len(out) == 0 {
		return ""
	}
	data, err := json.Marshal(out)
	if err != nil {
		return ""
	}
	return string(data)
}

// parseTaskOptions 读回任务选项（坏 JSON 按无选项处理，不阻断任务）。
func parseTaskOptions(raw string) map[string]bool {
	out := map[string]bool{}
	if strings.TrimSpace(raw) == "" {
		return out
	}
	_ = json.Unmarshal([]byte(raw), &out)
	return out
}

// ValidConvertTargets 任务产物允许的目标格式（白名单；防拼参数注入）。
var ValidConvertTargets = map[string]bool{"mp4": true, "mp3": true}

// SubmitResult 创建结果（含幂等冲突的 existing_task_id）。
type SubmitResult struct {
	Task       *store.Task `json:"task"`
	ExistingID string      `json:"existing_task_id,omitempty"`
}

// Submit 批量创建（单条 dedupe 冲突不阻塞其余）。
//
// kind 允许显式指定任务类型（qb / n115 / download）；留空时按 URL 自动判定：
// magnet 链接 → qb，其余 → download。n115 任务只能显式指定 —— 离线下载的目标 URL
// 与普通直链在形态上无法区分，需由调用方明确表达意图。
func (m *Manager) Submit(items []SubmitItem, source, sourceRef string) ([]SubmitResult, error) {
	results := make([]SubmitResult, 0, len(items))
	cfgVersion := m.cfg.Version()
	maxAttempts := m.cfg.GetInt("download.max_attempts")
	if maxAttempts <= 0 {
		maxAttempts = 3
	}
	// Web 手动提交不判重（2026-12-29 用户裁决「不要乱拦截」：同链接重复
	// 提交就是想再下一次）。Muse 同口径：助手推送的每一条都是用户在对话里
	// 亲手下的指令，不是轮询产物。订阅/直播轮询与其余消息集成通道（TG/微信）保留
	// 判重——那是防重复下载的功能依赖，不是拦截。
	dedupe := source != SourceWeb && !FromMuse(source, sourceRef)
	for _, it := range items {
		norm := store.NormalizeURL(it.URL)
		kind := KindDownload
		if it.Kind != "" {
			kind = it.Kind
		} else if engine.IsMagnet(norm) {
			// 磁力/种子的提交类型按存储策略路由（docs/01 §3.4 / docs/15 §3.7）：
			// n115_first → 先试 115 离线；local/qb_fallback → 直接 qB。
			kind = SubmitKindFor(m.cfg.GetString("storage.strategy"))
		} else if amule.IsEd2kLink(norm) {
			// ed2k 链接固定走 aMule 外部通道（未配置时任务如实失败，见 runAmule）
			kind = KindAmule
		}
		platform := engine.PlatformGuess(norm)
		if kind == KindQB {
			platform = "qb"
		} else if kind == KindN115 {
			platform = "115"
		} else if kind == KindAmule {
			platform = "amule"
		} else if kind == KindWebpage {
			platform = "webpage" // 平台帽子兼作并发分组：platform_cap 默认 2 即网页并发上限
		}
		quality := it.Quality
		if quality == "" {
			quality = m.cfg.GetString("download.default_quality")
		}
		convertTo := strings.ToLower(strings.TrimSpace(it.ConvertTo))
		if !ValidConvertTargets[convertTo] {
			convertTo = "" // 非白名单目标按「保持源格式」处理（老客户端/手滑都不至于 500）
		}
		t := &store.Task{
			ID:            store.NewTaskID(),
			Kind:          kind,
			Source:        source,
			SourceRef:     sourceRef,
			Platform:      platform,
			URL:           norm,
			DedupeKey:     store.DedupeKey(kind, platform, norm),
			Status:        StatusWaiting, // 回填：CreateTask 固定落 'waiting'
			Quality:       quality,
			SavePath:      it.SavePath,
			ConvertTo:     convertTo,
			Proxy:         strings.TrimSpace(it.Proxy),
			PlaylistItems: clampPlaylistItems(it.PlaylistItems),
			Options:       SanitizeTaskOptions(it.Options),
			RoutePath:     InitialRoutePath(kind, m.cfg.GetString("storage.strategy")),
			ConfigVersion: cfgVersion,
			MaxAttempts:   maxAttempts,
			CreatedAt:     time.Now().UnixMilli(),
			UpdatedAt:     time.Now().UnixMilli(),
		}
		err := m.st.CreateTaskDeduped(t, dedupe)
		var de *store.ErrDedupeActive
		if errors.As(err, &de) {
			results = append(results, SubmitResult{Task: nil, ExistingID: de.ExistingID})
			continue
		}
		if err != nil {
			return results, err
		}
		_ = m.st.AppendEvent(t.ID, "info", "created", fmt.Sprintf("任务创建（来源 %s）", source), "")
		m.hub.Broadcast("task.status", map[string]any{"task_id": t.ID, "status": "waiting"})
		results = append(results, SubmitResult{Task: t})
	}
	return results, nil
}

// ErrRetryNotAllowed 非 failed/cancelled 禁止重试。
type ErrRetryNotAllowed struct{ Status string }

func (e *ErrRetryNotAllowed) Error() string { return "当前状态不可重试: " + e.Status }

// Hub 暴露广播（handler 的 SSE 路由用）。
func (m *Manager) Hub() *sse.Hub { return m.hub }

// Engines 暴露引擎集（handler 自检/503 语义用）。
func (m *Manager) Engines() *engine.Set { return m.engines }

// SetCredentialResolver 注入凭据解析器（server 在 vault 就绪后调用）。
func (m *Manager) SetCredentialResolver(r CredentialResolver) { m.creds = r }

// Credentials 暴露凭据解析器（worker 取 cookie 用）。
func (m *Manager) Credentials() CredentialResolver { return m.creds }

// cookieWriter 返回 cookie 临时文件写入器（数据根 tmp 子目录）。
func (m *Manager) cookieWriter() cookieFileWriter {
	return cookieFileWriter{dir: filepath.Join(m.cfg.GetString("storage.data_dir"), "tmp")}
}

// SetExternalExecutor 注入 qB/115 外部通道执行器。
func (m *Manager) SetExternalExecutor(e *ExternalExecutor) { m.external = e }

// External 暴露外部通道执行器（server 路由用它做提交前可用性检查）。
func (m *Manager) External() *ExternalExecutor { return m.external }

// Preview 解析预览（POST /parse 行动作，不落库）。
// 引擎路由 / 网络代理 / 平台凭据三件事都与任务执行保持同一口径：
// 预览走 yt-dlp 而任务走 gallery-dl。
//
// 代理支持（自动 + 手工）：
//  1. 可通过 proxyOpt[0] 显式指定代理（手工切换代理尝试）；
//  2. 若未显式指定，使用 net.proxy 或直连；
//  3. 网络异常自动切换：当直连解析遇到网络类异常（超时/重置/人机验证），且配置了 net.proxy，
//     自动切换代理重试一次；反之若代理连接失败，且未强制指定代理，回退直连尝试。
//
// PreviewResolveTimeout 单次解析尝试的时限。
//
// 为什么单独给：预览一次最多试两个出口（主 + 备用），每个都要有独立时限；
// 而每次尝试都用**全新 ctx**（见 resolveWithProxy）——直连那次把 deadline
// 耗尽时，代理那次仍有完整的时限可用。之前复用同一个 ctx，直连超时后
// 代理重试必然秒失败，用户看到的就是「明明能下载却解析失败」。
const PreviewResolveTimeout = 45 * time.Second

// Preview 解析预览（POST /parse 行动作，不落库）。
//
// 引擎路由 / 网络出口 / 平台凭据三件事都与任务执行保持同一口径：
// 预览走 yt-dlp 而任务走 gallery-dl、或预览直连而任务走代理，都会造成
// 「预览成功、下载失败」（或反过来）的错位——预览的意义是让用户提前看清
// 这单能不能成，口径不一致它就在撒谎。
//
// 代理支持（与任务共用 task/resolve.go 的出口决策）：
//  1. 显式 proxy 参数 > 全局 net.proxy > 直连；
//  2. 主出口遇网络类异常 → 换备用出口（直连）重试一次；
//  3. 每次尝试用全新 ctx，避免第一次超时把第二次一起拖死。
func (m *Manager) Preview(ctx context.Context, url string, proxyOpt ...string) (*store.ParsePreview, error) {
	return m.PreviewKind(ctx, "", url, proxyOpt...)
}

// PreviewKind 带任务 kind 的解析预览（kind=webpage 时预览走存网页引擎，
// 与任务执行同口径）。
func (m *Manager) PreviewKind(ctx context.Context, kind, url string, proxyOpt ...string) (*store.ParsePreview, error) {
	eng := m.engines.EngineForKind(kind, url)
	if m.engineFor != nil {
		eng = m.engineFor(url)
	}
	var explicit string
	if len(proxyOpt) > 0 {
		explicit = strings.TrimSpace(proxyOpt[0])
	}
	primary, fallback := resolveAttempts(explicit, "", m.cfg.GetString("net.proxy"))

	cookieFile := m.previewCookieFile(url)
	defer m.cookieWriter().removeCookieFile(cookieFile)
	yuanbaoFile := m.previewYuanbaoCookieFile(url)
	defer m.cookieWriter().removeCookieFile(yuanbaoFile)

	res, usedProxy, routeNote, err := m.resolveWithProxy(ctx, eng, url, cookieFile, yuanbaoFile, primary, fallback, PreviewResolveTimeout)
	if err != nil {
		return nil, err
	}
	pv := &store.ParsePreview{
		URL:        url,
		Platform:   res.Platform,
		Title:      res.Title,
		Thumbnail:  res.Thumbnail,
		Uploader:   res.Uploader,
		Duration:   nilIfZero(res.Duration),
		IsPlaylist: res.IsPlaylist,
		Formats:    make([]store.FormatOption, 0, len(res.Formats)),
		ProxyUsed:  usedProxy,
		RouteNote:  routeNote,
		// 列表条目数：预览只解析第一条，但要告诉用户下载时是整个列表。
		PlaylistCount: res.PlaylistCount,
	}
	for _, f := range res.Formats {
		pv.Formats = append(pv.Formats, store.FormatOption{Quality: f.Quality, Size: f.Size, Note: f.Note, Host: f.Host})
	}
	if res.IsPlaylist {
		pv.Kind = "playlist"
	} else if len(res.Formats) > 0 {
		pv.Kind = "video"
	} else {
		pv.Kind = "unknown"
	}
	return pv, nil
}

func storeTaskTerminal(s string) bool { return s == "done" || s == "cancelled" }

// previewCookieFile 按 URL 平台猜测取凭据 → 临时 cookie 文件（无凭据返回空串，不阻断）。
// 与 worker.prepareCookieFile 同一套解析口径：预览时就能发现「需要登录」，
// 而不是等任务建好跑一遍才报 AUTH_REQUIRED。
func (m *Manager) previewCookieFile(url string) string {
	if m.creds == nil {
		return ""
	}
	platform := engine.PlatformGuess(url)
	if platform == "" {
		return ""
	}
	plain, err := m.creds.PlatformCredential(context.Background(), platform)
	if err != nil || plain == "" {
		return ""
	}
	path, err := m.cookieWriter().writeCookieFile(platform, plain)
	if err != nil {
		return ""
	}
	return path
}

// previewYuanbaoCookieFile 视频号分享链接专用：取「腾讯元宝」凭据 → 临时文件。
// 元宝登录态是分享链接直链解析的钥匙（resolve/wechat_yuanbao.go 通道），
// 与微信自身的会话 Cookie 是两把不同的钥匙，所以单独一路传入。
// 非视频号链接一律返回空串（不写盘、不解密）。
func (m *Manager) previewYuanbaoCookieFile(url string) string {
	if m.creds == nil || !engine.IsWeChatChannelsURL(url) {
		return ""
	}
	plain, err := m.creds.PlatformCredential(context.Background(), "yuanbao")
	if err != nil || plain == "" {
		return ""
	}
	path, err := m.cookieWriter().writeCookieFile("yuanbao", plain)
	if err != nil {
		return ""
	}
	return path
}

func nilIfZero(v int64) *int64 {
	if v == 0 {
		return nil
	}
	return &v
}

// statFree 磁盘余量（bytes）；与 server.handleHealthz 同源逻辑（task 侧独立，避免包循环）。
func statFree(dir string) (free, total uint64, err error) {
	var st syscall.Statfs_t
	if err = syscall.Statfs(dir, &st); err != nil {
		return 0, 0, err
	}
	return st.Bavail * uint64(st.Bsize), st.Blocks * uint64(st.Bsize), nil
}

// SafeJoin 校验产物路径在数据根内（防命名穿越；文件删除端点同用）。
func SafeJoin(root, rel string) (string, bool) {
	if strings.Contains(rel, "..") {
		return "", false
	}
	abs := filepath.Clean(filepath.Join(root, rel))
	if !strings.HasPrefix(abs, filepath.Clean(root)) {
		return "", false
	}
	return abs, true
}

// clampPlaylistItems 规整合集条目数上限：负数视为 0（全部），上限封顶。
//
// 封顶的理由：--playlist-items 是拼进命令行的，必须有界，避免被当成
// 「无限下载」的入口。
func clampPlaylistItems(n int) int {
	if n <= 0 {
		return 0
	}
	const maxPlaylistItems = 500
	if n > maxPlaylistItems {
		return maxPlaylistItems
	}
	return n
}
