import { Alert, Button, Card, Descriptions, PayMethod, StatusBadge, formatMoney, formatTime, statusLabel, usePageMeta, useSession } from '@goepay/ui';
import { useParams } from 'react-router';
import { MerchantLink, OrderLink } from '../../components/Bits';
import { Async, Columns, DetailHead, Steps, type StepItem } from '../../components/Layout';
import { LedgerLink } from '../ledger/LedgerLink';
import { merchantText } from '../../lib/options';
import { P } from '../../lib/perms';
import { useGet } from '../../lib/query';
import type { RefundDetail as Detail } from '../../lib/types';
import { OrderStatus } from '../orders/actions';
import { useRefundResolve, useRefundSync } from './sync';

const T = {
  title: '退款详情',
  crumbs: ['交易管理', '退款记录', '退款详情'],
  back: '返回退款记录',
  copy: '复制退款单号',
  sub: (m: string, t: string) => `商户 ${m} · 申请于 ${t}`,
  sync: '向上游查询',
  progress: '退款进度',
  sCreated: '发起退款',
  sDone: '退款成功',
  sFail: '退款失败',
  sPending: '上游处理中',
  sAbnormal: '异常待人工',
  markSuccess: '标记成功',
  markFail: '确认失败',
  abnormalTitle: '退款异常，需人工处理',
  abnormalTip: '上游返回退款异常（如买家账户异常、需线下退款），或该通道无法查询退款结果、重发不安全。系统不会自动补偿或重发，商户侧显示为处理中。请到上游商户平台核对后「标记成功」或「确认失败」（确认失败会退回商户余额）。',
  info: '退款信息',
  refundNo: '退款单号',
  outRefundNo: '商户退款单号',
  apiRefundNo: '上游退款单号',
  tradeNo: '原订单号',
  merchant: '商户',
  amount: '退款金额',
  deduct: '扣商户余额',
  source: '发起方',
  operator: '操作人',
  createdAt: '申请时间',
  finishedAt: '完成时间',
  err: '失败原因',
  order: '原订单',
  oName: '商品名称',
  oAmount: '订单金额',
  oPay: '实际支付',
  oRefunded: '累计已退',
  oRefundable: '剩余可退',
  oPayType: '支付方式',
  oStatus: '订单状态',
  oPaidAt: '支付时间',
  noOrder: '原订单已不存在',
  pendingTip: '上游尚未给出最终结果。定时任务会自动查询，也可以点击「向上游查询」立即同步。',
};

export default function RefundDetail() {
  const { refundNo = '' } = useParams();
  usePageMeta({ title: `${T.title} ${refundNo.slice(-6)}`, crumbs: T.crumbs });
  const q = useGet<Detail>(`/refunds/${refundNo}`);
  return <Async query={q}>{(d) => <View d={d} />}</Async>;
}

function View({ d }: { d: Detail }) {
  const { can } = useSession();
  const sync = useRefundSync();
  const resolve = useRefundResolve();
  const r = d.refund;
  const o = d.order;
  const steps: StepItem[] = [
    { key: 'created', name: T.sCreated, meta: formatTime(r.created_at), state: 'done' },
    r.status === 0 || r.status === 3
      ? { key: 'result', name: r.status === 3 ? T.sAbnormal : T.sPending, state: 'current' }
      : { key: 'result', name: r.status === 1 ? T.sDone : T.sFail, meta: formatTime(r.finished_at), state: r.status === 1 ? 'done' : 'fail' },
  ];
  return (
    <>
      <DetailHead
        back="/refunds"
        backLabel={T.back}
        title={r.refund_no}
        mono
        copyText={r.refund_no}
        copyLabel={T.copy}
        tags={<StatusBadge kind="refund" value={r.status} />}
        sub={T.sub(merchantText(r.merchant_id, r.merchant_name), formatTime(r.created_at))}
        actions={
          <>
            <LedgerLink bizNo={r.refund_no} />
            {d.can_sync && can(P.orderRefund) && (
              <Button icon="refresh" variant="primary" onClick={() => void sync(r.refund_no)}>
                {T.sync}
              </Button>
            )}
            {d.can_resolve && can(P.orderRefund) && (
              <>
                <Button icon="check-circle" onClick={() => void resolve(r.refund_no, 'success')}>
                  {T.markSuccess}
                </Button>
                <Button icon="x-circle" variant="danger" onClick={() => void resolve(r.refund_no, 'fail')}>
                  {T.markFail}
                </Button>
              </>
            )}
          </>
        }
      />
      {r.status === 0 && <Alert tone="info">{T.pendingTip}</Alert>}
      {r.status === 3 && (
        <Alert tone="warning" title={T.abnormalTitle}>
          {T.abnormalTip}
          {r.err_msg ? `（上游：${r.err_msg}）` : ''}
        </Alert>
      )}
      {r.status === 2 && r.err_msg && (
        <Alert tone="danger" title={T.err}>
          {r.err_msg}
        </Alert>
      )}
      <Card title={T.progress}>
        <Steps items={steps} label={T.progress} />
      </Card>
      <Columns
        main={
          <Card title={T.info}>
            <Descriptions
              columns={2}
              items={[
                { label: T.refundNo, value: r.refund_no, mono: true },
                { label: T.outRefundNo, value: r.out_refund_no || '-', mono: true },
                { label: T.apiRefundNo, value: r.api_refund_no || '-', mono: true },
                { label: T.tradeNo, value: <OrderLink tradeNo={r.trade_no} /> },
                { label: T.merchant, value: <MerchantLink id={r.merchant_id} name={r.merchant_name} /> },
                { label: T.amount, value: <span className="pa-money">{formatMoney(r.amount)}</span> },
                { label: T.deduct, value: formatMoney(r.deduct_amount) },
                { label: T.source, value: r.source_text ?? statusLabel('refundSource', r.source) },
                { label: T.operator, value: r.operator || '-' },
                { label: T.createdAt, value: formatTime(r.created_at) },
                { label: T.finishedAt, value: formatTime(r.finished_at) },
                { label: T.err, value: r.err_msg || '-', hidden: r.status !== 2 },
              ]}
            />
          </Card>
        }
        side={
          <Card title={T.order}>
            {o ? (
              <Descriptions
                items={[
                  { label: T.tradeNo, value: <OrderLink tradeNo={o.trade_no} /> },
                  { label: T.oName, value: o.name || '-' },
                  { label: T.oPayType, value: <PayMethod name={o.pay_type_name} showName={o.pay_type_show_name} /> },
                  { label: T.oAmount, value: formatMoney(o.amount) },
                  { label: T.oPay, value: formatMoney(o.pay_amount) },
                  { label: T.oRefunded, value: formatMoney(o.refunded) },
                  { label: T.oRefundable, value: formatMoney(o.refundable || '0') },
                  { label: T.oStatus, value: <OrderStatus o={o} /> },
                  { label: T.oPaidAt, value: formatTime(o.paid_at) },
                ]}
              />
            ) : (
              <p className="ad-hint">{T.noOrder}</p>
            )}
          </Card>
        }
      />
    </>
  );
}
