-- 0019: 撤掉「活跃任务同 dedupe_key 唯一」索引（2026-12-29 用户裁决）。
-- 用户明示同链接重复提交不拦截（「不要乱拦截」）：手动提交同一链接应直接再入队。
-- 判重改为纯应用层：订阅/直播轮询与集成通道（防重复下载的功能依赖）在
-- CreateTaskDeduped(dedupe=true) 里走 activeByDedupe 检查；Web 手动提交走
-- dedupe=false，不再被 409 挡住。库层唯一索引与该语义冲突，撤除。
DROP INDEX IF EXISTS idx_tasks_active_dedupe;
