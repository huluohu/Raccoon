package web

import "testing"

// 占位页不许引用 /assets/*（2026-12-31 白屏事故）：入库的 dist 只有
// index.html，assets 被 gitignore；占位页若引用带 hash 的资源，只编
// 后端的二进制必然白屏。正式构建覆盖 dist 后引用与文件同在，同样为空。
func TestMissingAssetsEmpty(t *testing.T) {
	if missing := MissingAssets(); len(missing) > 0 {
		t.Fatalf("index.html 引用的静态资源不在 embed 里: %v", missing)
	}
}
