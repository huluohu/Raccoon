package engine

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/huluohu/raccoon/internal/resolve"
)

func TestIsWeChatChannelsURL(t *testing.T) {
	cases := []struct {
		url  string
		want bool
	}{
		{"https://weixin.qq.com/sph/AbCdEf123", true},
		{"http://weixin.qq.com/sph/xyz", true},
		{"https://channels.weixin.qq.com/web/pages/feed?id=123", true},
		{"https://finder.video.qq.com/251/20302/stodownload?encfilekey=xxx", true},
		{"https://www.bilibili.com/video/BV1xx411c7mD", false},
		{"https://www.youtube.com/watch?v=dQw4w9WgXcQ", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := IsWeChatChannelsURL(tc.url); got != tc.want {
			t.Fatalf("IsWeChatChannelsURL(%q) = %v, want %v", tc.url, got, tc.want)
		}
	}
}

func TestWeChatEngine_PlatformGuess(t *testing.T) {
	if p := PlatformGuess("https://weixin.qq.com/sph/AbCdEf"); p != "wechat" {
		t.Fatalf("PlatformGuess weixin.qq.com/sph/ should be 'wechat', got %q", p)
	}
	if p := PlatformGuess("https://channels.weixin.qq.com/feed/123"); p != "wechat" {
		t.Fatalf("PlatformGuess channels.weixin.qq.com should be 'wechat', got %q", p)
	}
}

func TestWeChatEngine_ResolveDirectFinderLink(t *testing.T) {
	eng := NewWeChatEngine(nil)
	res, err := eng.Resolve(context.Background(), "https://finder.video.qq.com/direct/video.mp4", ResolveOpts{})
	if err != nil {
		t.Fatalf("解析直链不应报错: %v", err)
	}
	if res.Platform != "wechat" {
		t.Fatalf("Platform 应为 wechat，实际 %s", res.Platform)
	}
	if len(res.Formats) == 0 {
		t.Fatal("解析直链应有可用画质格式")
	}
}

func TestWeChatEngine_ResolveRequiresCookie(t *testing.T) {
	eng := NewWeChatEngine(nil)
	// 无 cookie 的非分享、非直链视频号链接（主页形态）走旧桥接路径：
	// 无凭据先短路 AUTH_REQUIRED（不发起网络请求）
	_, err := eng.Resolve(context.Background(), "https://channels.weixin.qq.com/profile/AbCdEf", ResolveOpts{})
	if err == nil {
		t.Fatal("无元宝 Cookie 解析视频号应返回 AUTH_REQUIRED 错误")
	}
	var ee *EngineError
	if !strings.Contains(err.Error(), "AUTH_REQUIRED") && !errors.As(err, &ee) {
		t.Fatalf("错误应指示 AUTH_REQUIRED，实际: %v", err)
	}
	if !strings.Contains(err.Error(), "元宝") {
		t.Fatalf("错误提示中应包含腾讯元宝引导，实际: %v", err)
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

// 分享链接 Download：Web 面无流（2026-12-23 实测），如实指引直链，不对死桥接空转。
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

func TestScrapeOpenGraph(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		html := `<!DOCTYPE html><html><head>
			<meta property="og:title" content="精彩视频号内容测试标题" />
			<meta property="og:image" content="https://finder.video.qq.com/thumb.jpg" />
			<meta property="og:description" content="视频号描述" />
		</head><body></body></html>`
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(html))
	}))
	defer server.Close()

	info, err := scrapeOpenGraph(context.Background(), server.URL, "")
	if err != nil {
		t.Fatalf("scrapeOpenGraph 失败: %v", err)
	}
	if info.Title != "精彩视频号内容测试标题" {
		t.Fatalf("标题解析错误: %q", info.Title)
	}
	if info.CoverURL != "https://finder.video.qq.com/thumb.jpg" {
		t.Fatalf("封面解析错误: %q", info.CoverURL)
	}
}

// ---- 诚实化改造（2026-12-23）：元宝桥接接口实测 404（不存在），----
// ---- 错误分类必须如实：接口坏了说接口坏了，不得谎报「链接过期」。----

// withYuanbaoEndpoint 测试期替换桥接端点（生产默认指向元宝线上地址）。
func withYuanbaoEndpoint(t *testing.T, url string) {
	t.Helper()
	old := yuanbaoResolveURL
	yuanbaoResolveURL = url
	t.Cleanup(func() { yuanbaoResolveURL = old })
}

// 桥接端点 404（线上实测行为）：归 UPSTREAM_BROKEN，带状态码，不得误导用户。
func TestResolveViaYuanbao_Upstream404(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	withYuanbaoEndpoint(t, srv.URL)

	_, err := resolveViaYuanbao(context.Background(), "https://weixin.qq.com/sph/x", "session=1", "")
	var ee *EngineError
	if !errors.As(err, &ee) {
		t.Fatalf("应返回 EngineError，实际 %T: %v", err, err)
	}
	if ee.Code != "UPSTREAM_BROKEN" {
		t.Fatalf("code = %s，want UPSTREAM_BROKEN", ee.Code)
	}
	if !strings.Contains(ee.Message, "404") {
		t.Errorf("报错应带 HTTP 状态码: %s", ee.Message)
	}
	if strings.Contains(ee.Message, "过期") || strings.Contains(ee.Message, "失效") {
		t.Errorf("404 不得误报成链接过期/凭据失效: %s", ee.Message)
	}
}

// 401 → 凭据失效，如实归 AUTH_REQUIRED。
func TestResolveViaYuanbao_AuthRequired(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	withYuanbaoEndpoint(t, srv.URL)

	_, err := resolveViaYuanbao(context.Background(), "https://weixin.qq.com/sph/x", "session=1", "")
	var ee *EngineError
	if !errors.As(err, &ee) || ee.Code != "AUTH_REQUIRED" {
		t.Fatalf("401 应归 AUTH_REQUIRED，实际: %v", err)
	}
}

// 正常应答 → 解析出直链与元信息。
func TestResolveViaYuanbao_Success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"msg":"ok","data":{"title":"标题","author":"作者","cover_url":"c.jpg","video_url":"https://finder.video.qq.com/v.mp4","duration":30}}`))
	}))
	defer srv.Close()
	withYuanbaoEndpoint(t, srv.URL)

	info, err := resolveViaYuanbao(context.Background(), "https://weixin.qq.com/sph/x", "session=1", "")
	if err != nil {
		t.Fatalf("正常应答不应报错: %v", err)
	}
	if info.MediaURL != "https://finder.video.qq.com/v.mp4" || info.Title != "标题" || info.Uploader != "作者" {
		t.Errorf("解析结果不符: %+v", info)
	}
}

// Download 遇到桥接 404：如实上抛 UPSTREAM_BROKEN，不再谎报「链接已过期」。
// （分享链接已在上游短路为 NOT_SUPPORTED 指引；此路径只剩非分享的 channels 形态。）
func TestWeChatEngine_DownloadUpstreamBroken(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	withYuanbaoEndpoint(t, srv.URL)

	cookieFile := filepath.Join(t.TempDir(), "cookie.txt")
	if err := os.WriteFile(cookieFile, []byte(".yuanbao.tencent.com\tTRUE\t/\tTRUE\t0\tsession\tabc\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	eng := NewWeChatEngine(NewYTDLP("yt-dlp", "ffmpeg"))
	_, err := eng.Download(context.Background(), "https://channels.weixin.qq.com/profile/x", DownloadOpts{Cookies: cookieFile}, nil)
	var ee *EngineError
	if !errors.As(err, &ee) {
		t.Fatalf("应返回 EngineError，实际 %v", err)
	}
	if ee.Code == "NOT_FOUND" {
		t.Errorf("桥接 404 不得谎报 NOT_FOUND（链接过期）: %s", ee.Message)
	}
	if ee.Code != "UPSTREAM_BROKEN" {
		t.Fatalf("code = %s，want UPSTREAM_BROKEN", ee.Code)
	}
}
