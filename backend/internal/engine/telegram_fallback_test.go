package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type fakeFallback struct {
	loggedIn bool
	files    []TelegramPostFile
	err      error
	called   bool
}

func (f *fakeFallback) LoggedIn() bool { return f.loggedIn }
func (f *fakeFallback) DownloadPost(ctx context.Context, channel string, postID int, destDir string,
	nameFor func(title string, index int, ext string) string,
	progress func(downloaded int64)) ([]TelegramPostFile, error) {
	f.called = true
	if channel != "pppp1993" || postID != 37828 {
		return nil, errors.New("频道/帖子解析错")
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
