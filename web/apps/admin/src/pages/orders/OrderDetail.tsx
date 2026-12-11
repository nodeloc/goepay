import {
  Button,
  ButtonAnchor,
  Card,
  Descriptions,
  PayMethod,
  StatusBadge,
  Table,
  Tag,
  TextLink,
  ellipsisMiddle,
  formatMoney,
  formatRate,
  formatTime,
  statusLabel,
  usePageMeta,
  useSession,
  type Column,
} from '@goepay/ui';
import { useParams } from 'react-router';
import { Masked, MerchantLink, BalanceBiz } from '../../components/Bits';
import { Async, Columns, DetailHead, Steps, Timeline, type StepItem, type TimelineEntry } from '../../components/Layout';
import { LedgerLink } from '../ledger/LedgerLink';
import { merchantText } from '../../lib/options';
import { P } from '../../lib/perms';
import { useGet } from '../../lib/query';
import type { BalanceRecord, OrderDetail as Detail, Refund } from '../../lib/types';
import { OrderStatus, OT, useOrderActions } from './actions';

/** 文案（对应 design/admin/OrderDetail.dc.html）。 */
const T = {
  title: '订单详情',
  crumbs: ['交易管理', '订单管理', '订单详情'],
  back: '返回订单列表',
  copy: '复制订单号',
  merchant: '商户',
  createdAt: '创建于',
  openPay: '打开收银台',
  progress: '订单进度',
  stepCreated: '创建订单',
  stepPaid: '支付成功',
  stepClosed: '已关闭',
  stepUnpaid: '等待支付',
  stepNotify: '通知商户',
  stepRefund: '退款',
  stepFrozen: '已冻结',
  notifyAttempt: (n: number) => `第 ${n} 次`,
  info: '订单信息',
  tradeNo: '系统订单号',
  outTradeNo: '商户订单号',
  apiTradeNo: '接口订单号',
  merchantNo: '商户号',
  name: '商品名称',
  amount: '订单金额',
  payType: '支付方式',
  channel: '支付通道',
  buyer: '付款账号',
  ip: '付款 IP',
  device: '设备',
  domain: '来源域名',
  bizType: '业务类型',
  signVersion: '签名方式',
  tradeDate: '交易日',
  expireAt: '过期时间',
  closedAt: '关闭时间',
  param: '附加参数',
  notifyUrl: '异步通知地址',
  returnUrl: '同步跳转地址',
  direct: '商户直清',
  money: '金额明细',
  mAmount: '订单金额',
  mPay: '实际支付',
  mFee: (rate: string) => `商户费率 ${rate}`,
  mShare: '商户分成',
  mCost: (rate: string) => `通道成本 ${rate}`,
  mProfit: '平台利润',
  mRefunded: '已退款',
  mRefundable: '剩余可退',
  notify: '回调通知记录',
  notifySub: '商户返回 success 视为通知成功；失败后按退避策略自动重试，每个订单记录最近一次投递结果',
  nAttempts: '累计次数',
  nLast: '最近通知时间',
  nCode: 'HTTP 状态',
  nError: '最近返回 / 错误',
  nNext: '下次重试',
  nStatus: '结果',
  noNotify: '该订单还没有通知任务（未支付的订单不会通知商户）',
  refunds: '退款记录',
  rNo: '退款单号',
  rAmount: '退款金额',
  rDeduct: '扣商户余额',
  rSource: '来源',
  rStatus: '状态',
  rTime: '发起时间',
  rErr: '失败原因',
  records: '资金流水',
  bTime: '时间',
  bBiz: '类型',
  bAmount: '金额',
  bAfter: '变动后余额',
  bRemark: '备注',
  log: '操作日志',
  noLog: '暂无操作记录',
  bizTypes: { 0: 'API 订单', 2: '余额充值', 3: '收款码', 9: '测试支付' } as Record<number, string>,
};

/** 百分比字符串相减（"100.00" - "99.00"），两位小数，避免浮点误差。 */
function subRate(a: string, b: string): string {
  const c = (s: string) => Math.round(Number(s) * 100);
  return ((c(a) - c(b)) / 100).toFixed(2);
}

const TONE: Record<string, TimelineEntry['tone']> = { created: 'info', paid: 'success', closed: 'neutral', refund: 'warning', notify: 'info', operate: 'neutral' };

export default function OrderDetail() {
  const { tradeNo = '' } = useParams();
  usePageMeta({ title: `${T.title} ${tradeNo.slice(-6)}`, crumbs: T.crumbs });
  const q = useGet<Detail>(`/orders/${tradeNo}`);
  return <Async query={q}>{(d) => <View d={d} />}</Async>;
}

function View({ d }: { d: Detail }) {
  const { can } = useSession();
  const acts = useOrderActions();
  const o = d.order;
  const a = d.actions;

  const steps: StepItem[] = [{ key: 'created', name: T.stepCreated, meta: formatTime(o.created_at), state: 'done' }];
  if (o.closed) steps.push({ key: 'closed', name: T.stepClosed, meta: formatTime(o.closed_at), state: 'fail' });
  else if (o.status === 0) steps.push({ key: 'paid', name: T.stepUnpaid, meta: o.expire_at ? `${T.expireAt} ${formatTime(o.expire_at)}` : undefined, state: 'current' });
  else steps.push({ key: 'paid', name: T.stepPaid, meta: formatTime(o.paid_at), state: 'done' });
  // 无通知任务且无通知地址（如通道测试订单）时不展示“通知商户”一步
  if (o.status !== 0 && (d.notify || o.notify_url)) {
    const n = d.notify;
    steps.push({
      key: 'notify',
      name: T.stepNotify,
      meta: n ? `${formatTime(n.last_at ?? n.created_at)} · ${T.notifyAttempt(n.attempts)} · ${statusLabel('notify', n.status)}` : '-',
      state: !n ? 'todo' : n.status === 1 ? 'done' : n.status === 2 ? 'fail' : 'current',
    });
  }
  if (o.status === 2 || d.refunds.length > 0) {
    const last = d.refunds[d.refunds.length - 1];
    steps.push({ key: 'refund', name: T.stepRefund, meta: `${formatMoney(o.refunded)}${last ? ` · ${formatTime(last.created_at)}` : ''}`, state: o.status === 2 ? 'done' : 'warn' });
  }
  if (o.status === 3) steps.push({ key: 'frozen', name: T.stepFrozen, state: 'warn' });

  const feeRate = subRate('100.00', o.rate_bp || '100.00');
  const fee = o.status === 0 ? null : (Math.round(Number(o.pay_amount) * 100) - Math.round(Number(o.merchant_amount) * 100)) / 100;
  const cost = d.channel ? d.channel.cost_bp : null;

  const timeline: TimelineEntry[] = [...d.timeline].reverse().map((t, i) => ({
    key: i,
    title: (
      <>
        {t.title}
        {t.detail && <span className="ad-muted"> · {t.detail}</span>}
      </>
    ),
    at: t.at,
    tone: t.kind === 'notify' && /已放弃|失败/.test(t.title) ? 'danger' : (TONE[t.kind] ?? 'info'),
  }));

  const refundCols: Column<Refund>[] = [
    { key: 'refund_no', title: T.rNo, render: (r) => <TextLink to={`/refunds/${r.refund_no}`} mono>{r.refund_no}</TextLink> },
    { key: 'amount', title: T.rAmount, align: 'right', render: (r) => <span className="pa-money">{formatMoney(r.amount)}</span> },
    { key: 'deduct', title: T.rDeduct, align: 'right', render: (r) => formatMoney(r.deduct_amount) },
    { key: 'source', title: T.rSource, render: (r) => statusLabel('refundSource', r.source) },
    { key: 'status', title: T.rStatus, render: (r) => <StatusBadge kind="refund" value={r.status} /> },
    { key: 'time', title: T.rTime, render: (r) => <span className="pa-num">{formatTime(r.created_at)}</span> },
    { key: 'err', title: T.rErr, wrap: true, render: (r) => r.err_msg || '-' },
  ];
  const recordCols: Column<BalanceRecord>[] = [
    { key: 'time', title: T.bTime, render: (r) => <span className="pa-num">{formatTime(r.created_at)}</span> },
    { key: 'biz', title: T.bBiz, render: (r) => <BalanceBiz type={r.biz_type} direction={r.direction} /> },
    { key: 'amount', title: T.bAmount, align: 'right', render: (r) => <span className={r.direction === 1 ? 'ad-success-text pa-money' : 'ad-danger-text pa-money'}>{formatMoney(r.direction === 1 ? r.amount : `-${r.amount}`, { sign: true })}</span> },
    { key: 'after', title: T.bAfter, align: 'right', render: (r) => formatMoney(r.balance_after) },
    { key: 'remark', title: T.bRemark, wrap: true, render: (r) => r.remark || '-' },
  ];

  return (
    <>
      <DetailHead
        back="/orders"
        backLabel={T.back}
        title={o.trade_no}
        mono
        copyText={o.trade_no}
        copyLabel={T.copy}
        tags={
          <>
            <OrderStatus o={o} />
            {o.channel_mode === 1 && <Tag tone="warning" plain>{T.direct}</Tag>}
            {o.biz_type !== 0 && <Tag tone="info" plain>{T.bizTypes[o.biz_type] ?? o.biz_type}</Tag>}
          </>
        }
        sub={`${T.merchant} ${merchantText(o.merchant_id, o.merchant_name)} · ${o.name || '-'} · ${T.createdAt} ${formatTime(o.created_at)}`}
        actions={
          <>
            {d.pay_url && (
              <ButtonAnchor href={d.pay_url} target="_blank" rel="noopener noreferrer" icon="external">
                {T.openPay}
              </ButtonAnchor>
            )}
            {o.status !== 0 && <LedgerLink bizNo={o.trade_no} />}
            {can(P.orderOperate) && (
              <>
                {a.renotify && <Button icon="bell" onClick={() => void acts.renotify(o)}>{OT.renotify}</Button>}
                {(a.sync || o.status === 0) && <Button icon="refresh" disabled={!a.sync} onClick={() => void acts.sync(o)}>{OT.sync}</Button>}
                {a.freeze && <Button icon="lock" onClick={() => void acts.freeze(o)}>{OT.freeze}</Button>}
                {a.unfreeze && <Button icon="key" onClick={() => void acts.unfreeze(o)}>{OT.unfreeze}</Button>}
                {a.close && <Button icon="x-circle" variant="danger" onClick={() => void acts.close(o)}>{OT.close}</Button>}
              </>
            )}
            {can(P.orderRefund) && a.refund && (
              <Button icon="undo" variant="danger" onClick={() => void acts.refund(o)}>
                {OT.refund}
              </Button>
            )}
          </>
        }
      />

      <Card title={T.progress}>
        <Steps items={steps} label={T.progress} />
      </Card>

      <Columns
        main={
          <>
            <Card title={T.info}>
              <Descriptions
                columns={2}
                items={[
                  { label: T.tradeNo, value: o.trade_no, mono: true },
                  { label: T.outTradeNo, value: o.out_trade_no || '-', mono: true },
                  { label: T.apiTradeNo, value: o.api_trade_no || '-', mono: true },
                  { label: T.merchantNo, value: <MerchantLink id={o.merchant_id} name={o.merchant_name} /> },
                  { label: T.name, value: o.name || '-' },
                  { label: T.amount, value: <span className="pa-num">{formatMoney(o.amount)}</span> },
                  { label: T.payType, value: <PayMethod name={o.pay_type_name} showName={o.pay_type_show_name} /> },
                  {
                    label: T.channel,
                    value: o.channel_id ? (
                      can(P.channelView) ? <TextLink to={`/channels/${o.channel_id}`}>{`#${o.channel_id} ${o.channel_name || ''} · ${o.plugin || '-'}`}</TextLink> : `#${o.channel_id} ${o.channel_name || ''} · ${o.plugin || '-'}`
                    ) : '-',
                  },
                  { label: T.buyer, value: <Masked value={o.buyer} mask={(v) => ellipsisMiddle(v)} mono /> },
                  { label: T.ip, value: o.client_ip || '-', mono: true },
                  { label: T.bizType, value: T.bizTypes[o.biz_type] ?? String(o.biz_type) },
                  { label: T.signVersion, value: o.sign_version === 1 ? 'RSA（V2）' : 'MD5（V1）' },
                  { label: T.device, value: o.device || '-' },
                  { label: T.domain, value: o.domain || '-', mono: true },
                  { label: T.tradeDate, value: o.trade_date || '-' },
                  { label: o.closed ? T.closedAt : T.expireAt, value: formatTime(o.closed ? o.closed_at : o.expire_at) },
                  { label: T.param, value: o.param || '-', mono: true, wide: true },
                  { label: T.notifyUrl, value: <span className="ad-break">{o.notify_url || '-'}</span>, mono: true, wide: true },
                  { label: T.returnUrl, value: <span className="ad-break">{o.return_url || '-'}</span>, mono: true, wide: true },
                ]}
              />
            </Card>

            <Card title={T.notify} sub={T.notifySub}>
              {d.notify ? (
                <Table
                  rowKey="id"
                  rows={[d.notify]}
                  columns={[
                    { key: 'attempts', title: T.nAttempts, render: (n) => n.attempts },
                    { key: 'last', title: T.nLast, render: (n) => <span className="pa-num">{formatTime(n.last_at)}</span> },
                    { key: 'code', title: T.nCode, mono: true, render: (n) => (n.last_code ? n.last_code : '-') },
                    { key: 'err', title: T.nError, wrap: true, render: (n) => <span className="pa-mono ad-break">{n.last_error || (n.status === 1 ? 'success' : '-')}</span> },
                    { key: 'next', title: T.nNext, render: (n) => <span className="pa-num">{n.status === 0 ? formatTime(n.next_at) : '-'}</span> },
                    { key: 'status', title: T.nStatus, render: (n) => <StatusBadge kind="notify" value={n.status} /> },
                  ]}
                />
              ) : (
                <p className="ad-hint">{T.noNotify}</p>
              )}
            </Card>

            {d.refunds.length > 0 && (
              <Card title={T.refunds}>
                <Table rowKey="refund_no" rows={d.refunds} columns={refundCols} />
              </Card>
            )}

            {d.balance_records.length > 0 && (
              <Card title={T.records}>
                <Table rowKey="id" rows={d.balance_records} columns={recordCols} />
              </Card>
            )}
          </>
        }
        side={
          <>
            <Card title={T.money}>
              <dl className="pa-dl ad-money-dl">
                <dt>{T.mAmount}</dt>
                <dd>{formatMoney(o.amount)}</dd>
                <dt>{T.mPay}</dt>
                <dd>{o.status === 0 ? '-' : formatMoney(o.pay_amount)}</dd>
                <dt>{T.mFee(formatRate(feeRate))}</dt>
                <dd className="ad-danger-text">{fee === null ? '-' : formatMoney(-fee)}</dd>
                <dt>{T.mShare}</dt>
                <dd style={{ fontWeight: 600 }}>{o.status === 0 ? '-' : formatMoney(o.merchant_amount)}</dd>
                {cost !== null && (
                  <>
                    <dt>{T.mCost(formatRate(cost))}</dt>
                    <dd>{o.status === 0 ? '-' : formatMoney(subMoney(o.pay_amount, o.merchant_amount, o.profit))}</dd>
                  </>
                )}
                <dt style={{ color: 'var(--ink)' }}>{T.mProfit}</dt>
                <dd className="ad-success-text" style={{ fontWeight: 600 }}>
                  {o.status === 0 ? '-' : formatMoney(o.profit)}
                </dd>
                {o.status !== 0 && (
                  <>
                    <dt>{T.mRefunded}</dt>
                    <dd>{formatMoney(o.refunded)}</dd>
                    <dt>{T.mRefundable}</dt>
                    <dd>{formatMoney(o.refundable || '0')}</dd>
                  </>
                )}
              </dl>
            </Card>
            <Card title={T.log}>
              <Timeline items={timeline} empty={T.noLog} />
            </Card>
          </>
        }
      />
    </>
  );
}

/** 通道成本 = 实付 − 商户分成 − 平台利润（元字符串，按分计算）。 */
function subMoney(pay: string, share: string, profit: string): string {
  const c = (s: string) => Math.round(Number(s || '0') * 100);
  return ((c(pay) - c(share) - c(profit)) / 100).toFixed(2);
}
