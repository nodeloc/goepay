import { useSession, type SessionData } from '@goepay/ui';

/**
 * `GET /admin/api/auth/session` 的返回（docs/CONSOLE_API_ADMIN.md 第 2 节）。
 * 用法：`const { session } = useSession<AdminSession>()`。
 */
export interface AdminSession extends SessionData {
  user: {
    id: number;
    username: string;
    is_super: boolean;
    totp_enabled: boolean;
    last_login_at?: string | null;
    last_login_ip?: string | null;
  };
  is_super: boolean;
  permissions: string[];
  expires_at?: string;
  site_name?: string;
}

/** 文案集中在各页面/模块顶部的 `T` 对象里，便于日后抽取做 i18n。 */
export const ROLE_TEXT = { super: '超级管理员', normal: '管理员' } as const;

export function roleName(s: AdminSession | null): string {
  return s?.user?.is_super ? ROLE_TEXT.super : ROLE_TEXT.normal;
}

/** 当前管理员是否超级管理员（管理员管理、模拟登录、重新生成平台密钥等仅超管可用）。 */
export function useIsSuper(): boolean {
  const { session } = useSession<AdminSession>();
  return session?.is_super === true || session?.user?.is_super === true;
}
