import { confirm, errorMessage, statusLabel, toast, useApi } from '@goepay/ui';
import { formDialog } from '../../components/FormDialog';
import { useInvalidate, useSetData } from '../../lib/query';
import type { RefundDetail } from '../../lib/types';

const T = {
  title: '向上游查询退款结果',
  content: '向支付通道查询这笔处理中的退款，并按上游结果更新退款状态。',
  ok: '查询完成',
  result: (s: string) => `查询完成：${s}`,
  successTitle: '人工标记退款成功',
  successDesc: '请先在上游商户平台确认这笔退款确实已退给买家。标记后退款单置为成功，不再变动商户余额（发起时已扣回）。',
  failTitle: '人工确认退款失败',
  failDesc: '请先在上游商户平台确认这笔退款没有退出、也不会再退出。确认后退款单置为失败，退回发起时扣的商户余额并恢复订单可退金额。',
  note: '处理说明',
  noteHelp: '必填，写入退款单与操作日志，例如上游平台的核对结果',
  resolved: (s: string) => `已处理：${s}`,
};

/** 处理中的退款：向上游查询（POST /refunds/{refund_no}/sync），返回最新详情。 */
export function useRefundSync() {
  const api = useApi();
  const invalidate = useInvalidate();
  const setData = useSetData();
  return async (refundNo: string): Promise<RefundDetail | undefined> => {
    if (!(await confirm({ title: T.title, content: T.content, confirmText: '查询' }))) return undefined;
    try {
      const d = await api.post<RefundDetail>(`/refunds/${refundNo}/sync`);
      setData(`/refunds/${refundNo}`, d);
      toast.success(T.result(statusLabel('refund', d.refund.status)));
      return d;
    } catch (err) {
      toast.error(errorMessage(err));
      return undefined;
    } finally {
      invalidate('/refunds', '/orders', '/badges');
    }
  };
}

/**
 * 异常待人工的退款（上游返回退款异常 / 无法查询的通道）：人工核对上游后标记成功或确认失败
 * （POST /refunds/{refund_no}/resolve），返回最新详情。
 */
export function useRefundResolve() {
  const api = useApi();
  const invalidate = useInvalidate();
  const setData = useSetData();
  return async (refundNo: string, result: 'success' | 'fail'): Promise<RefundDetail | undefined> => {
    const ok = result === 'success';
    const d = await formDialog<RefundDetail>({
      title: ok ? T.successTitle : T.failTitle,
      description: ok ? T.successDesc : T.failDesc,
      tone: ok ? 'primary' : 'danger',
      submitText: ok ? T.successTitle : T.failTitle,
      fields: [{ name: 'note', label: T.note, type: 'textarea', required: true, maxLength: 200, rows: 3, help: T.noteHelp }],
      onSubmit: (v) => api.post<RefundDetail>(`/refunds/${refundNo}/resolve`, { result, note: v.note }),
    });
    if (!d) return undefined;
    setData(`/refunds/${refundNo}`, d);
    toast.success(T.resolved(statusLabel('refund', d.refund.status)));
    invalidate('/refunds', '/orders', '/badges', '/dashboard', '/risk');
    return d;
  };
}
