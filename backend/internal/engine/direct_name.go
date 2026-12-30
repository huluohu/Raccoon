package engine

// direct_name.go：直链下载的确定性命名。
//
// 为什么需要（E2E 实测 2026-12-23）：generic extractor 对 302 直链的
// %(title)s 是**目标 CDN URL 本身**（含 ？｜&=/ 等字符），--write-info-json
// 与媒体文件都按它起名 → 写盘直接失败（"Cannot write video metadata to
// JSON file …"），自动重试三次全灭。平台引擎手里有干净标题与原生 ID，
// 直链场景必须自己构造模板，不吃 generic 的脏 title。

import (
	"fmt"
	"hash/fnv"
	"strings"
)

// maxFilenameBytes 文件名组件字节上限。文件系统按字节计（ext4 上限 255），
// 中文一字 3 字节，按字符截断会超限（Errno 36 File name too long）。
// 取 200 留余量给 yt-dlp 追加的 .part/.info.json/.cover.jpg 等后缀。
const maxFilenameBytes = 200

// directNameTmpl 构造直链下载模板：清洗后的标题（按字节截断）+ 原生 ID。
// 标题预算 = 总上限 - " [id]." 后缀 - 扩展名与临时后缀预留。
func directNameTmpl(title, id string) string {
	t := sanitizeFilename(title)
	if t == "" {
		t = "video"
	}
	suffix := fmt.Sprintf(" [%s].", id)
	budget := maxFilenameBytes - len(suffix) - 16
	if budget < 16 {
		budget = 16
	}
	t = truncateBytesUTF8(t, budget)
	return t + suffix + "%(ext)s"
}

// truncateBytesUTF8 按字节上限截断，不切断多字节字符，尾部空白一并去掉。
func truncateBytesUTF8(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	cut := 0
	for i := range s {
		if i > limit {
			break
		}
		cut = i
	}
	return strings.TrimSpace(s[:cut])
}

// sanitizeFilename 清掉文件名非法字符：路径分隔符（防穿越）、空字节与控制符。
// 全角标点（？｜）Linux 合法，保留不动。
func sanitizeFilename(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r == 0 || r < 0x20 {
			return '_'
		}
		return r
	}, s)
	return strings.TrimSpace(s)
}

// urlSlug 从 URL 派生短标识（拿不到原生 ID 的直链场景兜底）。
func urlSlug(rawURL string) string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(rawURL))
	return fmt.Sprintf("%016x", h.Sum64())
}
