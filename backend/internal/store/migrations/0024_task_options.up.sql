-- 0024：tasks.options 任务级选项 JSON（存网页的整页截图/强制渲染等提交时开关）。
-- 编号 0024：0023 已被存网页 kind 占用；live-douyu-huya 分支若加迁移需在此之后顺延。

ALTER TABLE tasks ADD COLUMN options TEXT NOT NULL DEFAULT '';
