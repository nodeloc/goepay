-- 统计补全：订单省份、地区统计聚合表，以及支付用户 / 代付 / 投诉统计用到的索引。

-- 订单省份：GB/T 2260 省级两位代码（11 北京 … 71 台湾 81 香港 82 澳门），0 = 未知（境外、内网或查不到）。
-- 下单时由买家 IP 经 ip2region 离线库计算；从易支付导入时取原订单的 province。
-- 带常量默认值的 ADD COLUMN 只改表元数据，不重写表。
ALTER TABLE orders ADD COLUMN province SMALLINT NOT NULL DEFAULT 0;

-- 地区统计：按「业务日 × 商户 × 省份」聚合，列的口径与 stats_daily 相同。
-- 支付成功 / 退款成功的事务内与 stats_daily 一起增量更新；order_count 由 stats_rollup 周期回填；
-- 昨日的成交与退款由 stats_rollup 用订单事实校准（与 stats_daily 同一事务）。
CREATE TABLE stats_region_daily (
    day             DATE     NOT NULL,
    merchant_id     BIGINT   NOT NULL,
    province        SMALLINT NOT NULL,
    order_count     INT      NOT NULL DEFAULT 0,
    paid_count      INT      NOT NULL DEFAULT 0,
    paid_amount     BIGINT   NOT NULL DEFAULT 0,
    merchant_amount BIGINT   NOT NULL DEFAULT 0,
    profit          BIGINT   NOT NULL DEFAULT 0,
    refund_count    INT      NOT NULL DEFAULT 0,
    refund_amount   BIGINT   NOT NULL DEFAULT 0,
    PRIMARY KEY (day, merchant_id, province)
);
CREATE INDEX stats_region_daily_merchant_idx ON stats_region_daily (merchant_id, day);

-- 历史数据：已有订单的省份都是未知，按 stats_daily 汇总成「未知」一行，保证地区统计的合计与交易统计一致。
INSERT INTO stats_region_daily (day, merchant_id, province,
    order_count, paid_count, paid_amount, merchant_amount, profit, refund_count, refund_amount)
SELECT day, merchant_id, 0,
       sum(order_count)::int, sum(paid_count)::int, sum(paid_amount)::bigint, sum(merchant_amount)::bigint,
       sum(profit)::bigint, sum(refund_count)::int, sum(refund_amount)::bigint
FROM stats_daily
GROUP BY day, merchant_id;

-- 支付用户统计：按支付时间范围扫描带买家标识的订单（只索引有 buyer 的行）。
CREATE INDEX orders_buyer_paid_idx ON orders (paid_at) WHERE buyer <> '';

-- 代付统计按申请时间范围聚合（已有的两个部分索引只覆盖处理中 / 已完结之一，范围查询用不上）。
CREATE INDEX transfers_created_idx ON transfers (created_at);

-- 投诉统计按投诉时间范围聚合。
CREATE INDEX complaints_created_idx ON complaints (created_at);
