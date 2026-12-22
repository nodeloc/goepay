-- 0019：资金类修复所需的字段。
--
-- 除 ps_order_items 的一次小范围回填外都是只改元数据的加列（常量默认值，不重写表），锁表时间极短；
-- 回填只涉及发生过分账回退的明细，放在 refunds / transfers 加列之前，避免持有这两张大表的锁时做数据修改。

-- ---------------------------------------------------------------- 分账：欠接收方的金额
--
-- 退款失败后，已经回退（或调低后已按少的金额分出）的钱仍欠接收方，挂在「分账待付」。此前只记账、不记在哪条明细上，
-- 之后同一订单再次退款时这笔钱既不会退给商户也不会从待付里消掉。现在逐明细记录：
--   short          因退款调低、退款失败后又没法恢复的金额（接收方应得 = amount + short）
--   owed           当前挂在分账待付、仍欠接收方的金额
--   owed_merchant  owed 中从商户余额扣出的部分（其余由平台承担）
--   resettled      管理员已在系统外补付给接收方的金额（不会再退给商户）
ALTER TABLE ps_order_items
    ADD COLUMN short         BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN owed          BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN owed_merchant BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN resettled     BIGINT NOT NULL DEFAULT 0;

-- 历史数据：退款失败时多退、已挂账的部分无法得知管理员是否已补付给接收方，一律按「已处理」对待：
-- 之后的退款不会自动把它退给商户（与升级前一致），需要时由管理员核对后手工调整。
UPDATE ps_order_items i
SET resettled = g.gap
FROM (
    SELECT x.id,
           LEAST(GREATEST(LEAST(GREATEST(o.pay_amount - o.refunded, 0) * x.rate_bp / 10000, x.amount) - x.amount + r.by_refund, 0),
                 r.by_refund) AS gap
    FROM ps_order_items x
    JOIN ps_orders p ON p.share_no = x.share_no
    JOIN orders o ON o.trade_no = p.trade_no
    JOIN LATERAL (
        SELECT COALESCE(sum(amount), 0)::bigint AS by_refund
        FROM ps_returns WHERE share_no = x.share_no AND item_id = x.id AND status = 1 AND source = 0
    ) r ON true
    WHERE x.returned > 0 AND x.status = 1
) g
WHERE g.id = i.id AND g.gap > 0;

-- 分账待付的应有余额 = Σ 分账单预扣 + Σ 明细欠付（直清通道不经平台账，不计）。其余与 0007 相同。
CREATE OR REPLACE FUNCTION ledger_expected_diffs()
RETURNS TABLE (acct_code TEXT, acct_name TEXT, owner_id BIGINT, expected BIGINT, actual BIGINT)
LANGUAGE sql STABLE AS $$
    WITH w AS (SELECT COALESCE(max(day), '-infinity'::date) AS d FROM ledger_rollups),
    cur AS (
        SELECT x.account_id, sum(x.credit - x.debit)::bigint AS bal FROM (
            SELECT ld.account_id, ld.debit, ld.credit FROM ledger_daily ld, w WHERE ld.day <= w.d
            UNION ALL
            SELECT l.account_id, l.debit, l.credit
            FROM journal_lines l JOIN journal_entries e ON e.id = l.entry_id, w WHERE e.day > w.d
        ) x GROUP BY x.account_id
    ),
    expect AS (
        SELECT 'M:' || id || ':AVAIL' AS code, '商户 ' || id || ' 可用余额' AS name, id AS mid, balance AS amount
        FROM merchants WHERE balance <> 0
        UNION ALL
        SELECT 'M:' || merchant_id || ':DEPOSIT', '商户 ' || merchant_id || ' 保证金', merchant_id, balance
        FROM merchant_deposits WHERE balance <> 0
        UNION ALL
        SELECT 'M:' || merchant_id || ':FROZEN', '商户 ' || merchant_id || ' 冻结订单款', merchant_id,
               sum(GREATEST(merchant_amount - refunded, 0))::bigint
        FROM orders WHERE status = 3 GROUP BY merchant_id
        UNION ALL
        SELECT 'PAYOUT:SETTLE', '结算在途', 0, COALESCE(sum(amount), 0)::bigint FROM settlements WHERE status IN (0, 2)
        UNION ALL
        SELECT 'PAYOUT:TRANSFER', '代付在途', 0, COALESCE(sum(cost_amount), 0)::bigint
        FROM transfers WHERE status = 0 AND merchant_id > 0
        UNION ALL
        SELECT 'PS:PAYABLE', '分账待付', 0,
               (SELECT COALESCE(sum(reserved), 0) FROM ps_orders)::bigint
             + (SELECT COALESCE(sum(i.owed), 0) FROM ps_order_items i JOIN ps_orders p ON p.share_no = i.share_no
                WHERE i.owed > 0 AND p.channel_mode = 0)::bigint
    ),
    managed AS (
        SELECT a.code, a.name, COALESCE(a.merchant_id, 0) AS mid, cur.bal
        FROM ledger_accounts a JOIN cur ON cur.account_id = a.id
        WHERE a.code IN ('PAYOUT:SETTLE', 'PAYOUT:TRANSFER', 'PS:PAYABLE')
           OR (a.merchant_id IS NOT NULL AND (a.code LIKE 'M:%:AVAIL' OR a.code LIKE 'M:%:DEPOSIT' OR a.code LIKE 'M:%:FROZEN'))
    )
    SELECT COALESCE(e.code, m.code), COALESCE(e.name, m.name), COALESCE(e.mid, m.mid),
           COALESCE(e.amount, 0)::bigint, COALESCE(m.bal, 0)::bigint
    FROM expect e FULL JOIN managed m ON m.code = e.code
    WHERE COALESCE(e.amount, 0) <> COALESCE(m.bal, 0)
$$;

-- ---------------------------------------------------------------- 用户组：已付时长的价值
--
-- paid_value 是 value_at 时剩余时长所值的金额，之后随时间线性减少；续费时把旧的剩余价值与新付的金额相加，
-- 不再用最近一次的单价给全部剩余时长重新定价。NULL = 升级前的记录，仍按 unit_price / unit_days 折算。
ALTER TABLE merchant_group_terms
    ADD COLUMN paid_value BIGINT,
    ADD COLUMN value_at   timestamptz;

-- ---------------------------------------------------------------- 退款 / 代付查询的轮转与收款确认凭据
--
-- checked_at：任务最近一次向上游查询的时间，处理中的单据按它轮转，不会总是只查最早的那一批。
-- confirm_package：需要收款人确认的转账（微信商家转账）上游返回的确认凭据，只在处理中时有值。
ALTER TABLE refunds ADD COLUMN checked_at timestamptz;
ALTER TABLE transfers
    ADD COLUMN checked_at      timestamptz,
    ADD COLUMN confirm_package TEXT NOT NULL DEFAULT '';
