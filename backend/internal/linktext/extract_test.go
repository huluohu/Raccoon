package linktext

import (
	"reflect"
	"testing"
)

// TestExtract_混合中文文本 聊天里最常见的形态：链接前后都贴着中文。
func TestExtract_混合中文文本(t *testing.T) {
	got := Extract("帮我下这个 https://v.douyin.com/iAbcD/ 谢谢，快点")
	want := []string{"https://v.douyin.com/iAbcD/"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// TestExtract_链接后紧跟中文 链接与中文之间没有空格也必须断干净。
func TestExtract_链接后紧跟中文(t *testing.T) {
	got := Extract("看这个https://www.bilibili.com/video/BV1xx411c7mD不错")
	want := []string{"https://www.bilibili.com/video/BV1xx411c7mD"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// TestExtract_尾标点脱落 中英文收尾标点都不是 URL 的一部分。
func TestExtract_尾标点脱落(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"链接：https://a.com/v/1。", []string{"https://a.com/v/1"}},
		{"（https://a.com/v/2）", []string{"https://a.com/v/2"}},
		{"看 https://a.com/v/3, 谢谢", []string{"https://a.com/v/3"}},
		{"「https://a.com/v/4」", []string{"https://a.com/v/4"}},
	}
	for _, c := range cases {
		if got := Extract(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("Extract(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

// TestExtract_Markdown链接 [文本](url) 的右括号要自然脱落。
func TestExtract_Markdown链接(t *testing.T) {
	got := Extract("看这篇[评测](https://a.com/post/9)写得不错")
	want := []string{"https://a.com/post/9"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// TestExtract_磁力链接 magnet 与 http 混排都要抓到。
func TestExtract_磁力链接(t *testing.T) {
	got := Extract("种子在这 magnet:?xt=urn:btih:abcdef0123456789 以及 https://a.com/f.zip")
	want := []string{"magnet:?xt=urn:btih:abcdef0123456789", "https://a.com/f.zip"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// TestExtract_去重保序 同一链接贴两遍只收一次，顺序按首次出现。
func TestExtract_去重保序(t *testing.T) {
	got := Extract("https://b.com/x 先看这个，还有 https://a.com/y 和 https://b.com/x。")
	want := []string{"https://b.com/x", "https://a.com/y"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// TestExtract_无链接忽略 纯聊天内容返回 nil——调用方据此静默忽略。
func TestExtract_无链接忽略(t *testing.T) {
	cases := []string{"", "   ", "今天天气不错", "链接明天发你"}
	for _, c := range cases {
		if got := Extract(c); got != nil {
			t.Errorf("Extract(%q) = %v, want nil", c, got)
		}
	}
}

// TestExtract_内网与乱串也要能抓出来 提取器只负责找链接；
// 危险地址由提交层的 SSRF 校验拦（分层职责，这里只验「找得到」）。
func TestExtract_内网与乱串也要能抓出来(t *testing.T) {
	got := Extract("http://169.254.169.254/latest/meta-data 试试这个")
	want := []string{"http://169.254.169.254/latest/meta-data"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
