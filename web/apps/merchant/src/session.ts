import { maskEmail, maskPhone, type SessionData } from '@goepay/ui';

/**
 * `GET /merchant/api/auth/session` 的返回（docs/CONSOLE_API_MERCHANT.md 2.3）。
 * 用法：`const { session } = useSession<MerchantSession>()`。
 */
export interface MerchantSession extends SessionData {
  merchant: {
    /** 商户 ID（pid） */
    id: number;
    /** 展示名：邮箱 > 手机号 > 商户号 */
    name: string;
    email: string | null;
    /** 邮箱从未验证过归属（注册时没有邮箱验证码）：验证前不能绑定其它登录方式 / 开启密钥登录 */
    email_unverified?: boolean;
    phone: string | null;
    /** 0 已封禁 1 正常 2 待审核 */
    status: number;
    /** 实时余额（元） */
    balance: string;
    group_id: number;
    totp_enabled: boolean;
    /** 是否已设置登录密码；为 false 时敏感操作不可用 */
    has_password: boolean;
    key_login: boolean;
    /** 是否开通了退款 / 代付 */
    refund_enabled: boolean;
    transfer_enabled: boolean;
  };
}

/** 文案集中在各页面/模块顶部的 `T` 对象里，便于日后抽取做 i18n。 */
const T = { pid: '商户号' } as const;

export function displayName(s: MerchantSession | null): string {
  const m = s?.merchant;
  if (!m) return '-';
  // 侧栏与顶栏常驻显示，默认脱敏；完整信息在「资料与结算账户」里查看
  if (m.email) return maskEmail(m.email);
  if (m.phone) return maskPhone(m.phone);
  return String(m.id);
}

/** 侧栏底部用户名下的小字：「商户号 1000」。 */
export function merchantRole(s: MerchantSession | null): string | undefined {
  const id = s?.merchant?.id;
  return id == null ? undefined : `${T.pid} ${id}`;
}
