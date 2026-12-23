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

// directNameTmpl 构造直链下载模板：清洗后的标题（截 120）+ 原生 ID。
func directNameTmpl(title, id string) string {
	t := sanitizeFilename(title)
	if t == "" {
		t = "video"
	}
	if runes := []rune(t); len(runes) > 120 {
		t = string(runes[:120])
	}
	return fmt.Sprintf("%s [%s].%%(ext)s", t, id)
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
