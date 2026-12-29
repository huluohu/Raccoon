package mcpserver

// tools.go：工具面定义（JSON Schema 最小面）与结果/参数辅助。
//
// 工具面是 HTTP API 的投影（单一任务系统不变，docs/01 §5.1）；描述写给模型看：
// 什么时候该调、返回什么、失败怎么转述。Muse 一类助手按方法逐个征求用户确认，
// 工具保持粗粒度、数量克制（6 个），不要为一个动作再拆细。

import (
	"encoding/json"
	"fmt"
)

// Tool 工具描述。
type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

// 工具名常量（两个传输与权限过滤共用）。
const (
	ToolAdd    = "raccoon_add"
	ToolList   = "raccoon_list"
	ToolStatus = "raccoon_status"
	ToolFiles  = "raccoon_files"
	ToolRetry  = "raccoon_retry"
	ToolCancel = "raccoon_cancel"
)

// IsWriteTool 会改变浣熊状态的工具（提交 / 重试 / 取消）：需要调用方持有写权限。
func IsWriteTool(name string) bool {
	return name == ToolAdd || name == ToolRetry || name == ToolCancel
}

// KnownTool 是否为本服务暴露的工具。
func KnownTool(name string) bool {
	for _, t := range Tools(nil) {
		if t.Name == name {
			return true
		}
	}
	return false
}

// Tools 工具清单；allowed 非 nil 时只保留放行的工具（按调用方权限裁剪工具面）。
func Tools(allowed func(string) bool) []Tool {
	str := func(desc string) map[string]any {
		return map[string]any{"type": "string", "description": desc}
	}
	integer := func(desc string) map[string]any {
		return map[string]any{"type": "integer", "description": desc}
	}
	boolean := func(desc string) map[string]any {
		return map[string]any{"type": "boolean", "description": desc}
	}
	obj := func(props map[string]any, required ...string) map[string]any {
		return map[string]any{"type": "object", "properties": props, "required": required}
	}
	all := []Tool{
		{
			Name: ToolAdd,
			Description: "把链接交给浣熊下载，立即返回 task_id（不等待下载完成）。" +
				"支持 B站 / YouTube / 抖音 / 腾讯视频 / 芒果TV / X 等站点链接、HTTP(S) 直链、magnet 磁力、ed2k；" +
				"能否下载由浣熊判定，不要事先猜测。之后用 raccoon_status 查进度。",
			InputSchema: obj(map[string]any{
				"url":        str("要下载的链接"),
				"quality":    str("清晰度：best/2160p/1440p/1080p/720p/480p/360p/audio（档位以解析结果为准），留空用默认"),
				"kind":       str("下载通道：qb（qBittorrent）/ n115（115 网盘离线）/ download（本地下载）；留空=自动（磁力按存储策略，其余本地）"),
				"convert_to": str("产物格式：mp4 / mp3，留空保持源格式"),
				"no_preview": boolean("兼容字段：服务端始终直接入队，不留预览"),
			}, "url"),
		},
		{
			Name:        ToolList,
			Description: "列出最近任务（状态 / 进度 / 错误）",
			InputSchema: obj(map[string]any{
				"status": str("按状态过滤：waiting/parsing/downloading/post/done/failed/cancelled"),
				"limit":  integer("返回条数（默认 20，上限 100）"),
			}),
		},
		{
			Name: ToolStatus,
			Description: "查询单个任务详情（进度 / 速度 / 错误与修复建议）。" +
				"失败任务的 error_code 与 fix_hint 要原样告诉用户，不要改写成自己的猜测。",
			InputSchema: obj(map[string]any{
				"task_id": str("任务 ID（raccoon_add 返回）"),
			}, "task_id"),
		},
		{
			Name:        ToolFiles,
			Description: "列出任务产物文件（路径 / 大小 / 类型）",
			InputSchema: obj(map[string]any{"task_id": str("任务 ID")}, "task_id"),
		},
		{
			Name:        ToolRetry,
			Description: "重试失败 / 取消的任务；可指定 kind 换通道（如直连不通换 115 离线）",
			InputSchema: obj(map[string]any{
				"task_id": str("任务 ID"),
				"kind":    str("换通道重试：qb / n115 / download；留空按原通道"),
			}, "task_id"),
		},
		{
			Name:        ToolCancel,
			Description: "取消进行中的任务",
			InputSchema: obj(map[string]any{"task_id": str("任务 ID")}, "task_id"),
		},
	}
	if allowed == nil {
		return all
	}
	out := make([]Tool, 0, len(all))
	for _, t := range all {
		if allowed(t.Name) {
			out = append(out, t)
		}
	}
	return out
}

// Text 工具结果（纯文本内容通道；isErr=true 时带 isError）。
func Text(text string, isErr bool) map[string]any {
	res := map[string]any{
		"content": []any{map[string]any{"type": "text", "text": text}},
	}
	if isErr {
		res["isError"] = true
	}
	return res
}

// JSONText 结构化结果序列化成缩进 JSON 文本（工具结果统一文本通道；客户端与模型都按 JSON 读）。
func JSONText(v any) string {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return string(raw)
}

// DecodeArgs 解析工具参数（坏参数按空参数处理：具体校验由各工具自己做并给出可读错误）。
func DecodeArgs(raw json.RawMessage) map[string]any {
	var args map[string]any
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &args)
	}
	if args == nil {
		args = map[string]any{}
	}
	return args
}

// ArgStr 字符串参数（非字符串按空串）。
func ArgStr(args map[string]any, key string) string {
	s, _ := args[key].(string)
	return s
}

// ArgInt 整数参数（非数字按 0）。
func ArgInt(args map[string]any, key string) int {
	n, _ := args[key].(float64)
	return int(n)
}
