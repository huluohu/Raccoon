package store

// task_source_stats_test.go：按来源（+ source_ref 前缀）统计任务——Muse 任务以 api 来源 +
// muse: 前缀归因，连接页卡片据此显示提交数与最近提交时间。

import (
	"testing"
	"time"
)

func TestTaskSourceStatsByRefPrefix(t *testing.T) {
	st := newTestStore(t)
	now := time.Now().UnixMilli()
	mk := func(id, source, ref string, createdAt int64) {
		t.Helper()
		if err := st.CreateTask(&Task{ID: id, Kind: "download", Source: source, SourceRef: ref, URL: "https://example.com/" + id,
			DedupeKey: "k-" + id, Status: "waiting", ConfigVersion: 1, MaxAttempts: 3, CreatedAt: createdAt, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	mk("m1", "api", "muse:tok_1", now)
	mk("m2", "api", "muse:tok_2", now+10)
	mk("w1", "api", "wechat:user1", now+20)
	mk("x1", "api", "museXtok", now+30)
	mk("web1", "web", "alice", now+40)

	cases := []struct {
		source, prefix string
		wantCount      int64
		wantLast       int64
	}{
		{"api", "muse:", 2, now + 10},
		{"api", "muse:tok_1", 1, now},
		{"api", "muse_", 0, 0}, // 下划线按字面匹配，不是单字符通配
		{"api", "", 4, now + 30},
		{"web", "", 1, now + 40},
		{"nope", "", 0, 0},
	}
	for _, c := range cases {
		count, last, err := st.TaskSourceStats(c.source, c.prefix)
		if err != nil || count != c.wantCount || last != c.wantLast {
			t.Errorf("TaskSourceStats(%q,%q) = %d/%d（err=%v），期望 %d/%d", c.source, c.prefix, count, last, err, c.wantCount, c.wantLast)
		}
	}
	// 软删除的不计。
	if err := st.SoftDelete("m2"); err != nil {
		t.Fatal(err)
	}
	if count, last, _ := st.TaskSourceStats("api", "muse:"); count != 1 || last != now {
		t.Errorf("软删除后 muse 统计应为 1 条，实际 %d/%d", count, last)
	}
}
