import { M } from '../locale';

/**
 * 状态字典：后端状态值（整数 / 字符串枚举）→ 中文文案 + 色调。
 * 取值含义以 migrations/0001_init.sql 的列注释为准；新增状态只改这里。
 * 文案集中在本文件，日后 i18n 时整体替换 `STATUS` 即可。
 */
export type Tone = 'info' | 'success' | 'warning' | 'danger' | 'neutral';

export interface StatusMeta {
  label: string;
  tone: Tone;
}

type Dict = Record<string | number, StatusMeta>;
const s = (label: string, tone: Tone): StatusMeta => ({ label, tone });

export const STATUS = {
  /** orders.status */
  order: { 0: s('未支付', 'info'), 1: s('已支付', 'success'), 2: s('已退款', 'warning'), 3: s('已冻结', 'danger') },
  /** orders.biz_type */
  orderBiz: { 0: s('API 订单', 'neutral'), 2: s('余额充值', 'info'), 3: s('收款码', 'info'), 9: s('测试支付', 'neutral') },
  /** refunds.status */
  refund: { 0: s('处理中', 'info'), 1: s('退款成功', 'success'), 2: s('退款失败', 'danger'), 3: s('异常待人工', 'warning') },
  /** refunds.source */
  refundSource: { 0: s('API', 'neutral'), 1: s('商户后台', 'neutral'), 2: s('管理后台', 'neutral'), 3: s('系统', 'neutral') },
  /** notify_tasks.status */
  notify: { 0: s('待投递', 'info'), 1: s('通知成功', 'success'), 2: s('已放弃', 'danger') },
  /** settlements.status */
  settlement: { 0: s('待结算', 'warning'), 1: s('已完成', 'success'), 2: s('处理中', 'info'), 3: s('已驳回', 'danger') },
  /** settle_batches.status */
  settleBatch: { 0: s('进行中', 'info'), 1: s('已完成', 'success') },
  /** merchants.settle_type / settlements.settle_type */
  settleType: { 1: s('支付宝', 'neutral'), 2: s('微信', 'neutral'), 3: s('QQ 钱包', 'neutral'), 4: s('银行卡', 'neutral') },
  /** transfers.status */
  transfer: { 0: s('处理中', 'info'), 1: s('转账成功', 'success'), 2: s('转账失败', 'danger') },
  /** transfers.source */
  transferSource: { 0: s('API', 'neutral'), 1: s('商户后台', 'neutral'), 2: s('管理后台', 'neutral'), 3: s('结算打款', 'neutral') },
  /** merchants.status */
  merchant: { 0: s('已封禁', 'danger'), 1: s('正常', 'success'), 2: s('待审核', 'warning') },
  /** merchants.pay_status */
  merchantPay: { 0: s('关闭收款', 'danger'), 1: s('正常', 'success') },
  /** merchants.settle_status */
  merchantSettle: { 0: s('关闭结算', 'danger'), 1: s('正常', 'success') },
  /** merchants.key_type */
  keyType: { 0: s('MD5 / RSA', 'neutral'), 1: s('仅 RSA', 'info') },
  /** merchants.fee_mode */
  feeMode: { 0: s('商户承担', 'neutral'), 1: s('买家承担', 'info') },
  /** merchant_domains.status */
  domain: { 0: s('待审核', 'warning'), 1: s('已通过', 'success'), 2: s('已拒绝', 'danger') },
  /** invite_codes.status */
  inviteCode: { 0: s('未使用', 'info'), 1: s('已使用', 'neutral') },
  /** channels.status */
  channel: { 0: s('已关闭', 'neutral'), 1: s('已开启', 'success') },
  /** channels.mode */
  channelMode: { 0: s('平台代收', 'info'), 1: s('商户直清', 'warning') },
  /** channel_groups.kind */
  channelGroupKind: { 0: s('顺序轮询', 'neutral'), 1: s('权重随机', 'neutral') },
  /** merchant_group_rules.mode */
  groupRuleMode: { 0: s('关闭', 'danger'), 1: s('自动', 'neutral'), 2: s('指定通道', 'info'), 3: s('指定轮询组', 'info') },
  /** pay_types.device */
  payDevice: { 0: s('全部设备', 'neutral'), 1: s('仅 PC', 'neutral'), 2: s('仅移动端', 'neutral') },
  /** wx_accounts.kind */
  wxAccountKind: { 0: s('公众号', 'neutral'), 1: s('小程序', 'neutral') },
  /** complaints.status */
  complaint: { 0: s('待处理', 'danger'), 1: s('处理中', 'warning'), 2: s('已完成', 'success') },
  /** complaint_replies.author_type */
  complaintAuthor: { 0: s('系统', 'neutral'), 1: s('平台', 'info'), 2: s('商户', 'neutral'), 3: s('用户', 'warning') },
  /** blacklist.kind */
  blacklistKind: { 0: s('支付账号', 'neutral'), 1: s('IP', 'neutral') },
  /** balance_records.direction */
  balanceDirection: { 1: s('收入', 'success'), 2: s('支出', 'danger') },
  /** balance_records.biz_type */
  balanceBiz: {
    order_income: s('订单收入', 'success'),
    order_fee: s('订单手续费', 'neutral'),
    refund: s('订单退款', 'warning'),
    refund_fee_return: s('退款返还手续费', 'neutral'),
    settle: s('结算', 'info'),
    settle_return: s('结算退回', 'warning'),
    transfer: s('代付', 'info'),
    transfer_return: s('代付退回', 'warning'),
    recharge: s('余额充值', 'success'),
    adjust: s('人工调整', 'neutral'),
  },
  /** jobs.last_status */
  job: { 0: s('未运行', 'neutral'), 1: s('成功', 'success'), 2: s('失败', 'danger') },
  /** audit_logs.actor_type */
  actor: { 0: s('系统', 'neutral'), 1: s('管理员', 'info'), 2: s('商户', 'neutral') },
  /** admin_users.status */
  admin: { 0: s('已禁用', 'danger'), 1: s('正常', 'success') },
  /** 通用启用状态：announcements / pay_types / wx_accounts / channel_groups 的 status */
  enabled: { 0: s('已停用', 'neutral'), 1: s('已启用', 'success') },
  /** 通用布尔 */
  yesNo: { true: s('是', 'success'), false: s('否', 'neutral'), 1: s('是', 'success'), 0: s('否', 'neutral') },
} satisfies Record<string, Dict>;

export type StatusKind = keyof typeof STATUS;

/** 查状态元信息；未知值返回中性色的原值，便于发现字典缺项。 */
export function statusMeta(kind: StatusKind, value: string | number | boolean | null | undefined): StatusMeta {
  if (value === null || value === undefined || value === '') return { label: '-', tone: 'neutral' };
  const dict: Dict = STATUS[kind];
  return dict[String(value)] ?? { label: String(value), tone: 'neutral' };
}

/** 状态的中文文案。 */
export function statusLabel(kind: StatusKind, value: string | number | boolean | null | undefined): string {
  return statusMeta(kind, value).label;
}

/**
 * 生成下拉选项（值统一为字符串，便于与 URL 过滤项同步）。
 * `all` 为 true（默认）时在最前面加「全部」（值为空串）。
 */
export function statusOptions(kind: StatusKind, all: boolean | string = true): { value: string; label: string }[] {
  const dict: Dict = STATUS[kind];
  const seen = new Set<string>();
  const opts: { value: string; label: string }[] = [];
  for (const [value, meta] of Object.entries(dict)) {
    if (value === 'true' || value === 'false') continue;
    if (seen.has(meta.label)) continue;
    seen.add(meta.label);
    opts.push({ value, label: meta.label });
  }
  return all ? [{ value: '', label: typeof all === 'string' ? all : M.common.all }, ...opts] : opts;
}

/** 支付方式调用值 → 展示信息（pay_types.name；未知的按原值显示）。 */
export const PAY_TYPES: Record<string, { label: string; mark: string; className: string }> = {
  alipay: { label: '支付宝', mark: '支', className: 'alipay' },
  wxpay: { label: '微信支付', mark: '微', className: 'wxpay' },
  qqpay: { label: 'QQ钱包', mark: 'Q', className: 'qqpay' },
  bank: { label: '银联支付', mark: '银', className: 'bank' },
};

export function payTypeMeta(name: string | null | undefined, showName?: string | null): { label: string; mark: string; className: string } {
  const known = name ? PAY_TYPES[name] : undefined;
  if (known) return showName ? { ...known, label: showName } : known;
  const label = showName || name || '-';
  return { label, mark: Array.from(label)[0]?.toUpperCase() ?? '?', className: 'other' };
}
