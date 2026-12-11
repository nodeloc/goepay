-- 退款与余额的资金正确性：退款「异常待人工」状态、退款串行锁（去掉对 Redis 的依赖）、
-- 退款失败时恢复分账联动、后台调账幂等。

-- 退款状态（refunds.status）新增 3 = 异常待人工：上游已从商户号扣款但没有退到买家（微信 ABNORMAL / CHANGE），
-- 或通道不支持查询且结果未知。不补偿、保留扣款，等管理员人工确认成功或失败。对商户 / API 按处理中展示。
COMMENT ON COLUMN refunds.status IS '0 处理中 1 成功 2 失败 3 异常待人工';
CREATE INDEX refunds_abnormal_idx ON refunds (created_at) WHERE status = 3;  -- 后台待处理计数

-- 交易串行锁（租约）：同一订单的退款「前置校验 → 前置钩子（可能调用上游分账回退）→ 事务 A」串行执行。
-- 持锁期间会访问上游，不能用事务级 / 会话级锁占住连接；租约到期（进程崩溃）后可被其它进程接管。
CREATE TABLE trade_locks (
    lock_key   TEXT PRIMARY KEY,
    owner      TEXT        NOT NULL,
    expires_at timestamptz NOT NULL
);

-- 分账回退所属的退款单（退款联动产生的回退）：'' = 尚未归属（前置钩子刚做完、事务 A 还没提交），
-- '-' = 退款没有生成、已补偿，其余为退款单号。退款最终失败时据此冲回这笔退款引起的回退。
ALTER TABLE ps_returns ADD COLUMN refund_no TEXT NOT NULL DEFAULT '';
UPDATE ps_returns SET refund_no = '-' WHERE source = 0;  -- 历史数据不再参与归属
CREATE INDEX ps_returns_refund_idx ON ps_returns (refund_no) WHERE refund_no NOT IN ('', '-');

-- 退款事务 A 对待分账 / 失败待处理的分账单所做的调低（每笔退款 × 每个明细一行），退款最终失败时按它恢复。
CREATE TABLE ps_refund_adjusts (
    refund_no   TEXT     NOT NULL,
    item_id     BIGINT   NOT NULL REFERENCES ps_order_items (id) ON DELETE CASCADE,
    share_no    TEXT     NOT NULL REFERENCES ps_orders (share_no) ON DELETE CASCADE,
    amount      BIGINT   NOT NULL,              -- 本次退款调低的分账金额
    reserved    BIGINT   NOT NULL,              -- 本次退款退回商户余额的预扣
    item_status SMALLINT NOT NULL,              -- 调低前的明细状态
    ps_status   SMALLINT NOT NULL,              -- 调低前的分账单状态
    restored    BOOLEAN  NOT NULL DEFAULT false, -- 退款失败后已恢复（或已改为从商户余额冲回）
    PRIMARY KEY (refund_no, item_id)
);

-- 后台调账的幂等键：前端打开调账弹窗时生成 request_id，超时重试沿用；同一 request_id 只调一次。
CREATE TABLE balance_adjust_requests (
    request_id  TEXT PRIMARY KEY,
    merchant_id BIGINT      NOT NULL,
    direction   SMALLINT    NOT NULL,
    amount      BIGINT      NOT NULL,
    record_id   BIGINT      NOT NULL DEFAULT 0,  -- 生成的余额流水
    operator    TEXT        NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL DEFAULT now()
);
