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
