import { AppShell, Button, CenterPage, Loading, errorMessage, useSession } from '@goepay/ui';
import { Suspense } from 'react';
import { Navigate, Outlet, useLocation, useNavigate, useRoutes } from 'react-router';
import { FormDialogHost } from './components/FormDialog';
import { SecretHost } from './components/Bits';
import { P } from './lib/perms';
import { useGet } from './lib/query';
import type { Todo } from './lib/types';
import { menu } from './menu';
import { routes } from './routes';
import { roleName, type AdminSession } from './session';

const T = {
  appTitle: 'GoePay 管理后台',
  brandSub: '支付管理中心',
  connectFailed: '无法连接服务器',
  retry: '重试',
  search: '搜索订单号',
  profile: '个人设置',
};

/** 路由入口。路由表见 routes.tsx。 */
export function App() {
  return (
    <>
      {useRoutes(routes(<RequireAuth />))}
      <FormDialogHost />
      <SecretHost />
    </>
  );
}

/** 需要登录的区域：未登录跳到 /login?redirect=当前地址，已登录渲染控制台骨架。 */
function RequireAuth() {
  const { status, error, refresh, signedOut } = useSession();
  const loc = useLocation();
  if (status === 'loading') return <Loading page />;
  if (status === 'error') {
    return (
      <CenterPage title={T.connectFailed} description={errorMessage(error)}>
        <Button variant="primary" icon="refresh" onClick={() => void refresh()}>
          {T.retry}
        </Button>
      </CenterPage>
    );
  }
  if (status === 'anonymous') {
    // 主动退出时不带 redirect；会话过期 / 直接访问深链时带上，登录后回到原地址
    const from = signedOut ? '/' : loc.pathname + loc.search;
    return <Navigate to={from === '/' ? '/login' : `/login?redirect=${encodeURIComponent(from)}`} replace />;
  }
  return <Shell />;
}

function Shell() {
  const { session, logout, can } = useSession<AdminSession>();
  const navigate = useNavigate();
  // 侧栏待办角标：未处理投诉、待审核商户、待结算、处理中的代付 / 退款、待审核域名（后端缓存 30 秒）
  const badges = useGet<Todo>('/badges', undefined, { refetchInterval: 60_000, staleTime: 30_000 }).data;
  // 扩展功能的待办：待审核的实名申请（无 realname.view 时恒为 0）、待审核的子通道
  const growth = useGet<{ realname_pending: number }>('/growth/badges', undefined, { refetchInterval: 60_000, staleTime: 30_000 }).data;
  const subs = useGet<{ count: number }>('/sub-channels/pending-count', undefined, { enabled: can(P.subchannelView), refetchInterval: 60_000, staleTime: 30_000 }).data;
  const extra = { certifications: growth?.realname_pending ?? 0, 'sub-channels': subs?.count ?? 0 };
  const onLogout = () => {
    void logout().finally(() => navigate('/login', { replace: true }));
  };
  const todo = (badges ? badges.complaints + badges.merchants + badges.settlements + badges.transfers + badges.domains : 0) + extra.certifications + extra['sub-channels'];
  return (
    <AppShell
      menu={menu}
      brandSub={T.brandSub}
      appTitle={T.appTitle}
      user={{ name: session?.user?.username ?? '-', role: roleName(session) }}
      onLogout={onLogout}
      settingsTo="/settings"
      badges={badges ? { ...badges, ...extra } : extra}
      notice={{ count: todo, to: '/' }}
      searchPlaceholder={T.search}
      onSearch={(q) => navigate(`/orders?q=${encodeURIComponent(q.trim())}`)}
      userMenu={[{ key: 'profile', label: T.profile, icon: 'user', to: '/profile' }]}
    >
      <Suspense fallback={<Loading page />}>
        <Outlet />
      </Suspense>
    </AppShell>
  );
}
