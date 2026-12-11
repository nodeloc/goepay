import { menuPaths } from '@goepay/ui';
import { lazy, type ReactElement } from 'react';
import type { RouteObject } from 'react-router';
import { menu } from './menu';
import Login from './pages/Login';
import NotFound from './pages/NotFound';

/**
 * 页面路由登记处（都渲染在控制台骨架内，需要登录）。
 * 路径不带前导斜杠，相对 /admin。页面组件用 default export + lazy，按路由拆包。
 * 详情页在页面内调用 usePageMeta() 声明页签标题与面包屑。
 */
const Dashboard = lazy(() => import('./pages/Dashboard'));
const Orders = lazy(() => import('./pages/orders/Orders'));
const OrderDetail = lazy(() => import('./pages/orders/OrderDetail'));
const NotifyLogs = lazy(() => import('./pages/orders/NotifyLogs'));
const Refunds = lazy(() => import('./pages/refunds/Refunds'));
const RefundDetail = lazy(() => import('./pages/refunds/RefundDetail'));
const Analytics = lazy(() => import('./pages/analytics/Analytics'));
const Transfers = lazy(() => import('./pages/transfers/Transfers'));
const TransferDetail = lazy(() => import('./pages/transfers/TransferDetail'));
const Settlements = lazy(() => import('./pages/settlements/Settlements'));
const SettlementDetail = lazy(() => import('./pages/settlements/SettlementDetail'));
const BatchDetail = lazy(() => import('./pages/settlements/BatchDetail'));
const Merchants = lazy(() => import('./pages/merchants/Merchants'));
const MerchantDetail = lazy(() => import('./pages/merchants/MerchantDetail'));
const MerchantForm = lazy(() => import('./pages/merchants/MerchantForm'));
const Groups = lazy(() => import('./pages/merchants/Groups'));
const GroupDetail = lazy(() => import('./pages/merchants/GroupDetail'));
const BalanceRecords = lazy(() => import('./pages/merchants/BalanceRecords'));
const Domains = lazy(() => import('./pages/merchants/Domains'));
const InviteCodes = lazy(() => import('./pages/merchants/InviteCodes'));
const Channels = lazy(() => import('./pages/channels/Channels'));
const ChannelForm = lazy(() => import('./pages/channels/ChannelForm'));
const PayTypes = lazy(() => import('./pages/channels/PayTypes'));
const Rolls = lazy(() => import('./pages/channels/Rolls'));
const WxAccounts = lazy(() => import('./pages/channels/WxAccounts'));
const Complaints = lazy(() => import('./pages/complaints/Complaints'));
const ComplaintDetail = lazy(() => import('./pages/complaints/ComplaintDetail'));
const Blacklist = lazy(() => import('./pages/risk/Blacklist'));
const RiskEvents = lazy(() => import('./pages/risk/RiskEvents'));
const Settings = lazy(() => import('./pages/system/Settings'));
const Announcements = lazy(() => import('./pages/system/Announcements'));
const Admins = lazy(() => import('./pages/system/Admins'));
const AuditLogs = lazy(() => import('./pages/system/AuditLogs'));
const LoginLogs = lazy(() => import('./pages/system/LoginLogs'));
const Jobs = lazy(() => import('./pages/system/Jobs'));
const SystemInfo = lazy(() => import('./pages/system/SystemInfo'));
const Profile = lazy(() => import('./pages/profile/Profile'));
// 第二批：商户增值、分账与子通道、账户与触达
const GroupPlans = lazy(() => import('./pages/growth/GroupPlans'));
const Deposits = lazy(() => import('./pages/growth/Deposits'));
const Invites = lazy(() => import('./pages/growth/Invites'));
const InnerTransfers = lazy(() => import('./pages/growth/InnerTransfers'));
const Realname = lazy(() => import('./pages/growth/Realname'));
const RealnameDetail = lazy(() => import('./pages/growth/RealnameDetail'));
const PsOrders = lazy(() => import('./pages/profitshare/PsOrders'));
const PsOrderDetail = lazy(() => import('./pages/profitshare/PsOrderDetail'));
const PsReceivers = lazy(() => import('./pages/profitshare/PsReceivers'));
const SubChannels = lazy(() => import('./pages/channels/SubChannels'));
const Notifications = lazy(() => import('./pages/system/Notifications'));
const Sms = lazy(() => import('./pages/system/Sms'));

const pages: RouteObject[] = [
  { index: true, element: <Dashboard /> },
  { path: 'orders', element: <Orders /> },
  { path: 'orders/:tradeNo', element: <OrderDetail /> },
  { path: 'notify-logs', element: <NotifyLogs /> },
  { path: 'refunds', element: <Refunds /> },
  { path: 'refunds/:refundNo', element: <RefundDetail /> },
  { path: 'analytics', element: <Analytics /> },
  { path: 'transfers', element: <Transfers /> },
  { path: 'transfers/:bizNo', element: <TransferDetail /> },
  { path: 'settlements', element: <Settlements /> },
  { path: 'settlements/:id', element: <SettlementDetail /> },
  { path: 'settle-batches/:batchNo', element: <BatchDetail /> },
  { path: 'merchants', element: <Merchants /> },
  { path: 'merchants/new', element: <MerchantForm /> },
  { path: 'merchants/:id', element: <MerchantDetail /> },
  { path: 'merchants/:id/edit', element: <MerchantForm /> },
  { path: 'merchant-groups', element: <Groups /> },
  { path: 'merchant-groups/:id', element: <GroupDetail /> },
  { path: 'balance-records', element: <BalanceRecords /> },
  { path: 'domains', element: <Domains /> },
  { path: 'invite-codes', element: <InviteCodes /> },
  { path: 'certifications', element: <Realname /> },
  { path: 'certifications/:id', element: <RealnameDetail /> },
  { path: 'group-plans', element: <GroupPlans /> },
  { path: 'deposits', element: <Deposits /> },
  { path: 'invites', element: <Invites /> },
  { path: 'internal-transfers', element: <InnerTransfers /> },
  { path: 'profit-sharing/records', element: <PsOrders /> },
  { path: 'profit-sharing/records/:shareNo', element: <PsOrderDetail /> },
  { path: 'profit-sharing/receivers', element: <PsReceivers /> },
  { path: 'channels', element: <Channels /> },
  { path: 'channels/new', element: <ChannelForm /> },
  { path: 'channels/:id', element: <ChannelForm /> },
  { path: 'sub-channels', element: <SubChannels /> },
  { path: 'pay-types', element: <PayTypes /> },
  { path: 'channel-groups', element: <Rolls /> },
  { path: 'wx-accounts', element: <WxAccounts /> },
  { path: 'complaints', element: <Complaints /> },
  { path: 'complaints/:id', element: <ComplaintDetail /> },
  { path: 'blacklist', element: <Blacklist /> },
  { path: 'risk-logs', element: <RiskEvents /> },
  { path: 'settings', element: <Settings /> },
  { path: 'announcements', element: <Announcements /> },
  { path: 'notifications', element: <Notifications /> },
  { path: 'sms', element: <Sms /> },
  { path: 'admins', element: <Admins /> },
  { path: 'audit-logs', element: <AuditLogs /> },
  { path: 'login-logs', element: <LoginLogs /> },
  { path: 'jobs', element: <Jobs /> },
  { path: 'system-info', element: <SystemInfo /> },
  { path: 'profile', element: <Profile /> },
];

/** 仅开发环境的组件陈列页：/admin/_kitchen（生产构建中整段被剔除）。 */
const Kitchen = import.meta.env.DEV ? lazy(() => import('./pages/_kitchen')) : null;

if (import.meta.env.DEV) {
  // 菜单里的每一项都必须有页面（不保留占位页）：开发时漏登记直接在控制台报错
  const done = new Set(pages.map((p) => (p.index ? '/' : `/${p.path ?? ''}`)));
  const missing = menuPaths(menu).filter((m) => !done.has(m.path));
  if (missing.length) console.error('[routes] 菜单项没有对应页面：', missing.map((m) => m.path).join(', '));
}

export function routes(guard: ReactElement): RouteObject[] {
  return [
    { path: '/login', element: <Login /> },
    ...(Kitchen ? [{ path: '/_kitchen', element: <Kitchen /> }] : []),
    { path: '/', element: guard, children: [...pages, { path: '*', element: <NotFound /> }] },
  ];
}
