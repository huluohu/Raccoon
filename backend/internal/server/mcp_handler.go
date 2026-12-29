package server

// mcp_handler.go：远程 MCP 端点（Streamable HTTP）——Muse 等 AI 助手的接入面。
//
// Muse 的智能体跑在 Meta 的云端 VM 里，只能回调公网可达的 HTTP 端点（用不了
// rc mcp 那种本机 stdio）。这里把 docs/16 的那套工具面以远程形态提供：
//
//	POST   /mcp（别名 /api/v1/mcp）  JSON-RPC 2.0，每请求一条消息（也兼容数组批量）
//	GET    /mcp                      405：不提供服务器推流（工具都是即时返回）
//	DELETE /mcp                      200：无状态，会话终止是空操作
//
// 工具调用不绕 HTTP：进程内直达任务系统，但走与 REST 完全相同的闸门
// （validateSubmitItems 的两层 SSRF + prepareSubmit 的引擎自检/白名单）。
// 协议核心与工具面在 internal/mcpserver，与 rc mcp 共用一份。
//
// 鉴权 = API Token（连接页「连接 Muse」签发的专用令牌）。Muse 注入 API Key 的
// 请求头名没有公开文档，这里认几种常见形态（见 mcpTokenFromRequest）——宽容只在
// 「从哪个头取值」，取到的值仍必须是服务端签发且哈希命中的令牌，不扩大任何权限。
// 权限按工具粒度判（写工具需 write、读工具需 read），不按 HTTP 方法。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/huluohu/raccoon/internal/httpx"
	"github.com/huluohu/raccoon/internal/mcpserver"
	"github.com/huluohu/raccoon/internal/store"
	"github.com/huluohu/raccoon/internal/task"
)

const mcpServerName = "raccoon"

// setupMCP 注册远程 MCP 端点。
func (s *Server) setupMCP() {
	s.router.POST("/mcp", s.handleMCP)
	s.router.POST("/api/v1/mcp", s.handleMCP)
	s.router.GET("/mcp", s.handleMCPNoStream)
	s.router.GET("/api/v1/mcp", s.handleMCPNoStream)
	s.router.DELETE("/mcp", s.handleMCPDelete)
	s.router.DELETE("/api/v1/mcp", s.handleMCPDelete)
}

// mcpTokenShape 服务端签发的令牌明文形态（rc_ + base64url）。
var mcpTokenShape = regexp.MustCompile(`^rc_[A-Za-z0-9_-]{40,64}$`)

// mcpTokenFromRequest 从请求里取令牌明文。Muse 注入 API Key 用的请求头名没有公开
// 文档（实测过 Bearer；社区有自定义 Authorization 头的说法），这里依次认：
// Authorization: Bearer <t> / Authorization: <t> / X-API-Key / Api-Key，以及任一
// 值恰为合法令牌形态的请求头。宽容只在「从哪个头取值」——值仍要走哈希命中。
func mcpTokenFromRequest(r *http.Request) string {
	if ah := strings.TrimSpace(r.Header.Get("Authorization")); ah != "" {
		if len(ah) > 7 && strings.EqualFold(ah[:7], "Bearer ") {
			return strings.TrimSpace(ah[7:])
		}
		if strings.EqualFold(ah, "Bearer") {
			return ""
		}
		return ah
	}
	for _, k := range []string{"X-API-Key", "Api-Key"} {
		if v := strings.TrimSpace(r.Header.Get(k)); v != "" {
			return v
		}
	}
	for k, vs := range r.Header {
		if strings.EqualFold(k, "Authorization") || strings.EqualFold(k, "Cookie") {
			continue
		}
		for _, v := range vs {
			if v = strings.TrimSpace(v); mcpTokenShape.MatchString(v) {
				return v
			}
		}
	}
	return ""
}

// mcpAuthShape 未认证请求的日志字段：只记请求头的形态，绝不记值。
func mcpAuthShape(r *http.Request) map[string]any {
	ah := strings.TrimSpace(r.Header.Get("Authorization"))
	shape := "none"
	switch {
	case ah == "":
	case len(ah) > 7 && strings.EqualFold(ah[:7], "Bearer "):
		shape = "bearer"
	case strings.EqualFold(ah, "Bearer"):
		shape = "bearer-empty"
	default:
		shape = "raw"
	}
	return map[string]any{
		"auth":       shape,
		"x_api_key":  r.Header.Get("X-API-Key") != "",
		"api_key":    r.Header.Get("Api-Key") != "",
		"remote":     clientIP(r),
		"user_agent": userAgentShape(r),
	}
}

// userAgentShape User-Agent 只留产品名段（第一个 / 之前，≤40 字符），够分辨 Muse 与 curl。
func userAgentShape(r *http.Request) string {
	ua := r.Header.Get("User-Agent")
	if i := strings.IndexByte(ua, '/'); i > 0 {
		ua = ua[:i]
	}
	if len(ua) > 40 {
		ua = ua[:40]
	}
	return ua
}

// mcpToolScope 工具所需权限位：写工具（提交/重试/取消）需 write，其余需 read。
func mcpToolScope(name string) int {
	if mcpserver.IsWriteTool(name) {
		return store.ScopeWrite
	}
	return store.ScopeRead
}

// handleMCP POST /mcp：鉴权 → JSON-RPC 分发。
func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) error {
	var (
		user  *store.User
		tok   *store.APIToken
		scope int
	)
	if s.AuthDisabled() {
		// 免登录模式：与 REST 同口径匿名放行（伪用户 local，全权限）。
		user, scope = anonymousLocalUser(), store.ScopeAll
	} else {
		raw := mcpTokenFromRequest(r)
		if raw == "" {
			s.log.Warn("MCP 请求缺少令牌", mcpAuthShape(r))
			return httpx.Unauthorized("需要访问令牌：在浣熊「连接 → Muse」里点「连接 Muse」获取，并以 Authorization: Bearer <令牌> 发送")
		}
		u, t, err := s.lookupToken(raw)
		if err != nil {
			s.log.Warn("MCP 令牌校验失败", mcpAuthShape(r))
			return err
		}
		user, tok, scope = u, t, t.Scope
		s.store.TouchToken(tok.ID)
	}
	return s.serveMCP(w, r, user, tok, scope)
}

// handleMCPNoStream GET /mcp：不提供服务器推流（Streamable HTTP 里 GET 是可选能力）。
func (s *Server) handleMCPNoStream(w http.ResponseWriter, r *http.Request) error {
	w.Header().Set("Allow", "POST, DELETE")
	httpx.WriteJSON(w, http.StatusMethodNotAllowed, map[string]any{
		"jsonrpc": "2.0", "id": nil,
		"error": map[string]any{"code": -32601, "message": "本服务不提供服务器推流：请用 POST 发送 JSON-RPC"},
	})
	return nil
}

// handleMCPDelete DELETE /mcp：无状态服务，会话终止是空操作。
func (s *Server) handleMCPDelete(w http.ResponseWriter, r *http.Request) error {
	httpx.WriteJSON(w, http.StatusOK, map[string]any{})
	return nil
}

// serveMCP 解析请求体（单条或数组）→ 逐条分发 → 只回有 id 的应答；全是通知回 202。
func (s *Server) serveMCP(w http.ResponseWriter, r *http.Request, user *store.User, tok *store.APIToken, scope int) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		return httpx.Validation("读取请求体失败")
	}
	body = bytes.TrimSpace(body)
	if !json.Valid(body) || len(body) == 0 {
		return writeMCPError(w, http.StatusBadRequest, mcpserver.ParseError())
	}
	backend := &mcpLoggingBackend{srv: s, inner: &mcpBackend{srv: s, token: tok}, tok: tok}
	opts := mcpserver.Options{
		ServerName:    mcpServerName,
		ServerVersion: version,
		Instructions:  mcpserver.DefaultInstructions,
		ToolAllowed:   func(name string) bool { return scope&mcpToolScope(name) != 0 },
	}
	// 单条消息；数组（≤2025-03-26 的批量形态）也接：逐条分发，应答保持数组。
	isBatch := body[0] == '['
	var raws []json.RawMessage
	if isBatch {
		if err := json.Unmarshal(body, &raws); err != nil {
			return writeMCPError(w, http.StatusBadRequest, mcpserver.ParseError())
		}
		if len(raws) == 0 {
			return writeMCPError(w, http.StatusBadRequest, mcpserver.InvalidRequest())
		}
	} else {
		raws = []json.RawMessage{body}
	}
	resps := make([]map[string]any, 0, len(raws))
	for _, raw := range raws {
		var msg mcpserver.Message
		if err := json.Unmarshal(raw, &msg); err != nil || msg.Method == "" {
			// 合法 JSON 但不是 JSON-RPC 请求对象（或是空对象）。
			return writeMCPError(w, http.StatusBadRequest, mcpserver.InvalidRequest())
		}
		if resp := mcpserver.Dispatch(r.Context(), &msg, backend, opts); resp != nil {
			resps = append(resps, resp)
		}
	}
	if len(resps) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return nil
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if isBatch {
		return enc.Encode(resps)
	}
	return enc.Encode(resps[0])
}

func writeMCPError(w http.ResponseWriter, status int, env map[string]any) error {
	httpx.WriteJSON(w, status, env)
	return nil
}

// ---- 工具调用后端：进程内直达任务系统 ----

// mcpLoggingBackend 给每次工具调用记一条日志（工具名 / 耗时 / 令牌 ID，不记参数）。
type mcpLoggingBackend struct {
	srv   *Server
	inner mcpserver.Backend
	tok   *store.APIToken
}

func (b *mcpLoggingBackend) CallTool(ctx context.Context, name string, args json.RawMessage) (string, bool) {
	start := time.Now()
	text, isErr := b.inner.CallTool(ctx, name, args)
	fields := map[string]any{"tool": name, "ms": time.Since(start).Milliseconds(), "is_error": isErr}
	if b.tok != nil {
		fields["token_id"] = b.tok.ID
		fields["token_name"] = b.tok.Name
	}
	b.srv.log.Info("MCP 工具调用", fields)
	return text, isErr
}

// mcpBackend 工具面实现：与 REST 同一道闸门、同一个 Manager/Store，不另起业务逻辑。
type mcpBackend struct {
	srv   *Server
	token *store.APIToken // 免登录模式下为 nil
}

func (b *mcpBackend) CallTool(ctx context.Context, name string, rawArgs json.RawMessage) (string, bool) {
	s := b.srv
	args := mcpserver.DecodeArgs(rawArgs)
	switch name {
	case mcpserver.ToolAdd:
		return s.mcpAdd(ctx, args, b.token)
	case mcpserver.ToolList:
		return s.mcpList(args)
	case mcpserver.ToolStatus:
		return s.mcpStatus(args)
	case mcpserver.ToolFiles:
		return s.mcpFiles(args)
	case mcpserver.ToolRetry:
		return s.mcpRetry(args)
	case mcpserver.ToolCancel:
		return s.mcpCancel(args)
	}
	return "未知工具: " + name, true
}

// mcpTaskSummary 工具结果里的任务摘要——给模型看的紧凑形状，不是 REST 的全字段。
type mcpTaskSummary struct {
	TaskID    string  `json:"task_id"`
	URL       string  `json:"url"`
	Title     string  `json:"title,omitempty"`
	Status    string  `json:"status"`
	Progress  float64 `json:"progress"`
	Source    string  `json:"source,omitempty"`
	CreatedAt int64   `json:"created_at"`
}

// mcpTaskStatus raccoon_status 的详情（失败原因与修复建议要能原样转述给用户）。
type mcpTaskStatus struct {
	mcpTaskSummary
	Kind           string `json:"kind"`
	Platform       string `json:"platform,omitempty"`
	Quality        string `json:"quality,omitempty"`
	ExpectedSize   *int64 `json:"expected_size,omitempty"`
	DownloadedSize int64  `json:"downloaded_size"`
	SpeedBps       int64  `json:"speed_bps"`
	WaitReason     string `json:"wait_reason,omitempty"`
	Attempt        int    `json:"attempt"`
	MaxAttempts    int    `json:"max_attempts"`
	RoutePath      string `json:"route_path,omitempty"`
	// CancelRequested 取消是异步生效的：true = 已请求取消，等待中的任务稍后转 cancelled。
	CancelRequested bool   `json:"cancel_requested"`
	ErrorCode       string `json:"error_code,omitempty"`
	ErrorMessage    string `json:"error_message,omitempty"`
	FixHint         string `json:"fix_hint,omitempty"`
	StartedAt       *int64 `json:"started_at,omitempty"`
	FinishedAt      *int64 `json:"finished_at,omitempty"`
	FilesCount      int    `json:"files_count"`
}

func newMCPTaskSummary(t *store.Task) mcpTaskSummary {
	return mcpTaskSummary{
		TaskID: t.ID, URL: t.URL, Title: t.Title, Status: t.Status, Progress: t.Progress,
		Source: t.Source, CreatedAt: t.CreatedAt,
	}
}

// mcpErrText 错误 → 给模型看的文本：message（code）+ detail（引擎/上游的真实原因）。
func mcpErrText(err error) string {
	var he *httpx.Error
	if errors.As(err, &he) {
		text := he.Message + "（" + string(he.Code) + "）"
		if he.Detail != "" {
			text += "\n" + he.Detail
		}
		return text
	}
	return err.Error()
}

// mcpAdd raccoon_add：与 REST 创建同一道闸门，来源记 muse（不判重，manager 按源路由）。
func (s *Server) mcpAdd(ctx context.Context, args map[string]any, tok *store.APIToken) (string, bool) {
	raw := strings.TrimSpace(mcpserver.ArgStr(args, "url"))
	if raw == "" {
		return "url 不能为空", true
	}
	items := []submitItemJSON{{
		URL:       raw,
		Quality:   strings.TrimSpace(mcpserver.ArgStr(args, "quality")),
		ConvertTo: strings.TrimSpace(mcpserver.ArgStr(args, "convert_to")),
		Kind:      strings.TrimSpace(mcpserver.ArgStr(args, "kind")),
	}}
	if err := validateSubmitItems(ctx, items); err != nil {
		return mcpErrText(err), true
	}
	prepared, err := s.prepareSubmit(items)
	if err != nil {
		return mcpErrText(err), true
	}
	// 来源 api + source_ref 前缀 muse:（见 task.MuseSourceRefPrefix 的说明）；manager 据此不判重。
	ref := task.MuseSourceRefPrefix + "anonymous"
	if tok != nil {
		ref = task.MuseSourceRefPrefix + tok.ID
	}
	results, err := s.tasks.Submit(prepared, task.SourceAPI, ref)
	if err != nil {
		s.log.Error("MCP 任务入队失败", map[string]any{"err": err.Error()})
		return "任务创建失败: " + err.Error(), true
	}
	out := struct {
		Tasks    []mcpTaskSummary `json:"tasks"`
		Existing []string         `json:"existing_task_ids"`
	}{Existing: []string{}}
	for _, res := range results {
		switch {
		case res.Task != nil:
			out.Tasks = append(out.Tasks, newMCPTaskSummary(res.Task))
		case res.ExistingID != "":
			out.Existing = append(out.Existing, res.ExistingID)
		}
	}
	return mcpserver.JSONText(out), false
}

// mcpList raccoon_list：最近任务（可按状态过滤）。
func (s *Server) mcpList(args map[string]any) (string, bool) {
	limit := mcpserver.ArgInt(args, "limit")
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	f := store.TaskFilter{Limit: limit}
	if st := strings.TrimSpace(mcpserver.ArgStr(args, "status")); st != "" {
		f.Statuses = strings.Split(st, ",")
	}
	res, err := s.store.ListTasks(f)
	if err != nil {
		s.log.Error("MCP 任务列表查询失败", map[string]any{"err": err.Error()})
		return "任务列表查询失败", true
	}
	out := struct {
		Items []mcpTaskSummary `json:"items"`
		Total int              `json:"total"`
	}{Items: []mcpTaskSummary{}, Total: res.Total}
	for _, t := range res.Items {
		out.Items = append(out.Items, newMCPTaskSummary(t))
	}
	return mcpserver.JSONText(out), false
}

// mcpStatus raccoon_status：单任务详情 + 产物数。
func (s *Server) mcpStatus(args map[string]any) (string, bool) {
	id := strings.TrimSpace(mcpserver.ArgStr(args, "task_id"))
	if id == "" {
		return "task_id 不能为空", true
	}
	t, err := s.store.GetTask(id)
	if err != nil {
		return mcpErrText(taskErrToHTTP(err)), true
	}
	files, _ := s.store.TaskFiles(id)
	st := mcpTaskStatus{
		mcpTaskSummary:  newMCPTaskSummary(t),
		Kind:            t.Kind,
		Platform:        t.Platform,
		Quality:         t.Quality,
		ExpectedSize:    t.ExpectedSize,
		DownloadedSize:  t.DownloadedSize,
		SpeedBps:        t.SpeedBps,
		WaitReason:      t.WaitReason,
		Attempt:         t.Attempt,
		MaxAttempts:     t.MaxAttempts,
		RoutePath:       t.RoutePath,
		CancelRequested: t.CancelRequested,
		ErrorCode:       t.ErrorCode,
		ErrorMessage:    t.ErrorMessage,
		FixHint:         t.FixHint,
		StartedAt:       t.StartedAt,
		FinishedAt:      t.FinishedAt,
		FilesCount:      len(files),
	}
	return mcpserver.JSONText(st), false
}

// mcpFiles raccoon_files：产物文件列表。
func (s *Server) mcpFiles(args map[string]any) (string, bool) {
	id := strings.TrimSpace(mcpserver.ArgStr(args, "task_id"))
	if id == "" {
		return "task_id 不能为空", true
	}
	if _, err := s.store.GetTask(id); err != nil {
		return mcpErrText(taskErrToHTTP(err)), true
	}
	files, err := s.store.TaskFiles(id)
	if err != nil {
		return mcpErrText(httpx.Internal("产物查询失败")), true
	}
	type fileRow struct {
		FileID string `json:"file_id"`
		Path   string `json:"path"`
		Size   int64  `json:"size"`
		Kind   string `json:"kind"`
	}
	out := struct {
		Items []fileRow `json:"items"`
	}{Items: []fileRow{}}
	for _, f := range files {
		out.Items = append(out.Items, fileRow{FileID: f.ID, Path: f.Path, Size: f.Size, Kind: f.Kind})
	}
	return mcpserver.JSONText(out), false
}

// mcpRetry raccoon_retry：按原通道或指定通道重试。
func (s *Server) mcpRetry(args map[string]any) (string, bool) {
	id := strings.TrimSpace(mcpserver.ArgStr(args, "task_id"))
	if id == "" {
		return "task_id 不能为空", true
	}
	if _, err := s.store.GetTask(id); err != nil {
		return mcpErrText(taskErrToHTTP(err)), true
	}
	var err error
	if k := strings.TrimSpace(mcpserver.ArgStr(args, "kind")); k != "" {
		kind, kerr := normalizeSubmitKind(k)
		if kerr != nil {
			return mcpErrText(kerr), true
		}
		err = s.tasks.RetryVia(id, kind)
	} else {
		err = s.tasks.Retry(id)
	}
	if err != nil {
		return mcpErrText(retryErrToHTTP(err)), true
	}
	return mcpserver.JSONText(map[string]any{"ok": true, "task_id": id, "status": task.StatusWaiting}), false
}

// mcpCancel raccoon_cancel：取消是异步生效的（等待中的任务在下一轮调度被领取后才转
// cancelled），所以如实回当前状态与「已请求取消」标记，不谎称已经 cancelled。
func (s *Server) mcpCancel(args map[string]any) (string, bool) {
	id := strings.TrimSpace(mcpserver.ArgStr(args, "task_id"))
	if id == "" {
		return "task_id 不能为空", true
	}
	if _, err := s.store.GetTask(id); err != nil {
		return mcpErrText(taskErrToHTTP(err)), true
	}
	if err := s.tasks.Cancel(id); err != nil {
		return mcpErrText(taskErrToHTTP(err)), true
	}
	cur, _ := s.store.GetTask(id)
	status, requested := "", true
	if cur != nil {
		status = cur.Status
		switch status {
		case task.StatusDone, task.StatusFailed, task.StatusCancelled:
			requested = false // 已是终态：取消是幂等空操作
		}
	}
	note := "已请求取消；等待中的任务稍后转为 cancelled"
	if !requested {
		note = "任务已是终态，无需取消"
	}
	return mcpserver.JSONText(map[string]any{
		"ok": true, "task_id": id, "status": status, "cancel_requested": requested, "note": note,
	}), false
}
