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
		progress func(downloaded, total int64)) ([]TelegramPostFile, error)
}

// TelegramPostFile 回退下载产物（与 tguser.PostMedia 同形，避免 engine 反向依赖）。
type TelegramPostFile struct {
	Path  string
	Size  int64
	Title string
}

// resolveTelegram 公开页解析（测试可替换，断言已登录路径不碰公开页）。
var resolveTelegram = resolve.ResolveTelegram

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
//
// 路线（2026-12-31 定版，参考 SaveAny-Bot 的 userbot 机制）：已扫码登录时
// 消息链接直接走 MTProto 登录会话，根本不碰公开网页——公开页对被封禁展示/
// 私有频道必失败，先碰它只会把任务卡死在解析阶段（1.0.53 实测：回退写在
// Download 里，但 worker 先调 Resolve，解析失败任务直接终态，回退永远轮不到）。
// 未登录才走公开页；公开页拿不到时明确引导扫码登录。
func (t *TelegramEngine) Resolve(ctx context.Context, rawURL string, opts ResolveOpts) (*ResolveResult, error) {
	if t.fallback != nil && t.fallback.LoggedIn() {
		if channel, postID, ok := resolve.TelegramPostParts(rawURL); ok {
			return &ResolveResult{
				Title:    fmt.Sprintf("Telegram @%s #%s", channel, postID),
				Platform: "telegram",
				VideoID:  channel + "_" + postID,
				Formats:  []FormatInfo{{Quality: "best", Note: "Telegram 登录态（MTProto）下载"}},
			}, nil
		}
	}
	res, err := resolveTelegram(ctx, rawURL, proxyClient(opts.Proxy))
	if err != nil {
		return nil, t.publicErr(rawURL, err)
	}
	return telegramToResolveResult(res), nil
}

// publicErr 未登录时公开页失败的错误：封禁/私有类引导扫码登录，其余如实分类。
func (t *TelegramEngine) publicErr(rawURL string, err error) error {
	if errors.Is(err, resolve.ErrUnsupported) {
		if _, _, ok := resolve.TelegramPostParts(rawURL); ok {
			return &EngineError{
				Code:    "AUTH_REQUIRED",
				Message: "Telegram 网页端不展示该频道帖子，公开页无法解析媒体；请到「连接」页扫码登录 Telegram 账号后重试，登录后直接用账号会话下载这类帖子",
			}
		}
	}
	return telegramEngineErr(err)
}

// Download 解析出媒体直链后逐个交给 yt-dlp 下载（组图/多视频全下）。
func (t *TelegramEngine) Download(ctx context.Context, rawURL string, opts DownloadOpts, onProgress func(Progress)) ([]DownloadedFile, error) {
	// 已登录：直接 MTProto，不碰公开页；失败报 MTProto 真实错误，
	// 不回退成公开页 NOT_SUPPORTED 误导排障。
	if t.fallback != nil && t.fallback.LoggedIn() {
		if fb := t.downloadViaLogin(ctx, rawURL, opts, onProgress); fb != nil {
			return fb.files, fb.err
		}
	}
	if t.ytdlp == nil {
		return nil, &EngineError{Code: "ENGINE_UNAVAILABLE", Message: "底层下载器不可用"}
	}
	res, err := resolveTelegram(ctx, rawURL, proxyClient(opts.HTTPProxy))
	if err != nil {
		return nil, t.publicErr(rawURL, err)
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
			Code:    "AUTH_REQUIRED",
			Message: "Telegram 网页端不展示该频道帖子，公开页无法解析媒体；请到「连接」页扫码登录 Telegram 账号后重试，登录后直接用账号会话下载这类帖子",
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
	// 总大小与百分比如实上报：Telegram 元数据给真实大小，前端据此从
	// 「大小未知」的不确定动画切换成真实百分比进度条。
	progress := func(downloaded, total int64) {
		if onProgress == nil {
			return
		}
		pct := -1.0
		if total > 0 {
			pct = float64(downloaded) / float64(total) * 100
			if pct > 100 {
				pct = 100
			}
		}
		onProgress(Progress{Percent: pct, Downloaded: downloaded, Total: total})
	}
	got, err := t.fallback.DownloadPost(ctx, channel, postID, opts.SaveDir, nameFor, progress)
	if err != nil {
		return &fallbackResult{err: &EngineError{
			Code:    "TELEGRAM_DOWNLOAD_FAILED",
			Message: "已登录 Telegram 账号，登录态下载失败：" + err.Error(),
		}}
	}
	files := make([]DownloadedFile, 0, len(got))
	for _, f := range got {
		files = append(files, DownloadedFile{Path: f.Path, Size: f.Size})
	}
	return &fallbackResult{files: files}
}
