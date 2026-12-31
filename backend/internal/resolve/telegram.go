package resolve

// telegram.go：Telegram 频道帖子解析（embed 公开页路线）。
//
// 链路（2026-12-30 线上实测）：t.me/{channel}/{post_id} 本体是 JS 空壳
// （yt-dlp generic 抓不到媒体、退出 0 无产物 → NO_OUTPUT）；
// 同帖加 ?embed=1 返回服务端渲染的 widget 页，内含
// tgme_widget_message_video 的 <video src> 直链（cdn*.telesco.pe mp4）与
// tgme_widget_message_photo_wrap 的 background-image 图片直链，无需凭据。
// 频道被网页端限制展示时 embed 页给 tgme_widget_message_error 说明
// （实测 pppp1993：「This channel can't be displayed because it was used
// to spread pornographic content.」），必须如实透传，不得谎报成无产物。
// 私有频道/禁止保存的帖子 embed 页同样无媒体，按错误文案分类。

import (
	"context"
	"fmt"
	"html"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// 线上基址，测试可注入替换（httptest 替身站）。
var telegramBase = "https://t.me"

const telegramUA = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0 Safari/537.36"

// telegramPostRe 频道帖子路径：/{channel}/{post_id} 或 /s/{channel}/{post_id}。
var telegramPostRe = regexp.MustCompile(`^/(?:s/)?([A-Za-z][A-Za-z0-9_]{3,})/(\d+)/?$`)

// telegramReserved 保留路径首段（非频道名）：邀请/贴纸/分享等形态不劫持。
var telegramReserved = map[string]bool{
	"s": true, "joinchat": true, "addstickers": true, "addemoji": true,
	"share": true, "proxy": true, "socks": true, "setlanguage": true,
	"iv": true, "c": true, "addlist": true, "boost": true,
}

// IsTelegramURL 判断是否**本层支持**的 Telegram 频道帖子入口。
// 只收公开频道帖子（/{channel}/{id}、/s/{channel}/{id}）；
// 频道主页、邀请链接、私有频道 /c/ 形态不收，回退 yt-dlp。
func IsTelegramURL(rawURL string) bool {
	host := strings.ToLower(hostOfURL(rawURL))
	if host != "t.me" && host != "telegram.me" && host != "telegram.dog" {
		return false
	}
	_, _, ok := TelegramPostParts(rawURL)
	return ok
}

// TelegramPostParts 提取频道名与帖子 ID（MTProto 回退下载用）。
func TelegramPostParts(rawURL string) (channel, postID string, ok bool) {
	s := strings.TrimSpace(rawURL)
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	idx := strings.Index(s, "://")
	if idx < 0 {
		return "", "", false
	}
	rest := s[idx+3:]
	slash := strings.Index(rest, "/")
	if slash < 0 {
		return "", "", false
	}
	m := telegramPostRe.FindStringSubmatch(rest[slash:])
	if m == nil || telegramReserved[strings.ToLower(m[1])] {
		return "", "", false
	}
	return m[1], m[2], true
}

// ResolveTelegram 解析 Telegram 频道帖子，返回媒体直链与元数据。
// hc 传 nil 用默认客户端。组图/多视频帖 MediaURLs 含全部媒体，
// MediaURL 为第一个（兼容单媒体消费方）。
func ResolveTelegram(ctx context.Context, rawURL string, hc *http.Client) (*Resolution, error) {
	channel, postID, ok := TelegramPostParts(rawURL)
	if !ok {
		return nil, ErrNotTelegram
	}
	if hc == nil {
		hc = &http.Client{Timeout: RequestTimeout}
	}
	page, err := telegramFetch(ctx, hc, telegramBase+"/"+channel+"/"+postID+"?embed=1")
	if err != nil {
		return nil, err
	}
	return telegramParseEmbed(page, channel, postID)
}

func telegramFetch(ctx context.Context, hc *http.Client, pageURL string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil)
	if err != nil {
		return "", fmt.Errorf("%w：%v", ErrUpstream, err)
	}
	req.Header.Set("User-Agent", telegramUA)
	resp, err := hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w：%v", ErrUpstream, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return "", fmt.Errorf("%w：Telegram 帖子页 404", ErrNotFound)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%w：Telegram 帖子页 HTTP %d", ErrUpstream, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", fmt.Errorf("%w：%v", ErrUpstream, err)
	}
	return string(body), nil
}

var (
	tgErrorRe   = regexp.MustCompile(`(?s)tgme_widget_message_error[^>]*>(.*?)</div>`)
	tgVideoRe   = regexp.MustCompile(`<video[^>]+src="([^"]+)"[^>]*class="tgme_widget_message_video`)
	tgVideoRe2  = regexp.MustCompile(`class="tgme_widget_message_video[^"]*"[^>]*src="([^"]+)"`)
	tgPhotoRe   = regexp.MustCompile(`tgme_widget_message_photo_wrap[^>]*background-image:url\('([^']+)'\)`)
	tgDocRe     = regexp.MustCompile(`<a[^>]+class="tgme_widget_message_document_wrap[^"]*"[^>]+href="([^"]+)"`)
	tgDocRe2    = regexp.MustCompile(`<a[^>]+href="([^"]+)"[^>]+class="tgme_widget_message_document_wrap`)
	tgThumbRe   = regexp.MustCompile(`tgme_widget_message_video_thumb[^>]*background-image:url\('([^']+)'\)`)
	tgTextRe    = regexp.MustCompile(`(?s)tgme_widget_message_text[^>]*>(.*?)</div>`)
	tgOwnerRe   = regexp.MustCompile(`(?s)tgme_widget_message_owner_name[^>]*>(?:<span[^>]*>)?(.*?)(?:</span>)?</a>`)
	tgDateRe    = regexp.MustCompile(`<time datetime="([^"]+)"`)
	tgTagRe     = regexp.MustCompile(`<[^>]+>`)
	tgDataPostR = regexp.MustCompile(`data-post="([^"]+)"`)
)

// telegramParseEmbed 从 embed 页 HTML 抽媒体与元数据（纯函数，fixture 锁定）。
func telegramParseEmbed(page, channel, postID string) (*Resolution, error) {
	if m := tgErrorRe.FindStringSubmatch(page); m != nil {
		msg := strings.TrimSpace(html.UnescapeString(tgTagRe.ReplaceAllString(m[1], "")))
		lower := strings.ToLower(msg)
		switch {
		case strings.Contains(lower, "not found"):
			return nil, fmt.Errorf("%w：Telegram 帖子不存在（%s）", ErrNotFound, msg)
		default:
			// 频道被网页端限制展示（违规封禁/私有/禁止保存等）：如实透传原文，
			// 公开页路线拿不到媒体，重试无用。
			return nil, fmt.Errorf("%w：Telegram 网页端不展示该频道帖子，公开页无法解析媒体（%s）", ErrUnsupported, msg)
		}
	}
	// 防串帖：embed 页 data-post 必须与请求帖子一致（重定向到别帖时宁可报错）。
	if m := tgDataPostR.FindStringSubmatch(page); m != nil &&
		!strings.EqualFold(m[1], channel+"/"+postID) {
		return nil, fmt.Errorf("%w：Telegram embed 页返回了其他帖子（%s）", ErrUpstream, m[1])
	}

	var media []string
	for _, m := range tgVideoRe.FindAllStringSubmatch(page, -1) {
		media = append(media, html.UnescapeString(m[1]))
	}
	if len(media) == 0 {
		for _, m := range tgVideoRe2.FindAllStringSubmatch(page, -1) {
			media = append(media, html.UnescapeString(m[1]))
		}
	}
	for _, m := range tgPhotoRe.FindAllStringSubmatch(page, -1) {
		media = append(media, html.UnescapeString(m[1]))
	}
	// 视频以文件形态发送时 embed 给 document_wrap 直链；不抓它，
	// 公开页路线会误报无媒体（链接预览图不在此列，不冒充媒体）。
	for _, re := range []*regexp.Regexp{tgDocRe, tgDocRe2} {
		for _, m := range re.FindAllStringSubmatch(page, -1) {
			media = append(media, html.UnescapeString(m[1]))
		}
	}
	media = dedupeStrings(media)
	if len(media) == 0 {
		if strings.Contains(page, "tgme_widget_message_text") {
			return nil, fmt.Errorf("%w：该 Telegram 帖子是纯文本，没有可下载的媒体", ErrUnsupported)
		}
		return nil, fmt.Errorf("%w：Telegram embed 页未给出媒体（频道可能私有或禁止保存）", ErrUnsupported)
	}

	res := &Resolution{
		Platform:  "telegram",
		VideoID:   channel + "_" + postID,
		MediaURL:  media[0],
		MediaURLs: media,
	}
	if m := tgTextRe.FindStringSubmatch(page); m != nil {
		text := strings.TrimSpace(html.UnescapeString(tgTagRe.ReplaceAllString(
			strings.ReplaceAll(m[1], "<br/>", " "), "")))
		res.Description = text
		res.Title = truncateRunes(text, 80)
	}
	if res.Title == "" {
		res.Title = "Telegram " + channel + " #" + postID
	}
	if m := tgOwnerRe.FindStringSubmatch(page); m != nil {
		res.Uploader = strings.TrimSpace(html.UnescapeString(tgTagRe.ReplaceAllString(m[1], "")))
	}
	if res.Uploader == "" {
		res.Uploader = channel
	}
	if m := tgThumbRe.FindStringSubmatch(page); m != nil {
		res.Thumbnail = html.UnescapeString(m[1])
	} else if len(media) > 0 && !strings.Contains(media[0], ".mp4") {
		res.Thumbnail = media[0]
	}
	if m := tgDateRe.FindStringSubmatch(page); m != nil {
		if t, err := time.Parse(time.RFC3339, m[1]); err == nil {
			res.AiredAt = t.Unix()
		}
	}
	return res, nil
}

func dedupeStrings(in []string) []string {
	seen := map[string]bool{}
	out := in[:0]
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return strings.TrimSpace(string(r[:n]))
}
