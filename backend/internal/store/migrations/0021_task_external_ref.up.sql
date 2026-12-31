-- 0021：tasks.external_ref——外部通道（qB hash / 115 离线 ID / aMule hash）
-- 的持久引用。进程重启后凭它重新挂轮询，不重复提交。
ALTER TABLE tasks ADD COLUMN external_ref TEXT NOT NULL DEFAULT '';
