-- 退款原因：结果未知的退款要用与首次请求完全相同的参数重发（PayPal 等按请求号幂等的上游），因此要把原因保存下来。
ALTER TABLE refunds ADD COLUMN reason TEXT NOT NULL DEFAULT '';
