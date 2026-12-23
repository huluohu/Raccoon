package engine

// mgtv_test.go：芒果TV 引擎的路由与适配。
// 解析逻辑本体在 internal/resolve（真实 fixture 锁定）；这里锁三件事：
//   1. 单集页路由到 MgtvEngine；
//   2. 系列页等不支持的形态回退 yt-dlp（不劫持）；
//   3. 解析结果 → ResolveResult 的字段与档位映射。

import (
	"testing"

	"github.com/huluohu/raccoon/internal/resolve"
)

func TestEngineFor_Mgtv(t *testing.T) {
	s := &Set{
		YTDLP: NewYTDLP("yt-dlp", "ffmpeg"),
		MGTV:  NewMgtvEngine(NewYTDLP("yt-dlp", "ffmpeg")),
	}
	cases := []struct {
		url  string
		mgtv bool
	}{
		{"https://www.mgtv.com/b/427837/15588271.html", true},
		{"https://w.mgtv.com/b/333652/7329822.html", true},
		// 系列页：IsMgtvURL 不收 → 回退 yt-dlp
		{"https://www.mgtv.com/s/3186780.html", false},
	}
	for _, c := range cases {
		got := s.EngineFor(c.url)
		if c.mgtv {
			if got != Engine(s.MGTV) {
				t.Errorf("EngineFor(%q) 应走芒果引擎，实际 %T", c.url, got)
			}
		} else if got != Engine(s.YTDLP) {
			t.Errorf("EngineFor(%q) 应回退 yt-dlp，实际 %T", c.url, got)
		}
	}
}

func TestEngineFor_MgtvNilSafe(t *testing.T) {
	s := &Set{YTDLP: NewYTDLP("yt-dlp", "ffmpeg")}
	if got := s.EngineFor("https://www.mgtv.com/b/1/2.html"); got != Engine(s.YTDLP) {
		t.Errorf("MGTV 为 nil 应回退 yt-dlp，实际 %T", got)
	}
}

func TestMgtvResolveAdapter(t *testing.T) {
	res := &resolve.Resolution{
		Platform: "mgtv", VideoID: "15588271", Title: "标题",
		Thumbnail: "http://2img.hitv.com/a.jpg", Duration: 4026,
		MediaURL:  "https://pcvideoaliyun.titan.mgtv.com/x.m3u8",
		Qualities: []string{"480P", "576P", "720P"},
	}
	got := mgtvToResolveResult(res)
	if got.Platform != "mgtv" || got.Title != "标题" || got.Duration != 4026 {
		t.Errorf("字段映射不符: %+v", got)
	}
	// 档位映射：3 档免费清晰度 → 3 个 Formats
	if len(got.Formats) != 3 {
		t.Fatalf("Formats = %d 档，期望 3", len(got.Formats))
	}
	if got.Formats[0].Quality != "480P" || got.Formats[2].Quality != "720P" {
		t.Errorf("档位名映射不符: %+v", got.Formats)
	}
}
