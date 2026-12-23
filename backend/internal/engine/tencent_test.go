package engine

// tencent_test.go：腾讯视频引擎的路由与适配。
// 解析逻辑本体在 internal/resolve（真实 fixture 锁定）；这里锁三件事：
//   1. 单集页路由到 TencentEngine；
//   2. 系列页等不支持的形态回退 yt-dlp（不劫持）；
//   3. 解析结果 → ResolveResult 的字段与档位映射。

import (
	"testing"

	"github.com/huluohu/raccoon/internal/resolve"
)

func TestEngineFor_Tencent(t *testing.T) {
	s := &Set{
		YTDLP:   NewYTDLP("yt-dlp", "ffmpeg"),
		Tencent: NewTencentEngine(NewYTDLP("yt-dlp", "ffmpeg")),
	}
	cases := []struct {
		url     string
		tencent bool
	}{
		{"https://v.qq.com/x/cover/mzc002000tqsinr/w41030yqiqq.html", true},
		{"https://v.qq.com/x/page/q326831cny0.html", true},
		// 系列页：IsQQVideoURL 不收 → 回退 yt-dlp
		{"https://v.qq.com/x/cover/mzc002000tqsinr.html", false},
		// 腾讯新闻不是视频页
		{"https://new.qq.com/omn/20261223/xxx.html", false},
		// 视频号归 wechat 引擎（wechat 为 nil 时回落 yt-dlp，也不该进 tencent）
		{"https://channels.weixin.qq.com/x/page/abc.html", false},
	}
	for _, c := range cases {
		got := s.EngineFor(c.url)
		isTencent := false
		if _, ok := got.(*TencentEngine); ok {
			isTencent = true
		}
		if isTencent != c.tencent {
			t.Errorf("EngineFor(%s) tencent=%v want %v", c.url, isTencent, c.tencent)
		}
	}
}

func TestEngineFor_TencentNilSafe(t *testing.T) {
	s := &Set{YTDLP: NewYTDLP("yt-dlp", "ffmpeg")}
	got := s.EngineFor("https://v.qq.com/x/page/abc.html")
	if _, ok := got.(*YTDLP); !ok {
		t.Fatalf("Tencent 未装配时应回退 yt-dlp，实得 %T", got)
	}
}

func TestTencentResolveAdapter(t *testing.T) {
	res := &resolve.Resolution{
		Platform:  "tencent",
		VideoID:   "w41030yqiqq",
		Title:     "第2期下：初舞台排位赛结束！谁能晋级二赛段",
		Duration:  6771,
		MediaURL:  "https://omexts.tc.qq.com/x/0265_xxx.ts.m3u8?ver=4",
		Qualities: []string{"480P", "720P"},
	}
	out := tencentToResolveResult(res)
	if out.Title != res.Title || out.Duration != 6771 || out.VideoID != "w41030yqiqq" {
		t.Fatalf("字段映射错: %+v", out)
	}
	if out.Platform != "tencent" {
		t.Errorf("Platform 错: %q", out.Platform)
	}
	if len(out.Formats) != 2 || out.Formats[0].Quality != "480P" || out.Formats[1].Quality != "720P" {
		t.Fatalf("档位映射错: %+v", out.Formats)
	}
	for _, f := range out.Formats {
		if f.Note != "免费档" {
			t.Errorf("档位 Note 应如实标免费档: %+v", f)
		}
	}
}
