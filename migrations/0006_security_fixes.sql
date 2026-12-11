-- 安全修复
-- 子通道「被平台停用」标记：管理员停用的子通道，商户不能自行重新启用（也不能借修改参数重新提交审核）。
ALTER TABLE sub_channels ADD COLUMN admin_locked BOOLEAN NOT NULL DEFAULT false;
