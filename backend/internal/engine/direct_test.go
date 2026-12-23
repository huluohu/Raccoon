package engine

// direct_test.go：直链媒体 URL 的显式支持。
//
// 「直链」= URL 本身就指向媒体文件（.mp4/.m3u8/…），不需要平台解析器，
// yt-dlp 的 generic extractor 即可下载。此前它「能用」纯属 generic 兜底的
// 副产品，且有两处真实的坑：
//   1. 挂在图站域名下的直链（i.redd.it/xxx.mp4、小红书 CDN 的 mp4）会被
//      EngineFor 按域名误路由到 gallery-dl，直接失败；
//   2. 徽章落成「通用网页」，用户不知道直链是被支持的。
// 显式识别它：路由不误伤 + 平台标识「direct」。

import "testing"

func TestIsDirectMediaURL(t *testing.T) {
	cases := []struct {
		url  string
		want bool
	}{
		{"https://cdn.example.com/video.mp4", true},
		{"https://cdn.example.com/video.mp4?token=abc&x=1", true}, // query 不影响
		{"https://cdn.example.com/live/stream.m3u8", true},
		{"https://cdn.example.com/v/audio.m4a", true},
		{"https://cdn.example.com/VIDEO.MP4", true}, // 大小写
		{"https://cdn.example.com/v/da.mp4#t=10", true},
		{"https://example.com/page", false},
		{"https://example.com/watch/v.mp4.html", false}, // .mp4 不是结尾
		{"https://example.com/a.b/c", false},
		{"https://www.youtube.com/watch?v=abc", false},
		{"https://www.bilibili.com/video/BV1xx", false},
		{"magnet:?xt=urn:btih:abc", false},
		{"", false},
	}
	for _, c := range cases {
		if got := IsDirectMediaURL(c.url); got != c.want {
			t.Errorf("IsDirectMediaURL(%q) = %v，期望 %v", c.url, got, c.want)
		}
	}
}

// 直链挂在图站域名下也必须走 yt-dlp：gallery-dl 对视频文件没有 extractor。
func TestEngineFor_直链不误入图站(t *testing.T) {
	s := &Set{
		YTDLP:     NewYTDLP("yt-dlp", "ffmpeg"),
		GalleryDL: NewGalleryDL("gallery-dl"),
	}
	cases := []struct {
		url   string
		ytdlp bool // 期望走 yt-dlp
	}{
		{"https://i.redd.it/abc123.mp4", true},
		{"https://sns-img.qhexpress.com/x.m3u8", true},
		{"https://cdn.xiaohongshu.com/video/1.mp4", true},
		{"https://www.reddit.com/r/golang/", false}, // 图集页仍归 gallery-dl
	}
	for _, c := range cases {
		got := s.EngineFor(c.url)
		if c.ytdlp {
			if got != Engine(s.YTDLP) {
				t.Errorf("EngineFor(%q) 应走 yt-dlp，实际 %T", c.url, got)
			}
		} else if got != Engine(s.GalleryDL) {
			t.Errorf("EngineFor(%q) 应走 gallery-dl，实际 %T", c.url, got)
		}
	}
}

// 平台标识：直链 → "direct"；页面 URL 不受影响。
func TestPlatformGuess_直链(t *testing.T) {
	if got := PlatformGuess("https://cdn.example.com/v/a.mp4?x=1"); got != "direct" {
		t.Errorf("PlatformGuess(直链) = %q，期望 direct", got)
	}
	if got := PlatformGuess("https://www.youtube.com/watch?v=abc"); got != "youtube" {
		t.Errorf("PlatformGuess(页面) = %q，期望 youtube", got)
	}
}
