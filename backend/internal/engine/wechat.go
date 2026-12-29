package engine

// wechat.go：微信视频号解析与下载支持。
//
// 能力边界（2026-12-23/28 多轮实测与纠错，含用户真实分享链接验证）：
//   - 分享链接（weixin.qq.com/sph/…）元数据（标题/作者/封面）匿名可取
//     （generalToken 空串）——resolve/wechat_channels.go。
//   - 分享链接的**视频直链**靠腾讯元宝解析通道（resolve/wechat_yuanbao.go）：
//     元宝登录态 → get_parse_result 换临时凭据 → 预览接口带凭据重打 →
//     feedInfo 出 h264/h265 直链。元宝 Cookie 在「平台账号」页配置
//     （hy_user/hy_token，网页元宝复制一次即可），配置后粘贴分享链接直接下载。
//   - 历史教训存档：最初实现的元宝桥接端点路径（/api/agent/wechat_video/resolve）
//     是臆造的，404 后曾被整体定性为「概念不存在」而删除——错。概念真实存在
//     （开源 sph-download / ltaoo/wx_channels_download 同源机制），错的只是
//     那条路径。2026-12-28 从 sph-download 源码核对出真实端点并匿名实测钉死。
//   - 微信客户端播放产生的 finder.video.qq.com 直链可直接提交下载（引擎直链路径）。

import (
	"context"
	"errors"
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

	// 2. 分享链接：元数据匿名可取；配置了元宝登录态则进一步解析视频直链。
	if resolve.IsWeChatShareURL(rawURL) {
		res, err := resolve.ResolveWeChatChannels(ctx, rawURL, proxyClient(opts.Proxy))
		if err != nil {
			return nil, resolveEngineErr(err, "视频号")
		}
		out := wechatShareToResolveResult(res)
		if videoURL, yerr := wechatYuanbaoVideoURL(ctx, rawURL, opts.YuanbaoCookies, opts.Proxy); yerr == nil && videoURL != "" {
			// 元宝通路可用：直链就绪（Download 会重新解析拿新鲜临时 URL）。
			out.Formats = []FormatInfo{
				{Quality: "best", Note: "原画直链（元宝解析，链接时效短，下载时自动重新解析）"},
			}
		}
		return out, nil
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
//（元宝凭据临时文件由任务层 writeCookieFile 落盘，同格式）。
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

// wechatShareToResolveResult 分享链接元数据 → 引擎预览结果。
// 未配元宝登录态时如实说明下载需要哪把钥匙；配了则由调用方改写 Formats。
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
			{Quality: "best", Note: "元数据预览；配置腾讯元宝凭据后分享链接可直接下载"},
		},
	}
}

// wechatYuanbaoVideoURL 读元宝凭据临时文件并解析分享链接直链（无凭据返回空）。
func wechatYuanbaoVideoURL(ctx context.Context, rawURL, yuanbaoCookieFile, proxy string) (string, error) {
	cookie := readCookieHeader(yuanbaoCookieFile)
	if cookie == "" {
		return "", nil // 未配置元宝登录态：交由调用方走诚实指引
	}
	return resolve.ResolveWeChatVideoViaYuanbao(ctx, rawURL, cookie, proxyClient(proxy))
}

// Download 下载微信视频号内容。
func (w *WeChatEngine) Download(ctx context.Context, rawURL string, opts DownloadOpts, onProgress func(Progress)) ([]DownloadedFile, error) {
	isShare := resolve.IsWeChatShareURL(rawURL)
	isDirect := strings.Contains(rawURL, "finder.video.qq.com") || strings.HasSuffix(strings.Split(rawURL, "?")[0], ".mp4")
	if !isShare && !isDirect {
		return nil, &EngineError{
			Code:    "NOT_FOUND",
			Message: "仅支持视频号分享链接（weixin.qq.com/sph/…）或视频直链（finder.video.qq.com/…mp4）",
		}
	}

	// 媒体直链下载：交由 yt-dlp（原生支持任何 direct HTTP MP4 视频流）
	if w.ytdlp != nil && isDirect {
		optsClean := opts
		optsClean.Cookies = "" // 直链不需要也不应携带任何站点凭据
		// finder CDN 的 URL 当 generic title 是脏名（direct_name.go 教训），用固定标题+URL 指纹命名
		optsClean.NameTmpl = directNameTmpl("微信视频号内容", urlSlug(rawURL))
		optsClean.WriteInfoJSON = false
		return w.ytdlp.Download(ctx, rawURL, optsClean, onProgress)
	}

	// 分享链接下载：元宝解析通道（凭据中心配置腾讯元宝登录态后即可直下）
	if videoURL, err := wechatYuanbaoVideoURL(ctx, rawURL, opts.YuanbaoCookies, opts.HTTPProxy); err != nil {
		if errors.Is(err, resolve.YuanbaoAuthExpiredError) {
			return nil, &EngineError{
				Code: "CREDENTIAL_REQUIRED",
				Message: "视频号分享链接下载需要腾讯元宝登录态（当前缺失或已失效）；" +
					"到「平台账号」页配置元宝凭据后重试",
			}
		}
		return nil, &EngineError{Code: "RESOLVE_FAILED", Message: "视频号解析失败: " + err.Error()}
	} else if videoURL != "" {
		optsClean := opts
		optsClean.Cookies = "" // 元宝解析后的直链不再携带任何站点凭据
		// finder CDN 校验站内 Referer（缺了 403）
		optsClean.Referer = "https://channels.weixin.qq.com/"
		optsClean.WriteInfoJSON = false
		// 必须覆盖 worker 的通用模板：直链没有 title/id 元数据，%(title)s
		// 会展开成整条 URL 路径 → 「File name too long」→ 引擎退出码 1
		//（2026-12-29 真机复现）。用分享链接元数据做确定性命名。
		title := "微信视频号内容"
		if res, rerr := resolve.ResolveWeChatChannels(ctx, rawURL, proxyClient(opts.HTTPProxy)); rerr == nil && res.Title != "" {
			title = res.Title
		}
		optsClean.NameTmpl = directNameTmpl(title, urlSlug(rawURL))
		return w.ytdlp.Download(ctx, videoURL, optsClean, onProgress)
	}

	// 未配置元宝登录态：如实告知钥匙在哪
	return nil, &EngineError{
		Code: "CREDENTIAL_REQUIRED",
		Message: "视频号分享链接下载需要腾讯元宝登录态：到「平台账号」页添加「腾讯元宝」凭据" +
			"（网页版元宝登录后复制 Cookie，含 hy_user/hy_token），配置后分享链接可直接下载；" +
			"已有视频直链（finder.video.qq.com/…mp4）也可直接提交",
	}
}
