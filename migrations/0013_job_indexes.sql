-- goepay:no-transaction
-- 0013：后台任务（清理、主动查单、通知记录清理）用的部分索引。
--
-- 本文件不包事务执行（首行标记，见 internal/db/migrate.go）：大表上用 CREATE INDEX CONCURRENTLY 在线创建，
-- 建索引期间订单照常读写；表很小（全新安装）时迁移程序自动改为事务内直接创建。
-- 每条语句都可以重复执行；中途失败留下的 INVALID 索引会在重跑时先删除再重建。

-- 未支付订单（含已关闭）按创建时间：cleanup 分批删除过期未支付订单。
-- 旧的 orders_unpaid_idx 只覆盖未关闭的订单，而待清理的过期订单几乎都已关闭，用不上它。
CREATE INDEX CONCURRENTLY IF NOT EXISTS orders_unpaid_any_created_idx ON orders (created_at) WHERE status = 0;

-- 最近关闭的未支付订单按关闭时间：主动查单把「关单前一刻付款、回调丢失」的订单也查一遍。
CREATE INDEX CONCURRENTLY IF NOT EXISTS orders_closed_unpaid_idx ON orders (closed_at) WHERE status = 0 AND closed_at IS NOT NULL;

-- 已结束（成功 / 放弃）的回调任务按创建时间：cleanup 分批删除过期通知记录。
CREATE INDEX CONCURRENTLY IF NOT EXISTS notify_tasks_done_created_idx ON notify_tasks (created_at) WHERE status <> 0;
