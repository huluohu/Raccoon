package engine

// wechat.go：微信视频号解析与下载支持。
//
// 能力边界（2026-12-23/28 两轮实测，含用户真实分享链接验证）：
//   - 分享链接（weixin.qq.com/sph/…）：finder-preview Web 面只提供元数据
//     （generalToken 空串免登录），不提供视频流——见 resolve/wechat_channels.go。
//   - 视频流的唯一真实来源：微信客户端播放时产生的 finder.video.qq.com 直链，
//     用户复制后直接提交下载（引擎直链路径）。
//   - 历史的「元宝桥接」接口（yuanbao.tencent.com/api/agent/wechat_video/resolve）
//     实测 404——最初实现是臆造的，自上线起从未走通，2026-12-28 连同
//     「平台账号」页的元宝 Cookie 入口一并彻底移除：接口不存在，
//     引导用户配置一个无处消费的凭据是在浪费用户时间。
//   - 微信把视频号的流锁在微信生态内（手机/PC 客户端/登录后的网页会话），
//     全自动分享链接下载需要微信登录态，属产品级立项（见记忆归档）。

import (
	"context"
	"os"
	"strings"

	"github.com/huluohu/raccoon/internal/resolve"
)

// WeChatEngine 微信视频号引擎。
type WeChatEngine struct {
	ytdlp *YTDLP // 复用 yt-dlp 的直链下载与进度解析能力
}

// NewWeChatEngine 构造微信视频号引擎。
func NewWeChatEngine(ytdlp *YTDLP) *WeChatEngine {
	return &WeChatEngine{ytdlp: ytdlp}
}

func (w *WeChatEngine) Name() string     { return "wechat" }
func (w *WeChatEngine) Available() error { return nil }
func (w *WeChatEngine) Version() string  { return "1.0.0" }

// IsWeChatChannelsURL 是否视频号相关链接（分享短链 / 预览页 / 媒体直链）。
func IsWeChatChannelsURL(rawURL string) bool {
	low := strings.ToLower(strings.TrimSpace(rawURL))
	return strings.Contains(low, "weixin.qq.com/sph/") ||
		strings.Contains(low, "channels.weixin.qq.com") ||
		strings.Contains(low, "finder.video.qq.com")
}

// Resolve 解析视频号链接。
func (w *WeChatEngine) Resolve(ctx context.Context, rawURL string, opts ResolveOpts) (*ResolveResult, error) {
	// 1. 已是解析出的媒体直链（finder.video.qq.com/…mp4），直接返回可下载结果
	if strings.Contains(rawURL, "finder.video.qq.com") || strings.HasSuffix(strings.Split(rawURL, "?")[0], ".mp4") {
		return &ResolveResult{
			Title:      "视频号直链内容",
			Platform:   "wechat",
			IsPlaylist: false,
			Formats: []FormatInfo{
				{Quality: "best", Note: "原画直链"},
			},
		}, nil
	}

	// 2. 分享链接：finder-preview 真实元数据接口（generalToken 空串免登录；
	// 平台账号页配置的视频号凭据会以 Cookie 形态携带。2026-12-28 带真实
	// 登录态实测：get_feed_info 仍只返回元数据不出流——登录态改变的是
	// 凭据可用性与自有账号能力，不改变「分享链接无流」这一平台硬边界）
	if resolve.IsWeChatShareURL(rawURL) {
		res, err := resolve.ResolveWeChatChannelsWithCookie(ctx, rawURL,
			readCookieHeader(opts.Cookies), proxyClient(opts.Proxy))
		if err != nil {
			return nil, resolveEngineErr(err, "视频号")
		}
		return wechatShareToResolveResult(res), nil
	}

	// 3. 其它微信链接：如实告知能力边界
	return nil, &EngineError{
		Code: "NOT_FOUND",
		Message: "仅支持视频号分享链接（weixin.qq.com/sph/…，可预览标题/作者/封面）" +
			"或视频直链（finder.video.qq.com/…mp4，可直接下载）；" +
			"微信不对 Web 端提供视频号视频流",
	}
}

// readCookieHeader 读临时 Netscape cookie 文件内容，转为一行 Cookie 头
// （平台账号页配置的视频号凭据，分享链接元数据请求会携带）。
func readCookieHeader(path string) string {
	if path == "" {
		return ""
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var pairs []string
	for _, l := range strings.Split(string(raw), "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		parts := strings.Split(l, "\t")
		if len(parts) >= 7 {
			name := strings.TrimSpace(parts[5])
			val := strings.TrimSpace(parts[6])
			if name != "" {
				pairs = append(pairs, name+"="+val)
			}
		}
	}
	return strings.Join(pairs, "; ")
}

// wechatShareToResolveResult 分享链接元数据 → 引擎预览结果（如实标注无流）。
func wechatShareToResolveResult(res *resolve.Resolution) *ResolveResult {
	return &ResolveResult{
		Title:      res.Title,
		Thumbnail:  res.Thumbnail,
		Uploader:   res.Uploader,
		AiredAt:    res.AiredAt,
		VideoID:    res.VideoID,
		Platform:   "wechat",
		IsPlaylist: false,
		Formats: []FormatInfo{
			{Quality: "best", Note: "元数据预览；下载需从微信客户端复制视频直链提交"},
		},
	}
}

// Download 下载微信视频号内容。
func (w *WeChatEngine) Download(ctx context.Context, rawURL string, opts DownloadOpts, onProgress func(Progress)) ([]DownloadedFile, error) {
	// 视频流的唯一真实来源是微信客户端播放时的 finder.video.qq.com 直链；
	// 分享链接与其它微信页面不含流（微信不对 Web 端提供），如实指引。
	if !strings.Contains(rawURL, "finder.video.qq.com") && !strings.HasSuffix(strings.Split(rawURL, "?")[0], ".mp4") {
		return nil, &EngineError{
			Code: "NOT_SUPPORTED",
			Message: "微信不对 Web 端提供视频号视频流，分享链接仅能预览元数据（标题/作者/封面）；" +
				"请从微信客户端复制视频直链（finder.video.qq.com/…mp4）后重新提交下载",
		}
	}

	// 媒体直链下载：交由 yt-dlp（原生支持任何 direct HTTP MP4 视频流）
	if w.ytdlp != nil {
		optsClean := opts
		optsClean.Cookies = "" // 直链不需要也不应携带任何站点凭据
		// finder CDN 的 URL 当 generic title 是脏名（direct_name.go 教训），用固定标题+URL 指纹命名
		optsClean.NameTmpl = directNameTmpl("微信视频号内容", urlSlug(rawURL))
		optsClean.WriteInfoJSON = false
		return w.ytdlp.Download(ctx, rawURL, optsClean, onProgress)
	}

	return nil, &EngineError{Code: "ENGINE_UNAVAILABLE", Message: "底层下载器不可用"}
}
