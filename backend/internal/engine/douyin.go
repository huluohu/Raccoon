package engine

// douyin.go：抖音引擎——自研解析（internal/resolve，真实 fixture 锁定）+
// yt-dlp 直链下载。为什么自研：yt-dlp 的抖音 extractor 需要新鲜 Cookie/签名，
// 而分享页 _ROUTER_DATA 无需任何凭据（2026-12-23 线上实测）。
// 下载直接交给 yt-dlp 的 generic 下载器：无水印直链是 302 到 CDN 的 mp4，
// 不需要任何站点 extractor 能力，也不携带任何 Cookie（防凭据外洒）。

import (
	"context"
	"errors"

	"github.com/huluohu/raccoon/internal/resolve"
)

// DouyinEngine 抖音引擎。
type DouyinEngine struct {
	ytdlp *YTDLP // 复用直链下载与进度解析能力
}

// NewDouyinEngine 构造抖音引擎。
func NewDouyinEngine(ytdlp *YTDLP) *DouyinEngine {
	return &DouyinEngine{ytdlp: ytdlp}
}

func (d *DouyinEngine) Name() string     { return "douyin" }
func (d *DouyinEngine) Available() error { return nil }
func (d *DouyinEngine) Version() string  { return "1.0.0" }

// Resolve 解析抖音视频元信息与无水印直链。
func (d *DouyinEngine) Resolve(ctx context.Context, rawURL string, opts ResolveOpts) (*ResolveResult, error) {
	res, err := resolve.ResolveDouyin(ctx, rawURL, proxyClient(opts.Proxy))
	if err != nil {
		return nil, douyinEngineErr(err)
	}
	return douyinToResolveResult(res), nil
}

// Download 解析出无水印直链后交给 yt-dlp 下载（进度口径与直链任务一致）。
func (d *DouyinEngine) Download(ctx context.Context, rawURL string, opts DownloadOpts, onProgress func(Progress)) ([]DownloadedFile, error) {
	if d.ytdlp == nil {
		return nil, &EngineError{Code: "ENGINE_UNAVAILABLE", Message: "底层下载器不可用"}
	}
	res, err := resolve.ResolveDouyin(ctx, rawURL, proxyClient(opts.HTTPProxy))
	if err != nil {
		return nil, douyinEngineErr(err)
	}
	optsClean := opts
	optsClean.Cookies = "" // 抖音 CDN 不需要也不该收到任何站点凭据
	// 直链的 generic title 是 302 目标 CDN URL（脏名会让 info.json/媒体文件写盘失败，
	// 见 direct_name.go），改用我们解析出的干净标题 + 原生 ID。
	optsClean.NameTmpl = directNameTmpl(res.Title, res.VideoID)
	// generic 的 info.json 也是脏名派生数据，不写——NFO 走 resolver 干净元数据兜底。
	optsClean.WriteInfoJSON = false
	return d.ytdlp.Download(ctx, res.MediaURL, optsClean, onProgress)
}

// douyinToResolveResult 解析结果 → 引擎预览结果。
func douyinToResolveResult(res *resolve.Resolution) *ResolveResult {
	return &ResolveResult{
		Title:       res.Title,
		Thumbnail:   res.Thumbnail,
		Uploader:    res.Uploader,
		Duration:    res.Duration,
		Platform:    res.Platform,
		IsPlaylist:  false,
		Description: res.Description,
		AiredAt:     res.AiredAt,
		VideoID:     res.VideoID,
		Formats: []FormatInfo{
			{Quality: "best", Note: "无水印原画直链"},
		},
	}
}

// douyinEngineErr 解析层错误分类 → 用户可见的 EngineError（每句都如实）。
func douyinEngineErr(err error) error {
	var msg string
	switch {
	case errors.Is(err, resolve.ErrNotFound):
		return &EngineError{Code: "NOT_FOUND", Message: "抖音内容不存在或已失效（" + errText(err) + "）"}
	case errors.Is(err, resolve.ErrRiskControl):
		return &EngineError{Code: "UPSTREAM_BROKEN", Message: "抖音风控拦截本次解析，请稍后重试或降低提交频率"}
	case errors.Is(err, resolve.ErrUnsupported):
		return &EngineError{Code: "NOT_SUPPORTED", Message: errText(err)}
	case errors.Is(err, resolve.ErrUpstream):
		return &EngineError{Code: "UPSTREAM_BROKEN", Message: "抖音解析上游异常：" + errText(err)}
	case errors.Is(err, resolve.ErrNotDouyin):
		return &EngineError{Code: "NOT_FOUND", Message: "该链接不是可解析的抖音视频页"}
	default:
		msg = errText(err)
		return &EngineError{Code: "ENGINE_ERROR", Message: msg}
	}
}

func errText(err error) string { return err.Error() }
