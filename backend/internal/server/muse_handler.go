package server

// muse_handler.go：Muse 连接（连接页卡片）——签发专用令牌、给出接入地址与指令、连通性自检。
//
// Muse（Meta 的个人 AI 助手）通过「自定义连接器 = 远程 MCP 服务器」接入第三方服务：
// 智能体在 Meta 云端运行，用 Streamable HTTP 回调公网 HTTPS 地址，凭据用 API Key。
// 公网地址是全局配置 server.public_url（部署属性，不挂在 muse 名下）。
// 浣熊这边的全部工作 = 让用户拿到三样东西并确认链路通：
//  1. 接入地址   {server.public_url}/mcp
//  2. 一句给 Muse 的话（含地址；Muse 会据此引导完成连接器创建）
//  3. 访问令牌   连接时签发的专用 API Token（读写、永不过期、可随时撤销；明文仅一次）
//
// 「测试连接」从浣熊服务器自己走公网地址打一遍 MCP 端点：验证反代 / 证书 / 鉴权头
// 是否被中间层剥掉——这些是 Muse 真正会走的路，本机自测代替不了。

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/huluohu/raccoon/internal/httpx"
	"github.com/huluohu/raccoon/internal/mcpserver"
	"github.com/huluohu/raccoon/internal/netguard"
	"github.com/huluohu/raccoon/internal/store"
	"github.com/huluohu/raccoon/internal/task"
)

// museTokenName 专用令牌在「设置 → API 令牌」列表里的名字。
const museTokenName = "Muse"

// setupMuse 注册 Muse 连接管理路由（状态只读；连接/断开/自检是写操作，挂 csrf）。
func (s *Server) setupMuse() {
	s.router.GET("/api/v1/integrations/muse/status", s.requireAuth(s.handleMuseStatus))
	s.router.POST("/api/v1/integrations/muse/connect", s.requireAuth(s.csrfForSession(s.handleMuseConnect)))
	s.router.POST("/api/v1/integrations/muse/disconnect", s.requireAuth(s.csrfForSession(s.handleMuseDisconnect)))
	s.router.POST("/api/v1/integrations/muse/test", s.requireAuth(s.csrfForSession(s.handleMuseTest)))
}

// ---- 状态 ----

// 专用令牌状态。
const (
	museTokenNone    = "none"
	museTokenActive  = "active"
	museTokenRevoked = "revoked"
	museTokenExpired = "expired"
)

// musePublicURL 配置的公网地址（全局部署属性 server.public_url，去尾斜杠）。
func (s *Server) musePublicURL() string {
	return strings.TrimRight(strings.TrimSpace(s.cfg.GetString("server.public_url")), "/")
}

// museMCPURL 接入地址 = 公网地址 + /mcp；未配置公网地址时为空。
func (s *Server) museMCPURL() string {
	base := s.musePublicURL()
	if base == "" {
		return ""
	}
	return base + "/mcp"
}

// museAssessPublic 地址评估函数（测试可替换：让自检端点对着本地 TLS 测试服务跑通全链路）。
var museAssessPublic = assessPublicURL

// assessPublicURL 公网地址评估。Muse 的云端访问不到内网/环回地址，也只连 HTTPS。
// 只看字面：不解析域名——服务器自己的解析器可能返回 fake-ip/内网视图，误判成「不是公网」。
//
// 状态：unset（未填）/ invalid（不是合法地址）/ not_https / private / ok。
func assessPublicURL(raw string) (state, detail string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "unset", "未填写公网地址"
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "invalid", "地址不合法（形如 https://raccoon.example.com:98）"
	}
	if u.Scheme != "https" {
		return "not_https", "Muse 只连 HTTPS 地址（当前是 " + u.Scheme + "）"
	}
	if err := netguard.Validate(raw, netguard.Options{}); err != nil {
		return "private", "不是公网地址：" + err.Error() + "——Muse 的云端访问不到内网或本机"
	}
	return "ok", ""
}

// museToken 专用令牌及其状态。令牌行不存在（库被清理）按失效处理。
func (s *Server) museToken() (*store.APIToken, string) {
	id := strings.TrimSpace(s.cfg.GetString("muse.token_id"))
	if id == "" {
		return nil, museTokenNone
	}
	tok, err := s.store.GetAPITokenByID(id)
	if err != nil {
		return nil, museTokenRevoked
	}
	switch {
	case tok.Revoked:
		return tok, museTokenRevoked
	case tok.ExpiresAt != nil && *tok.ExpiresAt < time.Now().UnixMilli():
		return tok, museTokenExpired
	}
	return tok, museTokenActive
}

// museConnected 专用令牌当前有效。
func (s *Server) museConnected() bool {
	_, state := s.museToken()
	return state == museTokenActive
}

// handleMuseStatus GET /integrations/muse/status。
func (s *Server) handleMuseStatus(w http.ResponseWriter, r *http.Request) error {
	tok, state := s.museToken()
	pub := s.musePublicURL()
	urlState, urlDetail := museAssessPublic(pub)
	count, last, _ := s.store.TaskSourceStats(task.SourceAPI, task.MuseSourceRefPrefix)
	data := map[string]any{
		"connected":         state == museTokenActive,
		"token_state":       state,
		"token":             nil,
		"public_url":        pub,
		"mcp_url":           s.museMCPURL(),
		"public_url_state":  urlState,
		"public_url_detail": urlDetail,
		"tasks_submitted":   count,
		"last_submitted_at": last,
		"auth_disabled":     s.AuthDisabled(),
	}
	if tok != nil {
		data["token"] = map[string]any{
			"id":           tok.ID,
			"name":         tok.Name,
			"scope":        tok.Scope,
			"created_at":   tok.CreatedAt,
			"last_used_at": tok.LastUsedAt,
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": data})
	return nil
}

// ---- 连接 / 断开 ----

// handleMuseConnect POST /integrations/muse/connect：撤销旧令牌 → 签发专用令牌（读写、
// 永不过期）→ 记下 ID → 返回明文（仅此一次）+ 接入地址 + 给 Muse 的一句话。
// 公网地址必须是可用的 HTTPS 公网地址，否则拒：没有可用地址，签了令牌也接不上。
func (s *Server) handleMuseConnect(w http.ResponseWriter, r *http.Request) error {
	urlState, urlDetail := museAssessPublic(s.musePublicURL())
	if urlState != "ok" {
		return httpx.Validation("先在「设置 → 服务」里填好浣熊公网地址：" + urlDetail)
	}
	u := userFrom(r)
	if u == nil {
		return httpx.Unauthorized("未登录")
	}
	if old, state := s.museToken(); old != nil && state == museTokenActive {
		_ = s.store.RevokeAPIToken(old.ID)
	}
	raw, err := newTokenPlain()
	if err != nil {
		return err
	}
	tok, err := s.store.CreateAPIToken(u.ID, museTokenName, store.HashToken(raw), store.ScopeRead|store.ScopeWrite, nil)
	if err != nil {
		return httpx.Internal("令牌保存失败")
	}
	if _, err := s.cfg.Persist(s.store.RW, "muse.token_id", tok.ID, ""); err != nil {
		_ = s.store.RevokeAPIToken(tok.ID)
		return httpx.Internal("保存 Muse 连接失败")
	}
	mcpURL := s.museMCPURL()
	s.log.Info("Muse 连接已签发专用令牌", map[string]any{"token_id": tok.ID})
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"data": map[string]any{
		"token":       raw,
		"mcp_url":     mcpURL,
		"instruction": museInstruction(mcpURL),
	}})
	return nil
}

// museInstruction 给 Muse 的一句话：含真实接入地址，Muse 会据此引导创建自定义连接器。
func museInstruction(mcpURL string) string {
	return "Create a Custom Connector named \"Raccoon\" for this remote MCP server: " + mcpURL + "\n" +
		"Transport: Streamable HTTP. Auth: API key — I'll paste the key when you ask for it; do not ask for it in chat.\n" +
		"After connecting, list the tools it exposes. From now on, when I ask to download a video or file, " +
		"submit the link with raccoon_add, tell me the task_id, then check it with raccoon_status and report the result " +
		"(quote error_code / fix_hint if it fails)."
}

// handleMuseDisconnect POST /integrations/muse/disconnect：撤销令牌 + 清空记录。
func (s *Server) handleMuseDisconnect(w http.ResponseWriter, r *http.Request) error {
	if tok, state := s.museToken(); tok != nil && state == museTokenActive {
		_ = s.store.RevokeAPIToken(tok.ID)
	}
	if _, err := s.cfg.Persist(s.store.RW, "muse.token_id", "", ""); err != nil {
		return httpx.Internal("保存失败")
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

// ---- 连通性自检 ----

// museCheck 自检单项。
type museCheck struct {
	Key    string `json:"key"`
	Label  string `json:"label"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// museProbeClient 自检专用客户端：不走任务代理，固定 12s 超时。
var museProbeClient = &http.Client{Timeout: 12 * time.Second}

// mcpProbe 向 MCP 端点发一条 JSON-RPC，回 HTTP 状态码与解析后的应答。
func mcpProbe(ctx context.Context, mcpURL, token string, msg map[string]any) (int, map[string]any, error) {
	body, err := json.Marshal(msg)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, mcpURL, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("User-Agent", "raccoon-muse-selftest/1")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := museProbeClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out, nil
}

// handleMuseTest POST /integrations/muse/test：从服务器自己走公网地址把 MCP 端点打一遍。
//
//	① 地址评估（HTTPS + 公网）
//	② 不带令牌 initialize → 401（链路通且端点要求鉴权；免登录模式下 200 也算通）
//	③ 带令牌 initialize   → 200 且 serverInfo=raccoon（鉴权头没被反代剥掉）
//	④ tools/list        → 工具数
//
// 带令牌的两步用一枚 5 分钟即撤销的临时令牌（明文只此一次，专用令牌的明文签发后已不可得）。
func (s *Server) handleMuseTest(w http.ResponseWriter, r *http.Request) error {
	mcpURL := s.museMCPURL()
	urlState, urlDetail := museAssessPublic(s.musePublicURL())
	checks := []museCheck{{Key: "address", Label: "公网地址", OK: urlState == "ok", Detail: mcpURL}}
	if urlState != "ok" {
		checks[0].Detail = urlDetail
		return writeMuseTest(w, checks, 0)
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	// ② 不带令牌：链路与鉴权要求。
	code, _, err := mcpProbe(ctx, mcpURL, "", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{"protocolVersion": mcpserver.LatestVersion, "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "raccoon-selftest"}},
	})
	if err != nil {
		checks = append(checks, museCheck{Key: "reachable", Label: "公网可达", Detail: selftestUnreachable(mcpURL, err)})
		return writeMuseTest(w, checks, time.Since(start))
	}
	switch code {
	case http.StatusUnauthorized:
		checks = append(checks, museCheck{Key: "reachable", Label: "公网可达", OK: true, Detail: "端点应答 401（可达，且要求令牌）"})
	case http.StatusOK:
		note := "端点应答 200：当前是免登录模式，任何知道地址的人都能提交任务——只应在隔离网络这样做"
		if !s.AuthDisabled() {
			note = "端点未带令牌也应答 200：请确认 security.auth_disabled 是否有意开启"
		}
		checks = append(checks, museCheck{Key: "reachable", Label: "公网可达", OK: true, Detail: note})
	default:
		detail := "未带令牌应答 401 或 200，实际 HTTP " + strconv.Itoa(code)
		if code == http.StatusMethodNotAllowed || code == http.StatusNotFound {
			detail = "HTTP " + strconv.Itoa(code) + "：公网地址没有打到浣熊的 /mcp（检查反代转发路径或端口）"
		}
		checks = append(checks, museCheck{Key: "reachable", Label: "公网可达", Detail: detail})
		return writeMuseTest(w, checks, time.Since(start))
	}

	// ③ ④ 带临时令牌。
	u := userFrom(r)
	if u == nil {
		return httpx.Unauthorized("未登录")
	}
	expires := time.Now().Add(5 * time.Minute).UnixMilli()
	plain, err := newTokenPlain()
	if err != nil {
		return err
	}
	probe, err := s.store.CreateAPIToken(u.ID, "Muse 自检（临时）", store.HashToken(plain), store.ScopeRead|store.ScopeWrite, &expires)
	if err != nil {
		return httpx.Internal("自检令牌创建失败")
	}
	defer s.store.RevokeAPIToken(probe.ID)

	code, resp, err := mcpProbe(ctx, mcpURL, plain, map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "initialize",
		"params": map[string]any{"protocolVersion": mcpserver.LatestVersion, "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "raccoon-selftest"}},
	})
	if err != nil {
		checks = append(checks, museCheck{Key: "auth", Label: "令牌鉴权", Detail: selftestUnreachable(mcpURL, err)})
		return writeMuseTest(w, checks, time.Since(start))
	}
	name := mcpResultServerName(resp)
	switch {
	case code == http.StatusOK && name == mcpServerName:
		checks = append(checks, museCheck{Key: "auth", Label: "令牌鉴权", OK: true, Detail: "带令牌握手成功（" + mcpResultVersion(resp) + "）"})
	case code == http.StatusUnauthorized:
		checks = append(checks, museCheck{Key: "auth", Label: "令牌鉴权", Detail: "带令牌仍 401：中间层（反代）可能剥掉了 Authorization 头"})
	default:
		checks = append(checks, museCheck{Key: "auth", Label: "令牌鉴权", Detail: "带令牌应答 200 且 serverInfo=raccoon，实际 HTTP " + strconv.Itoa(code)})
		return writeMuseTest(w, checks, time.Since(start))
	}

	code, resp, err = mcpProbe(ctx, mcpURL, plain, map[string]any{"jsonrpc": "2.0", "id": 3, "method": "tools/list"})
	if err != nil || code != http.StatusOK {
		detail := "工具列表应答 200，实际 HTTP " + strconv.Itoa(code)
		if err != nil {
			detail = selftestUnreachable(mcpURL, err)
		}
		checks = append(checks, museCheck{Key: "tools", Label: "工具面", Detail: detail})
		return writeMuseTest(w, checks, time.Since(start))
	}
	n := len(mcpResultTools(resp))
	detail := strconv.Itoa(n) + " 个工具（raccoon_add / list / status / files / retry / cancel）"
	if n != len(mcpserver.Tools(nil)) {
		detail += "——与本版本工具面数量不符，请确认公网地址打到的浣熊版本"
	}
	checks = append(checks, museCheck{Key: "tools", Label: "工具面", OK: n > 0, Detail: detail})
	s.log.Info("Muse 连通性自检完成", map[string]any{"ok": n > 0, "ms": time.Since(start).Milliseconds()})
	return writeMuseTest(w, checks, time.Since(start))
}

// selftestUnreachable 服务器自访公网地址失败的说法：可能是回环不通，不等于 Muse 访问不到。
func selftestUnreachable(mcpURL string, err error) string {
	return "浣熊服务器自己访问公网地址失败：" + err.Error() +
		"（可能是服务器回环访问自己的公网地址不通，不代表 Muse 访问不到；用手机流量打开 " + mcpURL + " 应看到 405 或 401）"
}

func mcpResultServerName(resp map[string]any) string {
	res, _ := resp["result"].(map[string]any)
	info, _ := res["serverInfo"].(map[string]any)
	name, _ := info["name"].(string)
	return name
}

func mcpResultVersion(resp map[string]any) string {
	res, _ := resp["result"].(map[string]any)
	v, _ := res["protocolVersion"].(string)
	if v == "" {
		return "协议版本未知"
	}
	return "协议 " + v
}

func mcpResultTools(resp map[string]any) []any {
	res, _ := resp["result"].(map[string]any)
	tools, _ := res["tools"].([]any)
	return tools
}

func writeMuseTest(w http.ResponseWriter, checks []museCheck, took time.Duration) error {
	ok := len(checks) > 0
	for _, c := range checks {
		ok = ok && c.OK
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": map[string]any{
		"ok":         ok,
		"checks":     checks,
		"latency_ms": took.Milliseconds(),
	}})
	return nil
}
