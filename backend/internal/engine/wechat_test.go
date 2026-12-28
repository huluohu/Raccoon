package engine

// wechat_test.go：微信视频号引擎的路由与行为。
// 分享链接元数据解析本体在 internal/resolve（真实 fixture 锁定）。

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/huluohu/raccoon/internal/resolve"
)

func TestIsWeChatChannelsURL(t *testing.T) {
	cases := []struct {
		url  string
		want bool
	}{
		{"https://weixin.qq.com/sph/AjVwphyfDH", true},
		{"https://channels.weixin.qq.com/finder-preview/pages/sph?id=AjVwphyfDH", true},
		{"https://finder.video.qq.com/251/20304/stodownload?encfilekey=x", true},
		{"https://v.qq.com/x/page/abc.html", false},
	}
	for _, c := range cases {
		if got := IsWeChatChannelsURL(c.url); got != c.want {
			t.Errorf("IsWeChatChannelsURL(%s)=%v want %v", c.url, got, c.want)
		}
	}
}

func TestWeChatEngine_PlatformGuess(t *testing.T) {
	if p := PlatformGuess("https://weixin.qq.com/sph/AbCdEf"); p != "wechat" {
		t.Errorf("分享链接应识别为 wechat 平台，实得 %q", p)
	}
}

func TestWeChatEngine_ResolveDirectFinderLink(t *testing.T) {
	eng := NewWeChatEngine(nil)
	res, err := eng.Resolve(context.Background(),
		"https://finder.video.qq.com/251/20304/stodownload?encfilekey=abc", ResolveOpts{})
	if err != nil {
		t.Fatalf("直链解析不应报错: %v", err)
	}
	if res.Platform != "wechat" || len(res.Formats) == 0 {
		t.Fatalf("直链结果不符: %+v", res)
	}
}

// 分享链接走 finder-preview 真实元数据：字段映射锁定（网络层在 resolve 包测）。
func TestWeChatEngine_ResolveShareLinkMetadata(t *testing.T) {
	out := wechatShareToResolveResult(&resolve.Resolution{
		Platform:  "wechat",
		VideoID:   "AjVwphyfDH",
		Title:     "韩立又打猴子了 都在演戏，你那么认真干嘛。",
		Uploader:  "雾里小妖怪",
		Thumbnail: "https://finder.video.qq.com/251/20304/stodownload?encfilekey=cover",
		AiredAt:   1797960052,
	})
	if out.Platform != "wechat" || out.Title == "" || out.Uploader != "雾里小妖怪" {
		t.Fatalf("字段映射错: %+v", out)
	}
	if out.AiredAt != 1797960052 || out.VideoID != "AjVwphyfDH" {
		t.Errorf("AiredAt/VideoID 映射错: %+v", out)
	}
	if len(out.Formats) != 1 || !strings.Contains(out.Formats[0].Note, "视频直链") {
		t.Fatalf("Formats 应如实标注需直链下载: %+v", out.Formats)
	}
}

// 分享链接 Download：Web 面无流（2026-12-23 实测），如实指引直链路径。
func TestWeChatEngine_DownloadShareLinkHonest(t *testing.T) {
	eng := NewWeChatEngine(NewYTDLP("yt-dlp", "ffmpeg"))
	_, err := eng.Download(context.Background(), "https://weixin.qq.com/sph/AbCdEf", DownloadOpts{}, nil)
	var ee *EngineError
	if !errors.As(err, &ee) {
		t.Fatalf("应返回 EngineError，实际 %v", err)
	}
	if ee.Code != "NOT_SUPPORTED" {
		t.Fatalf("code = %s，want NOT_SUPPORTED", ee.Code)
	}
	if !strings.Contains(ee.Message, "finder.video.qq.com") {
		t.Errorf("错误应指引直链提交路径: %s", ee.Message)
	}
}

// 非分享、非直链的微信链接：如实告知仅支持的两类入口。
func TestWeChatEngine_ResolveUnknownWeixinURL(t *testing.T) {
	eng := NewWeChatEngine(nil)
	_, err := eng.Resolve(context.Background(), "https://channels.weixin.qq.com/profile/x", ResolveOpts{})
	if err == nil {
		t.Fatal("不支持的微信链接应如实报错")
	}
	if !strings.Contains(err.Error(), "finder.video.qq.com") {
		t.Errorf("错误应包含两类支持入口的指引: %v", err)
	}
}
