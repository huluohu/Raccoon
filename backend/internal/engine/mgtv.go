package engine

// mgtv.go：芒果TV 引擎——自研三步解析（internal/resolve，真实 fixture 锁定）
// + yt-dlp 的 m3u8 下载能力。免费内容免登录（tk2 自造 token，2026-12-23 实测）；
// 会员/DRM 档位拿不到就如实报错，不碰解密（红线）。

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"github.com/huluohu/raccoon/internal/resolve"
)

// MgtvEngine 芒果TV 引擎。
type MgtvEngine struct {
	ytdlp *YTDLP
}

// NewMgtvEngine 构造芒果TV 引擎。
func NewMgtvEngine(ytdlp *YTDLP) *MgtvEngine {
	return &MgtvEngine{ytdlp: ytdlp}
}

func (m *MgtvEngine) Name() string     { return "mgtv" }
func (m *MgtvEngine) Available() error { return nil }
func (m *MgtvEngine) Version() string  { return "1.0.0" }

// Resolve 解析芒果TV 单集元信息与免费最高档 m3u8。
func (m *MgtvEngine) Resolve(ctx context.Context, rawURL string, opts ResolveOpts) (*ResolveResult, error) {
	res, err := resolve.ResolveMgtv(ctx, rawURL, proxyClient(opts.Proxy))
	if err != nil {
		return nil, resolveEngineErr(err, "芒果TV")
	}
	return mgtvToResolveResult(res), nil
}

// Download 下载芒果TV 单集：m3u8 交给 yt-dlp（ffmpeg 合并），带站内 Referer。
func (m *MgtvEngine) Download(ctx context.Context, rawURL string, opts DownloadOpts, onProgress func(Progress)) ([]DownloadedFile, error) {
	if m.ytdlp == nil {
		return nil, &EngineError{Code: "ENGINE_UNAVAILABLE", Message: "底层下载器不可用"}
	}
	res, err := resolve.ResolveMgtv(ctx, rawURL, proxyClient(opts.HTTPProxy))
	if err != nil {
		return nil, resolveEngineErr(err, "芒果TV")
	}
	optsClean := opts
	optsClean.Cookies = "" // 下载走芒果自家 CDN，不携带任何站点凭据
	// 媒体 CDN 校验 Referer 必须是站内页（实测不带会被 403/风控）。
	optsClean.Referer = resolve.MgtvReferer
	// m3u8 直链的 generic title 同样不可靠（CDN 文件名），用解析出的标题命名。
	optsClean.NameTmpl = directNameTmpl(res.Title, res.VideoID)
	// generic 的 info.json 是脏数据，不写——NFO 走 resolver 干净元数据兜底。
	optsClean.WriteInfoJSON = false
	return m.ytdlp.Download(ctx, res.MediaURL, optsClean, onProgress)
}

// mgtvToResolveResult 解析结果 → 引擎预览结果（免费档位 → Formats）。
func mgtvToResolveResult(res *resolve.Resolution) *ResolveResult {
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

// resolveEngineErr resolve 错误分类 → EngineError（站点名嵌入文案）。
func resolveEngineErr(err error, site string) error {
	switch {
	case errors.Is(err, resolve.ErrNotFound):
		return &EngineError{Code: "NOT_FOUND", Message: site + "内容不存在或已失效（" + err.Error() + "）"}
	case errors.Is(err, resolve.ErrRiskControl):
		return &EngineError{Code: "UPSTREAM_BROKEN", Message: site + "风控拦截本次解析，请稍后重试"}
	case errors.Is(err, resolve.ErrUnsupported):
		return &EngineError{Code: "NOT_SUPPORTED", Message: err.Error()}
	case errors.Is(err, resolve.ErrUpstream):
		return &EngineError{Code: "UPSTREAM_BROKEN", Message: site + "解析上游异常：" + err.Error()}
	default:
		return &EngineError{Code: "ENGINE_ERROR", Message: err.Error()}
	}
}

// proxyClient 带可选代理的解析客户端（与抖音引擎同口径）。
func proxyClient(proxy string) *http.Client {
	transport := &http.Transport{}
	if proxy != "" {
		if pu, err := url.Parse(proxy); err == nil {
			transport.Proxy = http.ProxyURL(pu)
		}
	}
	return &http.Client{Transport: transport, Timeout: resolve.RequestTimeout}
}
