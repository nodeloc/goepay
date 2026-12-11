import type { MenuGroup } from '@goepay/ui';

/**
 * 商户中心侧边栏菜单（数据文件）。
 *
 * 新增页面的步骤：
 *   1. 在这里加菜单项（`to` 为相对 /merchant 的路由路径）；
 *   2. 在 routes.tsx 的 `pages` 里登记同一路径的页面组件。
 * 只在这里登记、尚未在 routes.tsx 实现的路径会自动得到「建设中」占位页。
 *
 * - 路由路径不要以 `/api` 开头：`/merchant/api/*` 是后端接口前缀。
 * - 详情页等不进侧栏的页面不必登记：`/orders/:trade_no` 会自动归属「订单管理」并高亮，
 *   页签标题与面包屑由页面用 `usePageMeta()` 声明。
 * - 「代付转账」只对开通了代付的商户显示（App.tsx 按会话过滤，键名见 TRANSFER_KEY）。
 * - 扩展功能（站内转账、保证金、分账、子通道、实名认证、会员等级、消息通知、邀请返利）由平台开关控制，
 *   未开放且没有历史数据时不显示入口（lib/features.ts 按菜单 key 过滤）。
 * - 待审核的账号（session.merchant.status === 2）只显示 PENDING_KEYS 里的页面：其余接口后端一律 403。
 * - 文案集中在本文件，后续做 i18n 时整体替换即可。
 */
export const menu: MenuGroup[] = [
  { key: 'dashboard', label: '概览', icon: 'dashboard', to: '/' },
  {
    key: 'trade',
    label: '交易管理',
    icon: 'order',
    items: [
      { key: 'orders', label: '订单管理', to: '/orders' },
      { key: 'refunds', label: '退款记录', to: '/refunds' },
      { key: 'complaints', label: '交易投诉', to: '/complaints' },
      { key: 'notify-tasks', label: '通知记录', to: '/notify-tasks' },
      { key: 'stats-daily', label: '每日交易统计', to: '/stats/daily' },
      { key: 'stats-region', label: '地区数据统计', to: '/stats/region' },
    ],
  },
  {
    key: 'funds',
    label: '资金管理',
    icon: 'wallet',
    items: [
      { key: 'balance-records', label: '资金明细', to: '/balance-records' },
      { key: 'settlements', label: '结算管理', to: '/settlements' },
      { key: 'transfers', label: '代付转账', to: '/transfers' },
      { key: 'recharge', label: '余额充值', to: '/recharge' },
      { key: 'inner-transfers', label: '站内转账', to: '/inner-transfers' },
      { key: 'deposit', label: '保证金', to: '/deposit' },
    ],
  },
  {
    key: 'profit-sharing',
    label: '分账管理',
    icon: 'split',
    items: [
      { key: 'ps-records', label: '分账记录', to: '/profit-sharing/records' },
      { key: 'ps-receivers', label: '分账接收方', to: '/profit-sharing/receivers' },
    ],
  },
  {
    key: 'applyment',
    label: '商户进件',
    icon: 'file',
    items: [
      { key: 'apply-channels', label: '可用进件渠道', to: '/applyment/channels' },
      { key: 'apply-records', label: '我的进件', to: '/applyment/records', match: ['/applyment/new'] },
      { key: 'apply-risks', label: '管控记录', to: '/applyment/risks' },
    ],
  },
  {
    key: 'developer',
    label: 'API 接入',
    icon: 'api',
    items: [
      { key: 'dev-keys', label: '密钥信息', to: '/developer/keys' },
      { key: 'dev-domains', label: '授权域名', to: '/developer/domains' },
      { key: 'dev-sub-channels', label: '子通道', to: '/developer/sub-channels' },
      { key: 'dev-docs', label: '开发文档', to: '/developer/docs' },
    ],
  },
  {
    key: 'tools',
    label: '收款工具',
    icon: 'qrcode',
    items: [
      { key: 'test-pay', label: '测试支付', to: '/tools/test-pay' },
      { key: 'qrcode', label: '收款码', to: '/tools/qrcode' },
    ],
  },
  {
    key: 'account',
    label: '账户设置',
    icon: 'settings',
    items: [
      { key: 'profile', label: '资料与结算账户', to: '/account/profile' },
      { key: 'security', label: '安全设置', to: '/account/security' },
      { key: 'certification', label: '实名认证', to: '/account/certification' },
      { key: 'level', label: '会员等级', to: '/account/level' },
      { key: 'notifications', label: '消息通知', to: '/account/notifications' },
      { key: 'invite', label: '邀请返利', to: '/account/invite' },
    ],
  },
];

/** 需要商户开通代付（session.merchant.transfer_enabled）才显示的菜单项。 */
export const TRANSFER_KEY = 'transfers';

/** 账号待审核期间仍然可用的菜单项（与后端 internal/api/merchant 的 pendingAllowed 白名单对应）。 */
export const PENDING_KEYS: ReadonlySet<string> = new Set(['dashboard', 'profile', 'security', 'certification']);
