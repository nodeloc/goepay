/**
 * 管理后台 mock（仅开发）。演示账号：
 *   admin / admin123       超级管理员
 *   ops   / ops12345       普通管理员，开启了二次验证，动态码固定 123456
 * 后续页面的 mock 路由直接往 `adminMock` 里加：`'GET /orders': sessions.authed((req) => ok(paginate(rows, req.query)))`。
 */
import { applymentRoutes } from './applyment.ts';
import { createSessions, fail, ok, str, type MockRoutes } from './plugin.ts';

interface AdminUser {
  id: number;
  username: string;
  is_super: boolean;
  totp_enabled: boolean;
  permissions: string[];
}

const USERS: (AdminUser & { password: string; totp?: string })[] = [
  { id: 1, username: 'admin', password: 'admin123', is_super: true, totp_enabled: false, permissions: [] },
  // 权限点与 internal/model/perm.go 一致；超级管理员不看 permissions
  { id: 2, username: 'ops', password: 'ops12345', totp: '123456', is_super: false, totp_enabled: true, permissions: ['dashboard.view', 'order.view', 'order.operate', 'merchant.view', 'settle.view', 'transfer.view', 'complaint.view'] },
];

export const sessions = createSessions<AdminUser>('goepay_mock_admin');

export const adminMock: MockRoutes = {
  'POST /auth/login': (req) => {
    const found = USERS.find((u) => u.username === str(req.body.username));
    if (!found || found.password !== str(req.body.password)) return fail(401, '账号或密码错误');
    if (found.totp) {
      const code = str(req.body.totp_code);
      if (!code) return fail(401, '请输入动态验证码', { totp_required: true }, 1002);
      if (code !== found.totp) return fail(401, '动态验证码错误', { totp_required: true }, 1002);
    }
    const { id, username, is_super, totp_enabled, permissions } = found;
    const { cookie } = sessions.start({ id, username, is_super, totp_enabled, permissions });
    return ok(undefined, { cookies: [cookie] });
  },
  'GET /auth/session': sessions.authed((_req, s) => {
    const { permissions, ...user } = s.user;
    return ok({ user, permissions, is_super: user.is_super, csrf_token: s.csrf, expires_at: new Date(Date.now() + 8 * 3600_000).toISOString(), site_name: 'GoePay Demo' });
  }),
  'POST /auth/logout': (req) => ok(undefined, { cookies: [sessions.end(req)] }),
  // 外壳依赖的两个接口：侧栏待办角标与字典（真实字典很大，这里只给空表，页面会回退到内置文案）
  'GET /badges': sessions.authed(() => ok({ complaints: 0, merchants: 0, settlements: 0, transfers: 0, domains: 0 })),
  'GET /dict': sessions.authed(() => ok({ enums: {}, pay_types: [], channels: [], groups: [] })),
  // 第二批功能的角标（实名待审核、子通道待审核）
  'GET /growth/badges': sessions.authed(() => ok({ realname_pending: 0 })),
  'GET /sub-channels/pending-count': sessions.authed(() => ok({ count: 0 })),
  // 进件（mock/applyment.ts）
  ...applymentRoutes('admin', (h) => sessions.authed((req) => h(req, 0))),
};
