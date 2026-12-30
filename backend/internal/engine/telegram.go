package engine

// telegram.go：Telegram 频道帖子引擎——自研解析（internal/resolve，
// embed 公开页真实 fixture 锁定）+ yt-dlp 直链下载。
// 为什么自研：t.me 帖子页是 JS 空壳，yt-dlp generic 抓不到媒体且
// 退出 0 无产物（NO_OUTPUT，2026-12-30 线上实测 pppp1993/37828）；
// embed 页服务端渲染、含 telesco.pe 媒体直链，无需任何凭据。

import (
	"context"
	"errors"
	"fmt"

	"github.com/huluohu/raccoon/internal/resolve"
)

// TelegramEngine Telegram 频道帖子引擎。
type TelegramEngine struct {
	ytdlp *YTDLP // 复用直链下载与进度解析能力
}

// NewTelegramEngine 构造 Telegram 引擎。
func NewTelegramEngine(ytdlp *YTDLP) *TelegramEngine {
	return &TelegramEngine{ytdlp: ytdlp}
}

func (t *TelegramEngine) Name() string     { return "telegram" }
func (t *TelegramEngine) Available() error { return nil }
func (t *TelegramEngine) Version() string  { return "1.0.0" }

// Resolve 解析帖子元信息与媒体直链。
func (t *TelegramEngine) Resolve(ctx context.Context, rawURL string, opts ResolveOpts) (*ResolveResult, error) {
	res, err := resolve.ResolveTelegram(ctx, rawURL, proxyClient(opts.Proxy))
	if err != nil {
		return nil, telegramEngineErr(err)
	}
	return telegramToResolveResult(res), nil
}

// Download 解析出媒体直链后逐个交给 yt-dlp 下载（组图/多视频全下）。
func (t *TelegramEngine) Download(ctx context.Context, rawURL string, opts DownloadOpts, onProgress func(Progress)) ([]DownloadedFile, error) {
	if t.ytdlp == nil {
		return nil, &EngineError{Code: "ENGINE_UNAVAILABLE", Message: "底层下载器不可用"}
	}
	res, err := resolve.ResolveTelegram(ctx, rawURL, proxyClient(opts.HTTPProxy))
	if err != nil {
		return nil, telegramEngineErr(err)
	}
	media := res.MediaURLs
	if len(media) == 0 {
		media = []string{res.MediaURL}
	}
	var files []DownloadedFile
	for i, u := range media {
		optsClean := opts
		optsClean.Cookies = "" // telesco.pe CDN 不需要也不该收到任何站点凭据
		id := res.VideoID
		if len(media) > 1 {
			id = fmt.Sprintf("%s_%d", res.VideoID, i+1)
		}
		optsClean.NameTmpl = directNameTmpl(res.Title, id)
		optsClean.WriteInfoJSON = false
		got, err := t.ytdlp.Download(ctx, u, optsClean, onProgress)
		if err != nil {
			return files, err
		}
		files = append(files, got...)
	}
	return files, nil
}

func telegramToResolveResult(res *resolve.Resolution) *ResolveResult {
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
			{Quality: "best", Note: "Telegram 公开页媒体直链"},
		},
	}
}

// telegramEngineErr 解析层错误分类 → 用户可见的 EngineError（每句都如实）。
func telegramEngineErr(err error) error {
	switch {
	case errors.Is(err, resolve.ErrNotFound):
		return &EngineError{Code: "NOT_FOUND", Message: errText(err)}
	case errors.Is(err, resolve.ErrUnsupported):
		return &EngineError{Code: "NOT_SUPPORTED", Message: errText(err)}
	case errors.Is(err, resolve.ErrUpstream):
		return &EngineError{Code: "UPSTREAM_BROKEN", Message: "Telegram 解析上游异常：" + errText(err)}
	case errors.Is(err, resolve.ErrNotTelegram):
		return &EngineError{Code: "NOT_FOUND", Message: "该链接不是可解析的 Telegram 频道帖子"}
	default:
		return &EngineError{Code: "ENGINE_ERROR", Message: errText(err)}
	}
}
