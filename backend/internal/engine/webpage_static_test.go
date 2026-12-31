package engine

// webpage_static_test.go：静态优先质量门样本 + 路由流程（假 monolith/渲染钩子）。

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func longText(n int) string {
	return strings.Repeat("这是正文内容，用于填充页面文本长度。", n)
}

func TestAssessStaticHTML(t *testing.T) {
	cases := []struct {
		name        string
		title, html string
		upgrade     bool
		challenge   bool
	}{
		{"完整SSR文章", "文章", `<html><body><article><h1>标题</h1><p>` + longText(60) +
			`</p><img src="/a.png"><img src="/b.png"></article><script src="/app.js"></script></body></html>`, false, false},
		{"无脚本短页", "短页", `<html><body><article><h1>短文</h1><p>只有几句话的静态短页。</p></article></body></html>`, false, false},
		{"SPA空壳", "App", `<html><body><div id="app">加载中…</div><script>` +
			strings.Repeat("var x=1;", 500) + `</script></body></html>`, true, false},
		{"懒加载占位", "长图", `<html><body><article><p>` + longText(40) + `</p>` +
			`<img data-src="/1.png"><img src="data:image/gif;base64,R0lGOD" data-src="/2.png">` +
			`<img data-original="/3.png"><img src="/real.png"></article></body></html>`, true, false},
		{"软登录墙", "请登录", `<html><body><h1>请登录后查看</h1><form><input type="password"></form>` +
			`<p>摘要只有一小段。</p><script src="/a.js"></script></body></html>`, true, false},
		{"验证页", "Just a moment...", `<html><body><div class="cf-challenge">Checking your browser</div></body></html>`, true, true},
		{"SSR带水合脚本", "新闻", `<html><body><div id="root"><article><p>` + longText(80) +
			`</p></article></div><script>window.__DATA__={}</script></body></html>`, false, false},
		{"骨架屏脚本过半", "站", `<html><body><nav>首页 分类 关于</nav><p>加载中</p><script>` +
			strings.Repeat("function f(){return 1}", 400) + `</script></body></html>`, true, false},
	}
	for _, c := range cases {
		q := assessStaticHTML(c.title, c.html)
		if q.Upgrade != c.upgrade || q.Challenge != c.challenge {
			t.Errorf("%s: score=%d upgrade=%v challenge=%v reasons=%v，want upgrade=%v challenge=%v",
				c.name, q.Score, q.Upgrade, q.Challenge, q.Reasons, c.upgrade, c.challenge)
		}
		t.Logf("%s score=%d text=%d img=%d/%d reasons=%v", c.name, q.Score, q.TextRunes, q.ImgLazy, q.ImgTotal, q.Reasons)
	}
}

// fakeMonolith 写一个假 monolith：把 stdin 原样写到 -o 目标（够验证流程）。
func fakeMonolith(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "monolith")
	script := "#!/bin/sh\nout=\"\"\nprev=\"\"\nfor a in \"$@\"; do if [ \"$prev\" = \"-o\" ]; then out=\"$a\"; fi; prev=\"$a\"; done\ncat > \"$out\"\n"
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func staticTestSite(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/article", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<html><head><title>静态文章</title></head><body><article><h1>静态文章</h1><p>`+
			longText(60)+`</p></article></body></html>`)
	})
	mux.HandleFunc("/spa", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<html><head><title>SPA</title></head><body><div id="app">加载中…</div><script>`+
			strings.Repeat("var x=1;", 500)+`</script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// renderHook 记录渲染路是否被调用，并产出 html/md（截图开时加 png）。
func renderHook(called *bool) func(context.Context, string, DownloadOpts, string, *webpageArtifacts, func(string)) error {
	return func(ctx context.Context, rawURL string, opts DownloadOpts, tmpDir string, art *webpageArtifacts, note func(string)) error {
		*called = true
		art.title = "渲染标题"
		art.htmlPath = filepath.Join(tmpDir, "page.html")
		art.mdPath = filepath.Join(tmpDir, "page.md")
		_ = os.WriteFile(art.htmlPath, []byte("<html>rendered</html>"), 0o644)
		_ = os.WriteFile(art.mdPath, []byte("rendered md"), 0o644)
		if opts.WebpageScreenshot {
			art.pngPath = filepath.Join(tmpDir, "page.png")
			_ = os.WriteFile(art.pngPath, []byte{0x89, 'P', 'N', 'G'}, 0o644)
		}
		return nil
	}
}

func TestWebpageStaticFirstFlow(t *testing.T) {
	srv := staticTestSite(t)
	newEng := func(called *bool) *WebpageEngine {
		return &WebpageEngine{
			MonolithBin: fakeMonolith(t), ChromeBin: "/bin/true",
			allowPrivateForTest: true, renderHookForTest: renderHook(called),
		}
	}
	exts := func(files []DownloadedFile) map[string]bool {
		m := map[string]bool{}
		for _, f := range files {
			m[filepath.Ext(f.Path)] = true
		}
		return m
	}

	t.Run("静态达标不开浏览器无截图", func(t *testing.T) {
		called := false
		files, err := newEng(&called).Download(context.Background(), srv.URL+"/article",
			DownloadOpts{SaveDir: t.TempDir()}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if called {
			t.Fatal("静态达标不应启动浏览器渲染")
		}
		e := exts(files)
		if !e[".html"] || !e[".md"] || e[".png"] {
			t.Fatalf("产物应为 html+md 无 png: %v", e)
		}
	})

	t.Run("SPA不达标升级渲染", func(t *testing.T) {
		called := false
		var notes []string
		_, err := newEng(&called).Download(context.Background(), srv.URL+"/spa",
			DownloadOpts{SaveDir: t.TempDir()}, func(p Progress) { notes = append(notes, p.Note) })
		if err != nil {
			t.Fatal(err)
		}
		if !called {
			t.Fatal("SPA 空壳应升级渲染")
		}
		if !strings.Contains(strings.Join(notes, " "), "质量门") {
			t.Fatalf("事件应含质量门打分: %v", notes)
		}
	})

	t.Run("强制渲染跳过静态", func(t *testing.T) {
		called := false
		_, err := newEng(&called).Download(context.Background(), srv.URL+"/article",
			DownloadOpts{SaveDir: t.TempDir(), WebpageForceRender: true}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !called {
			t.Fatal("强制渲染应直接走渲染路")
		}
	})

	t.Run("开截图走渲染且有PNG", func(t *testing.T) {
		called := false
		files, err := newEng(&called).Download(context.Background(), srv.URL+"/article",
			DownloadOpts{SaveDir: t.TempDir(), WebpageScreenshot: true}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !called || !exts(files)[".png"] {
			t.Fatalf("开截图应渲染且产出 png: called=%v files=%v", called, files)
		}
	})
}
