package server

// muse_e2e_test.go：Muse 连接管理端到端用例（连接页卡片背后的四个端点）。
//
// 契约：未连接时如实说未连接；「连接」只在公网地址可用时签发专用令牌且明文仅一次；
// 令牌能打通 /mcp；断开 / 外部撤销后状态如实变化且令牌立即失效；「测试连接」从
// 服务器自己走公网地址把 MCP 端点打一遍（这里用本地 TLS 测试服务 + 可替换的
// 地址评估函数跑通全链路）。

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/huluohu/raccoon/internal/store"
)

// museStatusResp GET /integrations/muse/status 的 data。
type museStatusResp struct {
	Connected  bool   `json:"connected"`
	TokenState string `json:"token_state"`
	Token      *struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		Scope      int    `json:"scope"`
		LastUsedAt *int64 `json:"last_used_at"`
	} `json:"token"`
	PublicURL       string `json:"public_url"`
	McpURL          string `json:"mcp_url"`
	PublicURLState  string `json:"public_url_state"`
	PublicURLDetail string `json:"public_url_detail"`
	TasksSubmitted  int64  `json:"tasks_submitted"`
	LastSubmittedAt int64  `json:"last_submitted_at"`
	AuthDisabled    bool   `json:"auth_disabled"`
}

type museSession struct {
	baseURL string
	cookie  *http.Cookie
	csrf    string
}

func museEnv(t *testing.T) (srv *Server, sess museSession) {
	t.Helper()
	withFakeYTDLPPATH(t)
	srv, baseURL, user, pass := newSecEnv(t)
	cookie, csrf := secLoginSession(t, baseURL, user, pass)
	return srv, museSession{baseURL: baseURL, cookie: cookie, csrf: csrf}
}

func (m museSession) status(t *testing.T) museStatusResp {
	t.Helper()
	code, raw, _ := secDoBody(t, http.MethodGet, m.baseURL+"/api/v1/integrations/muse/status", "", secOpts{cookie: m.cookie})
	if code != http.StatusOK {
		t.Fatalf("status 应 200，实际 %d（%s）", code, raw)
	}
	var out struct {
		Data museStatusResp `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("解析 status 失败: %v（%s）", err, raw)
	}
	return out.Data
}

func (m museSession) post(t *testing.T, path string) (int, string) {
	t.Helper()
	code, raw, _ := secDoBody(t, http.MethodPost, m.baseURL+path, "", secOpts{cookie: m.cookie, csrf: m.csrf})
	return code, raw
}

func TestAssessPublicURL(t *testing.T) {
	cases := []struct{ raw, state string }{
		{"", "unset"},
		{"   ", "unset"},
		{"not a url", "invalid"},
		{"https://", "invalid"},
		{"http://raccoon.example.com:98", "not_https"},
		{"ftp://raccoon.example.com", "not_https"},
		{"https://127.0.0.1:8530", "private"},
		{"https://localhost:98", "private"},
		{"https://192.168.1.10", "private"},
		{"https://10.0.0.5:98", "private"},
		{"https://nas.local", "private"},
		{"https://raccoon.nxclass.fun:98", "ok"},
		{"https://raccoon.example.com:98/", "ok"},
	}
	for _, c := range cases {
		state, detail := assessPublicURL(c.raw)
		if state != c.state {
			t.Errorf("%q 应为 %s，实际 %s（%s）", c.raw, c.state, state, detail)
		}
	}
	if _, detail := assessPublicURL("http://x"); !strings.Contains(detail, "HTTPS") {
		t.Errorf("not_https 的说明应提到只连 HTTPS: %q", detail)
	}
	if _, detail := assessPublicURL("https://192.168.1.10"); !strings.Contains(detail, "内网") {
		t.Errorf("private 的说明应提到内网: %q", detail)
	}
}

func TestMuseStatusDisconnected(t *testing.T) {
	srv, sess := museEnv(t)
	st := sess.status(t)
	if st.Connected || st.TokenState != "none" || st.Token != nil || st.PublicURLState != "unset" || st.McpURL != "" {
		t.Fatalf("初始应未连接且未配置地址: %+v", st)
	}
	// 集成状态总表里也有 muse。
	code, raw, _ := secDoBody(t, http.MethodGet, sess.baseURL+"/api/v1/integrations/status", "", secOpts{cookie: sess.cookie})
	if code != http.StatusOK || !strings.Contains(raw, `"muse":{"configured":false}`) {
		t.Fatalf("integrations/status 应含 muse.configured=false: %d %s", code, raw)
	}
	if srv.museConnected() {
		t.Fatalf("museConnected 应为 false")
	}
}

func TestMuseConnectRequiresUsablePublicURL(t *testing.T) {
	srv, sess := museEnv(t)
	// 未填地址：拒，并说清缺什么。
	code, raw := sess.post(t, "/api/v1/integrations/muse/connect")
	if code != http.StatusBadRequest || !strings.Contains(raw, "公网地址") {
		t.Fatalf("未填公网地址应 400 并提示填写: %d %s", code, raw)
	}
	for _, bad := range []string{"http://127.0.0.1:8530", "https://192.168.1.10"} {
		if err := srv.cfg.Set("server.public_url", bad); err != nil {
			t.Fatal(err)
		}
		code, raw = sess.post(t, "/api/v1/integrations/muse/connect")
		if code != http.StatusBadRequest {
			t.Fatalf("%s 不可用于 Muse，连接应 400: %d %s", bad, code, raw)
		}
	}
	if st := sess.status(t); st.Connected {
		t.Fatalf("地址不可用时不应变成已连接")
	}
}

func TestMuseConnectUseRotateDisconnect(t *testing.T) {
	srv, sess := museEnv(t)
	if err := srv.cfg.Set("server.public_url", "https://raccoon.example.com:98/"); err != nil {
		t.Fatal(err)
	}
	st := sess.status(t)
	if st.PublicURL != "https://raccoon.example.com:98" || st.McpURL != "https://raccoon.example.com:98/mcp" || st.PublicURLState != "ok" {
		t.Fatalf("地址应去尾斜杠并拼出接入地址: %+v", st)
	}
	// 连接：明文只此一次 + 接入地址 + 给 Muse 的一句话。
	code, raw, _ := secDoBody(t, http.MethodPost, sess.baseURL+"/api/v1/integrations/muse/connect", "", secOpts{cookie: sess.cookie, csrf: sess.csrf})
	if code != http.StatusCreated {
		t.Fatalf("连接应 201，实际 %d（%s）", code, raw)
	}
	var conn struct {
		Data struct {
			Token       string `json:"token"`
			McpURL      string `json:"mcp_url"`
			Instruction string `json:"instruction"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &conn); err != nil {
		t.Fatal(err)
	}
	token := conn.Data.Token
	if !strings.HasPrefix(token, "rc_") || len(token) != 46 {
		t.Fatalf("应返回 rc_ 令牌明文: %q", token)
	}
	if conn.Data.McpURL != "https://raccoon.example.com:98/mcp" || !strings.Contains(conn.Data.Instruction, "https://raccoon.example.com:98/mcp") {
		t.Fatalf("接入地址与指令应含真实 /mcp 地址: %+v", conn.Data)
	}
	// 状态：已连接，令牌元信息可见，明文不再出现。
	st = sess.status(t)
	if !st.Connected || st.TokenState != "active" || st.Token == nil || st.Token.Name != "Muse" || st.Token.Scope != 3 || st.Token.LastUsedAt != nil {
		t.Fatalf("连接后状态不符: %+v", st)
	}
	// 专用令牌在「设置 → API 令牌」里可见（可随时在那里撤销）。
	tok, err := srv.store.GetAPITokenByID(st.Token.ID)
	if err != nil || tok.Revoked || tok.ExpiresAt != nil {
		t.Fatalf("专用令牌应存在、未撤销、永不过期: %v %+v", err, tok)
	}
	// 令牌打通 /mcp，并用它推一条任务。
	mcode, mraw := mcpRequest(t, http.MethodPost, sess.baseURL+"/mcp", mcpInitBody, mcpH(token), nil)
	if mcode != http.StatusOK || !strings.Contains(mraw, `"name":"raccoon"`) {
		t.Fatalf("专用令牌应能握手 /mcp: %d %s", mcode, mraw)
	}
	mcpAdded(t, sess.baseURL, token)
	st = sess.status(t)
	if st.Token.LastUsedAt == nil || st.TasksSubmitted != 1 || st.LastSubmittedAt == 0 {
		t.Fatalf("使用后应记录最近活动与提交统计: %+v", st)
	}
	// 重新连接：换一枚，旧令牌立即失效。
	code, raw, _ = secDoBody(t, http.MethodPost, sess.baseURL+"/api/v1/integrations/muse/connect", "", secOpts{cookie: sess.cookie, csrf: sess.csrf})
	if code != http.StatusCreated {
		t.Fatalf("重新连接应 201，实际 %d", code)
	}
	_ = json.Unmarshal([]byte(raw), &conn)
	if conn.Data.Token == token {
		t.Fatalf("重新连接应签发新令牌")
	}
	mcode, _, _ = func() (int, string, int) {
		c, r := mcpRequest(t, http.MethodPost, sess.baseURL+"/mcp", mcpInitBody, mcpH(token), nil)
		return c, r, 0
	}()
	if mcode != http.StatusUnauthorized {
		t.Fatalf("旧令牌应立即失效（401），实际 %d", mcode)
	}
	// 断开：令牌撤销、记录清空。
	if code, raw = sess.post(t, "/api/v1/integrations/muse/disconnect"); code != http.StatusOK || !strings.Contains(raw, `"ok":true`) {
		t.Fatalf("断开应 200 ok: %d %s", code, raw)
	}
	st = sess.status(t)
	if st.Connected || st.TokenState != "none" || st.Token != nil || st.TasksSubmitted != 1 {
		t.Fatalf("断开后应回到未连接（历史任务统计保留）: %+v", st)
	}
	mcode, _ = mcpRequest(t, http.MethodPost, sess.baseURL+"/mcp", mcpInitBody, mcpH(conn.Data.Token), nil)
	if mcode != http.StatusUnauthorized {
		t.Fatalf("断开后新令牌也应失效，实际 %d", mcode)
	}
	if strings.TrimSpace(srv.cfg.GetString("muse.token_id")) != "" {
		t.Fatalf("断开后 muse.token_id 应清空")
	}
}

func TestMuseTokenRevokedElsewhereShowsStale(t *testing.T) {
	srv, sess := museEnv(t)
	_ = srv.cfg.Set("server.public_url", "https://raccoon.example.com:98")
	code, raw, _ := secDoBody(t, http.MethodPost, sess.baseURL+"/api/v1/integrations/muse/connect", "", secOpts{cookie: sess.cookie, csrf: sess.csrf})
	if code != http.StatusCreated {
		t.Fatalf("连接应 201: %d", code)
	}
	st := sess.status(t)
	// 在「设置 → API 令牌」里撤销它。
	code, raw, _ = secDoBody(t, http.MethodDelete, fmt.Sprintf("%s/api/v1/tokens/%s", sess.baseURL, st.Token.ID), "", secOpts{cookie: sess.cookie, csrf: sess.csrf})
	if code != http.StatusOK {
		t.Fatalf("撤销应 200: %d %s", code, raw)
	}
	st = sess.status(t)
	if st.Connected || st.TokenState != "revoked" || st.Token == nil {
		t.Fatalf("外部撤销后应如实显示令牌已失效: %+v", st)
	}
	code, raw, _ = secDoBody(t, http.MethodGet, sess.baseURL+"/api/v1/integrations/status", "", secOpts{cookie: sess.cookie})
	if !strings.Contains(raw, `"muse":{"configured":false}`) {
		t.Fatalf("总表 configured 应随之变 false: %s", raw)
	}
}

func TestMuseSelfTestEndpoint(t *testing.T) {
	srv, sess := museEnv(t)
	// 未配置地址：只回地址一项且 ok=false。
	code, raw, _ := secDoBody(t, http.MethodPost, sess.baseURL+"/api/v1/integrations/muse/test", "", secOpts{cookie: sess.cookie, csrf: sess.csrf})
	if code != http.StatusOK || !strings.Contains(raw, `"ok":false`) || !strings.Contains(raw, "未填写公网地址") {
		t.Fatalf("未配置地址的自检应 ok=false 并说明原因: %d %s", code, raw)
	}

	// 本地 TLS 服务代替公网地址；地址评估换成放行，自检客户端信任自签证书。
	tlsTS := httptest.NewTLSServer(srv.Handler())
	t.Cleanup(tlsTS.Close)
	oldClient, oldAssess := museProbeClient, museAssessPublic
	museProbeClient, museAssessPublic = tlsTS.Client(), func(string) (string, string) { return "ok", "" }
	t.Cleanup(func() { museProbeClient, museAssessPublic = oldClient, oldAssess })
	_ = srv.cfg.Set("server.public_url", tlsTS.URL)

	code, raw, _ = secDoBody(t, http.MethodPost, sess.baseURL+"/api/v1/integrations/muse/test", "", secOpts{cookie: sess.cookie, csrf: sess.csrf})
	if code != http.StatusOK {
		t.Fatalf("自检应 200: %d %s", code, raw)
	}
	var out struct {
		Data struct {
			OK        bool        `json:"ok"`
			Checks    []museCheck `json:"checks"`
			LatencyMS int64       `json:"latency_ms"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatal(err)
	}
	if !out.Data.OK {
		t.Fatalf("自检应全部通过: %s", raw)
	}
	keys := map[string]museCheck{}
	for _, c := range out.Data.Checks {
		keys[c.Key] = c
	}
	if len(out.Data.Checks) != 4 || keys["address"].Key == "" || keys["reachable"].Key == "" || keys["auth"].Key == "" || keys["tools"].Key == "" {
		t.Fatalf("自检应含 地址/可达/鉴权/工具面 四项: %+v", out.Data.Checks)
	}
	if !strings.Contains(keys["reachable"].Detail, "401") || !strings.Contains(keys["auth"].Detail, "握手成功") || !strings.Contains(keys["tools"].Detail, "6 个工具") {
		t.Fatalf("自检明细不符: %+v", out.Data.Checks)
	}
	// 临时自检令牌用完即撤，不留可用凭据。
	var stale int
	for _, tk := range mustListTokens(t, srv) {
		if tk.Name == "Muse 自检（临时）" {
			if !tk.Revoked {
				stale++
			}
		}
	}
	if stale != 0 {
		t.Fatalf("临时自检令牌应已撤销，实际 %d 枚仍有效", stale)
	}
}

func mustListTokens(t *testing.T, srv *Server) []*store.APIToken {
	t.Helper()
	items, err := srv.store.ListAPITokens()
	if err != nil {
		t.Fatal(err)
	}
	return items
}
