// Package clawbot 微信个人号 Bot（ClawBot）经 OpenClaw 网关转发的接入协议。
//
// 与微信公众号通道的本质差异：微信服务器是固定对端（用 signature 三元组校验），
// 而 ClawBot 的对端是用户自己的 OpenClaw 网关——它把微信里收到的消息文本
// POST 到我们的接收端点（智能体 exec/curl 或 automation webhook 均可），
// 双方约定一个共享令牌即可。OpenClaw 不会主动外推消息，所以「接收端点 + 令牌」
// 是这条链路上唯一站稳的形态。
//
// 本包只做协议两件事：令牌校验（恒时比较）与请求体解析（宽容格式）；
// 链接提取归 linktext，任务提交归 task.Manager。
package clawbot

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"strings"
)

// Payload 一次转发请求的规范化结果。
type Payload struct {
	// Text 消息文本。JSON 模式取 text 字段；非 JSON 整段请求体即文本。
	Text string
	// From 发送者标识（微信 ID/昵称，OpenClaw 侧怎么传我们就怎么收）。
	// 空 = 调用方没带，白名单按「未声明发送者」处理。
	From string
}

// clawbotEnvelope 宽容 JSON 信封：text 之外的字段全部忽略，
// from 允许 string；调用方传 {"text": "...", "from": "wxid_xxx"} 即可。
type clawbotEnvelope struct {
	Text string `json:"text"`
	From string `json:"from"`
}

// ParsePayload 解析请求体：优先按 JSON（text/from 字段），解析失败或
// text 为空则把整段请求体当纯文本——最大兼容各种转发姿势
// （JSON、--data-binary '原文'、表单串都落进「能提链接就行」这一条路）。
func ParsePayload(body []byte) Payload {
	var env clawbotEnvelope
	if err := json.Unmarshal(body, &env); err == nil && strings.TrimSpace(env.Text) != "" {
		return Payload{Text: env.Text, From: strings.TrimSpace(env.From)}
	}
	return Payload{Text: string(body)}
}

// TokenFromRequest 从请求中取调用方声明的令牌：
// Authorization: Bearer <token> 优先，其次 ?token= 查询参数。
func TokenFromRequest(r *http.Request) string {
	auth := r.Header.Get("Authorization")
	if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	return strings.TrimSpace(r.URL.Query().Get("token"))
}

// VerifyToken 校验调用方令牌。恒时比较，防时序侧信道；
// 服务端未配置令牌一律 false（渠道未启用，任何请求都进不来）。
func VerifyToken(configured, provided string) bool {
	if configured == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(configured), []byte(provided)) == 1
}
