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
	"strconv"
	"strings"

	"github.com/huluohu/raccoon/internal/resolve"
)

// TelegramUserFallback 登录态 MTProto 回退下载（internal/tguser 实现，
// server 注入；nil = 未装配，只走公开页）。
type TelegramUserFallback interface {
	LoggedIn() bool
	DownloadPost(ctx context.Context, channel string, postID int, destDir string,
		nameFor func(title string, index int, ext string) string,
		progress func(downloaded int64)) ([]TelegramPostFile, error)
}

// TelegramPostFile 回退下载产物（与 tguser.PostMedia 同形，避免 engine 反向依赖）。
type TelegramPostFile struct {
	Path  string
	Size  int64
	Title string
}

// TelegramEngine Telegram 频道帖子引擎。
type TelegramEngine struct {
	ytdlp    *YTDLP // 复用直链下载与进度解析能力
	fallback TelegramUserFallback
}

// SetFallback 注入登录态回退下载器（server 装配时调用）。
func (t *TelegramEngine) SetFallback(f TelegramUserFallback) { t.fallback = f }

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
		// 公开页拿不到（频道被网页端封禁展示/私有等）：已扫码登录则
		// 自动改走 MTProto 登录会话；未登录给明确引导，不再只报封禁。
		if fbErr := t.downloadViaLogin(ctx, rawURL, opts, onProgress); fbErr != nil {
			return fbErr.files, fbErr.err
		}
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

type fallbackResult struct {
	files []DownloadedFile
	err   error
}

// downloadViaLogin 公开页失败后的登录态回退。返回 nil 表示不适用回退
// （未装配/链接形态不对），调用方报原始公开页错误。
func (t *TelegramEngine) downloadViaLogin(ctx context.Context, rawURL string, opts DownloadOpts, onProgress func(Progress)) *fallbackResult {
	if t.fallback == nil {
		return nil
	}
	channel, postIDStr, ok := resolve.TelegramPostParts(rawURL)
	if !ok {
		return nil
	}
	if !t.fallback.LoggedIn() {
		return &fallbackResult{err: &EngineError{
			Code:    "NOT_SUPPORTED",
			Message: "Telegram 网页端不展示该频道帖子，公开页无法解析媒体；请到「连接」页扫码登录 Telegram 账号后重试，登录态可下载这类帖子",
		}}
	}
	postID, err := strconv.Atoi(postIDStr)
	if err != nil {
		return nil
	}
	nameFor := func(title string, index int, ext string) string {
		id := channel + "_" + postIDStr
		if index > 0 {
			id = fmt.Sprintf("%s_%d", id, index+1)
		}
		return strings.Replace(directNameTmpl(title, id), ".%(ext)s", ext, 1)
	}
	progress := func(downloaded int64) {
		if onProgress != nil {
			onProgress(Progress{Percent: -1, Downloaded: downloaded})
		}
	}
	got, err := t.fallback.DownloadPost(ctx, channel, postID, opts.SaveDir, nameFor, progress)
	if err != nil {
		return &fallbackResult{err: &EngineError{Code: "NOT_SUPPORTED", Message: err.Error()}}
	}
	files := make([]DownloadedFile, 0, len(got))
	for _, f := range got {
		files = append(files, DownloadedFile{Path: f.Path, Size: f.Size})
	}
	return &fallbackResult{files: files}
}
