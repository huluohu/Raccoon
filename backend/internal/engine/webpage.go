package engine

// webpage.go：「存网页」引擎（普通网页链接 → 离线存档三件套）。
//
// 双路（静态优先，2026-12-31 用户批准反转顺序）：
//   - 静态路（默认）：先抓 HTML 过质量门（webpage_quality.go），达标直接
//     monolith 内联成单 HTML + Markdown 正文，完全不开浏览器——文章/文档/
//     公众号这类服务端渲染页又快又稳。
//   - 渲染路（升级）：质量门不达标（SPA 空壳/懒加载占位/软墙/验证页）、
//     用户勾了强制渲染、或开启截图时，headless Chrome 渲染（Cookie 注入/
//     同出口代理/滚动懒加载）→ DOM 管道喂 monolith。渲染失败（验证页除外）
//     回落静态产物，不整任务失败。
//   - 截图可选、默认关：开截图必须走渲染路。
//
// 三产物任一失败不整任务失败：至少一件成功即返回产物，缺件与完整度
// （内联成功/失败/跳过资源数）经 Progress.Note 报给 worker 写任务事件。
//
// 上限：单资源 20MB、资源数 300、总产物 200MB。超限资源在 DOM 里
// 换成占位保留原链接（data-raccoon-skipped），计数汇报，不整页失败。
// 总产物超限时 monolith 以 -i -F（去图去字体）重跑一次保正文。

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/huluohu/raccoon/internal/netguard"
)

const (
	webpageMaxResourceBytes = 20 << 20  // 单资源 20MB
	webpageMaxTotalBytes    = 200 << 20 // 总产物 200MB
	webpageMaxResources     = 300
	webpageHardTimeout      = 60 * time.Second // 渲染等待硬上限
	webpageScrollMaxSteps   = 30
	webpageScrollMaxTime    = 45 * time.Second
	webpageUserAgent        = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)

// trackerDomains 广告/追踪域名黑名单（monolith -d -B）：只挡已知追踪域，
// 不激进删内容——存档要的是原文，广告脚本内嵌进来离线也跑不起来，
// 但追踪像素会让离线打开时还往外发请求。
var trackerDomains = []string{
	"google-analytics.com", "googletagmanager.com", "doubleclick.net",
	"googlesyndication.com", "facebook.net", "connect.facebook.net",
	"hotjar.com", "clarity.ms", "hm.baidu.com", "cnzz.com",
	"scorecardresearch.com", "quantserve.com",
}

// WebpageEngine 存网页引擎。
type WebpageEngine struct {
	MonolithBin string
	ChromeBin   string // 可为空（降级静态路）

	// 测试钩子（同包单测用）：放宽 SSRF 私网校验给本地测试站、
	// 缩短超时。生产路径恒为零值。
	allowPrivateForTest bool
	hardTimeoutForTest  time.Duration
	// renderHookForTest 非空时替代真实渲染路（断言静态命中不开浏览器、
	// 不达标才升级、强制渲染跳过静态）。生产恒 nil。
	renderHookForTest func(ctx context.Context, rawURL string, opts DownloadOpts, tmpDir string, art *webpageArtifacts, note func(string)) error
}

func NewWebpageEngine() *WebpageEngine {
	return &WebpageEngine{
		MonolithBin: Lookup("monolith"),
		ChromeBin:   lookupChrome(),
	}
}

// lookupChrome 找 headless 浏览器：环境变量 > headless-shell > 完整 Chrome。
func lookupChrome() string {
	if p := os.Getenv("RACCOON_CHROME_BIN"); p != "" {
		return p
	}
	for _, name := range []string{"chrome-headless-shell", "chromium", "chromium-browser", "google-chrome", "chrome"} {
		if p := Lookup(name); isRegularFile(p) {
			return p
		}
	}
	if isRegularFile("/opt/chrome-headless-shell/chrome-headless-shell") {
		return "/opt/chrome-headless-shell/chrome-headless-shell"
	}
	return ""
}

func (e *WebpageEngine) Name() string { return "webpage" }

// Available：monolith 是硬依赖（两条路都靠它内联）；浏览器缺失只降级静态路。
func (e *WebpageEngine) Available() error {
	if e.MonolithBin == "" || !isRegularFile(e.MonolithBin) {
		if p, err := exec.LookPath(e.MonolithBin); err != nil || p == "" {
			return &EngineError{Code: "ENGINE_UNAVAILABLE", Message: "monolith 未安装，存网页不可用（升级镜像可恢复）"}
		}
	}
	return nil
}

func (e *WebpageEngine) Version() string {
	if e.MonolithBin == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, e.MonolithBin, "--version").Output()
	if err != nil {
		return ""
	}
	// 输出末行形如 "monolith 2.12.0"
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// IsWebpageURL 普通网页判定：http(s) 且不是已知平台/直链/图站/特殊引擎链接。
// platformGuess 落到 "web" 兜底的即普通网页（博客/文档/新闻/公众号文章等）。
func IsWebpageURL(rawURL string) bool {
	if hostOf(rawURL) == "" {
		return false
	}
	if IsDirectMediaURL(rawURL) || IsGalleryURL(rawURL) || IsWeChatChannelsURL(rawURL) {
		return false
	}
	// 公众号文章 platform 帽子是 wechat（凭据分组），但内容形态是普通网页文章，
	// 存档走 webpage（视频号 channels.weixin.qq.com 已在上面排除）。
	if hostMatches(hostOf(rawURL), "mp.weixin.qq.com") {
		return true
	}
	return platformOf("", rawURL) == "web"
}

func (e *WebpageEngine) validateURL(rawURL string) error {
	if e.allowPrivateForTest {
		return nil // 本地测试站（127.0.0.1）专用，生产恒 false
	}
	opts := netguard.Options{ResolveDNS: true}
	if err := netguard.Validate(rawURL, opts); err != nil {
		return &EngineError{Code: "SSRF_BLOCKED", Message: "链接指向内网/本机地址，已拒绝存档：" + err.Error()}
	}
	return nil
}

// Resolve 轻量解析：GET 页面头拿标题/封面，不渲染（预览要快）。
// 网络失败如实报错（worker 的代理回退逻辑靠错误码判断换出口）。
func (e *WebpageEngine) Resolve(ctx context.Context, rawURL string, opts ResolveOpts) (*ResolveResult, error) {
	if err := e.validateURL(rawURL); err != nil {
		return nil, err
	}
	title, thumb, err := e.fetchHead(ctx, rawURL, opts.Proxy, opts.Cookies)
	if err != nil {
		return nil, err
	}
	if title == "" {
		title = hostOf(rawURL)
	}
	return &ResolveResult{
		Title:     title,
		Thumbnail: thumb,
		Platform:  "webpage",
		Formats: []FormatInfo{
			{Quality: "网页存档", Note: "单 HTML + Markdown 正文（整页截图可选）"},
		},
	}, nil
}

var (
	titleRe   = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	ogImageRe = regexp.MustCompile(`(?is)<meta[^>]+property=["']og:image["'][^>]+content=["']([^"']+)["']`)
	ogTitleRe = regexp.MustCompile(`(?is)<meta[^>]+property=["']og:title["'][^>]+content=["']([^"']+)["']`)
)

func (e *WebpageEngine) fetchHead(ctx context.Context, rawURL, proxy, cookieFile string) (string, string, error) {
	client, err := httpClientWithProxy(proxy, 20*time.Second)
	if err != nil {
		return "", "", &EngineError{Code: "ENGINE_ERROR", Message: "代理配置无效：" + err.Error()}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", "", &EngineError{Code: "ENGINE_ERROR", Message: "链接无效：" + err.Error()}
	}
	req.Header.Set("User-Agent", webpageUserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	if cookieFile != "" {
		if cookies, cerr := parseNetscapeCookies(cookieFile); cerr == nil {
			if hdr := cookieHeaderFor(cookies, rawURL); hdr != "" {
				req.Header.Set("Cookie", hdr)
			}
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", "", classify(ctx.Err(), "")
		}
		return "", "", &EngineError{Code: "NET_TIMEOUT", Message: "打开网页失败：" + err.Error()}
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		return "", "", &EngineError{Code: "RATE_LIMITED", Message: "站点限流（429），稍后重试"}
	case resp.StatusCode >= 500:
		return "", "", &EngineError{Code: "HTTP_5XX", Message: fmt.Sprintf("站点返回 %d", resp.StatusCode)}
	case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized:
		return "", "", &EngineError{Code: "BOT_CHECK", Message: fmt.Sprintf("站点拒绝访问（%d），可能需要登录或被反爬拦截", resp.StatusCode)}
	case resp.StatusCode >= 400:
		return "", "", &EngineError{Code: "HTTP_FORBIDDEN", Message: fmt.Sprintf("站点返回 %d", resp.StatusCode)}
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	text := string(body)
	title := ""
	if m := ogTitleRe.FindStringSubmatch(text); m != nil {
		title = strings.TrimSpace(html.UnescapeString(m[1]))
	} else if m := titleRe.FindStringSubmatch(text); m != nil {
		title = strings.TrimSpace(html.UnescapeString(m[1]))
	}
	thumb := ""
	if m := ogImageRe.FindStringSubmatch(text); m != nil {
		thumb = html.UnescapeString(m[1])
	}
	if detectChallenge(title, text) {
		return "", "", &EngineError{Code: "BOT_CHECK", Message: "被站点人机验证拦截，未存档验证页；可稍后重试或换出口"}
	}
	return title, thumb, nil
}

// detectChallenge 验证页特征检测（Cloudflare/通用人机验证）。
// 命中即明确报错，不把验证页存下来冒充成功。
func detectChallenge(title, bodyHead string) bool {
	t := strings.ToLower(title)
	markers := []string{
		"just a moment", "attention required", "verify you are human",
		"checking your browser", "are you a robot", "人机验证", "安全验证",
		"请完成验证", "访问验证",
	}
	for _, m := range markers {
		if strings.Contains(t, m) {
			return true
		}
	}
	b := strings.ToLower(bodyHead)
	if strings.Contains(b, "cf-challenge") || strings.Contains(b, "challenge-platform") ||
		strings.Contains(b, "g-recaptcha") && len(bodyHead) < 4000 {
		// 正文很短且只有验证组件 → 验证页；长正文里嵌 recaptcha 的是正常页
		return len(bodyHead) < 8000
	}
	return false
}

// ---- Download ----

type webpageArtifacts struct {
	title       string
	finalURL    string
	htmlPath    string
	mdPath      string
	pngPath     string
	notes       []string
	inlined     int
	failedRes   int
	skippedRes  int
	videoCount  int
	loginHint   bool
	truncated   bool
	staticRoute bool
}

func (e *WebpageEngine) Download(ctx context.Context, rawURL string, opts DownloadOpts, onProgress func(Progress)) ([]DownloadedFile, error) {
	if err := e.validateURL(rawURL); err != nil {
		return nil, err
	}
	note := func(msg string) {
		if onProgress != nil {
			onProgress(Progress{Percent: -1, Note: msg})
		}
	}
	if err := os.MkdirAll(opts.SaveDir, 0o755); err != nil {
		return nil, &EngineError{Code: "ENGINE_ERROR", Message: "保存目录不可写：" + err.Error()}
	}
	tmpDir, err := os.MkdirTemp(opts.SaveDir, ".webpage-tmp-*")
	if err != nil {
		return nil, &EngineError{Code: "ENGINE_ERROR", Message: "创建临时目录失败：" + err.Error()}
	}
	defer os.RemoveAll(tmpDir)

	art := &webpageArtifacts{finalURL: rawURL}
	hasChrome := (e.ChromeBin != "" && isRegularFile(e.ChromeBin)) || e.renderHookForTest != nil
	// 静态优先：先抓 HTML 过质量门。强制渲染/开截图跳过静态直接渲染；
	// 静态抓取本身失败（403/验证页等）也升级渲染试一次，渲染仍失败才报错。
	var page *staticPage
	var quality staticQuality
	needRender := opts.WebpageForceRender || opts.WebpageScreenshot
	renderWhy := ""
	switch {
	case opts.WebpageForceRender:
		renderWhy = "用户勾选强制渲染"
	case opts.WebpageScreenshot:
		renderWhy = "已开启整页截图（需浏览器）"
	}
	if !needRender {
		note("静态抓取网页")
		p, ferr := e.fetchStaticPage(ctx, rawURL, opts)
		if ferr != nil {
			if ctx.Err() != nil || !hasChrome {
				return nil, ferr
			}
			needRender = true
			renderWhy = "静态抓取失败（" + ferr.Error() + "），升级浏览器渲染"
		} else {
			page = p
			quality = assessStaticHTML(p.title, p.html)
			note(fmt.Sprintf("静态质量门 %d 分（正文 %d 字，图片 %d 张含懒加载占位 %d 张）",
				quality.Score, quality.TextRunes, quality.ImgTotal, quality.ImgLazy))
			if quality.Upgrade {
				if hasChrome {
					needRender = true
					renderWhy = fmt.Sprintf("静态质量门 %d 分未达标（%s），升级浏览器渲染",
						quality.Score, strings.Join(quality.Reasons, "；"))
				} else if quality.Challenge {
					return nil, &EngineError{Code: "BOT_CHECK", Message: "被站点人机验证拦截，未存档验证页；可稍后重试或换出口"}
				} else {
					art.notes = append(art.notes, fmt.Sprintf(
						"静态质量门 %d 分未达标（%s），但镜像未带浏览器，只能静态存档，页面可能不完整",
						quality.Score, strings.Join(quality.Reasons, "；")))
				}
			}
		}
	}
	if needRender && (hasChrome || e.renderHookForTest != nil) {
		note(renderWhy)
		if e.renderHookForTest != nil {
			err = e.renderHookForTest(ctx, rawURL, opts, tmpDir, art, note)
		} else {
			err = e.renderRoute(ctx, rawURL, opts, tmpDir, art, note)
		}
		if err != nil {
			if isEngineCode(err, "BOT_CHECK") || ctx.Err() != nil {
				return nil, err
			}
			if quality.Challenge {
				// 静态已确认是验证页，渲染又没成：回落等于把验证页存下来冒充成功，不回落。
				return nil, &EngineError{Code: "BOT_CHECK", Message: "被站点人机验证拦截，未存档验证页；可稍后重试或换出口"}
			}
			// 渲染失败回落静态：已有预抓 HTML 直接用，没有则现抓。
			art.notes = append(art.notes, "浏览器渲染失败，已回落静态抓取（SPA 页面可能不完整）："+err.Error())
			art.staticRoute = true
			err = e.staticRoute(ctx, rawURL, opts, tmpDir, art, note, page)
		}
	} else {
		if needRender && !hasChrome {
			art.notes = append(art.notes, renderWhy+"，但镜像未带浏览器，走静态抓取（JS 渲染页面可能不完整）")
		}
		art.staticRoute = true
		err = e.staticRoute(ctx, rawURL, opts, tmpDir, art, note, page)
	}
	if err != nil {
		return nil, err
	}

	// 原子落盘：tmp 里齐了再逐个 rename 到正式名（中断不产半成品）。
	base := webpageBaseName(art.title, rawURL)
	var files []DownloadedFile
	var missing []string
	items := []struct{ src, ext, label string }{
		{art.htmlPath, ".html", "单 HTML"},
		{art.mdPath, ".md", "Markdown 正文"},
	}
	if opts.WebpageScreenshot {
		items = append(items, struct{ src, ext, label string }{art.pngPath, ".png", "整页截图"})
	}
	for _, item := range items {
		if item.src == "" {
			missing = append(missing, item.label)
			continue
		}
		dst := uniquePath(filepath.Join(opts.SaveDir, base+item.ext))
		if err := os.Rename(item.src, dst); err != nil {
			missing = append(missing, item.label)
			continue
		}
		st, _ := os.Stat(dst)
		var size int64
		if st != nil {
			size = st.Size()
		}
		files = append(files, DownloadedFile{Path: dst, Size: size})
	}
	if len(files) == 0 {
		return nil, &EngineError{Code: "NO_OUTPUT", Message: "网页存档未产出任何文件"}
	}
	// 完整度汇报（事件明示缺件/跳过/内嵌视频提示）。
	summary := fmt.Sprintf("网页存档完成（%s）：内联资源 %d 个，失败 %d 个，超限跳过 %d 个",
		map[bool]string{true: "静态抓取", false: "浏览器渲染"}[art.staticRoute],
		art.inlined, art.failedRes, art.skippedRes)
	if len(missing) > 0 {
		summary += "；缺：" + strings.Join(missing, "、")
	}
	if art.truncated {
		summary += "；页面过长滚动已截断"
	}
	if art.videoCount > 0 {
		summary += fmt.Sprintf("；页面含 %d 个视频未内嵌（保留封面与原链接），需要可单独提交链接下载", art.videoCount)
	}
	if art.loginHint {
		summary += "；页面疑似未登录态（有登录入口），如需完整内容请在连接页更新该站凭据后重试"
	}
	note(summary)
	for _, n := range art.notes {
		note(n)
	}
	return files, nil
}

func isEngineCode(err error, code string) bool {
	ee, ok := err.(*EngineError)
	return ok && ee.Code == code
}

// renderRoute 浏览器渲染路。
func (e *WebpageEngine) renderRoute(ctx context.Context, rawURL string, opts DownloadOpts, tmpDir string, art *webpageArtifacts, note func(string)) error {
	hard := webpageHardTimeout
	if e.hardTimeoutForTest > 0 {
		hard = e.hardTimeoutForTest
	}
	rctx, cancel := context.WithTimeout(ctx, hard+webpageScrollMaxTime+60*time.Second)
	defer cancel()

	chrome, err := launchChrome(rctx, e.ChromeBin, opts.HTTPProxy)
	if err != nil {
		return err
	}
	defer chrome.Close()
	if err := chrome.attach(rctx); err != nil {
		return err
	}
	if _, err := chrome.call(rctx, true, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 1280, "height": 900, "deviceScaleFactor": 1, "mobile": false,
	}); err != nil {
		return err
	}
	if _, err := chrome.call(rctx, true, "Network.setUserAgentOverride", map[string]any{
		"userAgent": webpageUserAgent,
	}); err != nil {
		return err
	}
	// Cookie 注入：域名匹配才注入（凭据中心的 Cookie 只发给它自己的站）。
	if opts.Cookies != "" {
		if cookies, cerr := parseNetscapeCookies(opts.Cookies); cerr == nil {
			matched := cookiesForURL(cookies, rawURL)
			if len(matched) > 0 {
				params := make([]map[string]any, 0, len(matched))
				for _, ck := range matched {
					params = append(params, map[string]any{
						"name": ck.Name, "value": ck.Value,
						"domain": ck.Domain, "path": ck.Path,
						"secure": ck.Secure, "httpOnly": false,
					})
				}
				_, _ = chrome.call(rctx, true, "Network.setCookies", map[string]any{"cookies": params})
			}
		}
	}
	if _, err := chrome.call(rctx, true, "Page.navigate", map[string]any{"url": rawURL}); err != nil {
		return err
	}

	probe, err := e.waitRendered(rctx, chrome, hard, note)
	if err != nil {
		return err
	}
	art.title = probe.Title
	art.finalURL = probe.URL
	art.videoCount = probe.VideoCount
	if detectChallenge(probe.Title, probe.BodyHead) {
		return &EngineError{Code: "BOT_CHECK", Message: "被站点人机验证拦截，未存档验证页；可稍后重试或换出口"}
	}
	art.loginHint = probe.HasPassword

	// 滚动触发懒加载。
	note("滚动加载页面内容")
	art.truncated = e.scrollLoad(rctx, chrome)
	_, _ = chrome.evaluate(rctx, `window.scrollTo(0,0)`)
	_, _ = chrome.evaluate(rctx, cleanupJS)
	// 等图片收尾（上限 10s，不阻塞产物）。
	e.waitImages(rctx, chrome, 10*time.Second)
	probe, _ = e.probe(rctx, chrome)
	if probe != nil {
		art.title = probe.Title
		art.finalURL = probe.URL
		art.videoCount = probe.VideoCount
		art.loginHint = probe.HasPassword
	}

	// 资源上限检查：超限/超数资源在 DOM 里中和，计数汇报。
	note("检查页面资源")
	blocked, skipped := e.checkResourceLimits(rctx, rawURL, opts, chrome)
	art.skippedRes = skipped
	if len(blocked) > 0 {
		blockedJSON, _ := json.Marshal(blocked)
		_, _ = chrome.evaluate(rctx, "("+neutralizeResourcesJS+")("+string(blockedJSON)+")")
	}

	// Markdown 正文（失败不整任务失败）。
	if raw, err := chrome.evaluate(rctx, extractMarkdownJS); err == nil {
		var ext struct {
			Title    string `json:"title"`
			Markdown string `json:"markdown"`
		}
		if json.Unmarshal(raw, &ext) == nil && strings.TrimSpace(ext.Markdown) != "" {
			md := webpageMarkdownHeader(art.title, art.finalURL) + ext.Markdown + "\n"
			p := filepath.Join(tmpDir, "page.md")
			if os.WriteFile(p, []byte(md), 0o644) == nil {
				art.mdPath = p
			}
		}
	}
	if art.mdPath == "" {
		art.notes = append(art.notes, "Markdown 正文提取失败（页面结构异常），单 HTML 不受影响")
	}

	// 整页截图：可选、默认关（开截图才进渲染路，见 Download）。
	if opts.WebpageScreenshot {
		if png, err := e.screenshot(rctx, chrome); err == nil && len(png) > 0 {
			p := filepath.Join(tmpDir, "page.png")
			if os.WriteFile(p, png, 0o644) == nil {
				art.pngPath = p
			}
		}
		if art.pngPath == "" {
			art.notes = append(art.notes, "整页截图失败，单 HTML 与 Markdown 不受影响")
		}
	}

	// DOM → monolith 内联单 HTML。
	note("内联资源生成单 HTML")
	domRaw, err := chrome.evaluate(rctx, `document.documentElement.outerHTML`)
	if err != nil {
		return err
	}
	var dom string
	if err := json.Unmarshal(domRaw, &dom); err != nil || dom == "" {
		return fmt.Errorf("取渲染后 DOM 失败")
	}
	dom = injectBaseHref(dom, art.finalURL)
	htmlPath := filepath.Join(tmpDir, "page.html")
	inlined, failed, err := e.runMonolith(ctx, monolithInput{
		stdinHTML: dom, baseURL: art.finalURL,
		cookieFile: opts.Cookies, proxy: opts.HTTPProxy, output: htmlPath,
	})
	art.inlined, art.failedRes = inlined, failed
	if err != nil {
		if art.mdPath == "" && art.pngPath == "" {
			return err
		}
		art.notes = append(art.notes, "单 HTML 内联失败："+err.Error())
		return nil
	}
	art.htmlPath = htmlPath
	return nil
}

// staticPage 静态抓回的页面（质量门评估与 monolith 内联共用一份，不二次抓取）。
type staticPage struct {
	html     string
	finalURL string
	title    string
}

// fetchStaticPage 抓完整 HTML（带 Cookie/同出口代理，手动跟重定向记最终 URL）。
func (e *WebpageEngine) fetchStaticPage(ctx context.Context, rawURL string, opts DownloadOpts) (*staticPage, error) {
	client, err := httpClientWithProxy(opts.HTTPProxy, 30*time.Second)
	if err != nil {
		return nil, &EngineError{Code: "ENGINE_ERROR", Message: "代理配置无效：" + err.Error()}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, &EngineError{Code: "ENGINE_ERROR", Message: "链接无效：" + err.Error()}
	}
	req.Header.Set("User-Agent", webpageUserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	if opts.Cookies != "" {
		if cookies, cerr := parseNetscapeCookies(opts.Cookies); cerr == nil {
			if hdr := cookieHeaderFor(cookies, rawURL); hdr != "" {
				req.Header.Set("Cookie", hdr)
			}
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, classify(ctx.Err(), "")
		}
		return nil, &EngineError{Code: "NET_TIMEOUT", Message: "打开网页失败：" + err.Error()}
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		return nil, &EngineError{Code: "RATE_LIMITED", Message: "站点限流（429），稍后重试"}
	case resp.StatusCode >= 500:
		return nil, &EngineError{Code: "HTTP_5XX", Message: fmt.Sprintf("站点返回 %d", resp.StatusCode)}
	case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized:
		return nil, &EngineError{Code: "BOT_CHECK", Message: fmt.Sprintf("站点拒绝访问（%d），可能需要登录或被反爬拦截", resp.StatusCode)}
	case resp.StatusCode >= 400:
		return nil, &EngineError{Code: "HTTP_FORBIDDEN", Message: fmt.Sprintf("站点返回 %d", resp.StatusCode)}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, &EngineError{Code: "NET_TIMEOUT", Message: "读取网页失败：" + err.Error()}
	}
	text := string(body)
	title := ""
	if m := ogTitleRe.FindStringSubmatch(text); m != nil {
		title = strings.TrimSpace(html.UnescapeString(m[1]))
	} else if m := titleRe.FindStringSubmatch(text); m != nil {
		title = strings.TrimSpace(html.UnescapeString(m[1]))
	}
	finalURL := rawURL
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	return &staticPage{html: text, finalURL: finalURL, title: title}, nil
}

// staticRoute 静态路：预抓 HTML 管道喂 monolith 内联（page 为空时现抓）。
func (e *WebpageEngine) staticRoute(ctx context.Context, rawURL string, opts DownloadOpts, tmpDir string, art *webpageArtifacts, note func(string), page *staticPage) error {
	if page == nil {
		note("静态抓取网页")
		p, err := e.fetchStaticPage(ctx, rawURL, opts)
		if err != nil {
			return err
		}
		page = p
		if detectChallenge(page.title, page.html) {
			return &EngineError{Code: "BOT_CHECK", Message: "被站点人机验证拦截，未存档验证页；可稍后重试或换出口"}
		}
	}
	art.title = page.title
	art.finalURL = page.finalURL
	art.videoCount = len(videoTagRe.FindAllString(page.html, -1))
	art.loginHint = passwordRe.MatchString(page.html)
	htmlPath := filepath.Join(tmpDir, "page.html")
	note("内联资源生成单 HTML")
	inlined, failed, err := e.runMonolith(ctx, monolithInput{
		stdinHTML: injectBaseHref(page.html, page.finalURL), baseURL: page.finalURL,
		cookieFile: opts.Cookies, proxy: opts.HTTPProxy, output: htmlPath,
	})
	art.inlined, art.failedRes = inlined, failed
	if err != nil {
		return err
	}
	art.htmlPath = htmlPath
	// 静态路 Markdown：从原始 HTML 粗提取正文（不用内联产物，data URI 会污染文本）。
	if md := htmlToMarkdownLite(page.html); strings.TrimSpace(md) != "" {
		p := filepath.Join(tmpDir, "page.md")
		full := webpageMarkdownHeader(art.title, page.finalURL) + md + "\n"
		if os.WriteFile(p, []byte(full), 0o644) == nil {
			art.mdPath = p
		}
	}
	if opts.WebpageScreenshot {
		art.notes = append(art.notes, "静态抓取无整页截图")
	}
	return nil
}

// ---- 等待/滚动/截图 ----

type pageProbe struct {
	Title       string `json:"title"`
	URL         string `json:"url"`
	ReadyState  string `json:"readyState"`
	TextLen     int    `json:"textLen"`
	Height      int    `json:"height"`
	ImgTotal    int    `json:"imgTotal"`
	ImgLoaded   int    `json:"imgLoaded"`
	HasPassword bool   `json:"hasPassword"`
	VideoCount  int    `json:"videoCount"`
	BodyHead    string `json:"bodyHead"`
}

func (e *WebpageEngine) probe(ctx context.Context, chrome *cdpClient) (*pageProbe, error) {
	raw, err := chrome.evaluate(ctx, pageProbeJS)
	if err != nil {
		return nil, err
	}
	var p pageProbe
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// waitDecision 等待判定纯函数：DOM 文本量与高度连续两次不变且 readyState
// 非 loading → 渲染稳定。networkidle 对长连接站永不成立，不用它。
func waitDecision(prev, cur *pageProbe, stableCount int) (done bool, nextStable int) {
	if cur == nil {
		return false, 0
	}
	if prev != nil && cur.TextLen == prev.TextLen && cur.Height == prev.Height &&
		cur.ReadyState != "loading" && cur.TextLen > 0 {
		stableCount++
	} else {
		stableCount = 0
	}
	return stableCount >= 2, stableCount
}

func (e *WebpageEngine) waitRendered(ctx context.Context, chrome *cdpClient, hard time.Duration, note func(string)) (*pageProbe, error) {
	deadline := time.Now().Add(hard)
	var prev *pageProbe
	stable := 0
	for {
		p, err := e.probe(ctx, chrome)
		if err == nil && p != nil {
			done, next := waitDecision(prev, p, stable)
			stable = next
			prev = p
			if done {
				return p, nil
			}
			if detectChallenge(p.Title, p.BodyHead) {
				return p, nil // 交上层统一报错
			}
		}
		if time.Now().After(deadline) {
			if prev != nil && prev.TextLen > 0 {
				note("页面渲染超时，用已渲染部分继续存档")
				return prev, nil
			}
			return nil, &EngineError{Code: "NET_TIMEOUT", Message: "网页打开超时（60s 内无内容），可稍后重试"}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// scrollLoad 分步滚动触发懒加载；返回是否因上限截断。
func (e *WebpageEngine) scrollLoad(ctx context.Context, chrome *cdpClient) bool {
	deadline := time.Now().Add(webpageScrollMaxTime)
	for step := 0; step < webpageScrollMaxSteps; step++ {
		if time.Now().After(deadline) {
			return true
		}
		raw, err := chrome.evaluate(ctx, scrollStepJS)
		if err != nil {
			return false
		}
		var st struct {
			AtBottom bool `json:"atBottom"`
		}
		_ = json.Unmarshal(raw, &st)
		select {
		case <-ctx.Done():
			return false
		case <-time.After(400 * time.Millisecond):
		}
		if st.AtBottom {
			return false
		}
	}
	// 步数用完还没到底 → 截断（无限流站点）
	raw, err := chrome.evaluate(ctx, scrollStepJS)
	if err == nil {
		var st struct {
			AtBottom bool `json:"atBottom"`
		}
		_ = json.Unmarshal(raw, &st)
		return !st.AtBottom
	}
	return true
}

func (e *WebpageEngine) waitImages(ctx context.Context, chrome *cdpClient, max time.Duration) {
	deadline := time.Now().Add(max)
	for time.Now().Before(deadline) {
		p, err := e.probe(ctx, chrome)
		if err != nil || p == nil || p.ImgTotal == 0 || p.ImgLoaded >= p.ImgTotal {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(400 * time.Millisecond):
		}
	}
}

func (e *WebpageEngine) screenshot(ctx context.Context, chrome *cdpClient) ([]byte, error) {
	// 整页高度（上限 20000px 防超大图吃内存）。
	raw, err := chrome.evaluate(ctx, `Math.min(Math.max(document.documentElement.scrollHeight, document.body.scrollHeight), 20000)`)
	if err != nil {
		return nil, err
	}
	var height float64
	_ = json.Unmarshal(raw, &height)
	if height < 900 {
		height = 900
	}
	raw, err = chrome.call(ctx, true, "Page.captureScreenshot", map[string]any{
		"format":                "png",
		"captureBeyondViewport": true,
		"clip": map[string]any{
			"x": 0, "y": 0, "width": 1280, "height": height, "scale": 1,
		},
	})
	if err != nil {
		return nil, err
	}
	var out struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.Data == "" {
		return nil, fmt.Errorf("截图数据为空")
	}
	return base64.StdEncoding.DecodeString(out.Data)
}

// ---- 资源上限 ----

// checkResourceLimits 列资源并 HEAD 查大小，返回要中和的 URL 与跳过计数。
// HEAD 不支持/无 Content-Length 的不拦（monolith 内联后总产物上限兜底）。
func (e *WebpageEngine) checkResourceLimits(ctx context.Context, pageURL string, opts DownloadOpts, chrome *cdpClient) ([]string, int) {
	raw, err := chrome.evaluate(ctx, resourceListJS)
	if err != nil {
		return nil, 0
	}
	var resources []string
	if json.Unmarshal(raw, &resources) != nil {
		return nil, 0
	}
	var blocked []string
	if len(resources) > webpageMaxResources {
		blocked = append(blocked, resources[webpageMaxResources:]...)
		resources = resources[:webpageMaxResources]
	}
	client, err := httpClientWithProxy(opts.HTTPProxy, 10*time.Second)
	if err != nil {
		return blocked, len(blocked)
	}
	var mu sync.Mutex
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for _, res := range resources {
		wg.Add(1)
		go func(res string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if resourceTooBig(ctx, client, res, opts.Cookies) {
				mu.Lock()
				blocked = append(blocked, res)
				mu.Unlock()
			}
		}(res)
	}
	wg.Wait()
	return blocked, len(blocked)
}

func resourceTooBig(ctx context.Context, client *http.Client, resURL, cookieFile string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, resURL, nil)
	if err != nil {
		return false
	}
	req.Header.Set("User-Agent", webpageUserAgent)
	if cookieFile != "" {
		if cookies, cerr := parseNetscapeCookies(cookieFile); cerr == nil {
			if hdr := cookieHeaderFor(cookies, resURL); hdr != "" {
				req.Header.Set("Cookie", hdr)
			}
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.ContentLength > webpageMaxResourceBytes
}

// ---- monolith ----

type monolithInput struct {
	targetURL  string // 静态路：直接抓
	stdinHTML  string // 渲染路：DOM 管道
	baseURL    string
	cookieFile string
	proxy      string
	output     string
}

// runMonolith 跑 monolith 内联，返回内联成功/失败资源数（数产物里的 data: 与外链）。
// 总产物超 200MB 时去图去字体重跑保正文。
func (e *WebpageEngine) runMonolith(ctx context.Context, in monolithInput) (int, int, error) {
	err := e.monolithOnce(ctx, in, false)
	if err != nil {
		return 0, 0, err
	}
	if st, serr := os.Stat(in.output); serr == nil && st.Size() > webpageMaxTotalBytes {
		if err := e.monolithOnce(ctx, in, true); err != nil {
			return 0, 0, err
		}
	}
	data, err := os.ReadFile(in.output)
	if err != nil {
		return 0, 0, &EngineError{Code: "ENGINE_ERROR", Message: "读取存档产物失败：" + err.Error()}
	}
	inlined, failed := countInlineCompleteness(string(data))
	return inlined, failed, nil
}

func (e *WebpageEngine) monolithOnce(ctx context.Context, in monolithInput, slim bool) error {
	args := []string{"-e", "-j", "-v", "-a", "-q", "-t", "30", "-u", webpageUserAgent}
	// -j 去脚本（离线存档不该跑原站 JS）、-v/-a 不内嵌音视频（体积爆炸，
	// 保留封面与原链接）、-e 单资源失败不整页失败。
	for _, d := range trackerDomains {
		args = append(args, "-d", d)
	}
	args = append(args, "-B")
	if slim {
		args = append(args, "-i", "-F")
	}
	if in.cookieFile != "" {
		args = append(args, "-C", in.cookieFile)
	}
	args = append(args, "-o", in.output)
	var stdin io.Reader
	if in.stdinHTML != "" {
		args = append(args, "-b", in.baseURL, "-")
		stdin = strings.NewReader(in.stdinHTML)
	} else {
		args = append(args, in.targetURL)
	}
	cmd := exec.CommandContext(ctx, e.MonolithBin, args...)
	cmd.Stdin = stdin
	cmd.Env = proxyEnv(in.proxy)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return classify(ctx.Err(), "")
		}
		detail := strings.TrimSpace(stderr.String())
		if len(detail) > 500 {
			detail = detail[:500]
		}
		return &EngineError{Code: "ENGINE_ERROR", Message: "网页内联失败", Detail: detail}
	}
	if st, err := os.Stat(in.output); err != nil || st.Size() == 0 {
		return &EngineError{Code: "NO_OUTPUT", Message: "网页内联未产出文件"}
	}
	return nil
}

// proxyEnv 给 monolith（reqwest）注入代理环境变量，同出口。
func proxyEnv(proxy string) []string {
	env := os.Environ()
	if strings.TrimSpace(proxy) == "" {
		return env
	}
	return append(env,
		"HTTP_PROXY="+proxy, "HTTPS_PROXY="+proxy,
		"http_proxy="+proxy, "https_proxy="+proxy,
		"ALL_PROXY="+proxy, "all_proxy="+proxy,
	)
}

var (
	dataURIRe = regexp.MustCompile(`(?:src|href)=["']data:`)
	extRefRe  = regexp.MustCompile(`(?:src|href)=["']https?://`)
	skippedRe = regexp.MustCompile(`data-raccoon-skipped=`)
)

// countInlineCompleteness 数内联成功（data: URI）与仍外链的资源数。
func countInlineCompleteness(htmlText string) (inlined, external int) {
	// <base href> 是我们注入的回链兜底，不是未内联资源，不计数。
	htmlText = regexp.MustCompile(`(?is)<base[^>]*>`).ReplaceAllString(htmlText, "")
	inlined = len(dataURIRe.FindAllString(htmlText, -1))
	external = len(extRefRe.FindAllString(htmlText, -1))
	return inlined, external
}

// ---- 工具 ----

func injectBaseHref(dom, base string) string {
	if strings.Contains(strings.ToLower(dom), "<base ") {
		return dom
	}
	tag := `<base href="` + html.EscapeString(base) + `">`
	lower := strings.ToLower(dom)
	if i := strings.Index(lower, "<head"); i >= 0 {
		if j := strings.Index(dom[i:], ">"); j >= 0 {
			pos := i + j + 1
			return dom[:pos] + tag + dom[pos:]
		}
	}
	return tag + dom
}

func webpageMarkdownHeader(title, rawURL string) string {
	var sb strings.Builder
	if strings.TrimSpace(title) != "" {
		sb.WriteString("# " + strings.TrimSpace(title) + "\n\n")
	}
	sb.WriteString("> 来源：" + rawURL + "\n> 存档时间：" +
		time.Now().Format("2006-01-02 15:04") + "\n\n")
	return sb.String()
}

var filenameUnsafeRe = regexp.MustCompile(`[\\/:*?"<>|\x00-\x1f]+`)

func webpageBaseName(title, rawURL string) string {
	name := strings.TrimSpace(filenameUnsafeRe.ReplaceAllString(title, " "))
	name = strings.Join(strings.Fields(name), " ")
	if name == "" {
		name = hostOf(rawURL)
	}
	// 按字节截断防超长文件名（中文 3 字节/字）。
	for len(name) > 120 {
		name = name[:len(name)-1]
	}
	name = strings.TrimSpace(strings.ToValidUTF8(name, ""))
	if host := hostOf(rawURL); host != "" && !strings.Contains(name, host) {
		name += " [" + host + "]"
	}
	return name
}

func uniquePath(path string) string {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return path
	}
	ext := filepath.Ext(path)
	stem := strings.TrimSuffix(path, ext)
	for i := 2; ; i++ {
		p := fmt.Sprintf("%s-%d%s", stem, i, ext)
		if _, err := os.Stat(p); os.IsNotExist(err) {
			return p
		}
	}
}

// htmlToMarkdownLite 静态路粗提取：去脚本/样式/导航标签后取文本段落。
func htmlToMarkdownLite(htmlText string) string {
	s := htmlText
	for _, tag := range []string{"script", "style", "noscript", "nav", "header", "footer", "svg"} {
		s = regexp.MustCompile(`(?is)<`+tag+`[^>]*>.*?</`+tag+`>`).ReplaceAllString(s, "")
	}
	s = regexp.MustCompile(`(?is)<h([1-6])[^>]*>(.*?)</h[1-6]>`).ReplaceAllStringFunc(s, func(m string) string {
		sub := regexp.MustCompile(`(?is)<h([1-6])[^>]*>(.*?)</h[1-6]>`).FindStringSubmatch(m)
		level := int(sub[1][0] - '0')
		return "\n\n" + strings.Repeat("#", level) + " " + stripTags(sub[2]) + "\n\n"
	})
	s = regexp.MustCompile(`(?is)</(p|div|li|tr|section|article)>`).ReplaceAllString(s, "\n\n")
	s = regexp.MustCompile(`(?is)<br[^>]*>`).ReplaceAllString(s, "\n")
	s = stripTags(s)
	s = html.UnescapeString(s)
	lines := []string{}
	for _, ln := range strings.Split(s, "\n") {
		ln = strings.TrimSpace(ln)
		if ln != "" {
			lines = append(lines, ln)
		}
	}
	return strings.Join(lines, "\n\n")
}

func stripTags(s string) string {
	return regexp.MustCompile(`(?s)<[^>]+>`).ReplaceAllString(s, "")
}

// ---- Cookie / HTTP ----

type netscapeCookie struct {
	Domain string
	Path   string
	Secure bool
	Name   string
	Value  string
}

func parseNetscapeCookies(path string) ([]netscapeCookie, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []netscapeCookie
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) < 7 {
			continue
		}
		out = append(out, netscapeCookie{
			Domain: f[0], Path: f[2], Secure: strings.EqualFold(f[3], "TRUE"),
			Name: f[5], Value: f[6],
		})
	}
	return out, nil
}

// cookiesForURL 只挑域名匹配的 Cookie（凭据不串站）。
func cookiesForURL(cookies []netscapeCookie, rawURL string) []netscapeCookie {
	host := hostOf(rawURL)
	if host == "" {
		return nil
	}
	var out []netscapeCookie
	for _, ck := range cookies {
		d := strings.TrimPrefix(strings.ToLower(ck.Domain), ".")
		if host == d || strings.HasSuffix(host, "."+d) {
			out = append(out, ck)
		}
	}
	return out
}

func cookieHeaderFor(cookies []netscapeCookie, rawURL string) string {
	matched := cookiesForURL(cookies, rawURL)
	parts := make([]string, 0, len(matched))
	for _, ck := range matched {
		parts = append(parts, ck.Name+"="+ck.Value)
	}
	return strings.Join(parts, "; ")
}

func httpClientWithProxy(proxy string, timeout time.Duration) (*http.Client, error) {
	tr := &http.Transport{}
	if strings.TrimSpace(proxy) != "" {
		pu, err := url.Parse(proxy)
		if err != nil {
			return nil, err
		}
		tr.Proxy = http.ProxyURL(pu)
	}
	return &http.Client{Transport: tr, Timeout: timeout}, nil
}
