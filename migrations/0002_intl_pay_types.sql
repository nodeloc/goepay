-- 国际支付方式（PayPal / Stripe 通道使用），默认关闭，按需在后台开启
INSERT INTO pay_types (id, name, show_name, sort, status) VALUES
    (5, 'paypal', 'PayPal', 5, 0),
    (6, 'stripe', '国际支付', 6, 0)
ON CONFLICT DO NOTHING;
