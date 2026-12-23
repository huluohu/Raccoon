package engine

// douyin_test.go：抖音引擎的路由与错误映射。
// 解析逻辑本体在 internal/resolve（对真实 fixture 测）；这里只锁三件事：
//   1. 抖音页面入口路由到 DouyinEngine（不再裸奔 yt-dlp）；
//   2. 不支持的抖音形态（用户页/直播页）回退 yt-dlp（判不准回退原则）；
//   3. resolve 的错误分类如实映射为 EngineError，不得谎报。

import (
	"errors"
	"strings"
	"testing"

	"github.com/huluohu/raccoon/internal/resolve"
)

func TestEngineFor_Douyin(t *testing.T) {
	s := &Set{
		YTDLP:     NewYTDLP("yt-dlp", "ffmpeg"),
		GalleryDL: NewGalleryDL("gallery-dl"),
		Douyin:    NewDouyinEngine(NewYTDLP("yt-dlp", "ffmpeg")),
	}
	cases := []struct {
		url    string
		douyin bool // 期望走抖音引擎
	}{
		{"https://v.douyin.com/JPa1xhq/", true},
		{"https://www.douyin.com/video/6961737553342991651", true},
		{"https://www.iesdouyin.com/share/video/6961737553342991651/", true},
		// 用户页/直播页/合集页：本版不支持的形态回退 yt-dlp（旧行为兜底）
		{"https://www.douyin.com/user/MS4wLjABAAAA", false},
		{"https://live.douyin.com/123456", false},
	}
	for _, c := range cases {
		got := s.EngineFor(c.url)
		if c.douyin {
			if got != Engine(s.Douyin) {
				t.Errorf("EngineFor(%q) 应走抖音引擎，实际 %T", c.url, got)
			}
		} else if got != Engine(s.YTDLP) {
			t.Errorf("EngineFor(%q) 应回退 yt-dlp，实际 %T", c.url, got)
		}
	}
}

// Douyin 为 nil（理论上不发生）时不得 panic，回退 yt-dlp。
func TestEngineFor_DouyinNilSafe(t *testing.T) {
	s := &Set{YTDLP: NewYTDLP("yt-dlp", "ffmpeg")}
	if got := s.EngineFor("https://www.douyin.com/video/1"); got != Engine(s.YTDLP) {
		t.Errorf("Douyin 为 nil 应回退 yt-dlp，实际 %T", got)
	}
}

// resolve 错误分类 → EngineError：每句用户可见文案都必须如实。
func TestDouyinResolveErrMapping(t *testing.T) {
	cases := []struct {
		err      error
		code     string
		contains string
	}{
		{resolve.ErrNotFound, "NOT_FOUND", "已失效"},
		{resolve.ErrRiskControl, "UPSTREAM_BROKEN", "风控"},
		{resolve.ErrUnsupported, "NOT_SUPPORTED", "暂不支持"},
		{resolve.ErrUpstream, "UPSTREAM_BROKEN", "上游"},
		{resolve.ErrNotDouyin, "NOT_FOUND", "抖音"},
	}
	for _, c := range cases {
		got := douyinEngineErr(c.err)
		var ee *EngineError
		if !errors.As(got, &ee) {
			t.Fatalf("%v 应映射为 EngineError，实际 %T", c.err, got)
		}
		if ee.Code != c.code {
			t.Errorf("%v → code = %s，期望 %s", c.err, ee.Code, c.code)
		}
		if !strings.Contains(ee.Message, c.contains) {
			t.Errorf("%v → 文案 %q 缺关键词 %q", c.err, ee.Message, c.contains)
		}
	}
}

// Resolve 成功路径的字段透传（解析层已对真实 fixture 测过，这里只验适配）。
func TestDouyinEngineResolveAdapter(t *testing.T) {
	// 造一个最小上游：走 resolve 包的可注入基址不在 engine 包内——
	// 此处直接构造 Resolution 验证适配层字段映射，网络行为归 resolve 测。
	res := &resolve.Resolution{
		Platform: "douyin", VideoID: "42", Title: "标题", Uploader: "UP",
		Thumbnail: "https://p.douyinpic.com/c.jpg", Duration: 30,
		MediaURL: "https://aweme.snssdk.com/aweme/v1/play/?video_id=x", AiredAt: 1700000000,
	}
	got := douyinToResolveResult(res)
	if got.Title != "标题" || got.Uploader != "UP" || got.Duration != 30 || got.Platform != "douyin" {
		t.Errorf("字段映射不符: %+v", got)
	}
	if len(got.Formats) == 0 {
		t.Error("应有画质档位")
	}
}
