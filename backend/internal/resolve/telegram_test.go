package resolve

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestIsTelegramURL(t *testing.T) {
	yes := []string{
		"https://t.me/pppp1993/37828",
		"https://t.me/s/telegram/452",
		"https://telegram.me/telegram/441",
		"https://t.me/telegram/441?embed=1",
	}
	for _, u := range yes {
		if !IsTelegramURL(u) {
			t.Errorf("IsTelegramURL(%q) 应为 true", u)
		}
	}
	no := []string{
		"https://t.me/telegram",            // 频道主页不劫持
		"https://t.me/joinchat/AAAAAEabc",  // 邀请链接
		"https://t.me/c/1234567890/42",     // 私有频道形态
		"https://t.me/addstickers/abc",     // 贴纸包
		"https://example.com/telegram/441", // 非 TG 域
		"https://t.me/telegram/abc",        // 非数字帖子 ID
	}
	for _, u := range no {
		if IsTelegramURL(u) {
			t.Errorf("IsTelegramURL(%q) 应为 false", u)
		}
	}
}

// 真实 fixture：2026-12-30 线上抓取的 embed 页（telegram 官方频道）。
func TestTelegramParseEmbedFixtures(t *testing.T) {
	video, err := os.ReadFile("testdata/telegram_embed_video.html")
	if err != nil {
		t.Fatal(err)
	}
	res, err := telegramParseEmbed(string(video), "telegram", "441")
	if err != nil {
		t.Fatalf("视频帖解析失败: %v", err)
	}
	if !strings.Contains(res.MediaURL, "telesco.pe") || !strings.Contains(res.MediaURL, ".mp4") {
		t.Errorf("视频直链不对: %s", res.MediaURL)
	}
	if res.Platform != "telegram" || res.VideoID != "telegram_441" {
		t.Errorf("平台/ID 不对: %s %s", res.Platform, res.VideoID)
	}
	if res.Title == "" || res.Uploader == "" || res.AiredAt == 0 {
		t.Errorf("元数据缺失: %+v", res)
	}

	photo, err := os.ReadFile("testdata/telegram_embed_photo.html")
	if err != nil {
		t.Fatal(err)
	}
	res, err = telegramParseEmbed(string(photo), "telegram", "452")
	if err != nil {
		t.Fatalf("图片帖解析失败: %v", err)
	}
	if !strings.Contains(res.MediaURL, "telesco.pe") {
		t.Errorf("图片直链不对: %s", res.MediaURL)
	}
}

// 真实 fixture：pppp1993 频道被网页端以色情内容封禁展示——
// 必须如实报 NOT_SUPPORTED 类错误并透传原文，不许再变 NO_OUTPUT。
func TestTelegramParseEmbedRestricted(t *testing.T) {
	page, err := os.ReadFile("testdata/telegram_embed_restricted.html")
	if err != nil {
		t.Fatal(err)
	}
	_, err = telegramParseEmbed(string(page), "pppp1993", "37828")
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("期望 ErrUnsupported，实际 %v", err)
	}
	if !strings.Contains(err.Error(), "pornographic") {
		t.Errorf("错误应透传 Telegram 原文: %v", err)
	}
}

func TestTelegramParseEmbedTextOnlyAndMismatch(t *testing.T) {
	textOnly := `<div data-post="chan/1"></div><div class="tgme_widget_message_text js-message_text" dir="auto">hello</div>`
	if _, err := telegramParseEmbed(textOnly, "chan", "1"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("纯文本帖期望 ErrUnsupported，实际 %v", err)
	}
	mismatch := `<div data-post="other/9"></div><video src="https://cdn1.telesco.pe/file/x.mp4" class="tgme_widget_message_video"></video>`
	if _, err := telegramParseEmbed(mismatch, "chan", "1"); !errors.Is(err, ErrUpstream) {
		t.Errorf("串帖期望 ErrUpstream，实际 %v", err)
	}
}

func TestResolveTelegramViaTestServer(t *testing.T) {
	page, err := os.ReadFile("testdata/telegram_embed_video.html")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/telegram/441" || r.URL.Query().Get("embed") != "1" {
			t.Errorf("请求路径不对: %s", r.URL)
		}
		_, _ = w.Write(page)
	}))
	defer srv.Close()
	old := telegramBase
	telegramBase = srv.URL
	defer func() { telegramBase = old }()

	res, err := ResolveTelegram(context.Background(), "https://t.me/telegram/441", srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.MediaURLs) == 0 || res.MediaURLs[0] != res.MediaURL {
		t.Errorf("MediaURLs 不对: %v", res.MediaURLs)
	}
	if _, err := ResolveTelegram(context.Background(), "https://example.com/x/1", srv.Client()); !errors.Is(err, ErrNotTelegram) {
		t.Errorf("非 TG 链接期望 ErrNotTelegram，实际 %v", err)
	}
}

func TestTelegramParseEmbedDocumentWrap(t *testing.T) {
	// 视频以文件形态发送：embed 只有 document_wrap 直链，也要抓到。
	page := `<div data-post="chan/2"></div><a class="tgme_widget_message_document_wrap" href="https://cdn1.telesco.pe/file/ep1.mp4"><div class="tgme_widget_message_document">ep1.mp4</div></a>`
	res, err := telegramParseEmbed(page, "chan", "2")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.MediaURLs) != 1 || res.MediaURLs[0] != "https://cdn1.telesco.pe/file/ep1.mp4" {
		t.Fatalf("document 直链未抓到: %v", res.MediaURLs)
	}
}
