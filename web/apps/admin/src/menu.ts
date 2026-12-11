import type { MenuGroup } from '@goepay/ui';
import { P, SUPER } from './lib/perms';

/**
 * 管理后台侧边栏菜单（数据文件）。
 *
 * 新增页面的步骤：
 *   1. 在这里加菜单项（`to` 为相对 /admin 的路由路径）；
 *   2. 在 routes.tsx 的 `pages` 里登记同一路径的页面组件。
 * 侧栏不保留未实现的功能：每一项都必须在 routes.tsx 里有对应页面（开发环境下缺页会在控制台报错）。
 *
 * - `perm`：所需权限点（见 lib/perms.ts），无权限的项自动隐藏；超管不受限。
 *   仅超管可用的页面用 `SUPER`（普通管理员不会拥有这个权限点）。
 * - 详情页等不进侧栏的页面不必登记：`/orders/:trade_no` 会自动归属「订单管理」并高亮，
 *   页签标题与面包屑由页面用 `usePageMeta()` 声明。前缀不同的子页面用 `match` 归属。
 * - `key` 与 `GET /badges` 的键一致的项（complaints、merchants、settlements、transfers、refunds、domains）显示待办角标；
 *   另有 certifications（待审核实名，`GET /growth/badges`）与 sub-channels（待审核子通道），见 App.tsx。
 * - 文案集中在本文件，后续做 i18n 时整体替换即可。
 */
export const menu: MenuGroup[] = [
  { key: 'dashboard', label: '仪表盘', icon: 'dashboard', to: '/' },
  {
    key: 'trade',
    label: '交易管理',
    icon: 'order',
    items: [
      { key: 'orders', label: '订单管理', to: '/orders', perm: P.orderView },
      { key: 'refunds', label: '退款记录', to: '/refunds', perm: P.orderView },
      { key: 'analytics', label: '交易统计', to: '/analytics', perm: P.dashboard },
      { key: 'region-stats', label: '地区数据统计', to: '/analytics/region', perm: P.dashboard },
      { key: 'buyer-stats', label: '支付用户统计', to: '/analytics/buyers', perm: P.orderView },
      { key: 'notify-logs', label: '通知记录', to: '/notify-logs', perm: P.orderView },
    ],
  },
  {
    key: 'profit-sharing',
    label: '分账管理',
    icon: 'split',
    items: [
      { key: 'ps-records', label: '分账记录', to: '/profit-sharing/records', perm: P.psView },
      { key: 'ps-receivers', label: '分账接收方', to: '/profit-sharing/receivers', perm: P.psView },
    ],
  },
  {
    key: 'transfer',
    label: '转账付款',
    icon: 'transfer',
    items: [
      { key: 'transfers', label: '代付记录', to: '/transfers', perm: P.transferView },
      { key: 'transfer-stats-account', label: '付款账号统计', to: '/transfer-stats/account', perm: P.transferView },
      { key: 'transfer-stats-channel', label: '通道代付统计', to: '/transfer-stats/channel', perm: P.transferView },
      { key: 'transfer-stats-merchant', label: '商户代付统计', to: '/transfer-stats/merchant', perm: P.transferView },
    ],
  },
  {
    key: 'settle',
    label: '结算管理',
    icon: 'settle',
    items: [{ key: 'settlements', label: '结算记录', to: '/settlements', perm: P.settleView, match: ['/settle-batches'] }],
  },
  {
    key: 'finance',
    label: '财务',
    icon: 'wallet',
    items: [
      { key: 'ledger-accounts', label: '总账', to: '/ledger/accounts', perm: P.ledgerView },
      { key: 'ledger-entries', label: '记账凭证', to: '/ledger/entries', perm: P.ledgerView },
      { key: 'ledger-checks', label: '账本对账', to: '/ledger/checks', perm: P.ledgerView },
    ],
  },
  {
    key: 'merchant',
    label: '商户管理',
    icon: 'merchant',
    items: [
      { key: 'merchants', label: '商户列表', to: '/merchants', perm: P.merchantView },
      { key: 'merchant-groups', label: '商户组', to: '/merchant-groups', perm: P.merchantView },
      { key: 'balance-records', label: '资金明细', to: '/balance-records', perm: P.merchantBalance },
      { key: 'certifications', label: '实名审核', to: '/certifications', perm: P.realnameView },
      { key: 'domains', label: '域名审核', to: '/domains', perm: P.merchantView },
      { key: 'invite-codes', label: '邀请码', to: '/invite-codes', perm: P.merchantView },
    ],
  },
  {
    key: 'growth',
    label: '商户增值',
    icon: 'coin',
    items: [
      { key: 'group-plans', label: '用户组套餐', to: '/group-plans', perm: P.merchantView },
      { key: 'deposits', label: '保证金', to: '/deposits', perm: P.depositView },
      { key: 'invites', label: '邀请返利', to: '/invites', perm: P.inviteView },
      { key: 'internal-transfers', label: '站内转账', to: '/internal-transfers', perm: P.innerTransferView },
    ],
  },
  {
    key: 'channel',
    label: '支付接口',
    icon: 'api',
    items: [
      { key: 'channels', label: '支付通道', to: '/channels', perm: P.channelView },
      { key: 'sub-channels', label: '子通道', to: '/sub-channels', perm: P.subchannelView },
      { key: 'pay-types', label: '支付方式', to: '/pay-types', perm: P.channelView },
      { key: 'channel-groups', label: '轮询组', to: '/channel-groups', perm: P.channelView },
      { key: 'wx-accounts', label: '公众号/小程序', to: '/wx-accounts', perm: P.channelView },
    ],
  },
  {
    key: 'applyment',
    label: '进件管理',
    icon: 'file',
    items: [
      { key: 'apply-channels', label: '进件渠道', to: '/apply-channels', perm: P.applymentView },
      { key: 'applyments', label: '进件商户', to: '/applyments', perm: P.applymentView },
      { key: 'mch-risks', label: '管控记录', to: '/mch-risks', perm: P.applymentView },
    ],
  },
  {
    key: 'complaint',
    label: '交易投诉',
    icon: 'complaint',
    items: [
      { key: 'complaints', label: '投诉处理', to: '/complaints', perm: P.complaintView },
      { key: 'complaint-stats', label: '投诉统计', to: '/complaint-stats', perm: P.dashboard },
    ],
  },
  {
    key: 'risk',
    label: '风控管理',
    icon: 'risk',
    items: [
      { key: 'blacklist', label: '黑名单', to: '/blacklist', perm: P.risk },
      { key: 'risk-logs', label: '风控记录', to: '/risk-logs', perm: P.risk },
    ],
  },
  {
    key: 'system',
    label: '系统管理',
    icon: 'settings',
    items: [
      { key: 'settings', label: '系统设置', to: '/settings', perm: P.systemConfig },
      { key: 'announcements', label: '公告管理', to: '/announcements', perm: P.systemConfig },
      { key: 'notifications', label: '消息通知', to: '/notifications', perm: P.messagingView },
      { key: 'sms', label: '短信服务', to: '/sms', perm: P.messagingView },
      { key: 'admins', label: '管理员', to: '/admins', perm: SUPER },
      { key: 'audit-logs', label: '操作日志', to: '/audit-logs', perm: P.systemLog },
      { key: 'login-logs', label: '登录日志', to: '/login-logs', perm: P.systemLog },
      { key: 'jobs', label: '定时任务', to: '/jobs', perm: P.systemConfig },
      { key: 'system-info', label: '系统状态', to: '/system-info', perm: P.systemConfig },
      { key: 'profile', label: '个人设置', to: '/profile', hidden: true },
    ],
  },
];
