package server

// clawbot_e2e_test.go：ClawBot（微信个人号 Bot / OpenClaw 转发）接收端点的
// 服务端端到端验证。
//
// 覆盖这条链路的契约面：
//   - 令牌校验：Bearer 头 / ?token=，恒时比较；未配置令牌一律 403；
//   - 铁律「没有链接就静默忽略」：纯闲聊 200 + ignored，不建任务、不报错；
//   - 链接识别：中文混排、Markdown、磁力、JSON/纯文本两种请求体都提取得到；
//   - 任务真的进同一队列：source=clawbot，sourceRef 带发送者；
//   - 集成通道判重保留：同链接重发回 duplicates，不重复建任务；
//   - 发送者白名单（可选）：名单外的转发静默忽略；
//   - SSRF：内网链接拒绝建任务，与其他入站通道同一道闸。

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/huluohu/raccoon/internal/store"
)

// clawbotPost 向接收端点发一次转发请求（可带 Bearer 令牌），返回状态码与响应体。
func clawbotPost(t *testing.T, baseURL, token, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, baseURL+"/api/v1/integrations/clawbot/webhook", strings.NewReader(body))
	if err != nil {
		t.Fatalf("构造请求失败: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

// clawbotReply 接收端点的 JSON 回执（只解析调用方关心的字段）。
type clawbotReply struct {
	Ignored  bool   `json:"ignored"`
	Reason   string `json:"reason"`
	Message  string `json:"message"`
	Accepted []struct {
		URL string `json:"url"`
		ID  string `json:"id"`
	} `json:"accepted"`
	Duplicates []struct {
		URL        string `json:"url"`
		ExistingID string `json:"existing_id"`
	} `json:"duplicates"`
	Rejected []struct {
		URL    string `json:"url"`
		Reason string `json:"reason"`
	} `json:"rejected"`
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

// TestClawBot_令牌错被拒 未配置令牌与令牌不符都必须 403。
func TestClawBot_令牌错被拒(t *testing.T) {
	srv, baseURL, _, _ := newSecEnv(t)
	// 令牌未配置：带任何令牌都进不来（渠道未启用）。
	code, _ := clawbotPost(t, baseURL, "anything", `{"text":"https://a.com/v/1","from":"u1"}`)
	if code != http.StatusForbidden {
		t.Fatalf("未配置令牌应 403，实际 %d", code)
	}
	if err := srv.cfg.Set("clawbot.token", "secret-123"); err != nil {
		t.Fatalf("设置令牌失败: %v", err)
	}
	code, _ = clawbotPost(t, baseURL, "wrong-token", `{"text":"https://a.com/v/1","from":"u1"}`)
	if code != http.StatusForbidden {
		t.Fatalf("令牌错误应 403，实际 %d", code)
	}
	code, _ = clawbotPost(t, baseURL, "", `{"text":"https://a.com/v/1","from":"u1"}`)
	if code != http.StatusForbidden {
		t.Fatalf("缺令牌应 403，实际 %d", code)
	}
}

// TestClawBot_查询参数令牌也可 ?token= 是 Bearer 之外的第二种携带方式
// （automation webhook 等不方便自定义头的调用方用）。
func TestClawBot_查询参数令牌也可(t *testing.T) {
	srv, baseURL, _, _ := newSecEnv(t)
	if err := srv.cfg.Set("clawbot.token", "secret-123"); err != nil {
		t.Fatalf("设置令牌失败: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost,
		baseURL+"/api/v1/integrations/clawbot/webhook?token=secret-123",
		strings.NewReader(`{"text":"今天天气不错","from":"u1"}`))
	if err != nil {
		t.Fatalf("构造请求失败: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("?token= 校验通过应 200，实际 %d", resp.StatusCode)
	}
}

// TestClawBot_纯闲聊静默忽略 铁律：消息里没有链接就忽略，不报错不建任务。
func TestClawBot_纯闲聊静默忽略(t *testing.T) {
	srv, baseURL, _, _ := newSecEnv(t)
	if err := srv.cfg.Set("clawbot.token", "secret-123"); err != nil {
		t.Fatalf("设置令牌失败: %v", err)
	}
	before := clawbotTaskCount(t, srv)
	code, raw := clawbotPost(t, baseURL, "secret-123", `{"text":"今天吃啥，有空聊聊","from":"wxid_boss"}`)
	if code != http.StatusOK {
		t.Fatalf("纯闲聊应 200（忽略不是错误），实际 %d（%s）", code, raw)
	}
	var reply clawbotReply
	if err := json.Unmarshal([]byte(raw), &reply); err != nil {
		t.Fatalf("回执应是合法 JSON: %v（%s）", err, raw)
	}
	if !reply.Ignored || reply.Reason != "no_link" {
		t.Fatalf("应 ignored=true reason=no_link，实际 %+v", reply)
	}
	if after := clawbotTaskCount(t, srv); after != before {
		t.Fatalf("纯闲聊不该建任务（%d → %d）", before, after)
	}
}

// TestClawBot_中文混排文本建任务 微信转发最常见形态：链接埋在一句话里。
// 纯文本请求体（非 JSON）也要走通——调用方只管把原文扔过来。
func TestClawBot_中文混排文本建任务(t *testing.T) {
	srv, baseURL, _, _ := newSecEnv(t)
	if err := srv.cfg.Set("clawbot.token", "secret-123"); err != nil {
		t.Fatalf("设置令牌失败: %v", err)
	}
	before := clawbotTaskCount(t, srv)
	code, raw := clawbotPost(t, baseURL, "secret-123",
		"帮我下这个 https://www.bilibili.com/video/BV1xx411c7mD 谢谢浣熊")
	if code != http.StatusOK {
		t.Fatalf("应 200，实际 %d（%s）", code, raw)
	}
	var reply clawbotReply
	if err := json.Unmarshal([]byte(raw), &reply); err != nil {
		t.Fatalf("回执应是合法 JSON: %v（%s）", err, raw)
	}
	if reply.Ignored || len(reply.Accepted) != 1 {
		t.Fatalf("应入队 1 个任务，实际 ignored=%v accepted=%+v", reply.Ignored, reply.Accepted)
	}
	after := clawbotTaskCount(t, srv)
	if after != before+1 {
		t.Fatalf("应建 1 条任务，之前 %d 现在 %d", before, after)
	}
	res, err := srv.store.ListTasks(store.TaskFilter{Limit: 100})
	if err != nil {
		t.Fatalf("查询任务失败: %v", err)
	}
	last := res.Items[len(res.Items)-1]
	if last.Source != "clawbot" {
		t.Errorf("任务来源应为 clawbot，实际 %q", last.Source)
	}
	if !strings.Contains(reply.Message, "已入队 1 个") {
		t.Errorf("message 应说明入队结果，实际 %q", reply.Message)
	}
}

// TestClawBot_来源带发送者 JSON 模式带 from 时，sourceRef 要能定位到人。
func TestClawBot_来源带发送者(t *testing.T) {
	srv, baseURL, _, _ := newSecEnv(t)
	if err := srv.cfg.Set("clawbot.token", "secret-123"); err != nil {
		t.Fatalf("设置令牌失败: %v", err)
	}
	code, raw := clawbotPost(t, baseURL, "secret-123",
		`{"text":"https://www.bilibili.com/video/BV1xx411c7mD","from":"wxid_boss"}`)
	if code != http.StatusOK {
		t.Fatalf("应 200，实际 %d（%s）", code, raw)
	}
	res, err := srv.store.ListTasks(store.TaskFilter{Limit: 100})
	if err != nil {
		t.Fatalf("查询任务失败: %v", err)
	}
	last := res.Items[len(res.Items)-1]
	if last.SourceRef != "clawbot:wxid_boss" {
		t.Errorf("sourceRef 应为 clawbot:wxid_boss，实际 %q", last.SourceRef)
	}
}

// TestClawBot_Markdown与磁力都能提取 Markdown 链接与磁力混排一条消息全收。
func TestClawBot_Markdown与磁力都能提取(t *testing.T) {
	srv, baseURL, _, _ := newSecEnv(t)
	if err := srv.cfg.Set("clawbot.token", "secret-123"); err != nil {
		t.Fatalf("设置令牌失败: %v", err)
	}
	before := clawbotTaskCount(t, srv)
	code, raw := clawbotPost(t, baseURL, "secret-123",
		`{"text":"[视频](https://www.bilibili.com/video/BV1xx411c7mD) 和种子 magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567","from":"wxid_boss"}`)
	if code != http.StatusOK {
		t.Fatalf("应 200，实际 %d（%s）", code, raw)
	}
	var reply clawbotReply
	if err := json.Unmarshal([]byte(raw), &reply); err != nil {
		t.Fatalf("回执应是合法 JSON: %v（%s）", err, raw)
	}
	if len(reply.Accepted) != 2 {
		t.Fatalf("Markdown 与磁力应各入队 1 个，实际 %+v", reply.Accepted)
	}
	if after := clawbotTaskCount(t, srv); after != before+2 {
		t.Fatalf("应建 2 条任务，之前 %d 现在 %d", before, after)
	}
}

// TestClawBot_重复链接回duplicates 集成通道判重保留：同一活跃链接重发
// 回 duplicates 提示，不重复建任务（与 Telegram 同口径）。
func TestClawBot_重复链接回duplicates(t *testing.T) {
	srv, baseURL, _, _ := newSecEnv(t)
	if err := srv.cfg.Set("clawbot.token", "secret-123"); err != nil {
		t.Fatalf("设置令牌失败: %v", err)
	}
	code, raw := clawbotPost(t, baseURL, "secret-123",
		`{"text":"https://www.bilibili.com/video/BV1xx411c7mD","from":"wxid_boss"}`)
	if code != http.StatusOK {
		t.Fatalf("首次提交应 200，实际 %d（%s）", code, raw)
	}
	before := clawbotTaskCount(t, srv)

	code, raw = clawbotPost(t, baseURL, "secret-123",
		`{"text":"再发一遍 https://www.bilibili.com/video/BV1xx411c7mD","from":"wxid_boss"}`)
	if code != http.StatusOK {
		t.Fatalf("重复提交应 200，实际 %d（%s）", code, raw)
	}
	var reply clawbotReply
	if err := json.Unmarshal([]byte(raw), &reply); err != nil {
		t.Fatalf("回执应是合法 JSON: %v（%s）", err, raw)
	}
	if len(reply.Duplicates) != 1 {
		t.Fatalf("重复链接应回 duplicates（1 个），实际 %+v（%s）", reply.Duplicates, raw)
	}
	if after := clawbotTaskCount(t, srv); after != before {
		t.Fatalf("重复链接不该再建任务（%d → %d）", before, after)
	}
}

// TestClawBot_白名单外发送者被忽略 配置了白名单就只放名单内的发送者；
// 未声明发送者的请求（纯文本转发）也按名单外处理。
func TestClawBot_白名单外发送者被忽略(t *testing.T) {
	srv, baseURL, _, _ := newSecEnv(t)
	if err := srv.cfg.Set("clawbot.token", "secret-123"); err != nil {
		t.Fatalf("设置令牌失败: %v", err)
	}
	if err := srv.cfg.Set("clawbot.allowed_users", "wxid_boss, wxid_alt"); err != nil {
		t.Fatalf("设置白名单失败: %v", err)
	}
	before := clawbotTaskCount(t, srv)
	code, raw := clawbotPost(t, baseURL, "secret-123",
		`{"text":"https://www.bilibili.com/video/BV1xx411c7mD","from":"wxid_stranger"}`)
	if code != http.StatusOK {
		t.Fatalf("应 200（忽略不是错误），实际 %d（%s）", code, raw)
	}
	var reply clawbotReply
	if err := json.Unmarshal([]byte(raw), &reply); err != nil {
		t.Fatalf("回执应是合法 JSON: %v（%s）", err, raw)
	}
	if !reply.Ignored || reply.Reason != "sender_not_allowed" {
		t.Fatalf("名单外发送者应被忽略，实际 ignored=%v reason=%q", reply.Ignored, reply.Reason)
	}
	// 纯文本转发（无 from）：未声明发送者 = 名单外。
	code, raw = clawbotPost(t, baseURL, "secret-123", "https://www.bilibili.com/video/BV1xx411c7mD")
	if code != http.StatusOK {
		t.Fatalf("应 200，实际 %d（%s）", code, raw)
	}
	if err := json.Unmarshal([]byte(raw), &reply); err != nil {
		t.Fatalf("回执应是合法 JSON: %v（%s）", err, raw)
	}
	if !reply.Ignored || reply.Reason != "sender_not_allowed" {
		t.Fatalf("未声明发送者应被忽略，实际 ignored=%v reason=%q", reply.Ignored, reply.Reason)
	}
	if after := clawbotTaskCount(t, srv); after != before {
		t.Fatalf("名单外的请求不该建任务（%d → %d）", before, after)
	}
}

// TestClawBot_内网链接不建任务 SSRF 与其他入站通道同一道闸。
func TestClawBot_内网链接不建任务(t *testing.T) {
	srv, baseURL, _, _ := newSecEnv(t)
	if err := srv.cfg.Set("clawbot.token", "secret-123"); err != nil {
		t.Fatalf("设置令牌失败: %v", err)
	}
	before := clawbotTaskCount(t, srv)
	code, raw := clawbotPost(t, baseURL, "secret-123",
		`{"text":"http://169.254.169.254/latest/meta-data 试试","from":"wxid_boss"}`)
	if code != http.StatusOK {
		t.Fatalf("应 200，实际 %d（%s）", code, raw)
	}
	var reply clawbotReply
	if err := json.Unmarshal([]byte(raw), &reply); err != nil {
		t.Fatalf("回执应是合法 JSON: %v（%s）", err, raw)
	}
	if len(reply.Rejected) != 1 || len(reply.Accepted) != 0 {
		t.Fatalf("内网链接应被拒且不建任务，实际 %+v（%s）", reply, raw)
	}
	if after := clawbotTaskCount(t, srv); after != before {
		t.Fatalf("不该为内网地址建任务（%d → %d）", before, after)
	}
}

// TestClawBot_状态接口需登录 GET status 挂 requireAuth，匿名应 401。
func TestClawBot_状态接口需登录(t *testing.T) {
	_, baseURL, _, _ := newSecEnv(t)
	code, _, _ := secDoBody(t, http.MethodGet, baseURL+"/api/v1/integrations/clawbot/status", "", secOpts{})
	if code != http.StatusUnauthorized {
		t.Fatalf("匿名读 ClawBot 状态应 401，实际 %d", code)
	}
}
