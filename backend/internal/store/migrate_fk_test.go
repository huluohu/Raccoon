package store

// migrate_fk_test.go：表重建迁移不得级联清空子表。
//
// 背景（2026-12-29 迁移演练，真实旧库 schema 15 → 最新）：0018/0020 用 DROP TABLE
// 重建 tasks，外键开启时 DROP 的隐式 DELETE 触发子表 ON DELETE 动作——task_events /
// task_files / qb_torrents / n115_offline 被清空，notifications 等的 task_id 被置空
// （实测 108 条事件、2 条产物归零）。Migrate 现在在迁移期间关闭外键 enforcement；
// 本用例让表重建迁移（0020）在带子表数据的库上再跑一遍，锁定「子表数据原样保留」。

import (
	"testing"
	"time"
)

func TestMigrateTableRebuildKeepsChildRows(t *testing.T) {
	st := newTestStore(t)
	now := time.Now().UnixMilli()
	for _, id := range []string{"t_a", "t_b"} {
		task := &Task{ID: id, Kind: "download", Source: "web", URL: "https://example.com/" + id, DedupeKey: "k-" + id,
			Status: "done", ConfigVersion: 1, MaxAttempts: 3, CreatedAt: now, UpdatedAt: now}
		if err := st.CreateTask(task); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SoftDelete("t_b"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"t_a", "t_b"} {
		if err := st.AppendEvent(id, "info", "done", "完成", ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.AddTaskFile(&TaskFile{ID: "f1", TaskID: "t_a", Path: "/data/x.mp4", Size: 10, Kind: "video", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RW.Exec(`INSERT INTO qb_torrents (id, task_id, qb_hash, status, added_at, updated_at) VALUES ('q1','t_a','abc','done',?,?)`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RW.Exec(`INSERT INTO notifications (id, kind, severity, title, task_id, read, created_at) VALUES ('n1','task_done','success','完成','t_a',0,?)`, now); err != nil {
		t.Fatal(err)
	}

	// 让 0020（tasks 表重建）在这份带子表数据的库上再跑一遍。
	if _, err := st.RW.Exec(`DELETE FROM schema_migrations WHERE version=20`); err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}

	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := st.RO.QueryRow(q, args...).Scan(&n); err != nil {
			t.Fatalf("统计失败: %v", err)
		}
		return n
	}
	if n := count(`SELECT COUNT(*) FROM tasks`); n != 2 {
		t.Errorf("任务应 2 条（含软删除），实际 %d", n)
	}
	if n := count(`SELECT COUNT(*) FROM task_events`); n != 2 {
		t.Errorf("task_events 应原样保留 2 条，实际 %d（被级联清空了）", n)
	}
	if n := count(`SELECT COUNT(*) FROM task_files`); n != 1 {
		t.Errorf("task_files 应原样保留 1 条，实际 %d", n)
	}
	if n := count(`SELECT COUNT(*) FROM qb_torrents`); n != 1 {
		t.Errorf("qb_torrents 应原样保留 1 条，实际 %d", n)
	}
	if n := count(`SELECT COUNT(*) FROM notifications WHERE task_id='t_a'`); n != 1 {
		t.Errorf("notifications.task_id 应保持关联，实际 %d", n)
	}
	// 迁移后外键恢复开启，完整性校验通过。
	var fk int
	if err := st.RW.QueryRow(`PRAGMA foreign_keys`).Scan(&fk); err != nil || fk != 1 {
		t.Errorf("迁移后外键应恢复开启，实际 %d（%v）", fk, err)
	}
	rows, err := st.RO.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		t.Fatalf("迁移后不应有悬空引用: %v", rows)
	}
	// 索引随重建恢复。
	if n := count(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND tbl_name='tasks' AND name='idx_tasks_source'`); n != 1 {
		t.Errorf("idx_tasks_source 应随重建恢复")
	}
}
