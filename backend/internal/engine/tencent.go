package engine

// tencent.go：腾讯视频引擎——自研解析（internal/resolve，真实 fixture 锁定）
// + yt-dlp 的 m3u8 下载能力。免费内容免登录（getvinfo + 自造 ckey，2026-12-23
// 线上实测 code=0.0）；带 drm 的档位在解析层已剔除，VIP 专享不冒充能下（红线）。
// 为什么不直接走 yt-dlp 的 VQQ extractor：它能下但标题永远是脏的
// "vqq-video video #<vid>"（页面 og/pinia 对匿名请求都不给），文件名与 NFO 全脏。

import (
	"context"

	"github.com/huluohu/raccoon/internal/resolve"
)

// TencentEngine 腾讯视频引擎。
type TencentEngine struct {
	ytdlp *YTDLP
}

// NewTencentEngine 构造腾讯视频引擎。
func NewTencentEngine(ytdlp *YTDLP) *TencentEngine {
	return &TencentEngine{ytdlp: ytdlp}
}

func (t *TencentEngine) Name() string     { return "tencent" }
func (t *TencentEngine) Available() error { return nil }
func (t *TencentEngine) Version() string  { return "1.0.0" }

// Resolve 解析腾讯视频单集元信息与免费档 m3u8。
func (t *TencentEngine) Resolve(ctx context.Context, rawURL string, opts ResolveOpts) (*ResolveResult, error) {
	res, err := resolve.ResolveQQVideo(ctx, rawURL, proxyClient(opts.Proxy))
	if err != nil {
		return nil, resolveEngineErr(err, "腾讯视频")
	}
	return tencentToResolveResult(res), nil
}

// Download 下载腾讯视频单集：m3u8 交给 yt-dlp（ffmpeg 合并），带站内 Referer。
func (t *TencentEngine) Download(ctx context.Context, rawURL string, opts DownloadOpts, onProgress func(Progress)) ([]DownloadedFile, error) {
	if t.ytdlp == nil {
		return nil, &EngineError{Code: "ENGINE_UNAVAILABLE", Message: "底层下载器不可用"}
	}
	res, err := resolve.ResolveQQVideo(ctx, rawURL, proxyClient(opts.HTTPProxy))
	if err != nil {
		return nil, resolveEngineErr(err, "腾讯视频")
	}
	optsClean := opts
	optsClean.Cookies = "" // 下载走腾讯自家 CDN，不携带任何站点凭据
	// 媒体 CDN 校验站内 Referer（同芒果口径）。
	optsClean.Referer = resolve.QQVideoReferer
	// 用解析出的真实标题命名（VQQ extractor 的 generic title 是脏名）。
	optsClean.NameTmpl = directNameTmpl(res.Title, res.VideoID)
	// extractor 路径的 info.json 标题是脏名派生数据，不写——NFO 走解析元数据兜底。
	optsClean.WriteInfoJSON = false
	return t.ytdlp.Download(ctx, res.MediaURL, optsClean, onProgress)
}

// tencentToResolveResult 解析结果 → 引擎预览结果（免费档位 → Formats）。
func tencentToResolveResult(res *resolve.Resolution) *ResolveResult {
	out := &ResolveResult{
		Title:       res.Title,
		Thumbnail:   res.Thumbnail,
		Uploader:    res.Uploader,
		Duration:    res.Duration,
		Platform:    res.Platform,
		IsPlaylist:  false,
		Description: res.Description,
		AiredAt:     res.AiredAt,
		VideoID:     res.VideoID,
	}
	for _, q := range res.Qualities {
		out.Formats = append(out.Formats, FormatInfo{Quality: q, Note: "免费档"})
	}
	if len(out.Formats) == 0 {
		out.Formats = []FormatInfo{{Quality: "best", Note: "免费直链"}}
	}
	return out
}
