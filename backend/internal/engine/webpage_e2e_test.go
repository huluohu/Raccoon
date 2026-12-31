package engine

// webpage_e2e_test.go：存网页五类页面实测（env 门控，CI 无浏览器时跳过）。
//
//	RACCOON_WEBPAGE_E2E=1 RACCOON_CHROME_BIN=/path/chrome \
//	RACCOON_MONOLITH_BIN=/path/monolith go test ./internal/engine/ -run TestWebpageE2E -v
//
// 本地测试站覆盖：静态文章 / SPA(JS 渲染) / 长图懒加载 / 登录态 Cookie /
// 人机验证页。真实外站实测另行手工跑（见分支汇报）。

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func e2eEngine(t *testing.T) *WebpageEngine {
	t.Helper()
	if os.Getenv("RACCOON_WEBPAGE_E2E") != "1" {
		t.Skip("RACCOON_WEBPAGE_E2E 未开启")
	}
	eng := &WebpageEngine{
		MonolithBin:         os.Getenv("RACCOON_MONOLITH_BIN"),
		ChromeBin:           os.Getenv("RACCOON_CHROME_BIN"),
		allowPrivateForTest: true,
		hardTimeoutForTest:  20 * time.Second,
	}
	if eng.MonolithBin == "" {
		eng.MonolithBin = Lookup("monolith")
	}
	if eng.ChromeBin == "" {
		eng.ChromeBin = lookupChrome()
	}
	if err := eng.Available(); err != nil {
		t.Fatalf("monolith 不可用: %v", err)
	}
	return eng
}

func testSite(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	// 1x1 png
	png := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}
	mux.HandleFunc("/img.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(png)
	})
	mux.HandleFunc("/static", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><html><head><title>静态文章标题</title>
<style>body{font-family:sans-serif;color:#222}</style></head><body>
<nav>导航栏噪音</nav><article><h1>静态文章标题</h1>
<p>这是静态文章的正文第一段，讲存网页的意义。</p>
<p>第二段带图。</p><img src="/img.png" alt="配图">
<p>第三段结尾。</p></article><footer>页脚噪音</footer></body></html>`)
	})
	mux.HandleFunc("/spa", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><html><head><title>SPA 应用</title></head>
<body><div id="app">加载中…</div><script>
setTimeout(() => {
  document.getElementById('app').innerHTML =
    '<main><h1>SPA 渲染出的标题</h1><p>这段内容由 JS 异步渲染，静态抓取拿不到。</p></main>';
}, 600);
</script></body></html>`)
	})
	mux.HandleFunc("/lazy", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		var sb strings.Builder
		sb.WriteString(`<!doctype html><html><head><title>长图懒加载</title>
<style>.spacer{height:1200px}</style></head><body><article><h1>长图懒加载</h1>`)
		for i := 0; i < 6; i++ {
			fmt.Fprintf(&sb, `<div class="spacer">第 %d 屏</div><img loading="lazy" data-src="/img.png?i=%d" alt="图%d">`, i, i, i)
		}
		sb.WriteString(`<p>底部正文，滚动到底才出现。</p></article>
<script>
const io = new IntersectionObserver(es => es.forEach(e => {
  if (e.isIntersecting) { e.target.src = e.target.dataset.src; io.unobserve(e.target); }
}));
document.querySelectorAll('img[data-src]').forEach(i => io.observe(i));
</script></body></html>`)
		fmt.Fprint(w, sb.String())
	})
	mux.HandleFunc("/private", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		ck, _ := r.Cookie("sess")
		if ck == nil || ck.Value != "letmein" {
			fmt.Fprint(w, `<!doctype html><html><head><title>请登录</title></head>
<body><h1>请登录后查看</h1><form><input type="password" name="pw"></form></body></html>`)
			return
		}
		fmt.Fprint(w, `<!doctype html><html><head><title>会员专属文章</title></head>
<body><article><h1>会员专属文章</h1><p>这是登录后才能看到的正文内容。</p></article></body></html>`)
	})
	mux.HandleFunc("/challenge", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><html><head><title>Just a moment...</title></head>
<body><div class="cf-challenge">Checking your browser before accessing.</div></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func downloadAndCheck(t *testing.T, eng *WebpageEngine, url string, opts DownloadOpts, wantInMD string) []DownloadedFile {
	t.Helper()
	opts.SaveDir = t.TempDir()
	var notes []string
	start := time.Now()
	files, err := eng.Download(context.Background(), url, opts, func(p Progress) {
		if p.Note != "" {
			notes = append(notes, p.Note)
		}
	})
	if err != nil {
		t.Fatalf("Download %s 失败: %v notes=%v", url, err, notes)
	}
	t.Logf("%s 耗时 %s notes: %v", url, time.Since(start).Round(time.Millisecond), notes)
	exts := map[string]bool{}
	for _, f := range files {
		exts[filepath.Ext(f.Path)] = true
		if f.Size == 0 {
			t.Errorf("产物为空: %s", f.Path)
		}
		t.Logf("产物 %s %d bytes", filepath.Base(f.Path), f.Size)
	}
	wantExts := []string{".html", ".md"}
	if opts.WebpageScreenshot {
		wantExts = append(wantExts, ".png")
	}
	for _, ext := range wantExts {
		if !exts[ext] {
			t.Errorf("缺产物 %s（files=%v notes=%v）", ext, files, notes)
		}
	}
	for _, f := range files {
		if filepath.Ext(f.Path) == ".md" {
			data, _ := os.ReadFile(f.Path)
			if wantInMD != "" && !strings.Contains(string(data), wantInMD) {
				t.Errorf("Markdown 缺正文 %q:\n%s", wantInMD, data)
			}
			if strings.Contains(string(data), "导航栏噪音") {
				t.Errorf("Markdown 混入导航噪音:\n%s", data)
			}
		}
		if filepath.Ext(f.Path) == ".html" {
			data, _ := os.ReadFile(f.Path)
			if !strings.Contains(string(data), "data:image") && strings.Contains(url, "static") {
				t.Errorf("单 HTML 图片未内联（断网会破图）")
			}
		}
	}
	return files
}

func TestWebpageE2E(t *testing.T) {
	eng := e2eEngine(t)
	srv := testSite(t)

	t.Run("static", func(t *testing.T) {
		downloadAndCheck(t, eng, srv.URL+"/static", DownloadOpts{}, "静态文章的正文第一段")
	})
	t.Run("spa", func(t *testing.T) {
		downloadAndCheck(t, eng, srv.URL+"/spa", DownloadOpts{}, "JS 异步渲染")
	})
	t.Run("lazy", func(t *testing.T) {
		downloadAndCheck(t, eng, srv.URL+"/lazy", DownloadOpts{}, "底部正文")
	})
	t.Run("login-cookie", func(t *testing.T) {
		// 凭据中心派生的 Netscape cookie 文件（域名须匹配测试站 host）
		host := strings.TrimPrefix(srv.URL, "http://")
		host = strings.Split(host, ":")[0]
		cookieFile := filepath.Join(t.TempDir(), "cookies.txt")
		content := "# Netscape HTTP Cookie File\n" + host + "\tFALSE\t/\tFALSE\t1893456000\tsess\tletmein\n"
		if err := os.WriteFile(cookieFile, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		downloadAndCheck(t, eng, srv.URL+"/private", DownloadOpts{Cookies: cookieFile}, "登录后才能看到的正文")
	})
	t.Run("challenge-blocked", func(t *testing.T) {
		_, err := eng.Download(context.Background(), srv.URL+"/challenge",
			DownloadOpts{SaveDir: t.TempDir()}, nil)
		if err == nil || !isEngineCode(err, "BOT_CHECK") {
			t.Fatalf("验证页应明确报 BOT_CHECK，got %v", err)
		}
	})
	t.Run("screenshot-on", func(t *testing.T) {
		downloadAndCheck(t, eng, srv.URL+"/static", DownloadOpts{WebpageScreenshot: true}, "静态文章的正文第一段")
	})
	t.Run("static-fallback-no-chrome", func(t *testing.T) {
		noChrome := *eng
		noChrome.ChromeBin = ""
		files := downloadAndCheckStatic(t, &noChrome, srv.URL+"/static")
		if len(files) == 0 {
			t.Fatal("静态路应至少产出单 HTML")
		}
	})
}

func downloadAndCheckStatic(t *testing.T, eng *WebpageEngine, url string) []DownloadedFile {
	t.Helper()
	var notes []string
	files, err := eng.Download(context.Background(), url,
		DownloadOpts{SaveDir: t.TempDir()}, func(p Progress) {
			if p.Note != "" {
				notes = append(notes, p.Note)
			}
		})
	if err != nil {
		t.Fatalf("静态路失败: %v notes=%v", err, notes)
	}
	t.Logf("static notes: %v", notes)
	return files
}
