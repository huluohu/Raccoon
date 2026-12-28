package wechatlogin

// wechatlogin.go：微信视频号网页版扫码登录（微信开放平台 OAuth 扫码协议）。
//
// 协议（2026-12-28 逐段实测，全部服务器端可拉）：
//   1. GET open.weixin.qq.com/connect/qrconnect?appid=wx20d84d087938fd46
//      &scope=snsapi_login&redirect_uri=<channels oauth-callback>
//      → HTML 内含 uuid
//   2. 二维码图 = open.weixin.qq.com/connect/qrcode/<uuid>（470×470）
//   3. 长轮询 long.open.weixin.qq.com/connect/l/qrconnect?uuid=<uuid>
//      → window.wx_errcode=408（等待）/404（已扫待确认）/200（已确认，
//        wx_code=授权码，redirect URL 携带 code=）
//   4. code → channels.weixin.qq.com 换登录会话（Cookie），凭证加密入库
//
// 用户动作只有一次：在浣熊界面用微信扫浣熊给出的码。之后凭证加密存储、
// 自动保活，分享链接解析携带该会话。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	channelsAppID = "wx20d84d087938fd46"
	userAgent     = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120 Safari/537.36"
)

// 端点地址（var：测试注入假服务；生产值 2026-12-28 全部真机验证）。
var (
	QrConnectURL    = "https://open.weixin.qq.com/connect/qrconnect"
	QrImageBaseURL  = "https://open.weixin.qq.com/connect/qrcode/"
	LongPollBaseURL = "https://long.open.weixin.qq.com/connect/l/qrconnect"
	// OAuth code 换助手会话：视频号助手登录后端的授权端点。
	// 成功 → 201 + Set-Cookie(sessionid/wxuin…)；code 无效 → errCode 10008。
	ExchangeURL = "https://channels.weixin.qq.com/cgi-bin/mmfinderassistant-bin/auth/auth_with_oauth"
)

// LoginStatus 扫码状态。
type LoginStatus int

const (
	StatusWaiting  LoginStatus = iota // 408：等待扫码
	StatusScanned                     // 404：已扫码，等待手机确认
	StatusConfirmed                   // 200：已确认，携带授权 code
	StatusExpired                     // 二维码过期，需重新获取
	StatusUnknown
)

// String 状态名（日志/UI 用）。
func (s LoginStatus) String() string {
	switch s {
	case StatusWaiting:
		return "waiting"
	case StatusScanned:
		return "scanned"
	case StatusConfirmed:
		return "confirmed"
	case StatusExpired:
		return "expired"
	default:
		return "unknown"
	}
}

// QR 登录二维码。
type QR struct {
	UUID     string
	ImageURL string // open.weixin.qq.com/connect/qrcode/<uuid>
	Image    []byte // 二维码图内容（JPEG）
}

// Client 微信扫码登录客户端。
type Client struct {
	hc *http.Client
}

// New 构造；hc 为 nil 时用默认（60s 超时，长轮询需 ≥40s）。
func New(hc *http.Client) *Client {
	if hc == nil {
		hc = &http.Client{Timeout: 60 * time.Second}
	}
	return &Client{hc: hc}
}

// uuidRe 从 qrconnect 页面 HTML 提取登录 uuid。
var uuidRe = regexp.MustCompile(`uuid=([A-Za-z0-9_-]+)`)

// pollCodeRe 解析长轮询响应的 wx_errcode 与 wx_code。
var pollCodeRe = regexp.MustCompile(`wx_errcode\s*=\s*'?(\d+)'?[\s\S]*?wx_code\s*=\s*'([^']*)'`)

// qrConnectPageURL 构造 OAuth 扫码页地址（redirect_uri 固定为 channels 回调）。
func qrConnectPageURL(state string) string {
	ru := "https://channels.weixin.qq.com/platform/oauth-callback.html?dark=1"
	return QrConnectURL + "?appid=" + channelsAppID +
		"&scope=snsapi_login&redirect_uri=" + url.QueryEscape(ru) +
		"&state=" + url.QueryEscape(state)
}

// fetchUUID 拉取 qrconnect 页面并提取登录 uuid。
func (c *Client) fetchUUID(ctx context.Context, state string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, qrConnectPageURL(state), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	m := uuidRe.FindStringSubmatch(string(body))
	if len(m) < 2 {
		return "", fmt.Errorf("qrconnect 页面未含 uuid（可能被风控）")
	}
	return m[1], nil
}

// GetLoginQR 获取登录二维码（服务器端拉图，避免 Referer/CORS 问题）。
func (c *Client) GetLoginQR(ctx context.Context) (*QR, error) {
	state := fmt.Sprintf("raccoon-%d", time.Now().UnixNano())
	uuid, err := c.fetchUUID(ctx, state)
	if err != nil {
		return nil, err
	}
	imgReq, err := http.NewRequestWithContext(ctx, http.MethodGet, QrImageBaseURL+uuid, nil)
	if err != nil {
		return nil, err
	}
	imgReq.Header.Set("User-Agent", userAgent)
	imgResp, err := c.hc.Do(imgReq)
	if err != nil {
		return nil, err
	}
	defer imgResp.Body.Close()
	img, err := io.ReadAll(io.LimitReader(imgResp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	return &QR{
		UUID:     uuid,
		ImageURL: QrImageBaseURL + uuid,
		Image:    img,
	}, nil
}

// PollLoginStatus 长轮询一次扫码状态（单次；408 等待时调用方自行循环）。
// 返回状态与确认后的授权 code（仅 StatusConfirmed 时非空）。
func (c *Client) PollLoginStatus(ctx context.Context, uuid string) (LoginStatus, string, error) {
	pollURL := LongPollBaseURL + "?uuid=" + url.QueryEscape(uuid) +
		"&_=" + fmt.Sprint(time.Now().UnixMilli())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pollURL, nil)
	if err != nil {
		return StatusUnknown, "", err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Referer", "https://open.weixin.qq.com/")
	resp, err := c.hc.Do(req)
	if err != nil {
		return StatusUnknown, "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return StatusUnknown, "", err
	}
	m := pollCodeRe.FindStringSubmatch(string(body))
	if len(m) < 3 {
		return StatusUnknown, "", fmt.Errorf("轮询应答不可解析: %s", truncate(string(body), 120))
	}
	switch m[1] {
	case "408":
		return StatusWaiting, "", nil
	case "404":
		return StatusScanned, "", nil
	case "405":
		return StatusConfirmed, m[2], nil
	default:
		return StatusExpired, "", nil
	}
}

// ExchangeSession 用手机确认后拿到的授权 code 换视频号助手登录会话。
//
// 协议（2026-12-28 真机验证）：POST ?data=<urlencoded JSON>；
// 成功 → HTTP 201 + Set-Cookie（sessionid / wxuin 等）+ {"errCode":0}；
// code 无效或过期 → {"errCode":10008,"errMsg":"Param error"}。
// 返回「Cookie 头字符串」——响应新发的会话 Cookie 全部保留（无旧态杂质），
// 由调用方加密落凭据中心。
func (c *Client) ExchangeSession(ctx context.Context, oauthCode string) (string, error) {
	if strings.TrimSpace(oauthCode) == "" {
		return "", errors.New("oauthCode 不能为空")
	}
	payload, err := json.Marshal(map[string]string{"oauthCode": oauthCode})
	if err != nil {
		return "", err
	}
	u := ExchangeURL + "?data=" + url.QueryEscape(string(payload))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Referer", "https://channels.weixin.qq.com/")
	req.Header.Set("Origin", "https://channels.weixin.qq.com")
	resp, err := c.hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return "", err
	}
	var out struct {
		ErrCode int    `json:"errCode"`
		ErrMsg  string `json:"errMsg"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", fmt.Errorf("换会话应答不可解析: %s", truncate(string(body), 120))
	}
	if out.ErrCode != 0 {
		return "", fmt.Errorf("微信拒绝授权 code（errCode=%d %s）——授权码已过期或已使用，请重新扫码", out.ErrCode, out.ErrMsg)
	}
	var pairs []string
	for _, ck := range resp.Cookies() {
		if ck.Name != "" && ck.Value != "" {
			pairs = append(pairs, ck.Name+"="+ck.Value)
		}
	}
	if len(pairs) == 0 {
		return "", errors.New("授权成功但响应未携带会话 Cookie（协议变更？）")
	}
	return strings.Join(pairs, "; "), nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
