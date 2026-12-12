-- 加密货币支付方式（BEpusdt 通道使用），默认关闭，按需在后台开启。
-- 从易支付导入的库里支付方式沿用原 ID，先把序列推到现有最大 ID 之后，避免新行撞上已有主键。
SELECT setval(pg_get_serial_sequence('pay_types', 'id'),
              GREATEST((SELECT COALESCE(MAX(id), 0) FROM pay_types), 100));
INSERT INTO pay_types (name, show_name, sort, status)
SELECT 'usdt', 'USDT', 7, 0
WHERE NOT EXISTS (SELECT 1 FROM pay_types WHERE name = 'usdt');
