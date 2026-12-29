// Package mcpserver 是 MCP（Model Context Protocol）服务端的协议核心：
// JSON-RPC 2.0 信封、方法分发与工具面定义，与传输无关。
//
// 两个传输共用这一份核心（单一工具面，docs/16）：
//   - rc mcp：stdio 传输，工具调用转 HTTP API（CLI 同源）；
//   - 服务端 /mcp 端点：Streamable HTTP，工具调用进程内直达任务系统
//     （Muse 等 AI 助手的远程接入——它们的智能体在云端运行，只能回调
//     公网可达的 HTTP 端点，用不了本机 stdio）。
//
// 协议实现是手写的最小面：initialize / notifications/* / ping / tools/list /
// tools/call 五个方法即覆盖主流客户端的接入需求，不引 SDK 依赖。
package mcpserver

import (
	"context"
	"encoding/json"
)

// LatestVersion 服务端最新支持的协议版本。
const LatestVersion = "2025-06-18"

// supportedVersions 协商时原样回显的版本集合。回显客户端请求的版本是协商的
// 本意——客户端只认自己认识的版本；我们只实现核心工具面，对这些版本行为一致。
var supportedVersions = map[string]bool{
	"2024-11-05": true,
	"2025-03-26": true,
	"2025-06-18": true,
}

// NegotiateVersion 客户端请求的版本在支持列表内则回显，否则回服务端最新版本。
func NegotiateVersion(requested string) string {
	if supportedVersions[requested] {
		return requested
	}
	return LatestVersion
}

// Message JSON-RPC 2.0 信封。
type Message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// IsNotification 无 id 的消息是通知：按规范不需要应答。
func (m *Message) IsNotification() bool {
	return len(m.ID) == 0 || string(m.ID) == "null"
}

// Backend 执行一次工具调用（传输层各自实现：HTTP 调用或进程内直达）。
// 返回文本内容与是否为工具执行错误（isErr=true → 结果带 isError，不是协议层错误）。
type Backend interface {
	CallTool(ctx context.Context, name string, args json.RawMessage) (text string, isErr bool)
}

// Options 分发选项。
type Options struct {
	ServerName    string
	ServerVersion string
	// Instructions 随 initialize 下发的 Agent 行为约定（客户端会注入系统提示）。
	Instructions string
	// ToolAllowed 按调用方权限过滤工具面：返回 false 的工具不出现在 tools/list，
	// tools/call 以权限不足回错。nil = 不过滤（rc mcp：权限由 HTTP API 裁决）。
	ToolAllowed func(name string) bool
}

// DefaultInstructions 随 initialize 下发的 Agent 行为约定（与 docs/16 的纪律同源）。
const DefaultInstructions = "浣熊（Raccoon）是自托管下载器。行为约定：\n" +
	"1. 用户要求下载任何链接（视频页 / 直链 / 磁力 / ed2k）时，把链接原样交给 raccoon_add，不要先猜测能否下载；" +
	"它立即返回 task_id，不等待下载完成。\n" +
	"2. 用 raccoon_status 查询进度（建议间隔 ≥15 秒），完成后用 raccoon_files 取产物列表告诉用户。\n" +
	"3. 失败时原样转述 error_code / error_message / fix_hint，不要编造原因；网络类失败可等自动重试耗尽后再用 raccoon_retry。\n" +
	"4. 只做用户明确要求的下载 / 查询 / 重试 / 取消，不要提交用户没有给出的链接。"

// Dispatch 处理一条消息，返回应答信封（map，含 jsonrpc/id/result|error）；通知返回 nil。
func Dispatch(ctx context.Context, msg *Message, backend Backend, opts Options) map[string]any {
	if msg.IsNotification() {
		return nil
	}
	result, rpcErr := handle(ctx, msg, backend, opts)
	resp := map[string]any{"jsonrpc": "2.0", "id": msg.ID}
	if rpcErr != nil {
		resp["error"] = rpcErr
	} else {
		resp["result"] = result
	}
	return resp
}

// ParseError 请求体不是合法 JSON 时的应答（id=null）。
func ParseError() map[string]any {
	return map[string]any{
		"jsonrpc": "2.0", "id": nil,
		"error": map[string]any{"code": -32700, "message": "parse error"},
	}
}

// InvalidRequest 请求体不是 JSON-RPC 对象时的应答（id=null）。
func InvalidRequest() map[string]any {
	return map[string]any{
		"jsonrpc": "2.0", "id": nil,
		"error": map[string]any{"code": -32600, "message": "invalid request"},
	}
}

func invalidParams(msg string) map[string]any {
	return map[string]any{"code": -32602, "message": msg}
}

func handle(ctx context.Context, msg *Message, backend Backend, opts Options) (any, map[string]any) {
	switch msg.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string         `json:"protocolVersion"`
			ClientInfo      map[string]any `json:"clientInfo"`
		}
		_ = json.Unmarshal(msg.Params, &p)
		return map[string]any{
			"protocolVersion": NegotiateVersion(p.ProtocolVersion),
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": opts.ServerName, "version": opts.ServerVersion},
			"instructions":    opts.Instructions,
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": Tools(opts.ToolAllowed)}, nil
	case "tools/call":
		return callTool(ctx, msg.Params, backend, opts)
	}
	return nil, map[string]any{"code": -32601, "message": "method not found: " + msg.Method}
}

// callTool 工具调用：名字/参数不合法按 MCP 语义回协议错误 -32602；
// 工具自身执行失败由 Backend 以 isErr 表达（结果 isError，不是协议错误）。
func callTool(ctx context.Context, params json.RawMessage, backend Backend, opts Options) (any, map[string]any) {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(params, &p); err != nil || p.Name == "" {
		return nil, invalidParams("params 解析失败或缺少 name")
	}
	if !KnownTool(p.Name) {
		return nil, invalidParams("未知工具: " + p.Name)
	}
	if opts.ToolAllowed != nil && !opts.ToolAllowed(p.Name) {
		return Text("令牌权限不足：无权调用 "+p.Name, true), nil
	}
	text, isErr := backend.CallTool(ctx, p.Name, p.Arguments)
	return Text(text, isErr), nil
}
