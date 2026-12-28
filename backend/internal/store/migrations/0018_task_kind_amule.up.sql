-- 0018：tasks.kind 增加 'amule'（2026-12-28，ED2K 外部通道集成）。
--
-- ed2k 链接（ed2k://|file|…）走 aMule 外部通道（internal/amule + amuled sidecar），
-- 与 qB/115 同一外部通道模型（提交→轮询→登记产物，docs/01 §5.8）。
--
-- SQLite 无法 ALTER CHECK 约束，必须重建表。为什么不用「rename 旧表」的经典姿势：
-- ALTER RENAME 会把**子表**（task_files 等 7 张引用 tasks 的表）的外键引用一并
-- 改写成 tasks_old，DROP 后全部悬空——产物登记等 INSERT 会静默 FK 失败。
-- 所以用 tasks_new 副本 + 延迟外键（defer_foreign_keys，整个迁移一个事务，
-- 提交时统一校验：子表引用的目标名 "tasks" 在 rename 后恢复有效）。
-- 注意列清单 = 0001 全列 + 0006/0008~0012/0015~0017 的 ALTER 追加列；
-- 本迁移之后给 tasks 加列照常 ALTER 即可，无需再动本文件。

PRAGMA defer_foreign_keys = ON;

CREATE TABLE IF NOT EXISTS tasks_new (
  id             TEXT PRIMARY KEY,
  parent_id      TEXT REFERENCES tasks(id) ON DELETE CASCADE,
  kind           TEXT    NOT NULL DEFAULT 'download'
                 CHECK (kind IN ('download','record','qb','n115','amule','postprocess')),
  source         TEXT    NOT NULL
                 CHECK (source IN ('web','telegram','api','cli','extension','subscription','live','system')),
  source_ref     TEXT,
  platform       TEXT,
  url            TEXT    NOT NULL,
  title          TEXT,
  thumbnail      TEXT,
  dedupe_key     TEXT    NOT NULL,
  status         TEXT    NOT NULL DEFAULT 'waiting'
                 CHECK (status IN ('waiting','parsing','downloading','post','done','failed','cancelled')),
  wait_reason    TEXT,
  quality        TEXT,
  save_path      TEXT,
  expected_size  INTEGER,
  downloaded_size INTEGER NOT NULL DEFAULT 0,
  speed_bps      INTEGER NOT NULL DEFAULT 0,
  progress       REAL    NOT NULL DEFAULT 0,
  resume_supported INTEGER NOT NULL DEFAULT 0,
  engine         TEXT,
  engine_version TEXT,
  config_version INTEGER NOT NULL,
  attempt        INTEGER NOT NULL DEFAULT 0,
  max_attempts   INTEGER NOT NULL DEFAULT 3,
  error_code     TEXT,
  error_message  TEXT,
  fix_hint       TEXT,
  cancel_requested INTEGER NOT NULL DEFAULT 0,
  scheduled_at   INTEGER,
  deleted_at     INTEGER,
  created_at     INTEGER NOT NULL,
  updated_at     INTEGER NOT NULL,
  started_at     INTEGER,
  finished_at    INTEGER,
  sub_favorite  INTEGER NOT NULL DEFAULT 0,
  priority      INTEGER NOT NULL DEFAULT 0,
  route_path    TEXT    NOT NULL DEFAULT '',
  convert_to    TEXT,
  summary       TEXT    NOT NULL DEFAULT '',
  proxy         TEXT    NOT NULL DEFAULT '',
  exit_used     TEXT    NOT NULL DEFAULT '',
  media_url     TEXT    NOT NULL DEFAULT '',
  media_host    TEXT    NOT NULL DEFAULT '',
  playlist_items INTEGER NOT NULL DEFAULT 0
);

INSERT INTO tasks_new (id, parent_id, kind, source, source_ref, platform, url, title, thumbnail,
  dedupe_key, status, wait_reason, quality, save_path, expected_size, downloaded_size,
  speed_bps, progress, resume_supported, engine, engine_version, config_version,
  attempt, max_attempts, error_code, error_message, fix_hint, cancel_requested,
  scheduled_at, deleted_at, created_at, updated_at, started_at, finished_at,
  sub_favorite, priority, route_path, convert_to, summary, proxy, exit_used,
  media_url, media_host, playlist_items)
SELECT id, parent_id, kind, source, source_ref, platform, url, title, thumbnail,
  dedupe_key, status, wait_reason, quality, save_path, expected_size, downloaded_size,
  speed_bps, progress, resume_supported, engine, engine_version, config_version,
  attempt, max_attempts, error_code, error_message, fix_hint, cancel_requested,
  scheduled_at, deleted_at, created_at, updated_at, started_at, finished_at,
  sub_favorite, priority, route_path, convert_to, summary, proxy, exit_used,
  media_url, media_host, playlist_items
FROM tasks;

DROP TABLE tasks;

ALTER TABLE tasks_new RENAME TO tasks;

CREATE INDEX IF NOT EXISTS idx_tasks_status ON tasks(status, scheduled_at) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_tasks_parent ON tasks(parent_id);
CREATE INDEX IF NOT EXISTS idx_tasks_dedupe ON tasks(dedupe_key) WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_tasks_active_dedupe
  ON tasks(dedupe_key) WHERE status IN ('waiting','parsing','downloading','post');
