-- 0020：tasks.source 增加 'clawbot'（2026-12-29，ClawBot 微信机器人通道）。
--
-- ClawBot（微信个人号 Bot，经用户侧 OpenClaw 网关转发消息文本）的链接以
-- 独立来源入队（task.SourceClawBot），任务列表与事件里能看出「这条任务
-- 来自微信机器人」，而不是笼统的 api。
--
-- 这同时清两笔旧账：
--   1. source CHECK 白名单里一直没有 'wechat'——微信公众号通道因此被迫
--      借道 SourceAPI 提交（SourceWeChat 常量定义了却用不上）。本次一并
--      放进白名单，后续微信通道切回真名不再需要迁移；
--   2. 0018 重建表时漏建了两条索引：idx_tasks_source / idx_tasks_created，
--      自那之后按来源过滤、按时间排序一直走全表扫描，本次恢复
--      （0019 已撤的 idx_tasks_active_dedupe 不恢复）。
--
-- SQLite 无法 ALTER CHECK 约束，必须重建表。为什么不用「rename 旧表」的
-- 经典姿势：见 0018 头注——ALTER RENAME 会把子表（task_files 等）的外键
-- 引用一并改写成 tasks_old，DROP 后全部悬空。所以用 tasks_new 副本 +
-- 延迟外键（defer_foreign_keys，整个迁移一个事务，提交时统一校验）。
-- 列清单 = 0018 全列；本迁移之后给 tasks 加列照常 ALTER 即可。

PRAGMA defer_foreign_keys = ON;

CREATE TABLE IF NOT EXISTS tasks_new (
  id             TEXT PRIMARY KEY,
  parent_id      TEXT REFERENCES tasks(id) ON DELETE CASCADE,
  kind           TEXT    NOT NULL DEFAULT 'download'
                 CHECK (kind IN ('download','record','qb','n115','amule','postprocess')),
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
CREATE INDEX IF NOT EXISTS idx_tasks_source ON tasks(source, source_ref);
CREATE INDEX IF NOT EXISTS idx_tasks_created ON tasks(created_at DESC) WHERE deleted_at IS NULL;
