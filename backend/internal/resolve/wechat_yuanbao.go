package resolve

// wechat_yuanbao.go：视频号分享链接 → 视频直链（腾讯元宝解析通道）。
//
// 这条通路推翻了本包此前「分享链接无流、服务器侧无解」的结论——错在把
// 「一个 404 的接口路径」当成了「概念不存在」：预览接口 get_feed_info 本身
// 就能出流，只是 generalToken 必须由元宝侧签发（匿名空串只给元数据）。
//
// 协议（2026-12-28 从开源 sph-download 源码核对，端点与鉴权错码匿名实测）：
//   1. 元宝登录态（Cookie 含 hy_user/hy_token）POST
//      yuanbao.tencent.com/api/weixin/get_parse_result
//      body {"type":"video_channel_url","url":"<分享链接>","scene":1}
//      → data.playable_url（query 携带 token 与 eid 临时凭据，时效很短）
//      匿名/失效 → HTTP 401 + {"error":{"code":"20000"}}（失效码表
//      20000/401/1001/20036）
//   2. 带 generalToken=token、exportId=eid 再打 finder-preview 的
//      get_feed_info → feedInfo.h264VideoInfo.videoUrl / h265VideoInfo.videoUrl
//      即可直接播放的 MP4 直链（无加密，下载需带预览页 Referer）
//
// 元宝登录态的获取在浣熊里走凭据中心（网页元宝复制 Cookie 粘贴）；
// 登录态归用户所有，服务端只保存与使用。

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// 端点（var：测试可注入替身站；生产值 2026-12-28 实测）。
var (
	yuanbaoAPIBase   = "https://yuanbao.tencent.com"
	weChatPreviewPub = "https://channels.weixin.qq.com"
)

// YuanbaoAuthExpiredError 元宝登录态缺失/失效（凭据中心该换 Cookie 了）。
var YuanbaoAuthExpiredError = errors.New("元宝登录态缺失或已失效")

// ErrYuanbaoNoVideo 链接有效但拿不到视频（已删除/纯图文/对方限制）。
var ErrYuanbaoNoVideo = errors.New("该链接拿不到视频（可能已删除、纯图文或作者限制）")

// yuanbaoAuthErrorCodes 元宝侧表示「未登录/会话过期」的业务错误码
// （与 sph-download 的失效码表一致，20000 已匿名实测）。
var yuanbaoAuthErrorCodes = map[string]bool{
	"20000": true, "20001": true, "401": true, "1001": true, "20036": true,
}

// RequiredYuanbaoCookieFields 元宝登录态必需的 Cookie 字段。
func RequiredYuanbaoCookieFields() []string { return []string{"hy_user", "hy_token"} }

// yuanbaoCookieMissing 校验 Cookie 是否含必需字段，返回缺失项。
func yuanbaoCookieMissing(cookie string) []string {
	var missing []string
	for _, k := range RequiredYuanbaoCookieFields() {
		if !cookieHasField(cookie, k) {
			missing = append(missing, k)
		}
	}
	return missing
}

// cookieHasField 判断 Cookie 头字符串里是否有某字段（非空值）。
func cookieHasField(cookie, name string) bool {
	for _, part := range strings.Split(cookie, ";") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) == 2 && kv[0] == name && strings.TrimSpace(kv[1]) != "" {
			return true
		}
	}
	return false
}

// cookieFieldValue 取某字段值（拼 X-Id / T-Userid 头用）。
func cookieFieldValue(cookie, name string) string {
	for _, part := range strings.Split(cookie, ";") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) == 2 && kv[0] == name {
			return strings.TrimSpace(kv[1])
		}
	}
	return ""
}

// cookieSummary 诊断摘要：字段数与关键长度（绝不包含值本身）。
func cookieSummary(cookie string) string {
	return fmt.Sprintf("%d 个字段共 %d 字符（hy_user %d / hy_token %d）",
		cookieFieldCount(cookie), len(cookie),
		len(cookieFieldValue(cookie, "hy_user")), len(cookieFieldValue(cookie, "hy_token")))
}

// cookieFieldCount 字段计数（诊断日志用，不回传值本身）。
func cookieFieldCount(cookie string) int {
	n := 0
	for _, part := range strings.Split(cookie, ";") {
		if strings.Contains(strings.TrimSpace(part), "=") {
			n++
		}
	}
	return n
}

// fingerprintTransport 克隆传输层并施加 Chrome 序 TLS 指纹（保留既有代理）。
//
// 为什么必须（2026-12-29 真机对照实验）：Go 默认 TLS ClientHello 在元宝
// 侧会话鉴权通过后仍被风控「静默丢弃」（HTTP 200 + 空 body），同一把
// Cookie 用 Python 栈或 Chrome 序密码套件的 Go 请求都能正常拿到
// playable_url。改密码套件与曲线顺序即改 JA3 指纹，零依赖放行。
func fingerprintTransport(hc *http.Client) *http.Client {
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	var base *http.Transport
	if t, ok := hc.Transport.(*http.Transport); ok && t != nil {
		base = t.Clone()
	} else if hc.Transport == nil {
		def, ok := http.DefaultTransport.(*http.Transport)
		if !ok {
			return hc
		}
		base = def.Clone()
	} else {
		return hc // 自定义传输实现：不动
	}
	base.TLSClientConfig = &tls.Config{
		MinVersion: tls.VersionTLS12,
		CipherSuites: []uint16{
			tls.TLS_AES_128_GCM_SHA256, tls.TLS_AES_256_GCM_SHA384, tls.TLS_CHACHA20_POLY1305_SHA256,
			tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256, tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
			tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384, tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
			tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305, tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305,
		},
		CurvePreferences: []tls.CurveID{tls.X25519, tls.CurveP256, tls.CurveP384},
	}
	return &http.Client{Transport: base, Timeout: hc.Timeout}
}

// ResolveWeChatVideoViaYuanbao 分享链接 → 可直接播放的视频直链。
// cookie 为元宝登录态（必需）。返回的 URL 有时效，调用方应立即下载。
func ResolveWeChatVideoViaYuanbao(ctx context.Context, rawURL, cookie string, hc *http.Client) (string, error) {
	shortID := ParseWeChatShareID(rawURL)
	if shortID == "" {
		return "", errors.New("不是视频号分享链接")
	}
	if missing := yuanbaoCookieMissing(cookie); len(missing) > 0 {
		return "", fmt.Errorf("%w（缺 %s）", YuanbaoAuthExpiredError, strings.Join(missing, "、"))
	}
	hc = fingerprintTransport(hc)

	// ---- 第 1 步：元宝解析，拿临时凭据（token + exportId）----
	shareURL := "https://weixin.qq.com/sph/" + shortID
	hyUser := cookieFieldValue(cookie, "hy_user")
	parseBody := map[string]any{"type": "video_channel_url", "url": shareURL, "scene": 1}
	raw, err := postJSON(ctx, hc, yuanbaoAPIBase+"/api/weixin/get_parse_result", parseBody, map[string]string{
		"Accept":           "application/json, text/plain, */*",
		"Origin":           yuanbaoAPIBase,
		"Referer":          yuanbaoAPIBase + "/",
		"X-Requested-With": "XMLHttpRequest",
		"X-Source":         "web",
		"X-Platform":       "mac",
		"X-Language":       "zh-CN",
		"X-Id":             hyUser,
		"T-Userid":         hyUser,
		"Cookie":           cookie,
	}, cookieSummary(cookie))
	if err != nil {
		return "", err
	}
	var parsed struct {
		Code  int    `json:"code"`
		Msg   string `json:"msg"`
		Error *struct {
			Code    any    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
		Data struct {
			PlayableURL string `json:"playable_url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", fmt.Errorf("元宝解析应答不可解析: %s", truncateStr(string(raw), 120))
	}
	errCode := ""
	if parsed.Error != nil && parsed.Error.Code != nil {
		errCode = fmt.Sprint(parsed.Error.Code)
	} else if parsed.Code != 0 {
		errCode = fmt.Sprint(parsed.Code)
	}
	if yuanbaoAuthErrorCodes[errCode] {
		return "", YuanbaoAuthExpiredError
	}
	playable := parsed.Data.PlayableURL
	if playable == "" {
		// 有登录态但这条拿不到视频（非视频帖/已删/限制）。
		if errCode != "" {
			return "", fmt.Errorf("%w（元宝错误码 %s %s）", ErrYuanbaoNoVideo, errCode, parsed.Msg)
		}
		return "", ErrYuanbaoNoVideo
	}
	pq, err := url.Parse(playable)
	if err != nil {
		return "", fmt.Errorf("playable_url 不可解析: %w", err)
	}
	q := pq.Query()
	token := q.Get("token")
	exportID := q.Get("eid")
	if token == "" || exportID == "" {
		return "", ErrYuanbaoNoVideo
	}

	// ---- 第 2 步：带凭据打预览接口，feedInfo 出直链 ----
	rid := fmt.Sprintf("%x-", time.Now().Unix()) + randomHex(8)
	apiURL := fmt.Sprintf("%s/finder-preview/api/feed/get_feed_info?_rid=%s&_pageUrl=%s",
		weChatPreviewPub, rid, url.QueryEscape(weChatPreviewPub+"/finder-preview/pages/feed"))
	referer := weChatPreviewPub + "/finder-preview/pages/feed?entry_card_type=48&comment_scene=39&appid=0" +
		"&token=" + url.QueryEscape(token) + "&entry_scene=0&eid=" + url.QueryEscape(exportID)
	feedRaw, err := postJSON(ctx, hc, apiURL,
		map[string]any{"baseReq": map[string]string{"generalToken": token}, "exportId": exportID},
		map[string]string{
			"Accept":  "application/json, text/plain, */*",
			"Origin":  weChatPreviewPub,
			"Referer": referer,
		}, cookieSummary(cookie))
	if err != nil {
		return "", err
	}
	var feed struct {
		ErrCode int    `json:"errCode"`
		ErrMsg  string `json:"errMsg"`
		Data    struct {
			ErrMsg struct {
				Type    int    `json:"type"`
				Title   string `json:"title"`
				Content string `json:"content"`
			} `json:"errMsg"`
			FeedInfo struct {
				H264 struct {
					VideoURL string `json:"videoUrl"`
				} `json:"h264VideoInfo"`
				H265 struct {
					VideoURL string `json:"videoUrl"`
				} `json:"h265VideoInfo"`
				VideoURL string `json:"videoUrl"`
			} `json:"feedInfo"`
		} `json:"data"`
	}
	if err := json.Unmarshal(feedRaw, &feed); err != nil {
		return "", fmt.Errorf("预览接口应答不可解析: %s", truncateStr(string(feedRaw), 120))
	}
	if feed.ErrCode != 0 {
		return "", fmt.Errorf("预览接口错误: errCode=%d %s", feed.ErrCode, feed.ErrMsg)
	}
	if feed.Data.ErrMsg.Type != 0 || feed.Data.ErrMsg.Title != "" {
		return "", fmt.Errorf("%w（%s）", ErrYuanbaoNoVideo,
			strings.TrimSpace(stripWeChatHTML(feed.Data.ErrMsg.Title+" "+feed.Data.ErrMsg.Content)))
	}
	if u := feed.Data.FeedInfo.H264.VideoURL; u != "" {
		return u, nil
	}
	if u := feed.Data.FeedInfo.H265.VideoURL; u != "" {
		return u, nil
	}
	if u := feed.Data.FeedInfo.VideoURL; u != "" {
		return u, nil
	}
	return "", ErrYuanbaoNoVideo
}

// postJSON POST JSON 并读回 JSON 应答（额外头带鉴权/来源）。
// postJSON POST JSON 并读回 JSON 应答（额外头带鉴权/来源）。
//
// 必须带浏览器级 User-Agent：真机（2026-12-28 用户部署实例）曾以缺省 UA
// 请求元宝解析接口，回 HTTP 200 + 空 body（风控静默拦截的形态）——加
// Chrome UA 与 sph-download 行为对齐。非 200 一律带状态码与 body 摘要
// 报错，让「空应答/风控页/登录跳转」在任务日志里可辨、可对症。
func postJSON(ctx context.Context, hc *http.Client, endpoint string, payload any, headers map[string]string, cookieDiag string) ([]byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if readErr != nil {
		return nil, fmt.Errorf("接口应答读取失败（HTTP %d）: %w", resp.StatusCode, readErr)
	}
	trimmed := strings.TrimSpace(strings.TrimPrefix(string(raw), "\ufeff"))
	snippet := truncateStr(trimmed, 160)

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		// 元宝/微信对登录态缺失回 401/403（body 里仍带业务错码，一并读出便于诊断）。
		var e struct {
			Error *struct {
				Code any `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &e) == nil && e.Error != nil && e.Error.Code != nil {
			if yuanbaoAuthErrorCodes[fmt.Sprint(e.Error.Code)] {
				return nil, YuanbaoAuthExpiredError
			}
		}
		return nil, fmt.Errorf("%w（HTTP %d: %s）", YuanbaoAuthExpiredError, resp.StatusCode, snippet)
	}
	// 2xx 均为成功：预览接口带凭据时回 201（真机实测），200/201 都收。
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("接口返回 HTTP %d: %s", resp.StatusCode, snippet)
	}
	// 2xx 但空 body / HTML 风控页：不是合法 JSON，单独点名。
	if trimmed == "" {
		return nil, fmt.Errorf("接口返回空应答（HTTP 200，响应类型 %s，端点 %s）——疑似风控或 Cookie 不被接受；"+
			"本次发送 %s；请到平台账号页重新粘贴一次**完整** Cookie（F12 → Network → 任意 yuanbao 请求 → 请求头 Cookie 整串）后重试",
			resp.Header.Get("Content-Type"), endpoint, cookieDiag)
	}
	if strings.HasPrefix(trimmed, "<!DOCTYPE") || strings.HasPrefix(strings.ToLower(trimmed), "<html") {
		return nil, fmt.Errorf("接口返回 HTML 页而非 JSON（风控/登录页）: %s", snippet)
	}
	return raw, nil
}

// randomHex n 个十六进制字符（_rid 抗缓存用，无需密码学强度）。
func randomHex(n int) string {
	const charset = "0123456789abcdef"
	b := make([]byte, n)
	now := time.Now().UnixNano()
	for i := range b {
		b[i] = charset[(now>>uint(i%12))&0xf] // 派生足够；抖动由 UnixNano 提供
		now = now*6364136223846793005 + 1442695040888963407
	}
	return string(b)
}

// stripWeChatHTML 预览接口 errMsg 里的轻量 HTML（<br> 等）转纯文本。
func stripWeChatHTML(s string) string {
	s = strings.ReplaceAll(s, "<br>", " ")
	s = strings.ReplaceAll(s, "<br/>", " ")
	for start := strings.IndexByte(s, '<'); start >= 0; start = strings.IndexByte(s, '<') {
		end := strings.IndexByte(s[start:], '>')
		if end < 0 {
			break
		}
		s = s[:start] + s[start+end+1:]
	}
	return strings.Join(strings.Fields(s), " ")
}

// truncateStr 截断（日志/错误用）。
func truncateStr(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
