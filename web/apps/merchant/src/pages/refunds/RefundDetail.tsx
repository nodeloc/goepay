import { Alert, Card, Copyable, Descriptions, Money, PayMethod, StatusBadge, TextLink, formatMoney, formatTime, statusLabel, usePageMeta } from '@goepay/ui';
import { useParams } from 'react-router';
import { Async } from '../../components/Async';
import { DetailHead } from '../../components/DetailHead';
import { OrderStatus } from '../../components/OrderStatus';
import { useGet } from '../../lib/query';
import type { RefundDetail as Detail } from '../../types';

const T = {
  title: '退款详情',
  crumbs: ['交易管理', '退款记录', '退款详情'],
  back: '返回退款记录',
  copyNo: '复制退款单号',
  createdAt: (t: string) => `申请于 ${t}`,
  processing: '上游正在处理这笔退款，结果出来后状态会自动更新。',
  failed: '退款失败',
  info: '退款信息',
  refundNo: '退款单号',
  outRefundNo: '商户退款单号',
  amount: '退款金额',
  deduct: '扣减余额',
  status: '状态',
  source: '来源',
  created: '申请时间',
  finished: '完成时间',
  err: '失败原因',
  order: '所属订单',
  viewOrder: '查看订单',
  tradeNo: '平台订单号',
  outTradeNo: '商户订单号',
  name: '商品名称',
  method: '支付方式',
  payAmount: '买家实付',
  refunded: '累计已退',
  orderStatus: '订单状态',
  paid: '支付时间',
};

/** 退款详情（GET /refunds/{refund_no}）。 */
export default function RefundDetailPage() {
  const { refund_no = '' } = useParams();
  usePageMeta({ title: T.title, crumbs: T.crumbs });
  const q = useGet<Detail>(`/refunds/${encodeURIComponent(refund_no)}`);
  return (
    <Async query={q}>
      {({ refund, order }) => (
        <>
          <DetailHead backTo="/refunds" backLabel={T.back} title={refund.refund_no} copyLabel={T.copyNo} mono tags={<StatusBadge kind="refund" value={refund.status} />} sub={T.createdAt(formatTime(refund.created_at))} />
          {refund.status === 0 && <Alert tone="info">{T.processing}</Alert>}
          {refund.status === 2 && (
            <Alert tone="danger" title={T.failed}>
              {refund.err_msg || '-'}
            </Alert>
          )}
          <div className="mc-grid-2">
            <Card title={T.info}>
              <Descriptions
                items={[
                  { label: T.refundNo, value: <Copyable text={refund.refund_no} mono /> },
                  { label: T.outRefundNo, value: refund.out_refund_no ? <Copyable text={refund.out_refund_no} mono /> : '-' },
                  { label: T.amount, value: <Money value={refund.amount} accent /> },
                  { label: T.deduct, value: formatMoney(refund.deduct_amount) },
                  { label: T.status, value: <StatusBadge kind="refund" value={refund.status} /> },
                  { label: T.source, value: statusLabel('refundSource', refund.source) },
                  { label: T.created, value: formatTime(refund.created_at) },
                  { label: T.finished, value: formatTime(refund.finished_at) },
                  { label: T.err, value: refund.err_msg || '-', hidden: !refund.err_msg },
                ]}
              />
            </Card>
            <Card title={T.order} tools={<TextLink to={`/orders/${order.trade_no}`}>{T.viewOrder}</TextLink>}>
              <Descriptions
                items={[
                  { label: T.tradeNo, value: <Copyable text={order.trade_no} mono /> },
                  { label: T.outTradeNo, value: order.out_trade_no || '-', mono: true },
                  { label: T.name, value: order.name || '-' },
                  { label: T.method, value: order.pay_type ? <PayMethod name={order.pay_type} showName={order.pay_type_name} /> : '-' },
                  { label: T.payAmount, value: formatMoney(order.pay_amount) },
                  { label: T.refunded, value: formatMoney(order.refunded) },
                  { label: T.orderStatus, value: <OrderStatus order={order} /> },
                  { label: T.paid, value: formatTime(order.paid_at) },
                ]}
              />
            </Card>
          </div>
        </>
      )}
    </Async>
  );
}
