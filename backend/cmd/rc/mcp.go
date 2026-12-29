// mcp.go：rc mcp —— MCP（Model Context Protocol）服务器子命令。
//
// 把浣熊的下载能力交给 AI 助手（Claude Desktop / 其他 MCP 客户端）代管：
// stdio 传输、JSON-RPC 2.0，工具面就是 HTTP API 的投影（单一任务系统不变，
// docs/01 §5.1）。配置方式与 docs/16 相同：先 rc login，再在 MCP 客户端里
// 把 `rc mcp` 注册为命令。
//
// 协议核心（信封 / 协商 / 分发）与工具面定义在 internal/mcpserver，与服务端
// 的远程 MCP 端点（/mcp，Muse 等云端助手用）共用一份；本文件只剩 stdio 传输
// 与「工具调用转 HTTP API」的后端。不引 SDK 依赖。
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/huluohu/raccoon/internal/mcpserver"
)

// mcpOverrideServer/mcpOverrideToken --server/--token 覆盖（不落盘）。
var (
	mcpOverrideServer string
	mcpOverrideToken  string
)

func cmdMCP(args []string) error {
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--server", "-s":
			i++
			if i >= len(args) {
				return fmt.Errorf("--server 缺参数")
			}
			mcpOverrideServer = strings.TrimRight(args[i], "/")
		case "--token", "-t":
			i++
			if i >= len(args) {
				return fmt.Errorf("--token 缺参数")
			}
			mcpOverrideToken = args[i]
		default:
			return fmt.Errorf("未知参数: %s（用法: rc mcp [--server <url>] [--token <token>]）", args[i])
		}
	}
	// MCP stdio 传输是协议通道：任何日志只能走 stderr，stdout 必须只有 JSON-RPC。
	return serveMCP(os.Stdin, os.Stdout, os.Stderr)
}

// serveMCP 主循环（in/out 显式传入便于测试）：每行一条 JSON-RPC 消息。
func serveMCP(in io.Reader, out, errW io.Writer) error {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	enc := json.NewEncoder(out)
	backend := &rcBackend{}
	opts := mcpserver.Options{
		ServerName:    "raccoon",
		ServerVersion: version,
		Instructions:  mcpserver.DefaultInstructions,
	}
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var msg mcpserver.Message
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			// 坏行按 JSON-RPC 规范回 parse error（id=null）。
			_ = enc.Encode(mcpserver.ParseError())
			continue
		}
		resp := mcpserver.Dispatch(context.Background(), &msg, backend, opts)
		if resp == nil {
			continue // notification：无需响应
		}
		if err := enc.Encode(resp); err != nil {
			return err
		}
	}
	return sc.Err()
}

// rcBackend 工具调用后端：全部转 HTTP API（CLI 同源，不另起业务逻辑）。
// 参数缺失 / 调用失败按 MCP 语义回 isError 文本（不是协议层错误）。
type rcBackend struct{}

func (rcBackend) CallTool(_ context.Context, name string, rawArgs json.RawMessage) (string, bool) {
	args := mcpserver.DecodeArgs(rawArgs)
	taskID := mcpserver.ArgStr(args, "task_id")

	var (
		method, path string
		body         any
		out          any
	)
	switch name {
	case mcpserver.ToolAdd:
		item := map[string]any{"url": mcpserver.ArgStr(args, "url")}
		if v := mcpserver.ArgStr(args, "quality"); v != "" {
			item["quality"] = v
		}
		if v := mcpserver.ArgStr(args, "convert_to"); v != "" {
			item["convert_to"] = v
		}
		if v := mcpserver.ArgStr(args, "kind"); v != "" {
			item["kind"] = v
		}
		method, path, body = http.MethodPost, "/api/v1/tasks", map[string]any{
			"items": []any{item}, "preview": false,
		}
		out = map[string]any{}
	case mcpserver.ToolList:
		limit := mcpserver.ArgInt(args, "limit")
		if limit <= 0 {
			limit = 20
		}
		if limit > 100 {
			limit = 100
		}
		method, path = http.MethodGet, fmt.Sprintf("/api/v1/tasks?limit=%d", limit)
		if st := mcpserver.ArgStr(args, "status"); st != "" {
			path += "&status=" + url.QueryEscape(st)
		}
		out = map[string]any{}
	case mcpserver.ToolStatus:
		if taskID == "" {
			return "task_id 不能为空", true
		}
		method, path = http.MethodGet, "/api/v1/tasks/"+url.PathEscape(taskID)
		out = map[string]any{}
	case mcpserver.ToolFiles:
		if taskID == "" {
			return "task_id 不能为空", true
		}
		method, path = http.MethodGet, "/api/v1/tasks/"+url.PathEscape(taskID)+"/files"
		out = map[string]any{}
	case mcpserver.ToolRetry:
		if taskID == "" {
			return "task_id 不能为空", true
		}
		method, path = http.MethodPost, "/api/v1/tasks/"+url.PathEscape(taskID)+"/retry"
		if k := mcpserver.ArgStr(args, "kind"); k != "" {
			body = map[string]any{"kind": k}
		}
	case mcpserver.ToolCancel:
		if taskID == "" {
			return "task_id 不能为空", true
		}
		method, path = http.MethodPost, "/api/v1/tasks/"+url.PathEscape(taskID)+"/cancel"
	default:
		// Dispatch 已按工具面拦下未知工具名；这里是防御。
		return "未知工具: " + name, true
	}
	if err := call(method, path, body, &out); err != nil {
		return "调用失败: " + err.Error(), true
	}
	return mcpserver.JSONText(out), false
}
