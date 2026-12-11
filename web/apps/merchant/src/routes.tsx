import { menuPaths } from '@goepay/ui';
import { lazy, type ReactElement } from 'react';
import type { RouteObject } from 'react-router';
import { menu } from './menu';
import Forgot from './pages/Forgot';
import Login from './pages/Login';
import NotFound from './pages/NotFound';
import OAuthCallback from './pages/OAuthCallback';
import Placeholder from './pages/Placeholder';
import Register from './pages/Register';

/**
 * 页面路由登记处（都渲染在控制台骨架内，需要登录）。
 *
 * 新增页面：
 *   const Orders = lazy(() => import('./pages/orders/Orders'));
 *   { path: 'orders', element: <Orders /> },
 *   { path: 'orders/:trade_no', element: <OrderDetail /> },   // 详情页：页面内调用 usePageMeta()
 * 路径不带前导斜杠，相对 /merchant。页面组件用 default export + lazy，按路由拆包。
 */
const Dashboard = lazy(() => import('./pages/Dashboard'));
const Orders = lazy(() => import('./pages/orders/Orders'));
const OrderDetail = lazy(() => import('./pages/orders/OrderDetail'));
const NotifyTasks = lazy(() => import('./pages/orders/NotifyTasks'));
const StatsDaily = lazy(() => import('./pages/stats/Daily'));
const StatsRegion = lazy(() => import('./pages/stats/Region'));
const Refunds = lazy(() => import('./pages/refunds/Refunds'));
const RefundDetail = lazy(() => import('./pages/refunds/RefundDetail'));
const Complaints = lazy(() => import('./pages/complaints/Complaints'));
const ComplaintDetail = lazy(() => import('./pages/complaints/ComplaintDetail'));
const BalanceRecords = lazy(() => import('./pages/funds/BalanceRecords'));
const Settlements = lazy(() => import('./pages/funds/Settlements'));
const Transfers = lazy(() => import('./pages/funds/Transfers'));
const Recharge = lazy(() => import('./pages/funds/Recharge'));
const Keys = lazy(() => import('./pages/developer/Keys'));
const Domains = lazy(() => import('./pages/developer/Domains'));
const Docs = lazy(() => import('./pages/developer/Docs'));
const TestPay = lazy(() => import('./pages/tools/TestPay'));
const PayCode = lazy(() => import('./pages/tools/PayCode'));
const Profile = lazy(() => import('./pages/account/Profile'));
const Security = lazy(() => import('./pages/account/Security'));
const InnerTransfers = lazy(() => import('./pages/funds/InnerTransfers'));
const Deposit = lazy(() => import('./pages/funds/Deposit'));
const PSRecords = lazy(() => import('./pages/profit/Records'));
const PSReceivers = lazy(() => import('./pages/profit/Receivers'));
const SubChannels = lazy(() => import('./pages/developer/SubChannels'));
const Realname = lazy(() => import('./pages/account/Realname'));
const Level = lazy(() => import('./pages/account/Level'));
const Notifications = lazy(() => import('./pages/account/Notifications'));
const Invite = lazy(() => import('./pages/account/Invite'));
// 商户进件
const ApplyChannels = lazy(() => import('./pages/applyment/Channels'));
const ApplyRecords = lazy(() => import('./pages/applyment/Records'));
const ApplyRecordDetail = lazy(() => import('./pages/applyment/RecordDetail'));
const ApplyEdit = lazy(() => import('./pages/applyment/Edit'));
const ApplyRisks = lazy(() => import('./pages/applyment/Risks'));

const pages: RouteObject[] = [
  { index: true, element: <Dashboard /> },
  { path: 'orders', element: <Orders /> },
  { path: 'orders/:trade_no', element: <OrderDetail /> },
  { path: 'refunds', element: <Refunds /> },
  { path: 'refunds/:refund_no', element: <RefundDetail /> },
  { path: 'complaints', element: <Complaints /> },
  { path: 'complaints/:id', element: <ComplaintDetail /> },
  { path: 'notify-tasks', element: <NotifyTasks /> },
  { path: 'stats/daily', element: <StatsDaily /> },
  { path: 'stats/region', element: <StatsRegion /> },
  { path: 'balance-records', element: <BalanceRecords /> },
  { path: 'settlements', element: <Settlements /> },
  { path: 'transfers', element: <Transfers /> },
  { path: 'recharge', element: <Recharge /> },
  { path: 'developer/keys', element: <Keys /> },
  { path: 'developer/domains', element: <Domains /> },
  { path: 'developer/docs', element: <Docs /> },
  { path: 'tools/test-pay', element: <TestPay /> },
  { path: 'tools/qrcode', element: <PayCode /> },
  { path: 'account/profile', element: <Profile /> },
  { path: 'account/security', element: <Security /> },
  { path: 'inner-transfers', element: <InnerTransfers /> },
  { path: 'deposit', element: <Deposit /> },
  { path: 'profit-sharing/records', element: <PSRecords /> },
  { path: 'profit-sharing/receivers', element: <PSReceivers /> },
  { path: 'developer/sub-channels', element: <SubChannels /> },
  { path: 'account/certification', element: <Realname /> },
  { path: 'account/level', element: <Level /> },
  { path: 'account/notifications', element: <Notifications /> },
  { path: 'account/invite', element: <Invite /> },
  { path: 'applyment/channels', element: <ApplyChannels /> },
  { path: 'applyment/new', element: <ApplyEdit /> },
  { path: 'applyment/records', element: <ApplyRecords /> },
  { path: 'applyment/records/:id', element: <ApplyRecordDetail /> },
  { path: 'applyment/records/:id/edit', element: <ApplyEdit /> },
  { path: 'applyment/risks', element: <ApplyRisks /> },
];

export function routes(guard: ReactElement): RouteObject[] {
  // 菜单里登记了、但还没有实现的路径 → 占位页
  const done = new Set(pages.map((p) => (p.index ? '/' : `/${p.path ?? ''}`)));
  const pending: RouteObject[] = menuPaths(menu)
    .filter((m) => !done.has(m.path))
    .map((m) => ({ path: m.path.replace(/^\//, ''), element: <Placeholder title={m.label} /> }));

  return [
    // 免登录页面
    { path: '/login', element: <Login /> },
    { path: '/register', element: <Register /> },
    { path: '/forgot', element: <Forgot /> },
    // 第三方快捷登录 / 绑定授权后跳回的页面（14.6，不在登录守卫之内）
    { path: '/oauth/callback', element: <OAuthCallback /> },
    { path: '/', element: guard, children: [...pages, ...pending, { path: '*', element: <NotFound /> }] },
  ];
}
