package server

// mcp_e2e_test.go：远程 MCP 端点（/mcp）端到端用例。
//
// 全部走真路由：签发令牌走真实 /tokens，MCP 请求用真 HTTP 打 /mcp，工具调用直达
// 真任务系统。这里测的是「Muse 之类云端助手按 Streamable HTTP 调过来」的契约：
// 握手、鉴权形态、权限按工具裁剪、提交落库为 muse 来源且不判重、错误如实透出。

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/huluohu/raccoon/internal/store"
	"github.com/huluohu/raccoon/internal/task"
)

// testMagnet 40 位 hex info_hash 的磁力链：不走重定向探测（无 HTTP 链路），
// 提交路径零外部网络依赖。
const testMagnet = "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567&dn=muse-e2e"

// mcpRequest 向 MCP 端点发请求（任意头 / 可选会话 Cookie），回状态码与响应体。
func mcpRequest(t *testing.T, method, url, body string, headers map[string]string, cookie *http.Cookie) (int, string) {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		t.Fatalf("构造请求失败: %v", err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("MCP 请求失败: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

func mcpH(token string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + token}
}

// mcpToolResult 解析 tools/call 应答：文本内容与 isError（协议层错误直接判失败）。
func mcpToolResult(t *testing.T, raw string) (string, bool) {
	t.Helper()
	var resp struct {
		Result struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatalf("应答不是 JSON: %v（%s）", err, raw)
	}
	if resp.Error != nil {
		t.Fatalf("不应是协议错误: %d %s", resp.Error.Code, resp.Error.Message)
	}
	if len(resp.Result.Content) == 0 {
		t.Fatalf("结果缺 content: %s", raw)
	}
	return resp.Result.Content[0].Text, resp.Result.IsError
}

// mcpCall 发一条 tools/call，解析结果文本与 isError。
func mcpCall(t *testing.T, baseURL, token, name, args string) (string, bool) {
	t.Helper()
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, name, args)
	code, raw := mcpRequest(t, http.MethodPost, baseURL+"/mcp", body, mcpH(token), nil)
	if code != http.StatusOK {
		t.Fatalf("tools/call 应答 200，实际 %d（body: %s）", code, raw)
	}
	return mcpToolResult(t, raw)
}

// mcpEnv 起环境（假 yt-dlp 让引擎自检过）并签发一枚读写令牌。
func mcpEnv(t *testing.T) (srv *Server, baseURL, token string) {
	t.Helper()
	withFakeYTDLPPATH(t)
	srv, baseURL, user, pass := newSecEnv(t)
	cookie, csrf := secLoginSession(t, baseURL, user, pass)
	_, token = secCreateToken(t, baseURL, cookie, csrf, "muse-test", store.ScopeRead|store.ScopeWrite)
	return srv, baseURL, token
}

// mcpAdded 提交一条磁力并返回任务 ID。
func mcpAdded(t *testing.T, baseURL, token string) string {
	t.Helper()
	text, isErr := mcpCall(t, baseURL, token, "raccoon_add", fmt.Sprintf(`{"url":%q}`, testMagnet))
	if isErr {
		t.Fatalf("add 不应失败: %s", text)
	}
	var add struct {
		Tasks []struct {
			TaskID string `json:"task_id"`
		} `json:"tasks"`
	}
	if err := json.Unmarshal([]byte(text), &add); err != nil || len(add.Tasks) != 1 {
		t.Fatalf("add 应返回 1 个任务: %v（%s）", err, text)
	}
	return add.Tasks[0].TaskID
}

const mcpInitBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"muse","version":"1"}}}`

func TestMCPEndpointInitialize(t *testing.T) {
	_, baseURL, token := mcpEnv(t)
	code, raw := mcpRequest(t, http.MethodPost, baseURL+"/mcp", mcpInitBody, mcpH(token), nil)
	if code != http.StatusOK {
		t.Fatalf("initialize 应答 200，实际 %d（%s）", code, raw)
	}
	var resp struct {
		ID     *float64 `json:"id"`
		Result struct {
			ProtocolVersion string `json:"protocolVersion"`
			ServerInfo      struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"serverInfo"`
			Capabilities map[string]any `json:"capabilities"`
			Instructions string         `json:"instructions"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatalf("解析应答失败: %v", err)
	}
	if resp.ID == nil || *resp.ID != 1 {
		t.Fatalf("应答回带请求 id，实际 %v", resp.ID)
	}
	if resp.Result.ProtocolVersion != "2025-06-18" || resp.Result.ServerInfo.Name != "raccoon" {
		t.Fatalf("握手结果不符: %+v", resp.Result)
	}
	if resp.Result.ServerInfo.Version == "" || resp.Result.Capabilities["tools"] == nil || !strings.Contains(resp.Result.Instructions, "raccoon_add") {
		t.Fatalf("握手应含版本、tools 能力与 Agent 约定: %+v", resp.Result)
	}
	// 别名路径同一份处理。
	code, _ = mcpRequest(t, http.MethodPost, baseURL+"/api/v1/mcp", mcpInitBody, mcpH(token), nil)
	if code != http.StatusOK {
		t.Fatalf("/api/v1/mcp 别名应答 200，实际 %d", code)
	}
	// 老版本客户端：原样回显它请求的版本。
	code, raw = mcpRequest(t, http.MethodPost, baseURL+"/mcp",
		`{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`, mcpH(token), nil)
	if code != http.StatusOK || !strings.Contains(raw, `"protocolVersion":"2024-11-05"`) {
		t.Fatalf("2024-11-05 应原样回显，实际 %d（%s）", code, raw)
	}
}

func TestMCPEndpointRequiresToken(t *testing.T) {
	_, baseURL, _ := mcpEnv(t)
	code, raw := mcpRequest(t, http.MethodPost, baseURL+"/mcp", mcpInitBody, nil, nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("无令牌应答 401，实际 %d（%s）", code, raw)
	}
	if !strings.Contains(raw, "UNAUTHORIZED") || !strings.Contains(raw, "连接") || !strings.Contains(raw, "Muse") {
		t.Fatalf("401 文案应指向连接页的 Muse 入口: %s", raw)
	}
	code, _ = mcpRequest(t, http.MethodPost, baseURL+"/mcp", mcpInitBody, mcpH("rc_"+strings.Repeat("x", 43)), nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("无效令牌应答 401，实际 %d", code)
	}
	// 会话 Cookie 不是 MCP 的凭据形态：带了也不算。
	cookie, _ := secLoginSession(t, baseURL, "sectest", "Passw0rd-123")
	code, _ = mcpRequest(t, http.MethodPost, baseURL+"/mcp", `{"jsonrpc":"2.0","id":1,"method":"ping"}`, nil, cookie)
	if code != http.StatusUnauthorized {
		t.Fatalf("仅带会话 Cookie 的 MCP 请求应 401，实际 %d", code)
	}
}

func TestMCPEndpointAlternateTokenHeaders(t *testing.T) {
	_, baseURL, token := mcpEnv(t)
	// Muse 注入 API Key 的请求头名没有公开文档：几种常见形态都要认。
	for name, headers := range map[string]map[string]string{
		"bearer":        mcpH(token),
		"raw-auth":      {"Authorization": token},
		"x-api-key":     {"X-API-Key": token},
		"api-key":       {"Api-Key": token},
		"custom-header": {"X-Custom-Auth": token},
	} {
		code, raw := mcpRequest(t, http.MethodPost, baseURL+"/mcp", mcpInitBody, headers, nil)
		if code != http.StatusOK || !strings.Contains(raw, `"name":"raccoon"`) {
			t.Errorf("令牌形态 %s 应通过握手，实际 %d（%s）", name, code, raw)
		}
	}
}

func TestMCPEndpointNotificationBatchAndVerbs(t *testing.T) {
	_, baseURL, token := mcpEnv(t)
	h := mcpH(token)

	// 通知：202 无应答体。
	code, raw := mcpRequest(t, http.MethodPost, baseURL+"/mcp", `{"jsonrpc":"2.0","method":"notifications/initialized"}`, h, nil)
	if code != http.StatusAccepted || strings.TrimSpace(raw) != "" {
		t.Fatalf("通知应 202 无应答，实际 %d（%q）", code, raw)
	}
	// 数组批量（旧协议形态）：逐条分发，应答保持数组，通知不占位。
	code, raw = mcpRequest(t, http.MethodPost, baseURL+"/mcp",
		`[`+mcpInitBody+`,{"jsonrpc":"2.0","method":"notifications/initialized"},{"jsonrpc":"2.0","id":9,"method":"ping"}]`, h, nil)
	if code != http.StatusOK {
		t.Fatalf("批量应答 200，实际 %d", code)
	}
	var batch []map[string]any
	if err := json.Unmarshal([]byte(raw), &batch); err != nil || len(batch) != 2 {
		t.Fatalf("批量应回 2 条应答，实际 %d（%s）", len(batch), raw)
	}
	if id := batch[1]["id"].(float64); id != 9 {
		t.Fatalf("应答顺序应与请求一致，实际第二条 id=%v", id)
	}
	// GET：不提供服务器推流。DELETE：空操作。
	code, _ = mcpRequest(t, http.MethodGet, baseURL+"/mcp", "", h, nil)
	if code != http.StatusMethodNotAllowed {
		t.Fatalf("GET 应 405，实际 %d", code)
	}
	code, _ = mcpRequest(t, http.MethodDelete, baseURL+"/mcp", "", h, nil)
	if code != http.StatusOK {
		t.Fatalf("DELETE 应 200，实际 %d", code)
	}
	// 坏 JSON / 非对象：400 + parse error / invalid request。
	code, raw = mcpRequest(t, http.MethodPost, baseURL+"/mcp", `{not-json`, h, nil)
	if code != http.StatusBadRequest || !strings.Contains(raw, "-32700") {
		t.Fatalf("坏 JSON 应 400 + parse error，实际 %d（%s）", code, raw)
	}
	code, raw = mcpRequest(t, http.MethodPost, baseURL+"/mcp", `"hello"`, h, nil)
	if code != http.StatusBadRequest || !strings.Contains(raw, "-32600") {
		t.Fatalf("非对象请求应 400 + invalid request，实际 %d（%s）", code, raw)
	}
	// 未知方法：协议错误 -32601（HTTP 200）。
	code, raw = mcpRequest(t, http.MethodPost, baseURL+"/mcp", `{"jsonrpc":"2.0","id":3,"method":"resources/list"}`, h, nil)
	if code != http.StatusOK || !strings.Contains(raw, "-32601") {
		t.Fatalf("未知方法应 -32601，实际 %d（%s）", code, raw)
	}
}

func TestMCPAddCreatesMuseTaskWithoutDedupe(t *testing.T) {
	srv, baseURL, token := mcpEnv(t)

	text, isErr := mcpCall(t, baseURL, token, "raccoon_add", fmt.Sprintf(`{"url":%q}`, testMagnet))
	if isErr {
		t.Fatalf("add 不应失败: %s", text)
	}
	var add struct {
		Tasks []struct {
			TaskID string `json:"task_id"`
			Status string `json:"status"`
			Source string `json:"source"`
			URL    string `json:"url"`
		} `json:"tasks"`
		Existing []string `json:"existing_task_ids"`
	}
	if err := json.Unmarshal([]byte(text), &add); err != nil || len(add.Tasks) != 1 {
		t.Fatalf("add 应返回 1 个任务: %v（%s）", err, text)
	}
	first := add.Tasks[0]
	if first.Status != "waiting" || first.Source != "api" || !strings.HasPrefix(first.URL, "magnet:") {
		t.Fatalf("任务摘要不符: %+v", first)
	}
	// 落库：api 来源 + muse: 前缀的 source_ref 记到具体令牌。
	tok, err := srv.store.GetAPITokenByHash(store.HashToken(token))
	if err != nil {
		t.Fatalf("按明文找不到令牌: %v", err)
	}
	row, err := srv.store.GetTask(first.TaskID)
	if err != nil {
		t.Fatalf("任务应已落库: %v", err)
	}
	if row.Source != "api" || row.SourceRef != "muse:"+tok.ID || !task.FromMuse(row.Source, row.SourceRef) {
		t.Fatalf("任务应为 api 来源且 source_ref 带 muse: 前缀指向令牌，实际 source=%q ref=%q", row.Source, row.SourceRef)
	}
	// 同链接再推：不判重，直接再入队（用户裁决「不要乱拦截」，Muse 同 Web 手动口径）。
	text, isErr = mcpCall(t, baseURL, token, "raccoon_add", fmt.Sprintf(`{"url":%q}`, testMagnet))
	if isErr {
		t.Fatalf("重复提交不应失败: %s", text)
	}
	if err := json.Unmarshal([]byte(text), &add); err != nil || len(add.Tasks) != 1 || len(add.Existing) != 0 {
		t.Fatalf("重复提交应再建一个任务且 existing 为空: %v（%s）", err, text)
	}
	if add.Tasks[0].TaskID == first.TaskID {
		t.Fatalf("重复提交应产生新任务 ID")
	}
	// 来源统计：连接页卡片的数据源。
	count, _, err := srv.store.TaskSourceStats("api", "muse:")
	if err != nil || count != 2 {
		t.Fatalf("muse 来源应 2 条，实际 %d（%v）", count, err)
	}
}

func TestMCPToolsStatusFilesCancelRetry(t *testing.T) {
	_, baseURL, token := mcpEnv(t)
	id := mcpAdded(t, baseURL, token)

	// list：能看到刚提交的任务。
	text, isErr := mcpCall(t, baseURL, token, "raccoon_list", `{"limit":5}`)
	if isErr || !strings.Contains(text, id) {
		t.Fatalf("list 应包含新任务: err=%v %s", isErr, text)
	}
	// status：详情 + 产物数（调度器可能在跑它，状态不锁定；只看形状）。
	text, isErr = mcpCall(t, baseURL, token, "raccoon_status", fmt.Sprintf(`{"task_id":%q}`, id))
	if isErr {
		t.Fatalf("status 不应失败: %s", text)
	}
	var st struct {
		TaskID      string `json:"task_id"`
		Status      string `json:"status"`
		Kind        string `json:"kind"`
		Attempt     int    `json:"attempt"`
		MaxAttempts int    `json:"max_attempts"`
		FilesCount  int    `json:"files_count"`
	}
	if err := json.Unmarshal([]byte(text), &st); err != nil || st.TaskID != id || st.Status == "" || st.FilesCount != 0 || st.Kind == "" || st.MaxAttempts == 0 {
		t.Fatalf("status 结果不符: %v（%s）", err, text)
	}
	// files：空数组而不是 null。
	text, isErr = mcpCall(t, baseURL, token, "raccoon_files", fmt.Sprintf(`{"task_id":%q}`, id))
	if isErr || !strings.Contains(text, `"items": []`) {
		t.Fatalf("files 应回空数组: err=%v %s", isErr, text)
	}
	// 取消：如实回当前状态 + 已请求标记（取消是异步生效的，不谎称已 cancelled）；
	// qB 未配置，调度器可能先一步把任务判失败——两种终态都是合法结果。
	text, isErr = mcpCall(t, baseURL, token, "raccoon_cancel", fmt.Sprintf(`{"task_id":%q}`, id))
	if isErr || !strings.Contains(text, `"ok": true`) || (!strings.Contains(text, `"cancel_requested": true`) && !strings.Contains(text, "已是终态")) {
		t.Fatalf("cancel 应成功并如实说明: err=%v %s", isErr, text)
	}
	deadline := time.Now().Add(8 * time.Second)
	for {
		text, isErr = mcpCall(t, baseURL, token, "raccoon_status", fmt.Sprintf(`{"task_id":%q}`, id))
		if isErr {
			t.Fatalf("status 不应失败: %s", text)
		}
		_ = json.Unmarshal([]byte(text), &st)
		if st.Status == "cancelled" || st.Status == "failed" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("取消后 8s 内应进入终态，实际 %s（%s）", st.Status, text)
		}
		time.Sleep(200 * time.Millisecond)
	}
	// 终态任务可重试 → 回到等待。
	text, isErr = mcpCall(t, baseURL, token, "raccoon_retry", fmt.Sprintf(`{"task_id":%q}`, id))
	if isErr || !strings.Contains(text, `"status": "waiting"`) {
		t.Fatalf("终态任务应可重试: err=%v %s", isErr, text)
	}
	// 不存在的任务 / 缺参数。
	text, isErr = mcpCall(t, baseURL, token, "raccoon_status", `{"task_id":"tsk_nope"}`)
	if !isErr || !strings.Contains(text, "任务不存在") {
		t.Fatalf("不存在的任务应报错: err=%v %s", isErr, text)
	}
	text, isErr = mcpCall(t, baseURL, token, "raccoon_retry", `{"task_id":"tsk_nope"}`)
	if !isErr || !strings.Contains(text, "任务不存在") {
		t.Fatalf("重试不存在的任务应报错: err=%v %s", isErr, text)
	}
	text, isErr = mcpCall(t, baseURL, token, "raccoon_status", `{}`)
	if !isErr || !strings.Contains(text, "task_id 不能为空") {
		t.Fatalf("缺 task_id 应报错: err=%v %s", isErr, text)
	}
	text, isErr = mcpCall(t, baseURL, token, "raccoon_add", `{"url":""}`)
	if !isErr || !strings.Contains(text, "url 不能为空") {
		t.Fatalf("缺 url 应报错: err=%v %s", isErr, text)
	}
}

func TestMCPAddValidationErrorsSurfaceVerbatim(t *testing.T) {
	srv, baseURL, token := mcpEnv(t)
	cases := []struct {
		name, args, want string
	}{
		{"ssrf", `{"url":"http://169.254.169.254/latest/meta-data"}`, "不允许访问内网地址"},
		{"bad-kind", fmt.Sprintf(`{"url":%q,"kind":"ftp"}`, testMagnet), "任务通道只能是 download / qb / n115"},
		{"bad-convert", fmt.Sprintf(`{"url":%q,"convert_to":"avi"}`, testMagnet), "convert_to 需为 mp4 / mp3"},
		{"bad-magnet", `{"url":"magnet:?xt=urn:btih:nothex"}`, "磁力链接无效"},
	}
	for _, c := range cases {
		text, isErr := mcpCall(t, baseURL, token, "raccoon_add", c.args)
		if !isErr || !strings.Contains(text, c.want) {
			t.Errorf("%s: 应以 isError 透出校验原因（含 %q）: err=%v %s", c.name, c.want, isErr, text)
		}
	}
	// 被拦的提交不落库。
	count, _, _ := srv.store.TaskSourceStats("api", "muse:")
	if count != 0 {
		t.Fatalf("校验失败的提交不应落库，实际 %d 条", count)
	}
}

func TestMCPScopeFiltersToolsAndCalls(t *testing.T) {
	withFakeYTDLPPATH(t)
	_, baseURL, user, pass := newSecEnv(t)
	cookie, csrf := secLoginSession(t, baseURL, user, pass)
	_, ro := secCreateToken(t, baseURL, cookie, csrf, "muse-readonly", store.ScopeRead)

	code, raw := mcpRequest(t, http.MethodPost, baseURL+"/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, mcpH(ro), nil)
	if code != http.StatusOK {
		t.Fatalf("tools/list 应 200，实际 %d", code)
	}
	var list struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tl := range list.Result.Tools {
		names[tl.Name] = true
	}
	if len(names) != 3 || names["raccoon_add"] || names["raccoon_retry"] || names["raccoon_cancel"] {
		t.Fatalf("只读令牌应只见 3 个读工具，实际 %v", names)
	}
	// 调用被拒的工具：isError，不触达任务系统。
	text, isErr := mcpCall(t, baseURL, ro, "raccoon_add", fmt.Sprintf(`{"url":%q}`, testMagnet))
	if !isErr || !strings.Contains(text, "权限不足") {
		t.Fatalf("只读令牌调写工具应报权限不足: err=%v %s", isErr, text)
	}
	// 读工具照常。
	text, isErr = mcpCall(t, baseURL, ro, "raccoon_list", `{"limit":1}`)
	if isErr || !strings.Contains(text, `"items": []`) {
		t.Fatalf("只读令牌应能调用读工具: err=%v %s", isErr, text)
	}
}
