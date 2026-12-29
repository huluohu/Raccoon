package mcpserver

// dispatch_test.go：协议核心的方法分发与工具面过滤。
//
// 这里只测协议面（信封 / 协商 / 错误码 / 权限过滤），Backend 用假实现；
// 真实工具行为由两个传输各自的测试覆盖（cmd/rc 的 HTTP 假服务、server 的进程内 e2e）。

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// fakeBackend 记录调用并回固定文本。
type fakeBackend struct {
	calls int
	name  string
	text  string
	isErr bool
}

func (f *fakeBackend) CallTool(_ context.Context, name string, _ json.RawMessage) (string, bool) {
	f.calls++
	f.name = name
	return f.text, f.isErr
}

func dispatchLine(t *testing.T, line string, backend Backend, opts Options) map[string]any {
	t.Helper()
	var msg Message
	if err := json.Unmarshal([]byte(line), &msg); err != nil {
		t.Fatalf("测试信封不是合法 JSON: %v", err)
	}
	return Dispatch(context.Background(), &msg, backend, opts)
}

func TestNegotiateVersion(t *testing.T) {
	for _, v := range []string{"2024-11-05", "2025-03-26", "2025-06-18"} {
		if got := NegotiateVersion(v); got != v {
			t.Errorf("支持的版本 %s 应原样回显，实际 %s", v, got)
		}
	}
	for _, v := range []string{"", "1999-01-01", "2099-01-01"} {
		if got := NegotiateVersion(v); got != LatestVersion {
			t.Errorf("未知版本 %q 应回最新版本 %s，实际 %s", v, LatestVersion, got)
		}
	}
}

func TestDispatchInitialize(t *testing.T) {
	resp := dispatchLine(t, `{"jsonrpc":"2.0","id":7,"method":"initialize","params":{"protocolVersion":"2025-03-26","clientInfo":{"name":"muse"}}}`, nil, Options{
		ServerName: "raccoon", ServerVersion: "1.2.3", Instructions: DefaultInstructions,
	})
	// id 原样回带（json.RawMessage，数字/字符串都不改形）。
	if string(resp["id"].(json.RawMessage)) != "7" {
		t.Fatalf("应答回带请求 id，实际 %v", resp["id"])
	}
	res := resp["result"].(map[string]any)
	if res["protocolVersion"] != "2025-03-26" {
		t.Fatalf("协议版本应回显客户端请求，实际 %v", res["protocolVersion"])
	}
	info := res["serverInfo"].(map[string]any)
	if info["name"] != "raccoon" || info["version"] != "1.2.3" {
		t.Fatalf("serverInfo 不符: %v", info)
	}
	if !strings.Contains(res["instructions"].(string), "raccoon_add") {
		t.Fatalf("instructions 应包含 Agent 行为约定，实际 %q", res["instructions"])
	}
	caps := res["capabilities"].(map[string]any)
	if _, ok := caps["tools"]; !ok {
		t.Fatalf("capabilities 应声明 tools: %v", caps)
	}
}

func TestDispatchNotificationNoReply(t *testing.T) {
	for _, line := range []string{
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":null,"method":"notifications/cancelled","params":{"requestId":1}}`,
	} {
		if resp := dispatchLine(t, line, nil, Options{}); resp != nil {
			t.Fatalf("通知不应答，实际 %v", resp)
		}
	}
}

func TestDispatchPing(t *testing.T) {
	resp := dispatchLine(t, `{"jsonrpc":"2.0","id":"p","method":"ping"}`, nil, Options{})
	if resp["error"] != nil {
		t.Fatalf("ping 不应出错: %v", resp)
	}
	if _, ok := resp["result"].(map[string]any); !ok {
		t.Fatalf("ping 结果应为空对象: %v", resp)
	}
	if string(resp["id"].(json.RawMessage)) != `"p"` {
		t.Fatalf("字符串 id 应原样回带，实际 %v", resp["id"])
	}
}

// errCode 取错误信封里的 code（分发层用 int，经 JSON 往返后是 float64，两者都认）。
func errCode(t *testing.T, resp map[string]any) int {
	t.Helper()
	e, ok := resp["error"].(map[string]any)
	if !ok {
		t.Fatalf("应答应为错误信封，实际 %v", resp)
	}
	switch c := e["code"].(type) {
	case int:
		return c
	case float64:
		return int(c)
	}
	t.Fatalf("错误码类型不符: %T", e["code"])
	return 0
}

func TestDispatchUnknownMethod(t *testing.T) {
	resp := dispatchLine(t, `{"jsonrpc":"2.0","id":1,"method":"resources/list"}`, nil, Options{})
	if code := errCode(t, resp); code != -32601 {
		t.Fatalf("未知方法应回 -32601，实际 %d", code)
	}
}

func TestDispatchToolsListFiltering(t *testing.T) {
	all := dispatchLine(t, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, nil, Options{})
	if n := len(all["result"].(map[string]any)["tools"].([]Tool)); n != 6 {
		t.Fatalf("不过滤时应 6 个工具，实际 %d", n)
	}
	// 只读调用方：写工具（add/retry/cancel）不出现在工具面。
	ro := dispatchLine(t, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, nil, Options{
		ToolAllowed: func(name string) bool { return !IsWriteTool(name) },
	})
	tools := ro["result"].(map[string]any)["tools"].([]Tool)
	if len(tools) != 3 {
		t.Fatalf("只读调用方应只见 3 个读工具，实际 %d", len(tools))
	}
	for _, tl := range tools {
		if IsWriteTool(tl.Name) {
			t.Fatalf("只读工具面不应含写工具 %s", tl.Name)
		}
		if tl.InputSchema == nil || tl.InputSchema["type"] != "object" {
			t.Fatalf("工具 %s 的 inputSchema 应为 object", tl.Name)
		}
	}
}

func TestDispatchCallTool(t *testing.T) {
	b := &fakeBackend{text: `{"ok":true}`}
	resp := dispatchLine(t, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"raccoon_add","arguments":{"url":"https://x/v1"}}}`, b, Options{})
	if resp["error"] != nil {
		t.Fatalf("成功调用不应有协议错误: %v", resp)
	}
	if b.calls != 1 || b.name != "raccoon_add" {
		t.Fatalf("Backend 应被调用一次且名字透传，实际 calls=%d name=%s", b.calls, b.name)
	}
	res := resp["result"].(map[string]any)
	content := res["content"].([]any)[0].(map[string]any)
	if content["type"] != "text" || content["text"] != `{"ok":true}` {
		t.Fatalf("结果应为文本内容: %v", res)
	}
	if _, has := res["isError"]; has {
		t.Fatalf("成功结果不应带 isError: %v", res)
	}
}

func TestDispatchCallToolExecutionError(t *testing.T) {
	b := &fakeBackend{text: "提交失败：网络超时", isErr: true}
	resp := dispatchLine(t, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"raccoon_status","arguments":{"task_id":"tsk1"}}}`, b, Options{})
	if resp["error"] != nil {
		t.Fatalf("工具执行失败不是协议错误（要走 isError 内容）: %v", resp)
	}
	res := resp["result"].(map[string]any)
	if res["isError"] != true {
		t.Fatalf("执行失败结果应带 isError=true: %v", res)
	}
	if got := res["content"].([]any)[0].(map[string]any)["text"]; got != "提交失败：网络超时" {
		t.Fatalf("错误文本应原样透出，实际 %v", got)
	}
}

func TestDispatchCallToolUnknownAndBadParams(t *testing.T) {
	b := &fakeBackend{}
	resp := dispatchLine(t, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"nope","arguments":{}}}`, b, Options{})
	if code := errCode(t, resp); code != -32602 {
		t.Fatalf("未知工具应回 -32602，实际 %d", code)
	}
	resp = dispatchLine(t, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"arguments":{}}}`, b, Options{})
	if code := errCode(t, resp); code != -32602 {
		t.Fatalf("缺少 name 应回 -32602，实际 %d", code)
	}
	if b.calls != 0 {
		t.Fatalf("协议错误不应触达 Backend，实际调用 %d 次", b.calls)
	}
}

func TestDispatchCallToolDeniedByScope(t *testing.T) {
	b := &fakeBackend{text: "不应到达"}
	resp := dispatchLine(t, `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"raccoon_add","arguments":{"url":"https://x"}}}`, b, Options{
		ToolAllowed: func(name string) bool { return !IsWriteTool(name) },
	})
	res := resp["result"].(map[string]any)
	if res["isError"] != true {
		t.Fatalf("权限不足应以 isError 表达: %v", resp)
	}
	if got := res["content"].([]any)[0].(map[string]any)["text"].(string); !strings.Contains(got, "权限不足") {
		t.Fatalf("错误文本应说明权限不足，实际 %q", got)
	}
	if b.calls != 0 {
		t.Fatalf("被拒的工具不应触达 Backend，实际调用 %d 次", b.calls)
	}
}

func TestDecodeArgs(t *testing.T) {
	args := DecodeArgs(json.RawMessage(`{"url":"https://a","limit":5,"kind":""}`))
	if ArgStr(args, "url") != "https://a" || ArgInt(args, "limit") != 5 || ArgStr(args, "kind") != "" {
		t.Fatalf("参数解析不符: %v", args)
	}
	if ArgInt(DecodeArgs(nil), "limit") != 0 {
		t.Fatalf("空参数应按 0 处理")
	}
	if ArgStr(DecodeArgs(json.RawMessage(`[1,2]`)), "url") != "" {
		t.Fatalf("非对象参数应按空参数处理")
	}
}

func TestKnownTool(t *testing.T) {
	if !KnownTool(ToolFiles) || KnownTool("nope") || !KnownTool(ToolCancel) {
		t.Fatalf("KnownTool 判定不符")
	}
}
