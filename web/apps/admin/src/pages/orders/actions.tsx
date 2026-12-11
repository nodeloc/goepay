import { ApiError, StatusBadge, Tag, confirm, errorMessage, formatMoney, toast, useApi } from '@goepay/ui';
import { formDialog } from '../../components/FormDialog';
import { newBizNo } from '../../lib/bizno';
import { useInvalidate, useSetData } from '../../lib/query';
import type { Order, OrderDetail, Refund } from '../../lib/types';

/** 订单操作的文案（详情页与列表行操作共用）。 */
export const OT = {
  sync: '补单',
  renotify: '重新通知',
  freeze: '冻结',
  unfreeze: '解冻',
  close: '关闭订单',
  refund: '退款',
  syncConfirm: '向上游查询该订单的支付状态，已支付则补记到账并通知商户。',
  syncOk: '已同步订单状态',
  renotifyConfirm: '把该订单的异步通知重新排入投递队列。',
  renotifyOk: '已重新排入通知队列',
  freezeTitle: '冻结订单',
  freezeConfirm: '冻结会从商户余额中扣回该订单已入账的商户分成（余额可能变为负数），解冻时退回。',
  freezeOk: '订单已冻结',
  unfreezeTitle: '解冻订单',
  unfreezeConfirm: '解冻会把冻结时扣回的商户分成退回商户余额（冻结期间已退款的部分除外）。',
  unfreezeOk: '订单已解冻',
  closeTitle: '关闭订单',
  closeConfirm: '关闭后买家无法再支付该订单（上游到账会记录为「关闭后到账」风控事件）。',
  closeOk: '订单已关闭',
  refundTitle: '订单退款',
  refundDesc: (left: string) => `剩余可退 ${formatMoney(left)}。提交后立即向上游发起退款并从商户余额扣回对应金额，无法撤销。`,
  refundAmount: '退款金额',
  refundAmountHelp: '默认退还剩余可退的全部金额',
  refundReason: '退款原因',
  refundOutNo: '退款单号',
  refundOutNoHelp: '打开弹窗时已自动生成；同一单号重复提交只会退款一次（返回已有退款单）',
  refundSubmit: '确认退款',
  refundOk: '退款成功',
  refundPending: '已提交，上游处理中，可稍后在退款记录里查询结果',
  refundTooMuch: '退款金额不能超过剩余可退金额',
};

/** 元字符串比较（两位小数以内），避免浮点。 */
function cents(v: string): number {
  const [i, f = ''] = v.split('.');
  return Number(i) * 100 + Number((f + '00').slice(0, 2));
}

/**
 * 订单操作：每个函数自带二次确认 / 表单，成功后提示并刷新订单相关查询，
 * 返回最新的订单详情（退款返回退款单）；取消或失败返回 undefined。
 */
export function useOrderActions() {
  const api = useApi();
  const invalidate = useInvalidate();
  const setData = useSetData();

  const done = (o: Pick<Order, 'trade_no'>, d: OrderDetail | undefined) => {
    if (d) setData(`/orders/${o.trade_no}`, d);
    invalidate('/orders', '/dashboard', '/badges', '/refunds', '/notify-tasks');
    return d;
  };

  const simple = async (o: Pick<Order, 'trade_no'>, op: 'sync' | 'renotify' | 'freeze' | 'unfreeze' | 'close', title: string, content: string, ok: string, tone: 'primary' | 'danger' = 'primary') => {
    if (!(await confirm({ title, content, tone, confirmText: title }))) return undefined;
    try {
      const d = await api.post<OrderDetail>(`/orders/${o.trade_no}/${op}`);
      toast.success(ok);
      return done(o, d);
    } catch (err) {
      toast.error(errorMessage(err));
      // 补单失败时订单状态可能已经变化，照样刷新
      invalidate(`/orders/${o.trade_no}`);
      return undefined;
    }
  };

  return {
    sync: (o: Pick<Order, 'trade_no'>) => simple(o, 'sync', OT.sync, OT.syncConfirm, OT.syncOk),
    renotify: (o: Pick<Order, 'trade_no'>) => simple(o, 'renotify', OT.renotify, OT.renotifyConfirm, OT.renotifyOk),
    freeze: (o: Pick<Order, 'trade_no'>) => simple(o, 'freeze', OT.freezeTitle, OT.freezeConfirm, OT.freezeOk, 'danger'),
    unfreeze: (o: Pick<Order, 'trade_no'>) => simple(o, 'unfreeze', OT.unfreezeTitle, OT.unfreezeConfirm, OT.unfreezeOk),
    close: (o: Pick<Order, 'trade_no'>) => simple(o, 'close', OT.closeTitle, OT.closeConfirm, OT.closeOk, 'danger'),
    refund: async (o: Pick<Order, 'trade_no' | 'refundable'>): Promise<Refund | undefined> => {
      const left = o.refundable || '0.00';
      // 打开弹窗时生成退款单号，弹窗内重试（如网络超时后再点提交）复用同一个，后端据此去重
      const outRefundNo = newBizNo('ADMRF');
      const r = await formDialog<Refund>({
        title: OT.refundTitle,
        description: OT.refundDesc(left),
        tone: 'danger',
        submitText: OT.refundSubmit,
        fields: [
          {
            name: 'amount',
            label: OT.refundAmount,
            type: 'money',
            required: true,
            value: left,
            help: OT.refundAmountHelp,
            validate: (v) => (typeof v === 'string' && cents(v) > cents(left) ? OT.refundTooMuch : cents(String(v)) <= 0 ? '退款金额必须大于 0' : undefined),
          },
          { name: 'reason', label: OT.refundReason, type: 'textarea', maxLength: 200, rows: 2 },
          { name: 'out_refund_no', label: OT.refundOutNo, maxLength: 64, value: outRefundNo, help: OT.refundOutNoHelp },
        ],
        onSubmit: async (v) => {
          try {
            const res = await api.post<{ refund: Refund }>(`/orders/${o.trade_no}/refund`, {
              amount: v.amount,
              reason: v.reason || undefined,
              out_refund_no: v.out_refund_no || undefined,
            });
            return res.refund;
          } catch (err) {
            // 上游明确拒绝：退款单已置为失败，关掉弹窗并刷新，让页面显示这张失败的退款单
            if (err instanceof ApiError && err.data && typeof err.data === 'object' && 'refund' in err.data) {
              invalidate(`/orders/${o.trade_no}`, '/refunds');
            }
            throw err;
          }
        },
      });
      if (r) {
        toast.success(r.status === 0 || r.status === 3 ? OT.refundPending : OT.refundOk);
        done(o, undefined);
      }
      return r;
    },
  };
}

/** 订单状态标签：已关闭（未支付订单的附加状态）优先显示。 */
export function OrderStatus({ o }: { o: Pick<Order, 'status' | 'closed'> }) {
  return o.closed ? <Tag tone="neutral">已关闭</Tag> : <StatusBadge kind="order" value={o.status} />;
}
