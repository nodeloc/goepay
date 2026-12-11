import { confirm, errorMessage, statusLabel, toast, useApi } from '@goepay/ui';
import { useInvalidate, useSetData } from '../../lib/query';
import type { RefundDetail } from '../../lib/types';

const T = {
  title: '向上游查询退款结果',
  content: '向支付通道查询这笔处理中的退款，并按上游结果更新退款状态。',
  ok: '查询完成',
  result: (s: string) => `查询完成：${s}`,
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
