package engine

// direct_name_test.go：直链下载的安全命名。
//
// E2E 实测（2026-12-23 一次性容器）：generic extractor 把 302 目标 CDN URL
// 当 %(title)s（含 ？｜&=/ 等字符），--write-info-json 按 %(title)s 起文件名
// 直接写盘失败（"Cannot write video metadata to JSON file"），三次重试全灭。
// 平台引擎（抖音/芒果TV/视频号直链）手里有干净的标题与原生 ID，
// 必须自己构造确定性模板，不吃 generic 的脏 title。

import "testing"

func TestDirectNameTmpl(t *testing.T) {
	cases := []struct {
		title, id, want string
	}{
		{"正常标题", "vid123", "正常标题 [vid123].%(ext)s"},
		// CDN 302 目标的脏名：路径分隔符与空字节必须清掉（防目录穿越/写失败）
		{"a/b\\c\x00d", "v1", "a_b_c_d [v1].%(ext)s"},
		// 空标题：兜底用平台前缀，避免模板里出现空段
		{"", "v2", "video [v2].%(ext)s"},
		// 超长中文标题按字节截断：预算 200-len(" [v3].")-16=177 字节=59 字
		{makeLong(200), "v3", makeLong(59) + " [v3].%(ext)s"},
	}
	for _, c := range cases {
		if got := directNameTmpl(c.title, c.id); got != c.want {
			t.Errorf("directNameTmpl(%q,%q) = %q，期望 %q", c.title, c.id, got, c.want)
		}
	}
}

// TestDirectNameTmplLongTitle 微信视频号长标题实锤用例：整段文案当标题，
// 截断后文件名组件（含扩展名与 .part 预留）不得超 200 字节，唯一后缀保留。
func TestDirectNameTmplLongTitle(t *testing.T) {
	title := "《关中吟》最厉害的地方，不是它写了多少东西。是它舍得留白。没有歌词，所以你把自己的事填进去。游子填的是路，老人填的是等人，你填的可能只是一个很久没回去的地方。它不替你说话，但它给你留了一个可以放话的位置。#北极星计划#关中吟#并肩激励计划"
	got := directNameTmpl(title, "0123456789abcdef")
	name := got[:len(got)-len("%(ext)s")] + "mp4.part"
	if len(name) > 200 {
		t.Errorf("文件名 %d 字节超 200：%q", len(name), name)
	}
	if want := " [0123456789abcdef].mp4.part"; name[len(name)-len(want):] != want {
		t.Errorf("唯一后缀丢失：%q", name)
	}
}

func makeLong(n int) string {
	out := make([]rune, n)
	for i := range out {
		out[i] = '字'
	}
	return string(out)
}
