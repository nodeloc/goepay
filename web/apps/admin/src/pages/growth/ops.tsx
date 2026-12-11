import { Alert, formatMoney, moneyToNumber, type ApiClient } from '@goepay/ui';
import { formDialog } from '../../components/FormDialog';
import type { DepositRecord, DepositState, GroupTerm, Realname } from '../../lib/ext-types';

/**
 * 商户增值的后台操作（保证金列表、商户详情共用）。都是命令式弹窗：成功 resolve 接口返回，取消 resolve undefined。
 */
export const GT = {
  required: '设置应缴额度',
  refund: '退还',
  offset: '抵扣欠款',
  penalty: '扣罚',
  inviter: '调整邀请人',
  groupTerm: '调整用户组到期',
  revoke: '撤销实名',
  exempt: '豁免实名',
  done: {
    required: '应缴额度已更新',
    refund: '已退还到商户余额',
    offset: '已用保证金抵扣欠款',
    penalty: '已扣罚',
    inviter: '邀请人已更新',
    groupTerm: '到期时间已更新',
    revoke: '已撤销实名',
    exempt: '已豁免实名',
  },
};

const MONEY = /^\d+(\.\d{1,2})?$/;

/** 设置商户的应缴额度；留空恢复为系统默认额度。 */
export function depositRequiredDialog(api: ApiClient, mid: number, cur: { required: string; custom: boolean }) {
  return formDialog<DepositState>({
    title: `${GT.required} · 商户 ${mid}`,
    description: '保证金未缴足时，订单收入按比例自动划入保证金；留空表示恢复为系统默认额度。',
    fields: [{ name: 'required', label: '应缴额度', type: 'money', value: cur.custom ? cur.required : '', placeholder: '留空沿用系统默认', help: cur.custom ? undefined : `当前沿用系统默认 ${formatMoney(cur.required)}` }],
    onSubmit: (v) => api.put<DepositState>(`/deposits/${mid}/required`, { required: v.required === '' ? null : v.required }),
  });
}

type DepositOp = 'refund' | 'offset' | 'penalty';

const OP_DESC: Record<DepositOp, string> = {
  refund: '从保证金退还到商户可用余额。默认同时把应缴额度下调到退还后的剩余金额（否则之后的订单收入又会被划回保证金）。',
  offset: '仅当商户余额为负数时可用：把保证金转入余额，最多补到 0。金额留空表示能抵多少抵多少；不改应缴额度。',
  penalty: '从保证金中扣除，钱归平台，不进任何余额。此操作不可撤销。',
};

/** 退还 / 抵扣欠款 / 扣罚。返回 `{record, deposit}`。 */
export function depositOpDialog(api: ApiClient, mid: number, op: DepositOp, balance: string) {
  const max = moneyToNumber(balance);
  // 同一次弹窗内重复提交使用同一个幂等键（网络重试不会重复扣款）
  const requestId = `adm-${op}-${mid}-${Date.now().toString(36)}${Math.random().toString(36).slice(2, 8)}`;
  return formDialog<{ record: DepositRecord; deposit: DepositState }>({
    title: `${GT[op]}保证金 · 商户 ${mid}`,
    tone: op === 'penalty' ? 'danger' : 'primary',
    submitText: GT[op],
    description: <Alert tone={op === 'penalty' ? 'warning' : 'info'}>{`${OP_DESC[op]} 当前保证金 ${formatMoney(balance)}。`}</Alert>,
    fields: [
      {
        name: 'amount',
        label: '金额',
        type: 'money',
        required: op !== 'offset',
        placeholder: op === 'offset' ? '留空表示能抵多少抵多少' : undefined,
        validate: (v) => (typeof v === 'string' && v !== '' && MONEY.test(v) && moneyToNumber(v) > max ? `不能超过保证金余额 ${formatMoney(balance)}` : typeof v === 'string' && v !== '' && op !== 'offset' && moneyToNumber(v) <= 0 ? '金额必须大于 0' : undefined),
      },
      { name: 'reason', label: '原因', type: 'textarea', required: true, maxLength: 200, rows: 2, help: '记入保证金流水备注与操作日志' },
      ...(op === 'refund' ? [{ name: 'keep_required', label: '保持应缴额度不变', type: 'checkbox' as const, help: '勾选后退还不下调应缴额度，之后的订单收入会继续划入保证金' }] : []),
    ],
    onSubmit: (v) =>
      api.post<{ record: DepositRecord; deposit: DepositState }>(`/deposits/${mid}/${op}`, {
        amount: v.amount === '' ? undefined : v.amount,
        reason: v.reason,
        keep_required: v.keep_required === true,
        request_id: requestId,
      }),
  });
}

/** 调整邀请人：0 表示解除。 */
export function inviterDialog(api: ApiClient, mid: number, cur: number | null) {
  return formDialog<{ invitee_id: number; inviter_id: number }>({
    title: `${GT.inviter} · 商户 ${mid}`,
    description: '邀请人变化后返利有效期从现在重新起算、累计返利清零；已产生的返利不受影响。不能自己邀请自己，也不能形成循环邀请。',
    fields: [{ name: 'inviter_id', label: '邀请人商户号', type: 'number', value: cur ? String(cur) : '', placeholder: '留空或 0 表示解除邀请关系' }],
    onSubmit: (v) => api.put<{ invitee_id: number; inviter_id: number }>(`/merchants/${mid}/inviter`, { inviter_id: Number(v.inviter_id || 0) }),
  });
}

/** `2026-06-30T23:59` ↔ RFC3339（北京时间）。 */
function toLocalInput(iso: string | null | undefined): string {
  if (!iso) return '';
  const d = new Date(iso);
  const bj = new Date(d.getTime() + 8 * 3600_000);
  return bj.toISOString().slice(0, 16).replace('T', ' ');
}

const DT = /^\d{4}-\d{2}-\d{2}( \d{2}:\d{2})?$/;

/** 调整用户组到期时间：设置日期 / 改为永久 / 清除到期记录。 */
export function groupTermDialog(api: ApiClient, mid: number, term: GroupTerm | null) {
  return formDialog<{ group_term: GroupTerm | null }>({
    title: `${GT.groupTerm} · 商户 ${mid}`,
    description: '到期后系统自动把商户移回回落组。清除到期记录后，当前组视为「不是买来的」，不会到期。',
    fields: [
      {
        name: 'mode',
        label: '方式',
        type: 'radio',
        value: term && term.expire_at === null ? 'forever' : 'date',
        options: [
          { value: 'date', label: '指定到期时间' },
          { value: 'forever', label: '永久' },
          { value: 'clear', label: '清除到期记录' },
        ],
      },
      {
        name: 'expire_at',
        label: '到期时间（北京时间）',
        value: toLocalInput(term?.expire_at),
        placeholder: '2026-06-30 23:59',
        help: '格式 YYYY-MM-DD 或 YYYY-MM-DD HH:mm，必须晚于现在',
        visible: (v) => v.mode === 'date',
        required: true,
        validate: (v) => (typeof v === 'string' && DT.test(v.trim()) ? undefined : '请按 YYYY-MM-DD HH:mm 填写'),
      },
    ],
    onSubmit: (v) => {
      if (v.mode === 'clear') return api.put<{ group_term: GroupTerm | null }>(`/merchants/${mid}/group-term`, { clear: true });
      if (v.mode === 'forever') return api.put<{ group_term: GroupTerm | null }>(`/merchants/${mid}/group-term`, { expire_at: null });
      const s = String(v.expire_at).trim();
      const iso = `${s.length === 10 ? `${s}T23:59:59` : `${s.replace(' ', 'T')}:00`}+08:00`;
      return api.put<{ group_term: GroupTerm | null }>(`/merchants/${mid}/group-term`, { expire_at: iso });
    },
  });
}

/** 撤销商户当前生效的实名。 */
export function revokeRealnameDialog(api: ApiClient, mid: number) {
  return formDialog<Realname | null>({
    title: `${GT.revoke} · 商户 ${mid}`,
    tone: 'danger',
    submitText: GT.revoke,
    description: '撤销后该商户视为未实名；若开启了实名要求，系统会在约 1 分钟内自动关闭其收款或结算。',
    fields: [{ name: 'reason', label: '原因', type: 'textarea', required: true, maxLength: 200, rows: 2 }],
    onSubmit: (v) => api.post<Realname | null>(`/merchants/${mid}/realname/revoke`, { reason: v.reason }),
  });
}

/** 豁免实名要求（写入一条「后台豁免」的已通过记录）。 */
export function exemptRealnameDialog(api: ApiClient, mid: number) {
  return formDialog<Realname>({
    title: `${GT.exempt} · 商户 ${mid}`,
    submitText: GT.exempt,
    description: '豁免后该商户视为已实名（没有证件信息），不受「未实名禁止收款 / 结算」限制。豁免原因商户看不到。',
    fields: [{ name: 'reason', label: '原因', type: 'textarea', required: true, maxLength: 200, rows: 2, placeholder: '如：迁移的老商户' }],
    onSubmit: (v) => api.post<Realname>(`/merchants/${mid}/realname/exempt`, { reason: v.reason }),
  });
}
