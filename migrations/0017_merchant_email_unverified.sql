-- 0017：商户邮箱是否验证过归属。
--
-- 系统关闭「注册需要邮箱验证码」时，任何人都可以用别人的邮箱注册。这个标记记下「该账号的邮箱从未验证过」：
--   - 验证之前不能绑定微信 / 支付宝 / 手机号、不能开启密钥登录（平台能发邮件时）；
--   - 邮箱的主人通过邮箱验证码找回密码时，视为收回账号：清掉此前留下的登录方式与凭据（见 account.ResetPassword）。
-- 已有商户一律视为已验证（默认 false），不受影响。
ALTER TABLE merchants ADD COLUMN IF NOT EXISTS email_unverified BOOLEAN NOT NULL DEFAULT FALSE;
