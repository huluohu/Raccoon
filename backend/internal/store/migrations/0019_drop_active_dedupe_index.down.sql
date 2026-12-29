-- 回滚：重建活跃 dedupe 唯一索引（0002 形状）。
CREATE UNIQUE INDEX IF NOT EXISTS idx_tasks_active_dedupe
  ON tasks(dedupe_key)
  WHERE deleted_at IS NULL AND status IN ('waiting','parsing','downloading','post');
