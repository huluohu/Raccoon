package amule

// amule_test.go：aMule EC 通道客户端，断言对着**真机抓取的 amulecmd 输出**
// （testdata/show_dl.txt，2026-12-28 一次性容器实测）。
//
// 工作流（已验证）：amulecmd -h <host> -p <port> -P <pw> -c "<cmd>"
//   status     → 连接与网络状态
//   add <link> → ed2k://|file|… 入队
//   show DL    → 下载队列：两行一条目（hash+name 行、[pct%] done/size - 状态 - part.met 行）
// 铁律：解析必须能吃下真实输出；aMule 改版时先重抓 fixture 再改解析。

import (
	"context"
	"os"
	"testing"
)

func TestIsEd2kLink(t *testing.T) {
	cases := []struct {
		url  string
		want bool
	}{
		{"ed2k://|file|sample.bin|1048576|0000000000000000000000000000ABCD|/", true},
		{"ED2K://|FILE|Sample.bin|1048576|ABCDEF0123456789ABCDEF0123456789|/", true}, // 大小写不敏感
		{"ed2k://|server|176.123.5.89|4725|/", false},                                // server 链接不是文件
		{"magnet:?xt=urn:btih:abcdef", false},
		{"https://v.qq.com/x/page/abc.html", false},
		{"", false},
	}
	for _, c := range cases {
		if got := IsEd2kLink(c.url); got != c.want {
			t.Errorf("IsEd2kLink(%q)=%v want %v", c.url, got, c.want)
		}
	}
}

func TestParseShowDL(t *testing.T) {
	raw, err := os.ReadFile("testdata/show_dl.txt")
	if err != nil {
		t.Fatalf("读 fixture: %v", err)
	}
	dl := parseShowDL(string(raw))
	if len(dl) != 2 {
		t.Fatalf("应解析出 2 个条目，实得 %d", len(dl))
	}
	if dl[0].Hash != "0000000000000000000000000000abcd" || dl[0].Name != "spike-test-file.bin" {
		t.Errorf("条目 0 hash/name 错（hash 统一小写规范化）: %+v", dl[0])
	}
	if dl[0].Percent != 0 || dl[0].Status != "Waiting" || dl[0].PartFile != "001.part.met" {
		t.Errorf("条目 0 进度/状态/partfile 错: %+v", dl[0])
	}
	if dl[1].Hash != "1a2b3c4d5e6f7a8b9c0d1e2f3a4b5c6d" || dl[1].Name != "大文件样本.iso" {
		t.Errorf("条目 1 hash/name 错: %+v", dl[1])
	}
	if dl[1].Percent != 37.5 {
		t.Errorf("条目 1 百分比错: %v", dl[1].Percent)
	}
	if dl[1].Done != 393216 || dl[1].Size != 1048576 {
		t.Errorf("条目 1 字节数错: done=%d size=%d", dl[1].Done, dl[1].Size)
	}
}

func TestParseShowDLRejectsHeader(t *testing.T) {
	// 只有连接横幅、无条目 → 空队列（不是错误）
	dl := parseShowDL("This is amulecmd 2.3.3\n\nCreating client...\nSucceeded! Connection established to aMule 2.3.3\n")
	if len(dl) != 0 {
		t.Fatalf("空队列应得 0 条目，实得 %d", len(dl))
	}
}

func TestParseStatus(t *testing.T) {
	out := "This is amulecmd 2.3.3\n\nCreating client...\nSucceeded! Connection established to aMule 2.3.3\n" +
		" > eD2k: Connected to eMule Sunrise [176.123.5.89:4725] with LowID\n > Kad: Not connected\n" +
		" > Download:\t0 bytes/sec\n > Upload:\t9 bytes/sec\n > Clients in queue:\t0\n > Total sources:\t0\n"
	st := parseStatus(out)
	if !st.Connected {
		t.Errorf("eD2k 已连接应识别: %+v", st)
	}
	if st.Server != "eMule Sunrise" {
		t.Errorf("服务器名错: %q", st.Server)
	}
	if !st.LowID {
		t.Errorf("LowID 应如实标出: %+v", st)
	}
}

// TestAddFailureDetection add 失败形态（无效链接时 amulecmd 会输出错误行）。
func TestAddFailureDetection(t *testing.T) {
	if !addLookedFailed("This is amulecmd 2.3.3\nCreating client...\nFailed to connect\nERROR: Wrong link format") {
		t.Error("含 ERROR 的输出应判失败")
	}
	if addLookedFailed("This is amulecmd 2.3.3\nCreating client...\nSucceeded! Connection established to aMule 2.3.3\n") {
		t.Error("正常输出不应判失败")
	}
}

func TestAvailableChecksBinary(t *testing.T) {
	c := New(Config{CmdPath: "/nonexistent/amulecmd", Timeout: 1})
	if err := c.Available(context.Background()); err == nil {
		t.Fatal("二进制不存在应报不可用")
	}
}
