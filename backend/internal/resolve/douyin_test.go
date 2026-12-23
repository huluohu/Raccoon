package resolve

// douyin_test.go：抖音解析器，全部断言对着**线上抓来的真实样本**（testdata/）。
//
// 数据链路（2026-12-23 实测验证）：
//   v.douyin.com/{code} --302--> www.iesdouyin.com/share/video/{aweme_id}/
//   分享页 HTML 内嵌 window._ROUTER_DATA（无签名、无 Cookie、移动 UA 即可）
//   item_list[0].video.play_addr.url_list[0] 是 /playwm/（带水印），
//   换成 /play/ 即无水印直链（实测 302 到 douyinvod.com 的 mp4）。
// 铁律：解析逻辑必须能吃下真实响应；线上改版时先重抓 fixture 再改解析。

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// fixtureServe 用真实抓取的分享页 HTML 起替身站，返回 (分享页基址, 短链基址)。
// 短链替身复刻线上行为：任何 code → 302 到分享页。
func fixtureServe(t *testing.T) (string, string) {
	t.Helper()
	raw, err := os.ReadFile("testdata/douyin_share_page.html")
	if err != nil {
		t.Fatalf("读 fixture: %v", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/share/video/6961737553342991651/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(raw)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	shortMux := http.NewServeMux()
	shortMux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		target := srv.URL + "/share/video/6961737553342991651/?region=CN&utm_source=copy_link"
		http.Redirect(w, r, target, http.StatusFound)
	})
	shortSrv := httptest.NewServer(shortMux)
	t.Cleanup(shortSrv.Close)
	return srv.URL, shortSrv.URL
}

func withDouyinBases(t *testing.T, shareBase, shortBase string) {
	t.Helper()
	oldShare, oldShort := douyinShareBase, douyinShortBase
	douyinShareBase, douyinShortBase = shareBase, shortBase
	t.Cleanup(func() { douyinShareBase, douyinShortBase = oldShare, oldShort })
}

func TestIsDouyinURL(t *testing.T) {
	cases := []struct {
		url  string
		want bool
	}{
		{"https://v.douyin.com/iRNBho6/", true},
		{"https://www.douyin.com/video/6961737553342991651", true},
		{"https://www.iesdouyin.com/share/video/6961737553342991651/", true},
		// 刻意不收的形态：用户页/直播页/无 ID 路径 → 回退 yt-dlp
		{"https://www.iesdouyin.com/share/user/MS4wLjABAAA", false},
		{"https://live.douyin.com/123456", false},
		{"https://www.douyin.com/discover", false},
		{"https://www.bilibili.com/video/BV1xx", false},
		{"https://douyinvod.com/x.mp4", false}, // CDN 不算页面入口
		{"", false},
	}
	for _, c := range cases {
		if got := IsDouyinURL(c.url); got != c.want {
			t.Errorf("IsDouyinURL(%q) = %v，期望 %v", c.url, got, c.want)
		}
	}
}

// 真实分享页 fixture → 完整 Resolution。
func TestResolveDouyinSharePage(t *testing.T) {
	shareBase, shortBase := fixtureServe(t)
	withDouyinBases(t, shareBase, shortBase)

	res, err := ResolveDouyin(context.Background(), "https://www.iesdouyin.com/share/video/6961737553342991651/", nil)
	if err != nil {
		t.Fatalf("ResolveDouyin: %v", err)
	}
	if res.VideoID != "6961737553342991651" {
		t.Errorf("VideoID = %q", res.VideoID)
	}
	if !strings.Contains(res.Title, "小小水手带你去远航") {
		t.Errorf("Title = %q", res.Title)
	}
	if res.Uploader != "杨超越" {
		t.Errorf("Uploader = %q", res.Uploader)
	}
	if res.Duration != 19 {
		t.Errorf("Duration = %d（19782 毫秒 → 19 秒）", res.Duration)
	}
	if res.AiredAt != 1620905839 {
		t.Errorf("AiredAt = %d", res.AiredAt)
	}
	if res.Thumbnail == "" || !strings.HasPrefix(res.Thumbnail, "https://") {
		t.Errorf("Thumbnail = %q", res.Thumbnail)
	}
	// 无水印：/playwm/ 必须被换成 /play/，query 原样保留
	if !strings.Contains(res.MediaURL, "/play/?video_id=v0300fg10000c2egtqtovkemgno0u7o0") {
		t.Errorf("MediaURL = %q（应为 /play/ 无水印直链）", res.MediaURL)
	}
	if strings.Contains(res.MediaURL, "playwm") {
		t.Errorf("MediaURL 仍带水印路径: %q", res.MediaURL)
	}
	if res.Platform != "douyin" {
		t.Errorf("Platform = %q", res.Platform)
	}
}

// 短链 → 302 → 分享页 全链路（JPa1xhq 为线上实测过的真实样例码）。
func TestResolveDouyinShortLink(t *testing.T) {
	shareBase, shortBase := fixtureServe(t)
	withDouyinBases(t, shareBase, shortBase)

	res, err := ResolveDouyin(context.Background(), "https://v.douyin.com/JPa1xhq/", nil)
	if err != nil {
		t.Fatalf("ResolveDouyin(短链): %v", err)
	}
	if res.VideoID != "6961737553342991651" {
		t.Errorf("短链解析 VideoID = %q", res.VideoID)
	}
}

// www.douyin.com/video/{id} 形态：直接提取 id，走分享页数据。
func TestResolveDouyinWebURL(t *testing.T) {
	shareBase, shortBase := fixtureServe(t)
	withDouyinBases(t, shareBase, shortBase)

	res, err := ResolveDouyin(context.Background(), "https://www.douyin.com/video/6961737553342991651", nil)
	if err != nil {
		t.Fatalf("ResolveDouyin(web): %v", err)
	}
	if res.VideoID != "6961737553342991651" {
		t.Errorf("VideoID = %q", res.VideoID)
	}
}

// 图集（images 非空）：明确不支持，不假装能下。
func TestResolveDouyinImageSetUnsupported(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<!DOCTYPE html><html><body><script>window._ROUTER_DATA = {"loaderData":{"video_(id)/page":{"videoInfoRes":{"item_list":[{"aweme_id":"1","desc":"图集","images":[{"url_list":["https://p3-sign.douyinpic.com/a.jpg"]}],"video":{}}]}}}}</script></body></html>`))
	}))
	defer srv.Close()
	withDouyinBases(t, srv.URL, srv.URL)

	_, err := ResolveDouyin(context.Background(), "https://www.douyin.com/video/1", nil)
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("图集应返回 ErrUnsupported，实际: %v", err)
	}
}

// 分享页无数据 → 链接失效，不得臆造结果。
func TestResolveDouyinNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<!DOCTYPE html><html><body><script>window._ROUTER_DATA = {"loaderData":{"video_(id)/page":{"videoInfoRes":{"item_list":[],"status_code":1000}}}}</script></body></html>`))
	}))
	defer srv.Close()
	withDouyinBases(t, srv.URL, srv.URL)

	_, err := ResolveDouyin(context.Background(), "https://www.douyin.com/video/999", nil)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("空 item_list 应返回 ErrNotFound，实际: %v", err)
	}
}

// 风控/改版页（无 _ROUTER_DATA）→ 如实报风控，不得崩溃或臆造。
func TestResolveDouyinRiskControl(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<!DOCTYPE html><html><body>Please wait...</body></html>"))
	}))
	defer srv.Close()
	withDouyinBases(t, srv.URL, srv.URL)

	_, err := ResolveDouyin(context.Background(), "https://www.douyin.com/video/1", nil)
	if !errors.Is(err, ErrRiskControl) {
		t.Fatalf("无 _ROUTER_DATA 应返回 ErrRiskControl，实际: %v", err)
	}
}

// 非 douyin 链接：直接拒绝，不发起任何网络请求。
func TestResolveDouyinRejectsForeignURL(t *testing.T) {
	_, err := ResolveDouyin(context.Background(), "https://www.bilibili.com/video/BV1xx", nil)
	if !errors.Is(err, ErrNotDouyin) {
		t.Fatalf("非抖音链接应返回 ErrNotDouyin，实际: %v", err)
	}
}

// 上游挂起时 ctx 超时必须生效（错误可 errors.Is 归到 ErrUpstream）。
func TestResolveDouyinContextCancel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(3 * time.Second)
	}))
	defer srv.Close()
	withDouyinBases(t, srv.URL, srv.URL)

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, err := ResolveDouyin(ctx, "https://www.douyin.com/video/1", nil)
	if !errors.Is(err, ErrUpstream) {
		t.Fatalf("ctx 超时应归 ErrUpstream，实际: %v", err)
	}
}
