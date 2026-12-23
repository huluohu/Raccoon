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
		// 超长标题截 120（与 worker 既有口径一致）
		{makeLong(200), "v3", makeLong(120) + " [v3].%(ext)s"},
	}
	for _, c := range cases {
		if got := directNameTmpl(c.title, c.id); got != c.want {
			t.Errorf("directNameTmpl(%q,%q) = %q，期望 %q", c.title, c.id, got, c.want)
		}
	}
}

func makeLong(n int) string {
	out := make([]rune, n)
	for i := range out {
		out[i] = '字'
	}
	return string(out)
}
