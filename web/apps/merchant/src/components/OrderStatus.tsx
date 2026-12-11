import { StatusBadge, Tag } from '@goepay/ui';
import { compareAmount } from '../lib/format';
import type { Order } from '../types';

const T = { closed: '已关闭', partial: '部分退款' };

/** 订单状态标签：在字典之外细分「已关闭」（未支付且已关闭）与「部分退款」。 */
export function OrderStatus({ order }: { order: Pick<Order, 'status' | 'closed' | 'refunded' | 'pay_amount'> }) {
  if (order.status === 0 && order.closed) return <Tag tone="neutral">{T.closed}</Tag>;
  if (order.status === 2 && compareAmount(order.refunded, order.pay_amount) < 0) return <Tag tone="warning">{T.partial}</Tag>;
  return <StatusBadge kind="order" value={order.status} />;
}
