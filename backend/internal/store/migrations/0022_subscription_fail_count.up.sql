-- 0022：订阅检查失败退避 + 到期扫描索引。
--
-- fail_count：连续检查失败次数，成功清零。调度据此指数退避
-- （interval × 2^min(fail_count,4)），单源长期故障不再每轮全速重试、
-- 也不和其它订阅同一时刻扎堆检查。
-- idx_subscriptions_due：DueSubscriptions 每分钟扫 enabled+next_check_at，
-- 此前无索引走全表扫描。

ALTER TABLE subscriptions ADD COLUMN fail_count INTEGER NOT NULL DEFAULT 0;
CREATE INDEX IF NOT EXISTS idx_subscriptions_due ON subscriptions(enabled, next_check_at);
