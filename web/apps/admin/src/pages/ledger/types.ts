/** 财务 / 总账（复式账本）的接口类型，见 docs/CONSOLE_API_ADMIN.md 第 24 节。金额均为元字符串。 */

export interface TrialRow {
  code: string;
  name: string;
  type: number;
  type_name: string;
  accounts: number;
  open_debit: string;
  open_credit: string;
  period_debit: string;
  period_credit: string;
  close_debit: string;
  close_credit: string;
}

export interface TrialBalance {
  from: string;
  to: string;
  merchant_id: number;
  rolled_through: string | null;
  rows: TrialRow[];
  total: TrialRow;
  balanced: boolean;
}

export interface LedgerEntry {
  id: number;
  entry_no: string;
  day: string;
  biz_type: string;
  biz_name: string;
  biz_no: string;
  merchant_id: number;
  amount: string;
  memo: string;
  reversal_of: number | null;
  created_at: string;
}

export interface LedgerLine {
  id: number;
  entry_id: number;
  account_id: number;
  account_code: string;
  account_name: string;
  account_type: number;
  debit: string;
  credit: string;
}

export interface LedgerEntryDetail extends LedgerEntry {
  lines: LedgerLine[];
}

export interface LedgerProblem {
  kind: string;
  merchant_id?: number;
  account?: string;
  entry_id?: number;
  msg: string;
}

export interface LedgerCheck {
  id: number;
  trigger: string;
  operator: string;
  ok: boolean;
  total_debit: string;
  total_credit: string;
  entries: number;
  merchants: number;
  last_entry_id: number;
  last_record_id: number;
  problems: LedgerProblem[] | null;
  duration_ms: number;
  created_at: string;
}

export interface LedgerRollup {
  day: string;
  entries: number;
  debit: string;
  credit: string;
  rolled_at: string;
}

/** 科目类型：1 资产、2 负债、3 权益、4 收入、5 费用。 */
export const ACCOUNT_TYPES = [
  { value: '1', label: '资产' },
  { value: '2', label: '负债' },
  { value: '3', label: '权益' },
  { value: '4', label: '收入' },
  { value: '5', label: '费用' },
];

/** 只在账本里出现的业务类型（其余与资金流水的 balance_biz 相同）。 */
export const JOURNAL_BIZ = [
  { value: 'opening', label: '期初' },
  { value: 'settle_done', label: '结算打款完成' },
  { value: 'transfer_done', label: '代付成功' },
  { value: 'ps_shared', label: '分账成功' },
  { value: 'ps_returned', label: '分账回退' },
  { value: 'deposit_fine', label: '保证金扣罚' },
];

/** 对账问题种类。 */
export const PROBLEM_KINDS: Record<string, { label: string; tone: 'danger' | 'warning' | 'neutral' }> = {
  global: { label: '全局不平', tone: 'danger' },
  entry: { label: '凭证不平衡', tone: 'danger' },
  account: { label: '科目不一致', tone: 'danger' },
  record: { label: '流水不衔接', tone: 'danger' },
  rollup: { label: '日结不一致', tone: 'danger' },
  suspense: { label: '待查明款项', tone: 'danger' },
  warn: { label: '提示', tone: 'warning' },
};

/** 凭证的业务单号 → 业务详情页（没有详情页或单号含义不唯一的返回 null）。 */
export function bizLink(bizType: string, bizNo: string): string | null {
  if (!bizNo) return null;
  if (bizType === 'refund') return `/refunds/${bizNo}`;
  if (bizType === 'order_income' || bizType === 'order_fee' || bizType === 'order_freeze' || bizType === 'order_unfreeze' || bizType === 'recharge') return `/orders/${bizNo}`;
  if (bizType.startsWith('settle') && /^\d+$/.test(bizNo)) return `/settlements/${bizNo}`;
  if (bizType.startsWith('transfer')) return `/transfers/${bizNo}`;
  return null;
}

/** 某个业务单号的凭证列表地址（「查看凭证」链接用）。 */
export function entriesOf(bizNo: string | number): string {
  return `/ledger/entries?biz_no=${encodeURIComponent(String(bizNo))}`;
}
