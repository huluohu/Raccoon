package server

// task_handler.go：任务域路由（docs/04 §2.2/§2.3/§2.9 的 tasks / parse / events）。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/huluohu/raccoon/internal/amule"
	"github.com/huluohu/raccoon/internal/engine"
	"github.com/huluohu/raccoon/internal/httpx"
	"github.com/huluohu/raccoon/internal/live"
	"github.com/huluohu/raccoon/internal/netguard"
	"github.com/huluohu/raccoon/internal/qb"
	"github.com/huluohu/raccoon/internal/sse"
	"github.com/huluohu/raccoon/internal/store"
	"github.com/huluohu/raccoon/internal/subscription"
	"github.com/huluohu/raccoon/internal/task"
)

// setupTasks 装配任务系统（Manager）+ 注册路由。
func (s *Server) setupTasks() {
	eng := engine.NewSet("", "")
	if s.tgUser != nil && eng.Telegram != nil {
		eng.Telegram.SetFallback(tgUserFallback{m: s.tgUser})
	}
	hub := sse.New(s.log)
	s.hub = hub
	tm := task.NewManager(s.store, s.cfg, eng, hub, s.log.With("tasks"))
	s.tasks = tm
	// 通知出口注入（task → notify 单向依赖）。
	tm.SetNotifier(notifierFunc(s.notify))
	// 凭据解析器注入（凭据中心 → 引擎 cookie 文件桥接）。
	tm.SetCredentialResolver(task.NewCookieResolver(s.store, s.vault))
	if err := eng.CheckAll(); err != nil {
		// 引擎不可用不阻断启动：/health 降级、任务提交 503（docs/04 §1.2）。
		s.log.Warn("引擎自检未通过，下载能力降级", map[string]any{"err": err.Error()})
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.shutdownCancel = cancel
	go tm.Start(ctx)

	// 订阅服务（Wave 3）：周期检查 + 走统一任务系统入队。
	s.subs = subscription.New(s.store, s.cfg, eng, tm, s.log.With("subscription"))
	go s.subs.Start(ctx)

	// 直播守护：按计划的检测间隔探测开播，开播即自动录制；
	// 「下播即成品」的收尾在 worker 任务终态（回写录制记录 + 复位源状态）。
	s.liveSvc = live.New(s.store, s.cfg, tm, s.log.With("live"))
	go s.liveSvc.Start(ctx)

	// tasks REST（docs/04 §2.2）。
	s.router.GET("/api/v1/tasks", s.requireAuth(s.handleTasksList))
	s.router.POST("/api/v1/tasks", s.requireAuth(s.csrfForSession(s.handleTasksCreate)))
	s.router.GET("/api/v1/tasks/:id", s.requireAuth(s.handleTaskDetail))
	s.router.GET("/api/v1/tasks/:id/events", s.requireAuth(s.handleTaskEvents))
	// 缩略图代理：平台封面直连会有黑边/防盗链/重复回源（见 thumbnail_handler.go）
	s.router.GET("/api/v1/tasks/:id/thumbnail", s.requireAuth(s.handleTaskThumbnail))
	s.router.POST("/api/v1/tasks/:id/cancel", s.requireAuth(s.csrfForSession(s.handleTaskCancel)))
	s.router.POST("/api/v1/tasks/:id/retry", s.requireAuth(s.csrfForSession(s.handleTaskRetry)))
	s.router.POST("/api/v1/tasks/:id/summary", s.requireAuth(s.csrfForSession(s.handleTaskSummary)))
	s.router.POST("/api/v1/tasks/:id/priority", s.requireAuth(s.csrfForSession(s.handleTaskPriority)))
	s.router.DELETE("/api/v1/tasks/:id", s.requireAuth(s.csrfForSession(s.handleTaskDelete)))
	s.router.POST("/api/v1/tasks/batch", s.requireAuth(s.csrfForSession(s.handleTasksBatch)))
	// 父子批量（播放列表/频道展开）。必须注册在 GET /tasks/:id 之前吗？——不需要：
	// 本路由是 POST，而 POST /tasks/:id 并不存在，两者不会争抢同一方法。
	// 注意将来若要加 GET /tasks/parent 会被 GET /tasks/:id 抢先匹配（先注册先匹配）。
	s.router.POST("/api/v1/tasks/parent", s.requireAuth(s.csrfForSession(s.handleTaskParentCreate)))
	s.router.GET("/api/v1/tasks/:id/files", s.requireAuth(s.handleTaskFiles))
	s.router.DELETE("/api/v1/tasks/:id/files/:fileId", s.requireAuth(s.csrfForSession(s.handleTaskFileDelete)))

	// parse 预览（不落库）。
	s.router.POST("/api/v1/parse", s.requireAuth(s.csrfForSession(s.handleParse)))

	// SSE 事件流（cookie 会话即可；EventSource 无法带 header）。
	s.router.GET("/api/v1/events", s.requireAuth(s.handleEvents))
}

// ---- tasks list ----

func (s *Server) handleTasksList(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	f := store.TaskFilter{
		Platform: q.Get("platform"),
		Q:        q.Get("q"),
		Kind:     q.Get("kind"),
		Limit:    atoiDefault(q.Get("limit"), 50),
		Cursor:   q.Get("cursor"),
	}
	if st := q.Get("status"); st != "" {
		f.Statuses = strings.Split(st, ",")
	}
	res, err := s.store.ListTasks(f)
	if err != nil {
		s.log.Error("任务列表查询失败", map[string]any{"err": err.Error()})
		return httpx.Internal("任务列表查询失败")
	}
	httpx.WriteJSON(w, http.StatusOK, res)
	return nil
}

// ---- tasks create ----

type createTasksReq struct {
	Items   []submitItemJSON `json:"items"`
	Preview bool             `json:"preview"`
	// Force 字段保留（老客户端可能带）但已无意义：Web 手动提交自
	// 2026-12-29 起不判重（用户裁决「不要乱拦截」），不会有 409 冲突。
	Force bool `json:"force"`
}

type submitItemJSON struct {
	URL       string `json:"url"`
	Quality   string `json:"quality"`
	SavePath  string `json:"save_path"`
	ConvertTo string `json:"convert_to"`      // ""=源格式 / mp4 / mp3
	Proxy     string `json:"proxy,omitempty"` // 任务级指定代理
	// Kind 任务通道：""=自动（磁力按存储策略，其余本地下载）/ download=本地 /
	// qb=qBittorrent / n115=115 网盘离线。
	//
	// 2026-10-30 加：此前这条通道选择**只能靠全局存储策略**（storage.strategy）
	// 决定——想给单个任务走 115，就得把全局策略翻成 n115_first，
	// 于是**所有**任务都跟着变。用户问「下载时如何直接选择用 115 或 qB」，
	// 答案是「做不到」。现在单任务可显式指定，全局策略仍是默认值。
	Kind string `json:"kind,omitempty"`
	// PlaylistItems 合集/频道要下多少条（0 = 全部，默认）。
	//
	// 预览只解析第一条、下载默认拉整个列表——这个字段让用户能显式限定范围。
	PlaylistItems int `json:"playlist_items,omitempty"`
	// Options 任务级开关（存网页截图/强制渲染，白名单布尔键，见 task.SanitizeTaskOptions）。
	Options map[string]any `json:"options,omitempty"`
}

// normalizeSubmitKind 归一任务通道取值；非法值返回错误。
//
// 只接受白名单里的三种显式通道 + 空串（自动）——通道值会进库并决定
// 哪个执行器接管，非法值不能被静默当成「本地下载」。
func normalizeSubmitKind(kind string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "":
		return "", nil
	case task.KindDownload:
		return task.KindDownload, nil
	case task.KindQB:
		return task.KindQB, nil
	case task.KindN115:
		return task.KindN115, nil
	case task.KindWebpage:
		return task.KindWebpage, nil
	default:
		return "", httpx.Validation("任务通道只能是 download / qb / n115 / webpage（留空=自动）")
	}
}

func (s *Server) handleTasksCreate(w http.ResponseWriter, r *http.Request) error {
	var req createTasksReq
	if err := httpx.DecodeJSON(r, &req); err != nil {
		return err
	}
	if len(req.Items) == 0 {
		return httpx.Validation("items 不能为空")
	}
	if len(req.Items) > 50 {
		return httpx.Validation("单次最多提交 50 个任务")
	}
	if err := validateSubmitItems(r.Context(), req.Items); err != nil {
		return err
	}
	if req.Preview {
		// preview:true 只解析不入队（多 URL 取第一个预览）。
		pv, err := s.tasks.Preview(r.Context(), req.Items[0].URL, strings.TrimSpace(req.Items[0].Proxy))
		if err != nil {
			return taskErrToHTTP(err)
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": pv})
		return nil
	}
	items, err := s.prepareSubmit(req.Items)
	if err != nil {
		return err
	}
	u := userFrom(r)
	results, err := s.tasks.Submit(items, task.SourceWeb, userRef(u))
	if err != nil {
		return httpx.Internal("任务创建失败: " + err.Error())
	}
	// Web 手动提交不判重（manager 按源路由），这里不会有同链接 409。
	// conflicts 字段保留为空数组兼容老前端/扩展的响应形状。
	conflicts := []map[string]any{}
	created := []*store.Task{}
	for _, res := range results {
		if res.Task != nil {
			created = append(created, res.Task)
		}
	}
	_ = conflicts
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{
		"data":      created,
		"conflicts": conflicts,
	})
	return nil
}

// validateSubmitURL 单条提交 URL 的两层 SSRF 防护（docs/04 §5）：
// 第一层协议白名单 + 私网/环回拒绝 + 域名解析后复核；第二层重定向逐跳复查。
//
// 2026-12-31 安全审查收口：此前只有 REST 创建与 MCP 走全两层，TG / 微信 /
// ClawBot / 批量父子任务只做第一层——入口 URL 是公网地址，不代表链路终点
// 也是，一个 302 就能把服务端带到 169.254.169.254（云元数据）或本机管理
// 端口去。所有提交通道必须同一道闸。磁力/ed2k 没有 HTTP 链路（真正去拉
// 种子的是 qB/115），不查重定向。
func validateSubmitURL(ctx context.Context, raw string) error {
	if err := validateOutboundURL(raw); err != nil {
		return err
	}
	if !engine.IsMagnet(raw) && !amule.IsEd2kLink(raw) {
		if err := netguard.CheckRedirectChain(ctx, raw, netguard.DefaultMaxRedirects); err != nil {
			return httpx.Validation("链接重定向到不安全地址（防 SSRF）：" + err.Error())
		}
	}
	return nil
}

// validateSubmitItems 批量条目逐个过闸（REST 创建与远程 MCP 的 raccoon_add）。
func validateSubmitItems(ctx context.Context, items []submitItemJSON) error {
	for _, it := range items {
		if err := validateSubmitURL(ctx, it.URL); err != nil {
			return err
		}
		// 任务级代理也要校验：此前零校验，认证用户可以把代理指向内网/云元数据地址，
		// 让引擎替他把请求发过去（出站跳板）。私网代理是正当用法，所以只禁链路本地。
		if err := ValidateProxyURL(it.Proxy); err != nil {
			return httpx.Validation(err.Error())
		}
	}
	return nil
}

// prepareSubmit 入队前的引擎可用性自检与字段归一（通道/转码白名单），返回可直接交给
// Manager.Submit 的条目。调用方须先过 validateSubmitItems。
func (s *Server) prepareSubmit(items []submitItemJSON) ([]task.SubmitItem, error) {
	// 引擎可用性（任务入队前自检；缺失 503）。
	//
	// 只有「本地下载」需要 yt-dlp：走 qB / 115 的任务由**它们**去下载，
	// 本机不需要引擎。2026-10-30 修：此前无条件要求 yt-dlp 可用，
	// 于是「种子交给 qB」这种部署（故意不装 yt-dlp 的省资源机器）也提交不了。
	if s.tasksNeedEngine(items) {
		if err := s.tasks.Engines().YTDLP.Available(); err != nil {
			return nil, &httpx.Error{HTTP: http.StatusServiceUnavailable, Code: httpx.CodeNoEngine, Message: err.Error()}
		}
	}
	out := make([]task.SubmitItem, 0, len(items))
	for _, it := range items {
		if !task.ValidConvertTargets[strings.ToLower(strings.TrimSpace(it.ConvertTo))] && strings.TrimSpace(it.ConvertTo) != "" {
			return nil, httpx.Validation("convert_to 需为 mp4 / mp3")
		}
		kind, err := normalizeSubmitKind(it.Kind)
		if err != nil {
			return nil, err
		}
		out = append(out, task.SubmitItem{
			URL:           it.URL,
			Quality:       it.Quality,
			SavePath:      it.SavePath,
			ConvertTo:     it.ConvertTo,
			Proxy:         it.Proxy,
			Kind:          kind,
			PlaylistItems: it.PlaylistItems,
			Options:       it.Options,
		})
	}
	return out, nil
}

// tasksNeedEngine 本批任务里是否有需要本机下载引擎的条目。
func (s *Server) tasksNeedEngine(items []submitItemJSON) bool {
	for _, it := range items {
		if k, kerr := normalizeSubmitKind(it.Kind); kerr == nil && k != "" && k != task.KindDownload {
			return false
		}
		if it.Kind == "" && amule.IsEd2kLink(it.URL) {
			// ed2k 固定走 aMule 外部通道，不需要本机 yt-dlp。
			return false
		}
		if it.Kind == "" && engine.IsMagnet(it.URL) {
			// 磁力按存储策略可能走 qB/115——但也可能走本地（qB 未配时失败）。
			// 保守起见仍要求引擎可用。
			continue
		}
	}
	return true
}

// ---- task detail / cancel / retry / delete ----

func (s *Server) handleTaskDetail(w http.ResponseWriter, r *http.Request) error {
	id := param(r, "id")
	t, err := s.store.GetTask(id)
	if err != nil {
		return taskErrToHTTP(err)
	}
	files, _ := s.store.TaskFiles(id)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": t, "files": files})
	return nil
}

func (s *Server) handleTaskCancel(w http.ResponseWriter, r *http.Request) error {
	id := param(r, "id")
	if _, err := s.store.GetTask(id); err != nil {
		return taskErrToHTTP(err)
	}
	if err := s.tasks.Cancel(id); err != nil {
		return taskErrToHTTP(err)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "status": "cancelled"})
	return nil
}

func (s *Server) handleTaskRetry(w http.ResponseWriter, r *http.Request) error {
	id := param(r, "id")
	if _, err := s.store.GetTask(id); err != nil {
		return taskErrToHTTP(err)
	}
	// body 可选（向后兼容：老客户端/扩展不带头即普通重试）；
	// {"kind":"n115"} = 手动换通道重试（docs/05 §7）。
	// {"proxy":"..."} 或 {"use_proxy":true} = 手工切换代理重试。
	var body struct {
		Kind     string `json:"kind"`
		Proxy    string `json:"proxy"`
		UseProxy bool   `json:"use_proxy"`
	}
	if r.Body != nil {
		if raw, err := io.ReadAll(io.LimitReader(r.Body, 4<<10)); err == nil && len(raw) > 0 {
			_ = json.Unmarshal(raw, &body)
		}
	}
	var err error
	if body.Kind != "" {
		err = s.tasks.RetryVia(id, body.Kind)
	} else if body.UseProxy || strings.TrimSpace(body.Proxy) != "" {
		// 换代理同样要校验（与提交任务同一口径）。
		if verr := ValidateProxyURL(body.Proxy); verr != nil {
			return httpx.Validation(verr.Error())
		}
		err = s.tasks.RetryWithProxy(id, body.Proxy)
	} else {
		err = s.tasks.Retry(id)
	}
	if err != nil {
		return retryErrToHTTP(err)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "status": "waiting"})
	return nil
}

// retryErrToHTTP 重试错误 → HTTP 信封（REST 与远程 MCP 的 raccoon_retry 共用）。
func retryErrToHTTP(err error) error {
	var notAllowed *task.ErrRetryNotAllowed
	if errors.As(err, &notAllowed) {
		return httpx.Conflict("仅失败、已取消或等待自动重试的任务可以重试")
	}
	var notConfigured *task.ErrChannelNotConfigured
	if errors.As(err, &notConfigured) {
		return httpx.Conflict(notConfigured.Error())
	}
	return taskErrToHTTP(err)
}

// handleTaskSummary 任务详情页一键生成 AI 总结（POST /api/v1/tasks/:id/summary）。
func (s *Server) handleTaskSummary(w http.ResponseWriter, r *http.Request) error {
	id := param(r, "id")
	t, err := s.store.GetTask(id)
	if err != nil {
		return taskErrToHTTP(err)
	}
	if t.Status != "done" {
		return httpx.Conflict("仅已完成（done）的任务可以生成 AI 总结")
	}
	if s.ai == nil {
		return httpx.Internal("AI 服务未初始化")
	}
	files, _, _ := s.store.ListMediaFiles(store.FileFilter{Limit: 100})
	var targetFile *store.MediaFile
	for _, f := range files {
		if f.TaskID == id {
			targetFile = f
			break
		}
	}
	if targetFile == nil {
		targetFile = &store.MediaFile{
			ID:       id,
			TaskID:   id,
			Name:     t.Title,
			Platform: t.Platform,
		}
	}
	summary, err := s.ai.GenerateMediaSummary(r.Context(), targetFile)
	if err != nil {
		return httpx.Conflict("生成总结失败: " + err.Error())
	}
	_ = s.store.UpdateTaskFields(id, map[string]any{"summary": summary}, "")
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "summary": summary})
	return nil
}

// handleTaskPriority 置顶/取消置顶（仅 waiting；docs/05 §3 优先级领取）。
func (s *Server) handleTaskPriority(w http.ResponseWriter, r *http.Request) error {
	id := param(r, "id")
	var req struct {
		Priority int `json:"priority"`
	}
	if r.Body != nil {
		if raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<10)); err == nil && len(raw) > 0 {
			_ = json.Unmarshal(raw, &req)
		}
	}
	if err := s.tasks.SetPriority(id, req.Priority); err != nil {
		var notAllowed *task.ErrRetryNotAllowed
		if errors.As(err, &notAllowed) {
			return httpx.Conflict("只有排队中的任务可以置顶（运行/终态任务没有排队位置）")
		}
		return taskErrToHTTP(err)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "priority": req.Priority})
	return nil
}

func (s *Server) handleTaskDelete(w http.ResponseWriter, r *http.Request) error {
	id := param(r, "id")
	if _, err := s.store.GetTask(id); err != nil {
		return taskErrToHTTP(err)
	}
	// 先取消再软删：运行中/重试退避中的任务只软删不停Worker，调度器残留
	// 会让「删除后重新入队同一链接」被 dedupe 409 卡死（2026-12-29 真机）。
	_ = s.tasks.Cancel(id)
	if err := s.store.SoftDelete(id); err != nil {
		return taskErrToHTTP(err)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (s *Server) handleTaskEvents(w http.ResponseWriter, r *http.Request) error {
	id := param(r, "id")
	if _, err := s.store.GetTask(id); err != nil {
		return taskErrToHTTP(err)
	}
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	events, _, err := s.store.ListEvents(id, after, 100)
	if err != nil {
		return httpx.Internal("事件查询失败")
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": events})
	return nil
}

// ---- parse ----

type parseReq struct {
	URL   string `json:"url"`
	Proxy string `json:"proxy,omitempty"`
	Kind  string `json:"kind,omitempty"` // webpage=存网页预览
}

func (s *Server) handleParse(w http.ResponseWriter, r *http.Request) error {
	if !s.parseLimiter.Allow(clientIP(r)) {
		w.Header().Set("Retry-After", "60")
		return &httpx.Error{HTTP: http.StatusTooManyRequests, Code: httpx.CodeRateLimited, Message: "解析请求过于频繁，请稍后再试"}
	}
	var req parseReq
	if err := httpx.DecodeJSON(r, &req); err != nil {
		return err
	}
	if err := validateOutboundURL(req.URL); err != nil {
		return err
	}
	// ed2k 链接没有「解析预览」（清晰度/时长是磁力类链接没有的东西，ed2k 也一样
	// ——真正去下载的是 aMule，本服务不预取任何内容）。直接引导提交。
	if amule.IsEd2kLink(strings.TrimSpace(req.URL)) {
		return &httpx.Error{
			HTTP:    http.StatusUnprocessableEntity,
			Code:    "ED2K_NO_PREVIEW",
			Message: "ed2k 链接无需解析预览，直接提交即可（需已在设置页配置 aMule 连接）",
		}
	}
	// SSRF 防护第二层：重定向逐跳复查（≤5 跳）。
	//
	// 解析端点同样会发起实际请求（引擎去抓页面），所以这里也要查——
	// 入口地址是公网地址，不代表链路终点也是。
	if err := netguard.CheckRedirectChain(r.Context(), req.URL, netguard.DefaultMaxRedirects); err != nil {
		return httpx.Validation("链接重定向到不安全地址（防 SSRF）：" + err.Error())
	}
	// 可用性检查与 Preview 同引擎口径：图片站走 gallery-dl，
	// 只检 yt-dlp 会让「gallery-dl 缺失」的预览一路跑进 PARSE_FAILED 才暴露。
	eng := s.tasks.Engines().EngineForKind(strings.TrimSpace(req.Kind), strings.TrimSpace(req.URL))
	if err := eng.Available(); err != nil {
		return &httpx.Error{HTTP: http.StatusServiceUnavailable, Code: httpx.CodeNoEngine, Message: err.Error()}
	}
	// 总时限要装得下两次解析尝试（每次 45s，见 task.PreviewResolveTimeout）：
	// 主出口超时后还有备用出口的完整时限可用。
	ctx, cancel := context.WithTimeout(r.Context(), 100*time.Second)
	defer cancel()
	if err := ValidateProxyURL(req.Proxy); err != nil {
		return httpx.Validation(err.Error())
	}
	pv, err := s.tasks.PreviewKind(ctx, strings.TrimSpace(req.Kind), strings.TrimSpace(req.URL), strings.TrimSpace(req.Proxy))
	if err != nil {
		return taskErrToHTTP(err)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": pv})
	return nil
}

// ---- events (SSE) ----

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) error {
	s.hub.ServeHTTP(w, r)
	return nil
}

// ---- 辅助 ----

func param(r *http.Request, name string) string {
	return Params(r)[name]
}

func atoiDefault(s string, def int) int {
	if s == "" {
		return def
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return def
	}
	return n
}

func userRef(u *store.User) string {
	if u == nil {
		return ""
	}
	return u.Username
}

// taskErrToHTTP store/task 错误 → HTTP 信封。
func taskErrToHTTP(err error) error {
	switch {
	case errors.Is(err, store.ErrTaskNotFound):
		return httpx.NotFound("任务不存在或已删除")
	case errors.Is(err, store.ErrNoSuchUser):
		return httpx.NotFound("用户不存在")
	}
	var ue *engine.UnavailableError
	if errors.As(err, &ue) {
		return &httpx.Error{HTTP: http.StatusServiceUnavailable, Code: httpx.CodeNoEngine, Message: ue.Error()}
	}
	var ee *engine.EngineError
	if errors.As(err, &ee) {
		he := httpx.Validation(ee.Message)
		// 引擎真实原因随 detail 带出（如「The page needs to be reloaded.」），
		// 用户才知道是链接问题、登录问题还是引擎版本问题。
		if ee.Detail != "" {
			he.WithDetail(ee.Detail)
		}
		// 引擎不可用（缺失/过旧）属于 503，与文档 §1.2 的 ENGINE_UNAVAILABLE 一致。
		if ee.Code == "ENGINE_UNAVAILABLE" || ee.Code == "ENGINE_OUTDATED" {
			he.HTTP = http.StatusServiceUnavailable
			he.Code = httpx.CodeNoEngine
		}
		return he
	}
	return httpx.Internal("服务内部错误")
}

// validateOutboundURL SSRF 第一层（docs/04 §5）：协议白名单 + 主机名不得为
// 私网/环回/链路本地 IPv4/IPv6 字面量，域名则**解析后逐条 IP 复核**
// （防「域名指向内网」型绕过）。
//
// 第二层（重定向逐跳复查）在提交入口做：入口 URL 是公网地址不代表它只会
// 停在公网——一个 302 就能把服务端带到 169.254.169.254 去。
func validateOutboundURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return httpx.Validation("URL 不能为空")
	}
	// 磁力链接：qB / 115 通道的入口形态。
	//
	// 2026-10-30 修：此前这里只放行 http/https，**磁力链接在所有入口都被
	// 拒掉**（Web 提交、批量、解析、Telegram、微信），于是
	// 「磁力 → 按存储策略路由到 qB/115」这条链路（manager.Submit 里写着的
	// 逻辑）**从用户侧永远走不到**——qB 配好了也收不到任何种子。
	//
	// 磁力链接没有主机名，SSRF 那套网段判定用不上（服务端不抓它，
	// 真正去拉种子的是 qB/115）。这里只校验 info_hash 合法。
	if engine.IsMagnet(raw) {
		if _, err := qb.ParseInfoHash(raw); err != nil {
			return httpx.Validation("磁力链接无效：缺少合法的 info_hash")
		}
		return nil
	}
	// ed2k 链接：aMule 通道的入口形态（同磁力：没有主机名、不发起 HTTP 请求，
	// 真正去下载的是 aMule）。只校验链接结构合法。
	if amule.IsEd2kLink(raw) {
		return nil
	}
	if strings.HasPrefix(strings.ToLower(raw), "ed2k://") {
		return httpx.Validation("ed2k 链接无效：应为 ed2k://|file|文件名|大小|32位哈希|/ 形态")
	}
	u := strings.ToLower(raw)
	if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		return httpx.Validation("仅支持 http/https 链接、magnet 磁力或 ed2k 链接")
	}
	host := hostOf(raw)
	if host == "" {
		return httpx.Validation("URL 缺少主机名")
	}
	if isPrivateHost(host) {
		return httpx.Validation("不允许访问内网地址（防 SSRF）")
	}
	if err := validateYouTubeID(raw); err != nil {
		return err
	}
	return nil
}

// validateYouTubeID YouTube watch 链接的视频 ID 长度校验。
//
// YouTube 视频 ID 恒为 11 位（[A-Za-z0-9_-]）。粘贴时多带/少带一位是最常见的
// 输错形式，而引擎对这种链接只会报一句「This video is unavailable」——
// 用户看不出是自己链接敲错了。这里在提交前就拦下来并说清楚。
func validateYouTubeID(raw string) error {
	host := strings.ToLower(hostOf(raw))
	if host != "youtube.com" && host != "www.youtube.com" && host != "m.youtube.com" {
		return nil
	}
	// 只校验 watch?v= 形式（shorts / embed / playlist 的 ID 规则不同，不在此拦）。
	idx := strings.Index(raw, "watch?v=")
	if idx < 0 {
		return nil
	}
	id := raw[idx+len("watch?v="):]
	if i := strings.IndexAny(id, "&#"); i >= 0 {
		id = id[:i]
	}
	// 11 位是唯一合法长度；其它长度一律提示，绝不放行到引擎。
	if len(id) == 11 {
		return nil
	}
	if id == "" {
		return httpx.Validation("YouTube 链接缺少视频 ID（应形如 watch?v=XXXXXXXXXXX）")
	}
	return httpx.Validation(fmt.Sprintf(
		"YouTube 视频 ID 应为 11 位，当前为 %d 位（%q）——请检查链接是否粘贴完整",
		len(id), id))
}

// isPrivateHost 主机名（IP 字面量或常见保留名）私网判定。
//
// 2026-10-30：这一层原先只判「字面量」，域名一律放行（注释里写着「交给
// yt-dlp 解析」）——于是 `http://evil.example/` 只要把 DNS 指向 127.0.0.1
// 就能让服务端去读内网，属于典型的 DNS 型 SSRF 绕过。
//
// 现在改为交给 netguard 统一判定：域名会被解析出来，逐条 A/AAAA 记录都要
// 是公网地址（任一条落在内网即拒——攻击者可以配「公网 IP + 127.0.0.1」
// 两条记录，只查第一条会漏）。
//
// 已知残留限制（诚实声明）：解析结果可能在真正发请求时被换掉
// （DNS rebinding）；本层是纵深防御，彻底解决需要能接管引擎的 HTTP 传输层。
func isPrivateHost(host string) bool {
	return netguard.Validate("http://"+host, netguard.Options{ResolveDNS: true}) != nil
}

// ipIsPrivate 私网/环回/链路本地/未指定/组播/保留段。
func ipIsPrivate(ip net.IP) bool {
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
		return true
	}
	// IPv4 保留段（net.IP.IsPrivate 已覆盖 RFC1918；补 0.0.0.0/8 与 100.64/10 CGNAT）。
	if v4 := ip.To4(); v4 != nil {
		switch {
		case v4[0] == 0: // 0.0.0.0/8
			return true
		case v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127: // CGNAT
			return true
		case v4[0] == 192 && v4[1] == 0 && v4[2] == 0: // 192.0.0.0/24
			return true
		case v4[0] == 198 && v4[1] == 18 || v4[0] == 198 && v4[1] == 19: // 基准测试段
			return true
		case v4[0] >= 240: // 240.0.0.0/4 保留
			return true
		}
	}
	return false
}

// hostOf 从 URL 提取主机名。
func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}
