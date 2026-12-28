package resolve

// wechat_channels.go：微信视频号分享链接的元数据解析。
//
// 数据链路（2026-12-23 真浏览器实测，fixture 为线上真实响应）：
//   weixin.qq.com/sph/<id>（客户端"复制链接"短链，SPA 客户端跳转）
//   ≡ channels.weixin.qq.com/finder-preview/pages/sph?id=<id>
//   → POST /finder-preview/api/feed/get_feed_info
//     body: {"baseReq":{"generalToken":""},"shortUri":"<id>"}（generalToken 空串即可，无需登录）
//   → authorInfo.nickname / feedInfo.description(即文案标题) / coverUrl / createtime
//
// 边界（诚实，2026-12-23 枚举过 Web 面全部端点）：
//   - finder-preview Web 面只有 get_feed_info / get_userpage 两个接口，
//     **不提供视频流**（预览页只给二维码"扫码前往微信观看"）——这不是
//     我们缺能力，是微信不在 Web 暴露流。视频流的真实来源只有微信客户端
//     的 finder.video.qq.com 直链（用户抓包复制提交，引擎已有该路径）。
//   - 本解析器只解决"分享链接预览全失败"：给出真实标题/作者/封面/日期。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// weChatPreviewAPIBase 可注入的 API 基址（测试用替身站覆盖）。
var weChatPreviewAPIBase = "https://channels.weixin.qq.com/finder-preview/api"

// IsWeChatShareURL 是否视频号分享链接（短链或预览页直链）。
// finder.video.qq.com 直链不算分享链接（那是已解析的媒体流）。
func IsWeChatShareURL(rawURL string) bool {
	host := hostOfURL(rawURL)
	if host == "weixin.qq.com" {
		return strings.HasPrefix(strings.ToLower(urlOfPath(rawURL)), "/sph/")
	}
	if host == "channels.weixin.qq.com" {
		return strings.Contains(rawURL, "/finder-preview/pages/sph")
	}
	return false
}

// urlOfPath 提取 URL 路径（hostOfURL 只取主机名，这里要路径）。
func urlOfPath(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	return u.Path
}

// ParseWeChatShareID 从分享链接提取短码 id。
func ParseWeChatShareID(rawURL string) string {
	host := hostOfURL(rawURL)
	if host == "weixin.qq.com" {
		segs := strings.Split(strings.Trim(urlOfPath(rawURL), "/"), "/")
		if len(segs) == 2 && segs[0] == "sph" && segs[1] != "" {
			return segs[1]
		}
		return ""
	}
	if host == "channels.weixin.qq.com" {
		u, err := url.Parse(strings.TrimSpace(rawURL))
		if err != nil {
			return ""
		}
		return u.Query().Get("id")
	}
	return ""
}

// weChatFeedResp get_feed_info 真实响应结构（fixture: wechat_feed_info.json）。
type weChatFeedResp struct {
	ErrCode int    `json:"errCode"`
	ErrMsg  string `json:"errMsg"`
	Data    struct {
		AuthorInfo struct {
			Nickname string `json:"nickname"`
		} `json:"authorInfo"`
		FeedInfo struct {
			Description string `json:"description"` // 文案即标题
			CoverURL    string `json:"coverUrl"`
			CreateTime  int64  `json:"createtime"` // unix 秒
		} `json:"feedInfo"`
		ErrMsg struct {
			Type int `json:"type"`
		} `json:"errMsg"`
	} `json:"data"`
}

// ResolveWeChatChannels 解析视频号分享链接的元数据（标题/作者/封面/日期）。
// cookieHeader：可选的 channels.weixin.qq.com 登录态 Cookie（平台账号页配置的
// 凭据）。2026-12-28 实测：匿名（generalToken 空串）即可拿元数据；携带登录态
// Cookie 能否解锁更多能力（如视频流）尚未验证——凭据到达后第一时间实测，
// 不臆测。注意：无论是否携带，本接口都只给元数据，不给视频流。
func ResolveWeChatChannels(ctx context.Context, rawURL string, hc *http.Client) (*Resolution, error) {
	return resolveWeChatChannels(ctx, rawURL, hc, "")
}

// ResolveWeChatChannelsWithCookie 携带登录态 Cookie 的解析（引擎在有凭据时使用）。
func ResolveWeChatChannelsWithCookie(ctx context.Context, rawURL, cookieHeader string, hc *http.Client) (*Resolution, error) {
	return resolveWeChatChannels(ctx, rawURL, hc, cookieHeader)
}

func resolveWeChatChannels(ctx context.Context, rawURL string, hc *http.Client, cookieHeader string) (*Resolution, error) {
	id := ParseWeChatShareID(rawURL)
	if id == "" {
		return nil, fmt.Errorf("%w: 未能从链接提取视频号短码", ErrNotFound)
	}
	generalToken := ""
	for _, pair := range strings.Split(cookieHeader, "; ") {
		if kv := strings.SplitN(pair, "=", 2); len(kv) == 2 && kv[0] == "token" {
			generalToken = kv[1]
		}
	}
	payload, _ := json.Marshal(map[string]any{
		"baseReq":  map[string]any{"generalToken": generalToken},
		"shortUri": id,
	})
	endpoint := strings.TrimSuffix(weChatPreviewAPIBase, "/") + "/feed/get_feed_info?_pageUrl=" +
		url.QueryEscape("https://channels.weixin.qq.com/finder-preview/pages/sph")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUpstream, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120 Safari/537.36")
	req.Header.Set("Referer", "https://channels.weixin.qq.com/finder-preview/pages/sph")
	// 2026-12-23 实测：无 Origin 头会被权限校验拒绝（curl 复现：缺 Origin →
	// "permission verification failed"，带上即通），TLS 指纹反而不是门槛。
	req.Header.Set("Origin", "https://channels.weixin.qq.com")
	req.Header.Set("Accept", "application/json, text/plain, */*")
	if cookieHeader != "" {
		req.Header.Set("Cookie", cookieHeader)
	}
	if hc == nil {
		hc = &http.Client{Timeout: RequestTimeout}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUpstream, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUpstream, err)
	}
	var fr weChatFeedResp
	if err := json.Unmarshal(body, &fr); err != nil {
		return nil, fmt.Errorf("%w: 响应不可解析: %v", ErrUpstream, err)
	}
	if fr.ErrCode != 0 {
		msg := fr.ErrMsg
		if msg == "" {
			msg = fmt.Sprintf("errCode %d", fr.ErrCode)
		}
		// 实测无效链接/权限问题都是 errCode!=0 + errMsg 如实透传
		return nil, fmt.Errorf("%w: 微信视频号接口拒绝（%s）", ErrUpstream, msg)
	}
	desc := strings.TrimSpace(fr.Data.FeedInfo.Description)
	if desc == "" {
		desc = "视频号内容 " + id
	}
	return &Resolution{
		Platform:  "wechat",
		VideoID:   id,
		Title:     desc,
		Uploader:  fr.Data.AuthorInfo.Nickname,
		Thumbnail: fr.Data.FeedInfo.CoverURL,
		AiredAt:   fr.Data.FeedInfo.CreateTime,
	}, nil
}
