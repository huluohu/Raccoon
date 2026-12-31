package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/huluohu/raccoon/internal/resolve"
)

type fakeFallback struct {
	loggedIn   bool
	files      []TelegramPostFile
	err        error
	called     bool
	progressFn func(progress func(downloaded, total int64)) // 非空时在 DownloadPost 里回调进度
}

func (f *fakeFallback) LoggedIn() bool { return f.loggedIn }
func (f *fakeFallback) DownloadPost(ctx context.Context, channel string, postID int, destDir string,
	nameFor func(title string, index int, ext string) string,
	progress func(downloaded, total int64)) ([]TelegramPostFile, error) {
	f.called = true
	if channel != "pppp1993" || postID != 37828 {
		return nil, errors.New("频道/帖子解析错")
	}
	if f.progressFn != nil {
		f.progressFn(progress)
	}
	// 命名规则：标题 + [channel_postid].ext
	if name := nameFor("标题", 0, ".mp4"); !strings.Contains(name, "[pppp1993_37828].mp4") {
		return nil, errors.New("命名不对: " + name)
	}
	return f.files, f.err
}

func TestTelegramFallbackNotLoggedInGuides(t *testing.T) {
	e := NewTelegramEngine(nil)
	e.SetFallback(&fakeFallback{loggedIn: false})
	res := e.downloadViaLogin(context.Background(), "https://t.me/pppp1993/37828", DownloadOpts{SaveDir: t.TempDir()}, nil)
	if res == nil || res.err == nil {
		t.Fatal("未登录应返回引导错误")
	}
	if !strings.Contains(res.err.Error(), "扫码登录") {
		t.Fatalf("错误应引导扫码登录: %v", res.err)
	}
}

func TestTelegramFallbackLoggedInDownloads(t *testing.T) {
	fb := &fakeFallback{loggedIn: true, files: []TelegramPostFile{{Path: "/dl/a.mp4", Size: 10, Title: "标题"}}}
	e := NewTelegramEngine(nil)
	e.SetFallback(fb)
	res := e.downloadViaLogin(context.Background(), "https://t.me/pppp1993/37828", DownloadOpts{SaveDir: t.TempDir()}, nil)
	if res == nil || res.err != nil || len(res.files) != 1 || res.files[0].Path != "/dl/a.mp4" {
		t.Fatalf("登录态回退应返回产物: %+v", res)
	}
	if !fb.called {
		t.Fatal("应调用回退下载")
	}
}

func TestTelegramFallbackNoFallbackNil(t *testing.T) {
	e := NewTelegramEngine(nil)
	if res := e.downloadViaLogin(context.Background(), "https://t.me/pppp1993/37828", DownloadOpts{}, nil); res != nil {
		t.Fatal("未装配回退应返回 nil（报原始公开页错误）")
	}
}

// 已登录：Resolve 与 Download 都直接走 MTProto，绝不请求公开页
// （1.0.53 实测根因：回退只写在 Download，worker 先调 Resolve 就终态了）。
func TestTelegramLoggedInSkipsPublicPage(t *testing.T) {
	publicCalled := false
	orig := resolveTelegram
	resolveTelegram = func(ctx context.Context, rawURL string, hc *http.Client) (*resolve.Resolution, error) {
		publicCalled = true
		return nil, errors.New("不该被调用")
	}
	defer func() { resolveTelegram = orig }()

	fb := &fakeFallback{loggedIn: true, files: []TelegramPostFile{{Path: "/dl/a.mp4", Size: 10, Title: "标题"}}}
	e := NewTelegramEngine(nil)
	e.SetFallback(fb)

	res, err := e.Resolve(context.Background(), "https://t.me/pppp1993/37828", ResolveOpts{})
	if err != nil || res == nil || res.Platform != "telegram" {
		t.Fatalf("已登录 Resolve 应直接给登录态结果: %+v err=%v", res, err)
	}
	files, err := e.Download(context.Background(), "https://t.me/pppp1993/37828", DownloadOpts{SaveDir: t.TempDir()}, nil)
	if err != nil || len(files) != 1 || files[0].Path != "/dl/a.mp4" {
		t.Fatalf("已登录 Download 应走 MTProto 落盘: %+v err=%v", files, err)
	}
	if publicCalled {
		t.Fatal("已登录路径不许请求公开页")
	}
	if !fb.called {
		t.Fatal("应调用 MTProto 回退下载")
	}
}

// 已登录但 MTProto 失败：报真实错误，不回退成公开页 NOT_SUPPORTED。
func TestTelegramLoggedInMTProtoErrorPassthrough(t *testing.T) {
	orig := resolveTelegram
	resolveTelegram = func(ctx context.Context, rawURL string, hc *http.Client) (*resolve.Resolution, error) {
		t.Fatal("已登录不许请求公开页")
		return nil, nil
	}
	defer func() { resolveTelegram = orig }()

	fb := &fakeFallback{loggedIn: true, err: errors.New("解析频道 @pppp1993 失败: CHANNEL_INVALID")}
	e := NewTelegramEngine(nil)
	e.SetFallback(fb)
	_, err := e.Download(context.Background(), "https://t.me/pppp1993/37828", DownloadOpts{SaveDir: t.TempDir()}, nil)
	var ee *EngineError
	if !errors.As(err, &ee) || ee.Code != "TELEGRAM_DOWNLOAD_FAILED" {
		t.Fatalf("应报 TELEGRAM_DOWNLOAD_FAILED: %v", err)
	}
	if !strings.Contains(ee.Message, "CHANNEL_INVALID") || strings.Contains(ee.Message, "NOT_SUPPORTED") {
		t.Fatalf("应透传 MTProto 真实错误: %s", ee.Message)
	}
}

// 未登录 + 公开页封禁：明确引导扫码登录（AUTH_REQUIRED），不报裸 NOT_SUPPORTED。
func TestTelegramNotLoggedInPublicBannedGuidesLogin(t *testing.T) {
	orig := resolveTelegram
	resolveTelegram = func(ctx context.Context, rawURL string, hc *http.Client) (*resolve.Resolution, error) {
		return nil, fmt.Errorf("%w：Telegram 网页端不展示该频道帖子", resolve.ErrUnsupported)
	}
	defer func() { resolveTelegram = orig }()

	e := NewTelegramEngine(nil)
	e.SetFallback(&fakeFallback{loggedIn: false})
	_, err := e.Resolve(context.Background(), "https://t.me/pppp1993/37828", ResolveOpts{})
	var ee *EngineError
	if !errors.As(err, &ee) || ee.Code != "AUTH_REQUIRED" || !strings.Contains(ee.Message, "扫码登录") {
		t.Fatalf("未登录封禁应引导扫码: %v", err)
	}
}

// 进度映射：回退下载报的字节/总大小要换成真实百分比透传给 worker，
// 不许恒报 -1——否则前端永远渲染「大小未知」的不确定动画进度条。
func TestTelegramFallbackProgressHasPercent(t *testing.T) {
	fb := &fakeFallback{
		loggedIn: true,
		progressFn: func(progress func(downloaded, total int64)) {
			progress(50, 100)
		},
	}
	e := NewTelegramEngine(nil)
	e.SetFallback(fb)
	var got []Progress
	_, err := e.Download(context.Background(), "https://t.me/pppp1993/37828", DownloadOpts{SaveDir: t.TempDir()},
		func(p Progress) { got = append(got, p) })
	if err != nil {
		t.Fatalf("下载不应报错: %v", err)
	}
	if len(got) == 0 {
		t.Fatal("应收到进度回调")
	}
	p := got[0]
	if p.Total != 100 {
		t.Fatalf("Total 应透传 100: %+v", p)
	}
	if p.Percent < 49.9 || p.Percent > 50.1 {
		t.Fatalf("Percent 应为真实百分比 50: %+v", p)
	}
}
