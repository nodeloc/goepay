import {
  Alert,
  Button,
  Card,
  Copyable,
  Descriptions,
  Money,
  PayMethod,
  StatusBadge,
  Table,
  Tag,
  TextLink,
  confirm,
  ellipsisMiddle,
  errorMessage,
  formatMoney,
  formatRate,
  formatTime,
  statusLabel,
  toast,
  useApi,
  usePageMeta,
  type Column,
} from '@goepay/ui';
import { useEffect, useRef, useState } from 'react';
import { useParams, useSearchParams } from 'react-router';
import { Async } from '../../components/Async';
import { DetailHead } from '../../components/DetailHead';
import { OrderStatus } from '../../components/OrderStatus';
import { Steps, type StepItem } from '../../components/Steps';
import { isZeroAmount } from '../../lib/format';
import { useGet, useInvalidate } from '../../lib/query';
import type { OrderDetail as Detail, Refund } from '../../types';
import { RefundDialog } from './RefundDialog';

const T = {
  title: '订单详情',
  crumbs: ['交易管理', '订单管理', '订单详情'],
  back: '返回订单列表',
  copyNo: '复制订单号',
  createdAt: (t: string) => `创建于 ${t}`,
  renotify: '重发通知',
  renotifyTitle: '重新发送支付结果通知？',
  renotifyContent: '将再次向订单的异步通知地址投递支付结果，投递是异步进行的，稍后可在本页查看结果。',
  renotifyDone: '已加入通知队列',
  refund: '退款',
  progress: '订单进度',
  stepCreate: '创建订单',
  stepPay: '买家支付',
  stepPaid: '支付成功',
  stepClosed: '订单已关闭',
  stepWait: '等待支付',
  expireAt: (t: string) => `${t} 过期`,
  stepNotify: '通知商户',
  notifyNone: '无需通知',
  notifyAttempts: (n: number) => `已尝试 ${n} 次`,
  stepRefund: '退款',
  refundedSum: (v: string) => `已退 ${v}`,
  frozen: '订单已被冻结，资金暂不可结算，如有疑问请联系平台。',
  info: '订单信息',
  tradeNo: '平台订单号',
  outTradeNo: '商户订单号',
  apiTradeNo: '上游交易号',
  bizType: '订单类型',
  name: '商品名称',
  method: '支付方式',
  buyer: '买家账号',
  clientIp: '下单 IP',
  device: '设备',
  param: '业务参数',
  notifyUrl: '异步通知地址',
  returnUrl: '同步跳转地址',
  created: '创建时间',
  paid: '支付时间',
  closedAt: '关闭时间',
  expire: '过期时间',
  money: '金额明细',
  amount: '订单金额',
  payAmount: '买家实付',
  fee: '手续费',
  rate: '分成比例',
  merchantAmount: '商户应得',
  refunded: '已退款',
  refundable: '剩余可退',
  notify: '异步通知',
  notifySub: '商户服务器返回 success 视为通知成功；失败后会按间隔自动重试',
  notifyEmpty: '该订单没有通知任务（未支付，或未设置异步通知地址）。',
  nStatus: '投递状态',
  nAttempts: '已尝试次数',
  nLastAt: '最近投递时间',
  nLastCode: '最近 HTTP 状态码',
  nLastError: '最近错误',
  nNextAt: '下次投递时间',
  refunds: '退款记录',
  refundsEmpty: '暂无退款记录',
  refundDisabled: '当前不能发起退款',
  rNo: '退款单号',
  rAmount: '退款金额',
  rDeduct: '扣减余额',
  rStatus: '状态',
  rSource: '来源',
  rTime: '申请时间',
  rErr: '失败原因',
};

/** 订单详情：信息、金额、通知状态、退款记录；操作：退款、重发通知。 */
export default function OrderDetailPage() {
  const { trade_no = '' } = useParams();
  usePageMeta({ title: T.title, crumbs: T.crumbs });
  const q = useGet<Detail>(`/orders/${encodeURIComponent(trade_no)}`);
  return <Async query={q}>{(d) => <View key={d.order.trade_no} detail={d} />}</Async>;
}

function View({ detail }: { detail: Detail }) {
  const api = useApi();
  const invalidate = useInvalidate();
  const [sp, setSp] = useSearchParams();
  const { order, notify, refunds } = detail;
  // 从列表的「发起退款」进入时带 ?action=refund：直接打开退款弹窗，并把参数从地址里去掉（刷新不会重复弹出）
  const [initialAction] = useState(() => sp.get('action'));
  const [refundOpen, setRefundOpen] = useState(initialAction === 'refund' && detail.can_refund);
  const [busy, setBusy] = useState(false);
  const handled = useRef(false);
  useEffect(() => {
    if (!initialAction || handled.current) return;
    handled.current = true;
    setSp(
      (prev) => {
        const next = new URLSearchParams(prev);
        next.delete('action');
        return next;
      },
      { replace: true },
    );
    if (initialAction === 'refund' && !detail.can_refund && detail.refund_disabled_reason) toast.warning(detail.refund_disabled_reason);
  }, [initialAction, setSp, detail.can_refund, detail.refund_disabled_reason]);
  const paidLike = order.status === 1 || order.status === 2 || order.status === 3;

  const renotify = async () => {
    if (busy) return;
    if (!(await confirm({ title: T.renotifyTitle, content: T.renotifyContent, confirmText: T.renotify }))) return;
    setBusy(true);
    try {
      await api.post(`/orders/${order.trade_no}/renotify`, {});
      toast.success(T.renotifyDone);
      invalidate('/orders', '/notify-tasks');
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  const steps: StepItem[] = [{ key: 'create', name: T.stepCreate, meta: formatTime(order.created_at), state: 'done' }];
  if (paidLike) steps.push({ key: 'pay', name: T.stepPaid, meta: formatTime(order.paid_at), state: 'done' });
  else if (order.closed) steps.push({ key: 'pay', name: T.stepClosed, meta: formatTime(order.closed_at), state: 'fail' });
  else steps.push({ key: 'pay', name: T.stepWait, meta: order.expire_at ? T.expireAt(formatTime(order.expire_at)) : undefined, state: 'current' });
  if (notify) {
    const state = notify.status === 1 ? 'done' : notify.status === 2 ? 'fail' : 'current';
    steps.push({ key: 'notify', name: T.stepNotify, meta: `${statusLabel('notify', notify.status)} · ${T.notifyAttempts(notify.attempts)}`, state });
  } else {
    steps.push({ key: 'notify', name: T.stepNotify, meta: paidLike ? T.notifyNone : undefined, state: 'todo' });
  }
  if (!isZeroAmount(order.refunded) || refunds.length > 0) {
    const processing = refunds.some((r) => r.status === 0);
    steps.push({ key: 'refund', name: T.stepRefund, meta: T.refundedSum(formatMoney(order.refunded)), state: processing ? 'current' : isZeroAmount(order.refunded) ? 'warn' : 'done' });
  }

  const refundColumns: Column<Refund>[] = [
    {
      key: 'refund_no',
      title: T.rNo,
      render: (r) => (
        <TextLink to={`/refunds/${r.refund_no}`} mono>
          {r.refund_no}
        </TextLink>
      ),
    },
    { key: 'amount', title: T.rAmount, align: 'right', render: (r) => <Money value={r.amount} /> },
    { key: 'deduct_amount', title: T.rDeduct, align: 'right', render: (r) => formatMoney(r.deduct_amount) },
    { key: 'status', title: T.rStatus, render: (r) => <StatusBadge kind="refund" value={r.status} /> },
    { key: 'source', title: T.rSource, render: (r) => statusLabel('refundSource', r.source) },
    { key: 'created_at', title: T.rTime, render: (r) => formatTime(r.created_at) },
    { key: 'err_msg', title: T.rErr, wrap: true, render: (r) => r.err_msg || '-' },
  ];

  return (
    <>
      <DetailHead
        backTo="/orders"
        backLabel={T.back}
        title={order.trade_no}
        copyLabel={T.copyNo}
        mono
        tags={
          <>
            <OrderStatus order={order} />
            <Tag tone="info" plain>
              {statusLabel('orderBiz', order.biz_type)}
            </Tag>
          </>
        }
        sub={`${order.name || '-'} · ${T.createdAt(formatTime(order.created_at))}`}
        actions={
          <>
            {detail.can_renotify && (
              <Button icon="send" loading={busy} onClick={() => void renotify()}>
                {T.renotify}
              </Button>
            )}
            {(order.status === 1 || order.status === 2) && (
              <Button variant="danger" icon="undo" disabled={!detail.can_refund} title={detail.can_refund ? undefined : detail.refund_disabled_reason} onClick={() => setRefundOpen(true)}>
                {T.refund}
              </Button>
            )}
          </>
        }
      />

      {order.status === 3 && <Alert tone="danger">{T.frozen}</Alert>}

      <Card title={T.progress}>
        <Steps items={steps} label={T.progress} />
      </Card>

      <div className="mc-cols">
        <div className="mc-col-main">
          <Card title={T.info}>
            <Descriptions
              columns={2}
              items={[
                { label: T.tradeNo, value: <Copyable text={order.trade_no} mono /> },
                { label: T.outTradeNo, value: order.out_trade_no ? <Copyable text={order.out_trade_no} mono /> : '-' },
                { label: T.apiTradeNo, value: order.api_trade_no ? <Copyable text={order.api_trade_no} mono /> : '-' },
                { label: T.bizType, value: statusLabel('orderBiz', order.biz_type) },
                { label: T.name, value: order.name || '-' },
                { label: T.method, value: order.pay_type ? <PayMethod name={order.pay_type} showName={order.pay_type_name} /> : '-' },
                { label: T.buyer, value: order.buyer ? <Copyable text={order.buyer} mono>{ellipsisMiddle(order.buyer, 8, 6)}</Copyable> : '-' },
                { label: T.clientIp, value: order.client_ip || '-', mono: true },
                { label: T.device, value: order.device || '-' },
                { label: T.param, value: order.param || '-', mono: true },
                { label: T.created, value: formatTime(order.created_at) },
                { label: T.paid, value: formatTime(order.paid_at) },
                { label: T.expire, value: formatTime(order.expire_at), hidden: paidLike || !order.expire_at },
                { label: T.closedAt, value: formatTime(order.closed_at), hidden: !order.closed_at },
                { label: T.notifyUrl, value: order.notify_url || '-', mono: true, wide: true },
                { label: T.returnUrl, value: order.return_url || '-', mono: true, wide: true },
              ]}
            />
          </Card>

          <Card title={T.refunds}>
            {!detail.can_refund && detail.refund_disabled_reason && (order.status === 1 || order.status === 2) && (
              <Alert tone="info" title={T.refundDisabled}>
                {detail.refund_disabled_reason}
              </Alert>
            )}
            <Table caption={T.refunds} columns={refundColumns} rows={refunds} rowKey="refund_no" empty={T.refundsEmpty} />
          </Card>
        </div>

        <div className="mc-col-side">
          <Card title={T.money}>
            <Descriptions
              alignRight
              items={[
                { label: T.amount, value: formatMoney(order.amount) },
                { label: T.payAmount, value: formatMoney(order.pay_amount) },
                { label: T.fee, value: formatMoney(detail.fee_amount) },
                { label: T.rate, value: formatRate(order.rate_bp) },
                { label: T.merchantAmount, value: <Money value={order.merchant_amount} accent /> },
                { label: T.refunded, value: formatMoney(order.refunded), hidden: isZeroAmount(order.refunded) },
                { label: T.refundable, value: formatMoney(detail.refundable), hidden: !(order.status === 1 || order.status === 2) },
              ]}
            />
          </Card>

          <Card title={T.notify} sub={T.notifySub}>
            {notify ? (
              <Descriptions
                items={[
                  { label: T.nStatus, value: <StatusBadge kind="notify" value={notify.status} /> },
                  { label: T.nAttempts, value: notify.attempts },
                  { label: T.nLastAt, value: formatTime(notify.last_at) },
                  { label: T.nLastCode, value: notify.last_code || '-', mono: true },
                  { label: T.nLastError, value: notify.last_error || '-' },
                  { label: T.nNextAt, value: formatTime(notify.next_at), hidden: notify.status !== 0 },
                ]}
              />
            ) : (
              <p className="mc-hint">{T.notifyEmpty}</p>
            )}
          </Card>
        </div>
      </div>

      <RefundDialog open={refundOpen} onClose={() => setRefundOpen(false)} detail={detail} />
    </>
  );
}
