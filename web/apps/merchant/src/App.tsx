import { AppShell, Button, CenterPage, Loading, errorMessage, useSession, type MenuGroup, type Paged } from '@goepay/ui';
import { Suspense, useMemo } from 'react';
import { Navigate, Outlet, useLocation, useNavigate, useRoutes } from 'react-router';
import { useFeatureMenu } from './lib/features';
import { useGet } from './lib/query';
import { TRANSFER_KEY, menu } from './menu';
import { routes } from './routes';
import { displayName, merchantRole, type MerchantSession } from './session';

const T = {
  appTitle: 'GoePay 商户中心',
  brandSub: '商户中心',
  connectFailed: '无法连接服务器',
  retry: '重试',
  search: '搜索订单号',
};

/** 路由入口。路由表见 routes.tsx。 */
export function App() {
  return useRoutes(routes(<RequireAuth />));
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

/** 按会话过滤菜单：没开通代付的商户不显示「代付转账」；平台未开放的扩展功能不显示（lib/features.ts）。 */
function useMenu(session: MerchantSession | null): MenuGroup[] {
  const transfer = session?.merchant.transfer_enabled ?? false;
  const base = useMemo(() => (transfer ? menu : menu.map((g) => (g.items ? { ...g, items: g.items.filter((l) => l.key !== TRANSFER_KEY) } : g))), [transfer]);
  return useFeatureMenu(base);
}

function Shell() {
  const { session, logout } = useSession<MerchantSession>();
  const navigate = useNavigate();
  const visibleMenu = useMenu(session);
  // 侧栏徽标：待处理投诉数（列表接口附带的 pending），每 2 分钟刷新一次
  const complaints = useGet<Paged<unknown> & { pending?: number }>('/complaints', { page: 1, page_size: 1, status: 0 }, { staleTime: 60_000, refetchInterval: 120_000 });
  const pending = complaints.data?.pending ?? 0;
  const badges = useMemo(() => ({ complaints: pending }), [pending]);

  const onLogout = () => {
    void logout().finally(() => navigate('/login', { replace: true }));
  };
  // 顶栏搜索：纯数字的长串按平台订单号查，其余按商户订单号查（两者都是精确匹配）
  const onSearch = (keyword: string) => {
    const field = /^\d{16,}$/.test(keyword) ? 'trade_no' : 'out_trade_no';
    navigate(`/orders?${field}=${encodeURIComponent(keyword)}`);
  };

  return (
    <AppShell menu={visibleMenu} brandSub={T.brandSub} appTitle={T.appTitle} user={{ name: displayName(session), role: merchantRole(session) }} onLogout={onLogout} settingsTo="/account/profile" badges={badges} searchPlaceholder={T.search} onSearch={onSearch}>
      <Suspense fallback={<Loading page />}>
        <Outlet />
      </Suspense>
    </AppShell>
  );
}
