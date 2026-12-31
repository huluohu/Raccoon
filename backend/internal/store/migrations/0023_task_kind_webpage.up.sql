-- 0023：tasks.kind 增加 'webpage'（存网页引擎）+ task_files.kind 增加 'document'。
--
-- 普通网页链接存档为单 HTML/Markdown/截图三件套，任务 kind='webpage'，
-- 产物 html/md 的文件 kind='document'。两个 CHECK 都要重建表（理由见 0018 头注：
-- tasks_new 副本 + defer_foreign_keys，不用 rename 旧表姿势）。
-- 编号 0023：0022 已被订阅增强分支占用（fail_count），合并时两边顺序执行无冲突。
-- 列清单 = 0020 全列 + 0021 external_ref。

PRAGMA defer_foreign_keys = ON;

CREATE TABLE IF NOT EXISTS tasks_new (
  id             TEXT PRIMARY KEY,
  parent_id      TEXT REFERENCES tasks(id) ON DELETE CASCADE,
  kind           TEXT    NOT NULL DEFAULT 'download'
                 CHECK (kind IN ('download','record','qb','n115','amule','postprocess','webpage')),
  source         TEXT    NOT NULL
                 CHECK (source IN ('web','telegram','wechat','clawbot','api','cli','extension','subscription','live','system')),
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
  playlist_items INTEGER NOT NULL DEFAULT 0,
  external_ref   TEXT    NOT NULL DEFAULT ''
);

INSERT INTO tasks_new (id, parent_id, kind, source, source_ref, platform, url, title, thumbnail,
  dedupe_key, status, wait_reason, quality, save_path, expected_size, downloaded_size,
  speed_bps, progress, resume_supported, engine, engine_version, config_version,
  attempt, max_attempts, error_code, error_message, fix_hint, cancel_requested,
  scheduled_at, deleted_at, created_at, updated_at, started_at, finished_at,
  sub_favorite, priority, route_path, convert_to, summary, proxy, exit_used,
  media_url, media_host, playlist_items, external_ref)
SELECT id, parent_id, kind, source, source_ref, platform, url, title, thumbnail,
  dedupe_key, status, wait_reason, quality, save_path, expected_size, downloaded_size,
  speed_bps, progress, resume_supported, engine, engine_version, config_version,
  attempt, max_attempts, error_code, error_message, fix_hint, cancel_requested,
  scheduled_at, deleted_at, created_at, updated_at, started_at, finished_at,
  sub_favorite, priority, route_path, convert_to, summary, proxy, exit_used,
  media_url, media_host, playlist_items, external_ref
FROM tasks;

DROP TABLE tasks;

ALTER TABLE tasks_new RENAME TO tasks;

CREATE INDEX IF NOT EXISTS idx_tasks_status ON tasks(status, scheduled_at) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_tasks_parent ON tasks(parent_id);
CREATE INDEX IF NOT EXISTS idx_tasks_dedupe ON tasks(dedupe_key) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_tasks_source ON tasks(source, source_ref);
CREATE INDEX IF NOT EXISTS idx_tasks_created ON tasks(created_at DESC) WHERE deleted_at IS NULL;

-- task_files.kind 增加 'document'（html/md 产物）
CREATE TABLE IF NOT EXISTS task_files_new (
  id       TEXT PRIMARY KEY,
  task_id  TEXT    NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  path     TEXT    NOT NULL,
  size     INTEGER NOT NULL,
  mime     TEXT,
  kind     TEXT    NOT NULL DEFAULT 'other'
           CHECK (kind IN ('video','audio','image','subtitle','metadata','torrent','document','other')),
  created_at INTEGER NOT NULL
);
INSERT INTO task_files_new (id, task_id, path, size, mime, kind, created_at)
SELECT id, task_id, path, size, mime, kind, created_at FROM task_files;
DROP TABLE task_files;
ALTER TABLE task_files_new RENAME TO task_files;
CREATE INDEX IF NOT EXISTS idx_task_files_task ON task_files(task_id);
