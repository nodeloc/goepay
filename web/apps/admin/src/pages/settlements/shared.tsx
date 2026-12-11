import { formatCount, formatMoney, maskAccount, statusLabel, type ApiClient, type SelectOption } from '@goepay/ui';
import { formDialog } from '../../components/FormDialog';
import './settle.css';
import { useGet } from '../../lib/query';
import type { Settlement, SettlementDetail } from '../../lib/types';

/** 结算、代付、风控页面共用的文案与小工具（仅本目录与 transfers/ 使用）。 */
export const ST = {
  pay: '打款',
  payTitle: '经代付通道打款',
  payDesc: (s: Settlement) => `将把实际到账金额 ${formatMoney(s.real_amount)} 打给「${s.name || '-'}」${statusLabel('settleType', s.settle_type)}账号 ${maskAccount(s.account)}。上游明确失败时结算单会退回待结算，可更换通道重试或驳回。`,
  channel: '代付通道',
  channelAuto: '按系统设置自动选择',
  channelHelp: '只列出支持该收款方式的通道；已关闭的通道不可选',
  payOk: (d: SettlementDetail) => (d.settlement.status === 1 ? '打款成功，结算单已完成' : d.settlement.status === 2 ? '已提交打款，结果待上游确认' : `打款失败：${d.settlement.result || '上游拒绝'}，结算单已退回待结算`),
  complete: '标记已完成',
  completeTitle: '标记结算已完成',
  completeDesc: (s: Settlement) => `确认已在线下把 ${formatMoney(s.real_amount)} 打给「${s.name || '-'}」？标记后不会再经通道打款。`,
  result: '处理说明',
  resultPh: '如：已线下转账（选填）',
  completeOk: '已标记为完成',
  reject: '驳回',
  rejectTitle: '驳回结算单',
  rejectDesc: (s: Settlement) => `驳回后结算金额 ${formatMoney(s.amount)} 将原路退回商户余额。`,
  reason: '驳回原因',
  rejectOk: '已驳回，金额已退回商户余额',
  confirm: '确认',
};

export interface TransferChannel {
  id: number;
  name: string;
  plugin: string;
  status: number;
  trans_types: string[] | null;
}

/** 支持代付的通道（含未开启的），`GET /transfers/channels`。 */
export function useTransferChannels(enabled = true): TransferChannel[] {
  return useGet<{ items: TransferChannel[] }>('/transfers/channels', undefined, { staleTime: 60_000, enabled }).data?.items ?? [];
}

/** 结算方式 → 代付方式（QQ 钱包没有代付）。 */
export function transTypeOfSettle(settleType: number): string | null {
  return ({ 1: 'alipay', 2: 'wxpay', 4: 'bank' } as Record<number, string>)[settleType] ?? null;
}

/** 代付通道下拉：按代付方式过滤；关闭的通道禁用。 */
export function transferChannelOptions(list: TransferChannel[], transType: string | null, autoLabel?: string): SelectOption[] {
  const opts: SelectOption[] = list
    .filter((c) => !transType || (c.trans_types ?? []).includes(transType))
    .map((c) => ({ value: String(c.id), label: `#${c.id} ${c.name}${c.status ? '' : '（已关闭）'}`, disabled: c.status !== 1 }));
  return autoLabel ? [{ value: '', label: autoLabel }, ...opts] : opts;
}

/** 打款：选择通道（可不选）→ 提交。返回最新详情；取消返回 undefined。 */
export function payDialog(api: ApiClient, s: Settlement, channels: TransferChannel[]): Promise<SettlementDetail | undefined> {
  return formDialog({
    title: ST.payTitle,
    description: ST.payDesc(s),
    submitText: ST.pay,
    fields: [{ name: 'channel_id', label: ST.channel, type: 'select', value: '', options: transferChannelOptions(channels, transTypeOfSettle(s.settle_type), ST.channelAuto), help: ST.channelHelp }],
    onSubmit: (v) => api.post<SettlementDetail>(`/settlements/${s.id}/pay`, v.channel_id ? { channel_id: Number(v.channel_id) } : {}),
  });
}

export function completeDialog(api: ApiClient, s: Settlement): Promise<SettlementDetail | undefined> {
  return formDialog({
    title: ST.completeTitle,
    description: ST.completeDesc(s),
    submitText: ST.complete,
    fields: [{ name: 'result', label: ST.result, type: 'textarea', placeholder: ST.resultPh, maxLength: 200, rows: 2 }],
    onSubmit: (v) => api.post<SettlementDetail>(`/settlements/${s.id}/complete`, v.result ? { result: v.result } : {}),
  });
}

export function rejectDialog(api: ApiClient, s: Settlement): Promise<SettlementDetail | undefined> {
  return formDialog({
    title: ST.rejectTitle,
    description: ST.rejectDesc(s),
    submitText: ST.reject,
    tone: 'danger',
    fields: [{ name: 'reason', label: ST.reason, type: 'textarea', required: true, maxLength: 200, rows: 2 }],
    onSubmit: (v) => api.post<SettlementDetail>(`/settlements/${s.id}/reject`, { reason: v.reason }),
  });
}


/** 卡片工具区的状态分段选择，带各状态数量（status_counts）。 */
export function CountSegmented({ items, value, counts, onChange, label }: { items: { value: string; label: string; index?: number }[]; value: string; counts?: number[]; onChange: (v: string) => void; label: string }) {
  return (
    <div className="pa-segmented st-seg" role="group" aria-label={label}>
      {items.map((it) => {
        const n = it.index !== undefined ? counts?.[it.index] : undefined;
        return (
          <button key={it.value} type="button" aria-pressed={it.value === value} onClick={() => it.value !== value && onChange(it.value)}>
            {it.label}
            {n ? ` ${formatCount(n)}` : ''}
          </button>
        );
      })}
    </div>
  );
}

/** 本月第一天（YYYY-MM-DD，本地时区）。 */
export function monthStart(now = new Date()): string {
  return `${now.getFullYear()}-${String(now.getMonth() + 1).padStart(2, '0')}-01`;
}
