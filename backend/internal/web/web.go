// Package web 内嵌前端构建产物（web/dist）。CI 将前端构建输出拷贝到本目录后重新编译即完成托管（ADR-5）。
package web

import (
	"embed"
	"io/fs"
	"net/http"
	"regexp"
	"strings"
)

//go:embed dist
var distFS embed.FS

// FS 返回去掉 dist 前缀的文件系统。
func FS() (fs.FS, error) {
	return fs.Sub(distFS, "dist")
}

// FileServer 返回静态文件服务（SPA fallback 由上层 server 处理）。
func FileServer() (http.Handler, error) {
	sub, err := FS()
	if err != nil {
		return nil, err
	}
	return http.FileServer(http.FS(sub)), nil
}

// IndexHTML 读取 SPA 入口（fallback 用）。
func IndexHTML() ([]byte, error) {
	return distFS.ReadFile("dist/index.html")
}

var assetRefRe = regexp.MustCompile(`(?:src|href)="(/assets/[^"]+)"`)

// MissingAssets 返回 index.html 引用但 embed 里不存在的静态资源。
// 2026-12-31 白屏事故：只换二进制发镜像时漏跑前端构建，dist 里只有
// 入库的 index.html、assets 被 gitignore 没进 embed，页面引用不存在的
// JS/CSS 直接白屏。启动自检用它把这类坏构建喊出来，不许静默白屏。
func MissingAssets() []string {
	idx, err := IndexHTML()
	if err != nil {
		return []string{"index.html"}
	}
	var missing []string
	for _, m := range assetRefRe.FindAllSubmatch(idx, -1) {
		p := strings.TrimPrefix(string(m[1]), "/")
		if _, err := distFS.Open("dist/" + p); err != nil {
			missing = append(missing, string(m[1]))
		}
	}
	return missing
}
