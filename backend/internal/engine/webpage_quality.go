package engine

// webpage_quality.go：静态抓取质量门（静态优先改造）。
//
// 顺序反转后静态路先跑，质量门判定静态 HTML 是否完整：不达标升级
// 浏览器渲染路重抓。阈值保守——宁可多渲染一次，不许存残页报成功。
// 但有一个关键例外：页面根本没有脚本、也没有懒加载占位时，渲染
// 不可能变出更多内容，短页面也直接接受（静态文章/文档/公众号的常态）。
//
// 指标：正文文本长度、图片真实地址占比（data-src/占位图识别）、
// 脚本与正文占比、SPA 挂载点空壳、软登录墙/验证页特征。

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// staticQuality 静态 HTML 质量评估结果。
type staticQuality struct {
	Score     int      // 0-100，<70 升级渲染
	Upgrade   bool     // 是否升级浏览器渲染
	Challenge bool     // 验证页特征（升级渲染仍命中则 BOT_CHECK）
	Reasons   []string // 扣分/升级原因（写任务事件）
	TextRunes int      // 正文文本字数
	ImgTotal  int
	ImgLazy   int // 只有 data-src/占位、静态抓不到真图的张数
	HasScript bool
}

const webpageQualityThreshold = 70

var (
	scriptBlockRe = regexp.MustCompile(`(?is)<script[^>]*>(.*?)</script>`)
	styleBlockRe  = regexp.MustCompile(`(?is)<style[^>]*>.*?</style>`)
	noscriptRe    = regexp.MustCompile(`(?is)<noscript[^>]*>.*?</noscript>`)
	imgTagRe      = regexp.MustCompile(`(?is)<img[^>]*>`)
	attrRe        = regexp.MustCompile(`(?is)\b(src|data-src|data-original|data-lazy-src|data-url)\s*=\s*["']([^"']*)["']`)
	mountShellRe  = regexp.MustCompile(`(?is)<div[^>]+id=["'](app|root|__next|__nuxt|__svelte|q-app)["'][^>]*>(.*?)</div>`)
	passwordRe    = regexp.MustCompile(`(?is)<input[^>]+type=["']password["']`)
	videoTagRe    = regexp.MustCompile(`(?is)<video[\s>]`)
	// 只收「动作型」话术：会员专属/开通会员这类词会出现在已登录拿到的
	// 文章标题里，收进来会把完整页误判成墙（E2E 实测）。
	softWallPhrases = []string{
		"登录后查看", "登录后阅读", "请登录", "登录查看全文", "开通会员后",
		"付费阅读", "订阅后查看", "sign in to continue",
		"log in to continue", "subscribe to continue",
	}
	loadingPhrases = []string{
		"加载中", "loading...", "loading…", "请稍候", "正在加载",
	}
)

// assessStaticHTML 评估静态 HTML 完整度。title 供验证页检测。
func assessStaticHTML(title, htmlText string) staticQuality {
	q := staticQuality{Score: 100}
	lower := strings.ToLower(htmlText)

	if detectChallenge(title, htmlText) {
		q.Challenge = true
		q.Score = 0
		q.Upgrade = true
		q.Reasons = append(q.Reasons, "命中人机验证页特征")
		return q
	}

	// 脚本体积与正文文本。
	scriptBytes := 0
	for _, m := range scriptBlockRe.FindAllStringSubmatch(htmlText, -1) {
		scriptBytes += len(m[1])
	}
	q.HasScript = strings.Contains(lower, "<script")
	text := visibleText(htmlText)
	q.TextRunes = utf8.RuneCountInString(text)

	// 图片真实地址占比。
	for _, tag := range imgTagRe.FindAllString(htmlText, -1) {
		q.ImgTotal++
		if imgIsLazyOnly(tag) {
			q.ImgLazy++
		}
	}

	// SPA 挂载点空壳：挂载 div 内几乎无文本 + 有脚本 → 内容全靠 JS 渲染。
	shell := false
	if m := mountShellRe.FindStringSubmatch(htmlText); m != nil {
		inner := visibleText(m[2])
		if utf8.RuneCountInString(inner) < 50 && q.HasScript {
			shell = true
		}
	}
	if shell {
		q.Score -= 60
		q.Reasons = append(q.Reasons, "SPA 挂载点为空壳，正文靠 JS 渲染")
	}

	// 正文过短：有脚本时可能是未渲染完；无脚本时渲染也变不出内容，不扣。
	if q.HasScript {
		switch {
		case q.TextRunes < 100:
			q.Score -= 50
			q.Reasons = append(q.Reasons, fmt.Sprintf("正文仅 %d 字，疑似未渲染", q.TextRunes))
		case q.TextRunes < 300:
			q.Score -= 30
			q.Reasons = append(q.Reasons, fmt.Sprintf("正文仅 %d 字，偏短", q.TextRunes))
		}
		// 脚本占比高而正文少：典型 SPA/骨架屏。
		if len(htmlText) > 0 && float64(scriptBytes)/float64(len(htmlText)) > 0.5 && q.TextRunes < 1000 {
			q.Score -= 25
			q.Reasons = append(q.Reasons, "脚本占页面体积过半而正文偏少")
		}
		// 加载中占位文案 + 正文短。
		if q.TextRunes < 300 {
			for _, p := range loadingPhrases {
				if strings.Contains(lower, p) {
					q.Score -= 20
					q.Reasons = append(q.Reasons, "页面含「加载中」占位文案")
					break
				}
			}
		}
	}

	// 懒加载图片：静态抓不到真图，渲染滚动后才换上真实地址。
	if q.ImgLazy > 0 {
		ratio := float64(q.ImgLazy) / float64(q.ImgTotal)
		switch {
		case q.ImgLazy >= 2 && ratio > 0.3:
			q.Score -= 40
			q.Reasons = append(q.Reasons, fmt.Sprintf("%d/%d 张图片只有懒加载占位", q.ImgLazy, q.ImgTotal))
		case ratio > 0.5:
			q.Score -= 25
			q.Reasons = append(q.Reasons, fmt.Sprintf("%d/%d 张图片只有懒加载占位", q.ImgLazy, q.ImgTotal))
		}
	}

	// 软登录墙：密码框/登录付费话术 + 正文不长 → 静态可能只拿到摘要。
	// 升级渲染让 Cookie 登录态在浏览器里生效；渲染后仍是墙则 loginHint 明示。
	softWall := passwordRe.MatchString(htmlText)
	if !softWall {
		for _, p := range softWallPhrases {
			if strings.Contains(lower, strings.ToLower(p)) {
				softWall = true
				break
			}
		}
	}
	if softWall && q.TextRunes < 1000 {
		q.Score -= 35
		q.Reasons = append(q.Reasons, "疑似登录/付费墙，静态可能只拿到摘要")
	}

	if q.Score < 0 {
		q.Score = 0
	}
	q.Upgrade = q.Score < webpageQualityThreshold
	return q
}

// visibleText 去脚本/样式/导航等非正文标签后的文本（空白折叠）。
func visibleText(htmlText string) string {
	s := scriptBlockRe.ReplaceAllString(htmlText, "")
	s = styleBlockRe.ReplaceAllString(s, "")
	s = noscriptRe.ReplaceAllString(s, "")
	for _, tag := range []string{"nav", "header", "footer", "svg"} {
		s = regexp.MustCompile(`(?is)<`+tag+`[^>]*>.*?</`+tag+`>`).ReplaceAllString(s, "")
	}
	s = stripTags(s)
	return strings.Join(strings.Fields(s), " ")
}

// imgIsLazyOnly 图片是否只有懒加载占位：无 src、src 是占位图/data URI 小图，
// 真实地址藏在 data-src 等属性里。src 本身是真实地址（哪怕同时有 data-src）
// 时静态路能抓到，不算占位。
func imgIsLazyOnly(tag string) bool {
	attrs := map[string]string{}
	for _, m := range attrRe.FindAllStringSubmatch(tag, -1) {
		attrs[strings.ToLower(m[1])] = strings.TrimSpace(m[2])
	}
	src := attrs["src"]
	if src != "" && !isPlaceholderSrc(src) {
		return false
	}
	// src 缺失/占位，且有懒加载属性指向真实地址 → 静态抓不到。
	for _, k := range []string{"data-src", "data-original", "data-lazy-src", "data-url"} {
		if v := attrs[k]; v != "" && !isPlaceholderSrc(v) {
			return true
		}
	}
	// src 缺失且无懒加载属性：图片本就无源，不计占位（渲染也救不回）。
	return false
}

func isPlaceholderSrc(src string) bool {
	s := strings.ToLower(src)
	if strings.HasPrefix(s, "data:") {
		// 内联小图多为占位/spacer；大 data URI 是真图已内联。
		return len(src) < 1024
	}
	for _, p := range []string{"placeholder", "spacer", "blank.gif", "transparent", "1x1", "loading.gif", "grey.gif", "gray.gif"} {
		if strings.Contains(s, p) {
			return true
		}
	}
	return false
}
