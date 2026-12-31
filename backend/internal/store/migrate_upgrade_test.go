package store

// migrate_upgrade_test.go：0021/0022 升级路径。
//
// 背景：重启恢复（1.0.60）与订阅增强并行开发都占用了迁移号 0021，
// 合并时订阅的 fail_count 改号 0022。本用例锁定两条升级路径：
//   - 1.0.60 → 新版：0021（tasks.external_ref）已执行，只跑 0022，不重跑不报错；
//   - 1.0.59 → 新版：0021、0022 顺序执行。
// 两条路径都要求存量数据无损、fail_count 列与 idx_subscriptions_due 建好。

import (
	"testing"
	"time"
)

func seedUpgradeRows(t *testing.T, st *Store) {
	t.Helper()
	now := time.Now().UnixMilli()
	if _, err := st.RW.Exec(`INSERT INTO subscriptions
		(id, platform, source_type, source_id, source_url, title, next_check_at, created_at, updated_at)
		VALUES ('sub1','bilibili','uploader','42','https://example.com/u/42','存量订阅',?,?,?)`,
		now, now, now); err != nil {
		t.Fatal(err)
	}
	task := &Task{ID: "t_up", Kind: "download", Source: "web", URL: "https://example.com/v",
		DedupeKey: "k-up", Status: "done", ConfigVersion: 1, MaxAttempts: 3,
		CreatedAt: now, UpdatedAt: now}
	if err := st.CreateTask(task); err != nil {
		t.Fatal(err)
	}
}

func assertUpgraded(t *testing.T, st *Store) {
	t.Helper()
	var title string
	var failCount int
	if err := st.RO.QueryRow(`SELECT title, fail_count FROM subscriptions WHERE id='sub1'`).
		Scan(&title, &failCount); err != nil {
		t.Fatalf("升级后订阅行应可读（含 fail_count）: %v", err)
	}
	if title != "存量订阅" || failCount != 0 {
		t.Errorf("存量订阅数据应无损且 fail_count 默认 0，实际 title=%q fail_count=%d", title, failCount)
	}
	var extRef string
	if err := st.RO.QueryRow(`SELECT external_ref FROM tasks WHERE id='t_up'`).Scan(&extRef); err != nil {
		t.Fatalf("升级后 tasks.external_ref 应可读: %v", err)
	}
	var idx int
	if err := st.RO.QueryRow(`SELECT COUNT(*) FROM sqlite_master
		WHERE type='index' AND name='idx_subscriptions_due'`).Scan(&idx); err != nil || idx != 1 {
		t.Errorf("idx_subscriptions_due 应存在，实际 %d（%v）", idx, err)
	}
	for _, v := range []int{21, 22} {
		var n int
		if err := st.RO.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version=?`, v).
			Scan(&n); err != nil || n != 1 {
			t.Errorf("迁移 %04d 应恰好记录一次，实际 %d（%v）", v, n, err)
		}
	}
}

// rollbackTo 回退到指定迁移版本（含）之前的库状态，模拟旧版数据库。
func rollbackTo(t *testing.T, st *Store, appliedThrough int) {
	t.Helper()
	stmts := []string{
		`DROP INDEX IF EXISTS idx_subscriptions_due`,
		`ALTER TABLE subscriptions DROP COLUMN fail_count`,
	}
	if appliedThrough < 21 {
		stmts = append(stmts, `ALTER TABLE tasks DROP COLUMN external_ref`)
	}
	for _, q := range stmts {
		if _, err := st.RW.Exec(q); err != nil {
			t.Fatalf("回退模拟失败 %q: %v", q, err)
		}
	}
	if _, err := st.RW.Exec(`DELETE FROM schema_migrations WHERE version>?`, appliedThrough); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateUpgradeFrom1060(t *testing.T) {
	st := newTestStore(t)
	seedUpgradeRows(t, st)
	// 1.0.60 状态：0021 已执行（external_ref 在），0022 未执行。
	rollbackTo(t, st, 21)
	if err := st.Migrate(); err != nil {
		t.Fatalf("1.0.60 升级迁移失败: %v", err)
	}
	assertUpgraded(t, st)
	// 再跑一遍应为 no-op（不重跑、不报错）。
	if err := st.Migrate(); err != nil {
		t.Fatalf("重复迁移应无操作，实际报错: %v", err)
	}
}

func TestMigrateUpgradeFrom1059(t *testing.T) {
	st := newTestStore(t)
	seedUpgradeRows(t, st)
	// 1.0.59 状态：0021、0022 都未执行，顺序补齐。
	rollbackTo(t, st, 20)
	if err := st.Migrate(); err != nil {
		t.Fatalf("1.0.59 直升迁移失败: %v", err)
	}
	assertUpgraded(t, st)
}

// 迁移版本号不得重复：并行分支撞号（两个 0021）会在启动时 checksum 冲突或主键冲突。
func TestMigrationVersionsUnique(t *testing.T) {
	migs, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[int]string{}
	for _, m := range migs {
		if prev, ok := seen[m.Version]; ok {
			t.Errorf("迁移号 %04d 重复：%s 与 %s", m.Version, prev, m.Name)
		}
		seen[m.Version] = m.Name
	}
}
