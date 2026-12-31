package engine

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/huluohu/raccoon/internal/resolve"
)

func TestNextPartNumber_续录不覆盖(t *testing.T) {
	dir := t.TempDir()
	if got := nextPartNumber(dir, "9999"); got != 1 {
		t.Fatalf("空目录应从 part001 开始，得到 %d", got)
	}
	for _, name := range []string{
		"标题 [9999] 20261231-100000 part001.mkv",
		"标题 [9999] 20261231-100200 part002.mkv",
		"其他 [8888] 20261231-100000 part009.mkv",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := nextPartNumber(dir, "9999"); got != 3 {
		t.Fatalf("续录应从 part003 开始，得到 %d", got)
	}
}

func TestLiveSegmentName(t *testing.T) {
	room := &resolve.LiveRoom{Platform: "douyu", RoomID: "9999", Title: "陪伴每一天！"}
	name := liveSegmentName(room, 1)
	if filepath.Ext(name) != ".mkv" {
		t.Fatalf("分段应为 mkv：%s", name)
	}
}
