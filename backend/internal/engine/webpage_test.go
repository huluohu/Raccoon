package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIsWebpageURL(t *testing.T) {
	cases := []struct {
		url  string
		want bool
	}{
		{"https://example.com/blog/post-1", true},
		{"https://mp.weixin.qq.com/s/abc123", true}, // 公众号文章=普通网页存档
		{"https://www.youtube.com/watch?v=abc", false},
		{"https://www.bilibili.com/video/BV1xx", false},
		{"https://cdn.example.com/movie.mp4", false},
		{"https://zhihu.com/question/123", false}, // 图站走 gallery-dl
		{"https://t.me/channel/123", false},
		{"magnet:?xt=urn:btih:abc", false},
		{"not a url", false},
		{"", false},
	}
	for _, c := range cases {
		if got := IsWebpageURL(c.url); got != c.want {
			t.Errorf("IsWebpageURL(%q)=%v want %v", c.url, got, c.want)
		}
	}
}

func TestDetectChallenge(t *testing.T) {
	if !detectChallenge("Just a moment...", "checking") {
		t.Error("Cloudflare 验证页应命中")
	}
	if !detectChallenge("安全验证", "") {
		t.Error("中文验证页应命中")
	}
	if detectChallenge("一篇正常文章", strings.Repeat("正文内容", 3000)) {
		t.Error("正常长文不应命中")
	}
	// 长正文里嵌 recaptcha 的正常页不误判
	long := strings.Repeat("x", 9000) + "g-recaptcha"
	if detectChallenge("正常页", long) {
		t.Error("长正文嵌 recaptcha 不应命中")
	}
}

func TestWaitDecision(t *testing.T) {
	p1 := &pageProbe{TextLen: 1000, Height: 2000, ReadyState: "complete"}
	p2 := &pageProbe{TextLen: 1000, Height: 2000, ReadyState: "complete"}
	done, stable := waitDecision(p1, p2, 0)
	if done || stable != 1 {
		t.Fatalf("第一次稳定不应 done: done=%v stable=%d", done, stable)
	}
	done, stable = waitDecision(p2, p2, stable)
	if !done {
		t.Fatalf("连续两次稳定应 done: stable=%d", stable)
	}
	growing := &pageProbe{TextLen: 2000, Height: 3000, ReadyState: "complete"}
	done, stable = waitDecision(p2, growing, 2)
	if done || stable != 0 {
		t.Fatalf("内容增长应重置稳定计数: done=%v stable=%d", done, stable)
	}
	loading := &pageProbe{TextLen: 1000, Height: 2000, ReadyState: "loading"}
	done, _ = waitDecision(p1, loading, 5)
	if done {
		t.Fatal("loading 中不应 done")
	}
}

func TestCountInlineCompleteness(t *testing.T) {
	htmlText := `<img src="data:image/png;base64,xx"><link href="data:text/css,yy">` +
		`<img src="https://cdn.example.com/a.png"><a href="https://example.com/other">x</a>`
	inlined, external := countInlineCompleteness(htmlText)
	if inlined != 2 || external != 2 {
		t.Fatalf("inlined=%d external=%d want 2/2", inlined, external)
	}
}

func TestCookiesForURLDomainMatch(t *testing.T) {
	cookies := []netscapeCookie{
		{Domain: ".example.com", Name: "a", Value: "1"},
		{Domain: "other.com", Name: "b", Value: "2"},
		{Domain: ".sub.example.com", Name: "c", Value: "3"},
	}
	matched := cookiesForURL(cookies, "https://www.example.com/page")
	if len(matched) != 1 || matched[0].Name != "a" {
		t.Fatalf("域名匹配错误: %+v", matched)
	}
	matched = cookiesForURL(cookies, "https://sub.example.com/page")
	if len(matched) != 2 {
		t.Fatalf("子域应同时匹配父域与自身: %+v", matched)
	}
	if hdr := cookieHeaderFor(cookies, "https://unrelated.org/"); hdr != "" {
		t.Fatalf("无关站不应带 Cookie: %q", hdr)
	}
}

func TestParseNetscapeCookies(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "cookies.txt")
	content := "# Netscape HTTP Cookie File\n.example.com\tTRUE\t/\tTRUE\t1893456000\tsess\tabc123\nbad line\n"
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cookies, err := parseNetscapeCookies(p)
	if err != nil || len(cookies) != 1 || cookies[0].Name != "sess" || cookies[0].Value != "abc123" {
		t.Fatalf("解析错误: %+v err=%v", cookies, err)
	}
}

func TestWebpageBaseName(t *testing.T) {
	name := webpageBaseName("标题: 带/非法*字符?", "https://example.com/a")
	if strings.ContainsAny(name, `/:*?"<>|`) {
		t.Fatalf("文件名含非法字符: %q", name)
	}
	if !strings.Contains(name, "[example.com]") {
		t.Fatalf("应带域名后缀: %q", name)
	}
	long := webpageBaseName(strings.Repeat("长", 200), "https://example.com/")
	if len(long) > 140 {
		t.Fatalf("长标题应截断: %d bytes", len(long))
	}
	if !strings.ContainsRune(long, '长') {
		t.Fatalf("截断不应切坏 UTF-8: %q", long)
	}
}

func TestInjectBaseHref(t *testing.T) {
	out := injectBaseHref("<html><head><title>x</title></head><body>y</body></html>", "https://example.com/a/")
	if !strings.Contains(out, `<base href="https://example.com/a/">`) {
		t.Fatalf("base 未注入: %s", out)
	}
	already := `<html><head><base href="https://orig.example/"></head></html>`
	if injectBaseHref(already, "https://example.com/") != already {
		t.Fatal("已有 base 不应重复注入")
	}
}

func TestHTMLToMarkdownLite(t *testing.T) {
	md := htmlToMarkdownLite(`<html><head><style>x</style></head><body><nav>导航</nav>` +
		`<h1>标题</h1><p>第一段 &amp; 内容</p><script>evil()</script><p>第二段</p></body></html>`)
	if !strings.Contains(md, "# 标题") || !strings.Contains(md, "第一段 & 内容") || !strings.Contains(md, "第二段") {
		t.Fatalf("粗提取缺正文: %q", md)
	}
	if strings.Contains(md, "导航") || strings.Contains(md, "evil") {
		t.Fatalf("粗提取应剔除导航/脚本: %q", md)
	}
}

func TestChromeProxyArg(t *testing.T) {
	if got := chromeProxyArg("http://user:pass@127.0.0.1:7890"); got != "http://127.0.0.1:7890" {
		t.Fatalf("应剥代理认证: %q", got)
	}
	if got := chromeProxyArg("socks5://127.0.0.1:1080"); got != "socks5://127.0.0.1:1080" {
		t.Fatalf("socks5 应透传: %q", got)
	}
}
