// Package linktext 从自由文本中提取可下载链接。
//
// 为什么单独成包：入站渠道（Telegram / 微信 / ClawBot）各自都要
// 「从一段聊天文字里找出链接」，此前 tgbot 与 wechat 各留了一份正则，
// 语义漂移（一个支持磁力、一个不支持）。本包是两者的超集，供新渠道使用；
// 存量两份实现保持不动（行为已在线上验证，合并收益不值回归风险）。
//
// 识别范围与裁剪规则见 Extract。纯函数，禁止 IO。
package linktext

import (
	"regexp"
	"strings"
)

// urlPattern 一段文本里的可下载链接：
//   - http/https：路径停在空白、引号/尖括号或中文字符上——
//     「看这个https://v.douyin.com/iAbc快看」里链接到 iAbc 为止；
//   - magnet：btih 哈希按字母数字截断。
var urlPattern = regexp.MustCompile(`https?://[^\s<>"'\x{4e00}-\x{9fa5}]+|magnet:\?xt=urn:btih:[A-Za-z0-9]+`)

// trailingTrim 链接尾部允许出现的标点（中英文齐全）：聊天里「链接。」
// 「链接）」「[标题](链接)」的收尾字符不是 URL 的一部分。
var trailingTrim = func(r rune) bool {
	return strings.ContainsRune(".,;:!?)'\"、。，；：！？）”’》】」", r)
}

// Extract 从自由文本中提取全部可下载链接（http/https 与磁力），去重、保序。
//
// 裁剪规则：剥掉尾部标点——中文全角标点、英文标点、引号与收尾括号
// （Markdown `[文本](url)` 的右括号因此自然脱落）。无链接返回 nil。
func Extract(text string) []string {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	hits := urlPattern.FindAllString(text, -1)
	if len(hits) == 0 {
		return nil
	}
	out := make([]string, 0, len(hits))
	seen := map[string]bool{}
	for _, h := range hits {
		h = strings.TrimRightFunc(h, trailingTrim)
		if h == "" || seen[h] {
			continue
		}
		seen[h] = true
		out = append(out, h)
	}
	return out
}
