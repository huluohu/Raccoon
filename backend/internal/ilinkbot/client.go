// Package ilinkbot 微信 ClawBot（个人号官方 Bot 插件，iLink 协议）客户端。
//
// 协议来源：腾讯官方插件 @tencent-weixin/openclaw-weixin 的实现细节
// （扫码登录、长轮询收消息、带 context_token 回消息），全部为
// https://ilinkai.weixin.qq.com 下的 HTTP/JSON 接口。设计对齐 internal/tgbot：
// 登录态是一次扫码授权（bot_token），收消息走长轮询，浣熊自己就是 Bot 本体，
// 不依赖任何外部网关。
//
// 本包只做协议；链接提取归 linktext，任务提交归 task.Manager。
package ilinkbot

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
)

// FixedBaseURL iLink 固定接入域（扫码阶段固定；登录确认后服务端会下发
// 专属 baseurl 做 IDC 亲和，后续收发请求用它）。
const FixedBaseURL = "https://ilinkai.weixin.qq.com"

// iLink-App-Id 官方插件包顶层 ilink_appid 字段，固定值 "bot"。
const appID = "bot"

// channelVersion 本客户端的渠道版本（base_info.channel_version / 客户版本头）。
const channelVersion = "1.0.0"

// botAgent 上报的代理标识（UA 语法 name/version，官方侧仅用于识别来源）。
const botAgent = "Raccoon/1.0"

// 各类请求的超时：长轮询服务端 hold 35s，客户端留余量；普通请求 15s。
const (
	longPollTimeout  = 40 * time.Second
	qrPollTimeout    = 35 * time.Second
	defaultAPITimeou = 15 * time.Second
)

// Client iLink Bot API 客户端。
type Client struct {
	// HTTP 底层 HTTP 客户端（测试注入 httptest）。
	HTTP *http.Client
	// Base 请求基址。空 = FixedBaseURL。
	Base string
	// Token 扫码授权得到的 bot_token；空表示未授权（仅扫码接口可用）。
	Token string
}

// NewClient 构造客户端。
func NewClient(base, token string) *Client {
	if base == "" {
		base = FixedBaseURL
	}
	return &Client{HTTP: &http.Client{Timeout: longPollTimeout}, Base: base, Token: token}
}

// ---- 协议枚举（对齐官方 api/types.js）----

// MessageType 消息来源：USER=微信用户发出，BOT=机器人发出。
const (
	MessageTypeUser = 1
	MessageTypeBot  = 2
)

// MessageState 0=NEW 1=GENERATING（流式半截）2=FINISH（完整）。
const MessageStateFinish = 2

// MessageItemType item_list 条目类型；TEXT=1 文本。
const MessageItemTypeText = 1

// ---- 线上形状 ----

// baseInfo 每个请求体都带的公共块。
type baseInfo struct {
	ChannelVersion string `json:"channel_version"`
	BotAgent       string `json:"bot_agent"`
}

// QRCodeResp get_bot_qrcode 应答。QRContent 是要编码成二维码的 URL
// （手机微信扫码打开），QRCode 是状态轮询票据。
type QRCodeResp struct {
	Ret       int64  `json:"ret"`
	QRCode    string `json:"qrcode"`
	QRContent string `json:"qrcode_img_content"`
}

// QRStatusResp get_qrcode_status 应答（长轮询，服务端最多 hold 35s）。
//
// status 全集（对齐官方登录状态机）：
//
//	wait / scaned / need_verifycode / expired / verify_code_blocked /
//	binded_redirect（已绑定过别处）/ scaned_but_redirect（IDC 重定向，
//	后续轮询换 redirect_host）/ confirmed（扫码授权完成）。
type QRStatusResp struct {
	Status       string `json:"status"`
	Ret          int64  `json:"ret"`
	VerifyCode   string `json:"-"` // 请求侧参数，应答不携带
	BotToken     string `json:"bot_token"`
	BotID        string `json:"ilink_bot_id"`
	UserID       string `json:"ilink_user_id"`
	BaseURL      string `json:"baseurl"`
	RedirectHost string `json:"redirect_host"`
}

// Message 一条入站消息。message_id 是 uint64，用 json.Number 保精度。
type Message struct {
	FromUserID   string        `json:"from_user_id"`
	ToUserID     string        `json:"to_user_id"`
	MessageType  int64         `json:"message_type"`
	MessageState int64         `json:"message_state"`
	ContextToken string        `json:"context_token"`
	CreateTimeMS int64         `json:"create_time_ms"`
	MessageID    json.Number   `json:"message_id"`
	Items        []MessageItem `json:"item_list"`
}

// Text 返回第一个文本条目的正文（对齐官方 extractTextBody）；非文本消息为空。
func (m *Message) Text() string {
	for _, it := range m.Items {
		if it.Type == MessageItemTypeText && it.TextItem != nil {
			return it.TextItem.Text
		}
	}
	return ""
}

// MessageItem item_list 条目；浣熊 v1 只消费文本。
type MessageItem struct {
	Type     int64     `json:"type"`
	TextItem *TextItem `json:"text_item"`
}

// TextItem 文本条目。
type TextItem struct {
	Text string `json:"text"`
}

// UpdatesResp getupdates 应答。
type UpdatesResp struct {
	Ret                  int64     `json:"ret"`
	Errcode              int64     `json:"errcode"`
	Errmsg               string    `json:"errmsg"`
	Msgs                 []Message `json:"msgs"`
	UpdatesBuf           string    `json:"get_updates_buf"`
	LongPollingTimeoutMS int64     `json:"longpolling_timeout_ms"`
}

// ErrStaleToken 服务端判定 bot_token 失效（官方 session-guard 约定：
// 收到后暂停 1 小时再试；恢复只能重新扫码授权）。
const ErrStaleToken = -14

// ---- 请求头 ----

// randomUIN X-WECHAT-UIN：随机 uint32 → 十进制字符串 → base64（每次请求都变）。
func randomUIN() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	n := binary.BigEndian.Uint32(b[:])
	return base64.StdEncoding.EncodeToString([]byte(strconv.FormatUint(uint64(n), 10)))
}

// clientVersion uint32 编码 0x00MMNNPP（对齐官方 buildClientVersion）。
func clientVersion(v string) uint32 {
	var major, minor, patch int
	_, _ = fmt.Sscanf(v, "%d.%d.%d", &major, &minor, &patch)
	return uint32(major&0xff)<<16 | uint32(minor&0xff)<<8 | uint32(patch&0xff)
}

func (c *Client) commonHeaders() map[string]string {
	return map[string]string{
		"iLink-App-Id":            appID,
		"iLink-App-ClientVersion": strconv.FormatUint(uint64(clientVersion(channelVersion)), 10),
	}
}

func (c *Client) fullHeaders() map[string]string {
	h := map[string]string{
		"Content-Type":            "application/json",
		"AuthorizationType":       "ilink_bot_token",
		"X-WECHAT-UIN":            randomUIN(),
		"iLink-App-Id":            appID,
		"iLink-App-ClientVersion": strconv.FormatUint(uint64(clientVersion(channelVersion)), 10),
	}
	if c.Token != "" {
		h["Authorization"] = "Bearer " + c.Token
	}
	return h
}

// do 发一次请求并解析 JSON 应答。timeoutMs<=0 用客户端默认。
func (c *Client) do(ctx context.Context, method, endpoint string, body any, timeout time.Duration, out any) error {
	url := c.Base + "/" + endpoint
	var rdr io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("ilinkbot: 编码请求失败: %w", err)
		}
		rdr = bytes.NewReader(buf)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rdr)
	if err != nil {
		return fmt.Errorf("ilinkbot: 构造请求失败: %w", err)
	}
	for k, v := range c.fullHeaders() {
		req.Header.Set(k, v)
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
		req = req.WithContext(ctx)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("ilinkbot: 请求失败: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("ilinkbot: 读取应答失败: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("ilinkbot: %s %d: %s", endpoint, resp.StatusCode, truncate(raw, 200))
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("ilinkbot: 解析应答失败: %w（%s）", err, truncate(raw, 200))
		}
	}
	return nil
}

func truncate(b []byte, n int) string {
	if len(b) > n {
		return string(b[:n]) + "…"
	}
	return string(b)
}

// ---- 协议方法 ----

// GetBotQRCode 取扫码授权二维码（bot_type 固定 3，对齐官方 DEFAULT_ILINK_BOT_TYPE）。
// 扫码接口无需已授权 token。
func (c *Client) GetBotQRCode(ctx context.Context) (*QRCodeResp, error) {
	var out QRCodeResp
	err := c.do(ctx, http.MethodPost,
		"ilink/bot/get_bot_qrcode?bot_type=3",
		map[string]any{"local_token_list": []string{}},
		defaultAPITimeou, &out)
	if err != nil {
		return nil, err
	}
	if out.Ret != 0 {
		return nil, fmt.Errorf("ilinkbot: get_bot_qrcode ret=%d", out.Ret)
	}
	return &out, nil
}

// PollQRStatus 长轮询扫码状态。verifyCode 非空时携带（need_verifycode 后续轮询）。
// 网络层抖动按 wait 处理（对齐官方：网关超时/524 不终止登录流程）。
func (c *Client) PollQRStatus(ctx context.Context, qrcode, verifyCode string) *QRStatusResp {
	ep := "ilink/bot/get_qrcode_status?qrcode=" + qrcode
	if verifyCode != "" {
		ep += "&verify_code=" + verifyCode
	}
	var out QRStatusResp
	if err := c.do(ctx, http.MethodGet, ep, nil, qrPollTimeout+5*time.Second, &out); err != nil {
		return &QRStatusResp{Status: "wait"}
	}
	return &out
}

// GetUpdates 长轮询收消息。buf 为上次游标（首次空串）。
func (c *Client) GetUpdates(ctx context.Context, buf string) (*UpdatesResp, error) {
	var out UpdatesResp
	err := c.do(ctx, http.MethodPost, "ilink/bot/getupdates",
		map[string]any{
			"get_updates_buf": buf,
			"base_info":       baseInfo{ChannelVersion: channelVersion, BotAgent: botAgent},
		},
		longPollTimeout, &out)
	if err != nil {
		// 超时是长轮询的正常退出方式，回空应答让调用方续轮询。
		if ctx.Err() != nil {
			return &UpdatesResp{Ret: 0, UpdatesBuf: buf}, nil
		}
		return nil, err
	}
	return &out, nil
}

// SendText 发文本消息。contextToken 取自对应入站消息（协议要求原样回带，
// 否则消息不会落到正确会话窗口）。
func (c *Client) SendText(ctx context.Context, to, text, contextToken string) error {
	body := map[string]any{
		"msg": map[string]any{
			"from_user_id":  "",
			"to_user_id":    to,
			"client_id":     fmt.Sprintf("raccoon-%d", time.Now().UnixNano()),
			"message_type":  MessageTypeBot,
			"message_state": MessageStateFinish,
			"item_list": []map[string]any{{
				"type":      MessageItemTypeText,
				"text_item": map[string]any{"text": text},
			}},
			"context_token": contextToken,
		},
		"base_info": baseInfo{ChannelVersion: channelVersion, BotAgent: botAgent},
	}
	var out struct {
		Ret    int64  `json:"ret"`
		Errmsg string `json:"errmsg"`
	}
	if err := c.do(ctx, http.MethodPost, "ilink/bot/sendmessage", body, defaultAPITimeou, &out); err != nil {
		return err
	}
	if out.Ret != 0 {
		return fmt.Errorf("ilinkbot: sendmessage ret=%d errmsg=%s", out.Ret, out.Errmsg)
	}
	return nil
}

// NotifyStart / NotifyStop 上下线告知（官方 notifystart/notifystop；失败仅记日志不影响主流程）。
func (c *Client) NotifyStart(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "ilink/bot/msg/notifystart",
		map[string]any{"base_info": baseInfo{ChannelVersion: channelVersion, BotAgent: botAgent}},
		defaultAPITimeou, nil)
}
