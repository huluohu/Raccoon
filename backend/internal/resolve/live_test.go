//go:build live

package resolve

// live_test.go：线上冒烟（go test -tags live -run TestLive -v）。
// 不进 CI：网络/风控都可能抖，只用于人工回归。线上改版时先跑这个，
// 拿到最新响应后更新 testdata/ 再改解析器。

import (
	"context"
	"strings"
	"testing"
)

func TestLiveDouyin(t *testing.T) {
	res, err := ResolveDouyin(context.Background(),
		"https://www.iesdouyin.com/share/video/6961737553342991651/", nil)
	if err != nil {
		t.Fatalf("线上解析失败: %v", err)
	}
	t.Logf("VideoID=%s Title=%q Uploader=%q Duration=%ds", res.VideoID, res.Title, res.Uploader, res.Duration)
	t.Logf("MediaURL=%s", res.MediaURL)
	if res.MediaURL == "" {
		t.Fatal("无水印直链为空")
	}
}

func TestLiveMgtv(t *testing.T) {
	res, err := ResolveMgtv(context.Background(),
		"https://www.mgtv.com/b/427837/15588271.html", nil)
	if err != nil {
		t.Fatalf("线上解析失败: %v", err)
	}
	t.Logf("VideoID=%s Title=%q Duration=%ds Qualities=%v", res.VideoID, res.Title, res.Duration, res.Qualities)
	if !strings.Contains(res.MediaURL, "mgtv.com") {
		t.Fatalf("MediaURL 异常: %s", res.MediaURL)
	}
}

func TestLiveWeChatChannels(t *testing.T) {
	// 真实分享链接（2026-12-23 用户提供）
	res, err := ResolveWeChatChannels(context.Background(),
		"https://weixin.qq.com/sph/AjVwphyfDH", nil)
	if err != nil {
		t.Fatalf("线上解析失败: %v", err)
	}
	t.Logf("VideoID=%s Title=%q Uploader=%q AiredAt=%d", res.VideoID, res.Title, res.Uploader, res.AiredAt)
	if res.Title == "" || res.Uploader == "" {
		t.Fatal("分享链接元数据不完整")
	}
	if res.MediaURL != "" {
		t.Fatal("Web 面无流接口，不应产出 MediaURL（诚实边界）")
	}
}

func TestLiveQQVideo(t *testing.T) {
	res, err := ResolveQQVideo(context.Background(),
		"https://v.qq.com/x/cover/mzc002000tqsinr/w41030yqiqq.html", nil)
	if err != nil {
		t.Fatalf("线上解析失败: %v", err)
	}
	t.Logf("VideoID=%s Title=%q Duration=%ds Qualities=%v", res.VideoID, res.Title, res.Duration, res.Qualities)
	t.Logf("MediaURL=%s", res.MediaURL)
	if res.Title == "" || res.Title == "vqq-video video #w41030yqiqq" {
		t.Fatalf("标题应为 API 真实值，实得 %q", res.Title)
	}
	if !strings.Contains(res.MediaURL, ".m3u8") {
		t.Fatalf("MediaURL 应为 HLS 清单: %s", res.MediaURL)
	}
}

func TestLiveTelegram(t *testing.T) {
	res, err := ResolveTelegram(context.Background(), "https://t.me/telegram/441", nil)
	if err != nil {
		t.Fatalf("线上解析失败: %v", err)
	}
	t.Logf("VideoID=%s Title=%q Uploader=%q Media=%v", res.VideoID, res.Title, res.Uploader, res.MediaURLs)
	// pppp1993 频道被网页端封禁展示：应如实报不支持并透传原文。
	_, err = ResolveTelegram(context.Background(), "https://t.me/pppp1993/37828", nil)
	t.Logf("pppp1993/37828 err=%v", err)
	if err == nil || !strings.Contains(err.Error(), "pornographic") {
		t.Fatalf("pppp1993 应报封禁原文，实际 %v", err)
	}
}
