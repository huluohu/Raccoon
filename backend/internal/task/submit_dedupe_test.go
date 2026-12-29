package task

// submit_dedupe_test.go：按来源的判重口径（2026-12-29 用户裁决「不要乱拦截」）。
//
// Web 手动提交与 Muse（AI 助手在对话里替用户推的链接：api 来源 + muse: 前缀的
// source_ref）不判重：每一条都是用户亲手下的指令，同链接再提交就是想再下一次。
// 订阅/直播轮询与其余消息集成通道（Telegram / 微信 ClawBot / 公众号）保留判重——
// 那是防重复下载的功能依赖。

import (
	"testing"
)

func TestSubmit_DedupeBySource(t *testing.T) {
	const url = "https://www.bilibili.com/video/BV1xx411c7mD"
	cases := []struct {
		source, ref string
		wantDedupe  bool
	}{
		{SourceWeb, "", false},
		{SourceAPI, MuseSourceRefPrefix + "tok_1", false},
		{SourceAPI, "wechat:user1", true},
		{SourceAPI, "", true},
		{SourceTelegram, "123", true},
		{SourceClawBot, "clawbot:wx", true},
		{SourceSubscription, "sub_1", true},
	}
	for _, c := range cases {
		m := newExtTestManager(t)
		first, err := m.Submit([]SubmitItem{{URL: url}}, c.source, c.ref)
		if err != nil || len(first) != 1 || first[0].Task == nil {
			t.Fatalf("%s/%q：首次提交应建任务（err=%v，%+v）", c.source, c.ref, err, first)
		}
		if first[0].Task.Source != c.source || first[0].Task.SourceRef != c.ref {
			t.Errorf("%s/%q：落库来源不符，实际 %q/%q", c.source, c.ref, first[0].Task.Source, first[0].Task.SourceRef)
		}
		second, err := m.Submit([]SubmitItem{{URL: url}}, c.source, c.ref)
		if err != nil || len(second) != 1 {
			t.Fatalf("%s/%q：二次提交出错（err=%v，%+v）", c.source, c.ref, err, second)
		}
		switch {
		case c.wantDedupe && (second[0].Task != nil || second[0].ExistingID != first[0].Task.ID):
			t.Errorf("%s/%q：同链接活跃中应判重并回 existing_task_id，实际 %+v", c.source, c.ref, second[0])
		case !c.wantDedupe && (second[0].Task == nil || second[0].ExistingID != "" || second[0].Task.ID == first[0].Task.ID):
			t.Errorf("%s/%q：同链接应直接再入队（不拦截），实际 %+v", c.source, c.ref, second[0])
		}
	}
}

func TestFromMuse(t *testing.T) {
	if !FromMuse(SourceAPI, "muse:tok_1") || FromMuse(SourceAPI, "muse") && !FromMuse(SourceAPI, "muse:") {
		t.Errorf("api + muse: 前缀应判为 Muse")
	}
	for _, c := range [][2]string{{SourceWeb, "muse:tok_1"}, {SourceAPI, "wechat:user"}, {SourceAPI, ""}, {SourceTelegram, "muse:x"}} {
		if FromMuse(c[0], c[1]) {
			t.Errorf("%q/%q 不应判为 Muse", c[0], c[1])
		}
	}
}
