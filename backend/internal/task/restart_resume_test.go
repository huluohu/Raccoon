package task

// restart_resume_test.go：下载中重启不失败（停机中断回队列续传）。

import (
	"context"
	"testing"
)

// 下载中任务推进到 downloading 并写入进度/attempt，返回最新任务。
func downloadingTask(t *testing.T, m *Manager) (taskID string) {
	t.Helper()
	task := newExtTask(t, m, KindDownload, "https://example.com/v.mp4")
	if err := m.st.UpdateTaskFields(task.ID, map[string]any{
		"status": "downloading", "progress": 42.0, "downloaded_size": int64(420),
		"attempt": 1,
	}, "parsing"); err != nil {
		t.Fatalf("推进 downloading 失败：%v", err)
	}
	return task.ID
}

func Test停机中断不终态化(t *testing.T) {
	m := newExtTestManager(t)
	id := downloadingTask(t, m)
	m.shuttingDown.Store(true)
	w := &Worker{mgr: m}
	cur, _ := m.st.GetTask(id)
	w.handleEngineErr(context.Background(), cur, "downloading", context.Canceled, "")
	got, _ := m.st.GetTask(id)
	if got.Status != "waiting" || got.WaitReason != "interrupted" {
		t.Fatalf("停机中断应回 waiting/interrupted，实际 %s/%s", got.Status, got.WaitReason)
	}
	if got.Attempt != 1 {
		t.Errorf("attempt 不应递增，实际 %d", got.Attempt)
	}
	if got.Progress != 42 {
		t.Errorf("进度应保留 42，实际 %v", got.Progress)
	}
}

func Test用户取消仍取消_停机期间(t *testing.T) {
	m := newExtTestManager(t)
	id := downloadingTask(t, m)
	_ = m.st.UpdateTaskFields(id, map[string]any{"cancel_requested": true}, "")
	m.shuttingDown.Store(true)
	w := &Worker{mgr: m}
	cur, _ := m.st.GetTask(id)
	w.handleEngineErr(context.Background(), cur, "downloading", context.Canceled, "")
	got, _ := m.st.GetTask(id)
	if got.Status != "cancelled" {
		t.Fatalf("用户取消应 cancelled，实际 %s", got.Status)
	}
}

func Test非停机取消仍取消(t *testing.T) {
	m := newExtTestManager(t)
	id := downloadingTask(t, m)
	w := &Worker{mgr: m}
	cur, _ := m.st.GetTask(id)
	w.handleEngineErr(context.Background(), cur, "downloading", context.Canceled, "")
	got, _ := m.st.GetTask(id)
	if got.Status != "cancelled" {
		t.Fatalf("非停机 context.Canceled 应 cancelled，实际 %s", got.Status)
	}
}

func Test启动恢复保留进度(t *testing.T) {
	m := newExtTestManager(t)
	id := downloadingTask(t, m)
	m.recoverInterrupted()
	got, _ := m.st.GetTask(id)
	if got.Status != "waiting" || got.WaitReason != "interrupted" {
		t.Fatalf("恢复应 waiting/interrupted，实际 %s/%s", got.Status, got.WaitReason)
	}
	if got.Progress != 42 || got.DownloadedSize != 420 {
		t.Errorf("进度应保留 42/420，实际 %v/%d", got.Progress, got.DownloadedSize)
	}
	if got.Attempt != 1 {
		t.Errorf("attempt 不应递增，实际 %d", got.Attempt)
	}
}

func Test外部任务重启重挂不重复提交(t *testing.T) {
	m := newExtTestManager(t)
	task := newExtTask(t, m, KindQB, "magnet:?xt=urn:btih:aabbccdd")
	_ = m.st.UpdateTaskFields(task.ID, map[string]any{"external_ref": "aabbccdd"}, "parsing")
	task.ExternalRef = "aabbccdd"
	qb := &fakeQB{torrents: []QBTorrent{{
		Hash: "aabbccdd", State: "seeding", Percent: 100, Size: 1024,
		SavePath: t.TempDir(), Name: "movie.mkv", Downloaded: 1024,
	}}}
	e := fastExec(m, qb, nil)
	e.Run(context.Background(), task)
	if qb.addCalls != 0 {
		t.Errorf("已有 external_ref 不应重复提交，实际提交 %d 次", qb.addCalls)
	}
	got, _ := m.st.GetTask(task.ID)
	if got.Status != "done" {
		t.Fatalf("重挂轮询应完成，实际 %s", got.Status)
	}
}

func Test外部轮询停机中断回队列(t *testing.T) {
	m := newExtTestManager(t)
	task := newExtTask(t, m, KindQB, "magnet:?xt=urn:btih:aabbccdd")
	_ = m.st.UpdateTaskFields(task.ID, map[string]any{"status": "downloading", "external_ref": "aabbccdd"}, "parsing")
	m.shuttingDown.Store(true)
	e := fastExec(m, &fakeQB{}, nil)
	e.interruptedOrCancelled(task.ID, "downloading")
	got, _ := m.st.GetTask(task.ID)
	if got.Status != "waiting" || got.WaitReason != "interrupted" {
		t.Fatalf("停机轮询中断应 waiting/interrupted，实际 %s/%s", got.Status, got.WaitReason)
	}
	if got.ExternalRef != "aabbccdd" {
		t.Errorf("external_ref 应保留供重挂，实际 %q", got.ExternalRef)
	}
}
