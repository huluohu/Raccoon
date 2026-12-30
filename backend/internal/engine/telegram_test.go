package engine

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/huluohu/raccoon/internal/resolve"
)

func TestEngineFor_Telegram(t *testing.T) {
	s := &Set{
		YTDLP:    NewYTDLP("yt-dlp", "ffmpeg"),
		Telegram: NewTelegramEngine(NewYTDLP("yt-dlp", "ffmpeg")),
	}
	if got := s.EngineFor("https://t.me/pppp1993/37828"); got != Engine(s.Telegram) {
		t.Errorf("频道帖子应走 Telegram 引擎，实际 %T", got)
	}
	if got := s.EngineFor("https://t.me/s/telegram/452"); got != Engine(s.Telegram) {
		t.Errorf("/s/ 形态应走 Telegram 引擎，实际 %T", got)
	}
	// 频道主页/邀请链接不劫持，回退 yt-dlp。
	if got := s.EngineFor("https://t.me/telegram"); got != Engine(s.YTDLP) {
		t.Errorf("频道主页应回退 yt-dlp，实际 %T", got)
	}
	if got := PlatformGuess("https://t.me/pppp1993/37828"); got != "telegram" {
		t.Errorf("PlatformGuess = %q，期望 telegram", got)
	}
}

func TestTelegramEngineErrMapping(t *testing.T) {
	cases := []struct {
		err      error
		code     string
		contains string
	}{
		{fmt.Errorf("%w：Telegram 网页端不展示该频道帖子（pornographic）", resolve.ErrUnsupported), "NOT_SUPPORTED", "pornographic"},
		{resolve.ErrNotFound, "NOT_FOUND", ""},
		{resolve.ErrUpstream, "UPSTREAM_BROKEN", ""},
		{resolve.ErrNotTelegram, "NOT_FOUND", "不是可解析的 Telegram"},
	}
	for _, c := range cases {
		got := telegramEngineErr(c.err)
		var ee *EngineError
		if !errors.As(got, &ee) {
			t.Fatalf("期望 EngineError，实际 %T", got)
		}
		if ee.Code != c.code {
			t.Errorf("%v → code %q，期望 %q", c.err, ee.Code, c.code)
		}
		if c.contains != "" && !strings.Contains(ee.Message, c.contains) {
			t.Errorf("message %q 应含 %q", ee.Message, c.contains)
		}
	}
}
