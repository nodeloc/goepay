import { Alert, Button, Can, Card, Descriptions, Money, Table, Tag, TwoLine, confirm, errorMessage, formatMoney, formatRate, formatTime, moneyToNumber, statusLabel, toast, useApi, usePageMeta, type Column } from '@goepay/ui';
import { useState } from 'react';
import { useParams } from 'react-router';
import { MerchantLink, OrderLink } from '../../components/Bits';
import { Async, Columns, DetailHead } from '../../components/Layout';
import type { PsItem, PsOrder, PsReturn } from '../../lib/ext-types';
import { PS_FINISH_TONE, PS_ITEM_TONE, PS_TONE, SEND_TONE } from '../../lib/ext';
import { P } from '../../lib/perms';
import { useGet, useInvalidate, useSetData } from '../../lib/query';

const T = {
  title: '分账详情',
  crumbs: ['分账管理', '分账记录', '分账详情'],
  back: '返回分账记录',
  sub: (m: string, at: string) => `商户 ${m} · 生成于 ${at}`,
  info: '分账单',
  shareNo: '分账单号',
  tradeNo: '订单号',
  merchant: '商户',
  channel: '通道',
  subChannel: '子通道',
  mode: '资金模式',
  requestNo: '当前请求号',
  apiNo: '上游分账单号',
  attempt: '重新发起次数',
  operator: '最近操作人',
  due: '计划发起',
  submitted: '发起时间',
  checked: '最近查询',
  finished: '完结时间',
  created: '生成时间',
  finish: '资金解冻',
  finishAttempts: '解冻尝试',
  err: '上游返回',
  money: '金额',
  orderAmount: '订单实付',
  amount: '分账金额',
  reserved: '商户预扣（未分出）',
  returned: '已回退',
  items: '接收方明细',
  colAccount: '接收方账号',
  colType: '账号类型',
  colBearer: '承担方',
  colRate: '比例',
  colAmount: '金额',
  colReturned: '已回退 / 回退中',
  colOwed: '欠付 / 已补付',
  colStatus: '状态',
  colErr: '原因',
  returns: '回退记录',
  colReturnNo: '回退单号',
  colSource: '来源',
  colTime: '时间',
  sync: '同步',
  synced: '已同步回退结果',
  noReturns: '暂无回退记录',
  ops: {
    submit: { label: '立即发起', title: '立即向上游发起分账？', body: '待分账的单子不再等待延迟；分账失败的单子会换一个请求号重新发起。', ok: '已发起分账' },
    query: { label: '查询结果', title: '向上游查询这张分账单的结果？', body: '处理中的分账单会按上游结果收敛；其它状态直接返回当前详情。', ok: '已查询' },
    cancel: { label: '取消分账', title: '取消这张分账单？', body: '取消后不再分账，预扣的金额退回商户余额，并随即尝试解冻上游冻结的资金。', ok: '已取消' },
    return: { label: '全部回退', title: '把已分出的金额全部回退？', body: '每个接收方生成一张回退单，向上游请求把分出的钱退回；回退全部成功后状态为「已回退」。', ok: '已提交回退' },
    finish: { label: '解冻资金', title: '解冻上游的剩余冻结资金？', body: '用于「待解冻」或「解冻失败」的分账单；结果未知时任务会继续重试。', ok: '已提交解冻' },
    'resolve-owed': { label: '登记已补付', title: '确认已把欠付的钱补给接收方？', body: '退款失败后，已回退或少分的钱仍欠接收方。请先在系统外（如上游商户平台）把「欠付」金额付给接收方，再在这里登记。登记后同一订单再次退款时，这笔钱不会退给商户；没有实际付款请勿登记。', ok: '已登记补付' },
  },
};

type Op = keyof typeof T.ops;

export default function PsOrderDetail() {
  const { shareNo = '' } = useParams();
  usePageMeta({ title: `${T.title} ${shareNo}`, crumbs: T.crumbs });
  const path = `/profit-share/orders/${encodeURIComponent(shareNo)}`;
  const q = useGet<PsOrder>(path);
  return <Async query={q}>{(o) => <View o={o} path={path} />}</Async>;
}

/** 各操作在什么状态下可用（与文档 22.7 一致；不可用时后端同样会拒绝）。 */
function available(o: PsOrder): Op[] {
  const ops: Op[] = [];
  if (o.status === 0 || o.status === 3) ops.push('submit', 'cancel');
  if (o.status === 1) ops.push('query');
  if (o.status === 2) ops.push('return');
  if (o.finish_status === 1 || o.finish_status === 3) ops.push('finish');
  if (o.items?.some((it) => moneyToNumber(it.owed) > 0)) ops.push('resolve-owed');
  return ops;
}

function View({ o, path }: { o: PsOrder; path: string }) {
  const api = useApi();
  const setData = useSetData();
  const invalidate = useInvalidate();
  const [busy, setBusy] = useState<Op | null>(null);

  const run = async (op: Op) => {
    const m = T.ops[op];
    if (!(await confirm({ title: m.title, content: m.body, confirmText: m.label, tone: op === 'cancel' || op === 'return' || op === 'resolve-owed' ? 'danger' : 'primary' }))) return;
    setBusy(op);
    try {
      const next = await api.post<PsOrder>(`${path}/${op}`, {});
      setData(path, next);
      toast.success(m.ok);
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setBusy(null);
      invalidate('/profit-share/orders', '/balance-records');
    }
  };
  const syncReturn = async (r: PsReturn) => {
    try {
      const next = await api.post<PsOrder>(`/profit-share/returns/${encodeURIComponent(r.return_no)}/sync`, {});
      setData(path, next);
      toast.success(T.synced);
      invalidate('/profit-share/orders');
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const itemCols: Column<PsItem>[] = [
    { key: 'acc', title: T.colAccount, render: (it) => <TwoLine top={<span className="pa-mono">{it.account_mask}</span>} bottom={it.name_mask || undefined} /> },
    { key: 'type', title: T.colType, render: (it) => <TwoLine top={it.account_type_text} bottom={it.owner_text} /> },
    { key: 'bearer', title: T.colBearer, render: (it) => it.bearer_text },
    { key: 'rate', title: T.colRate, align: 'right', render: (it) => formatRate(it.rate_bp) },
    { key: 'amt', title: T.colAmount, align: 'right', render: (it) => <Money value={it.amount} /> },
    { key: 'ret', title: T.colReturned, align: 'right', render: (it) => <TwoLine top={formatMoney(it.returned)} bottom={moneyToNumber(it.in_return) > 0 ? formatMoney(it.in_return) : undefined} /> },
    { key: 'owed', title: T.colOwed, align: 'right', render: (it) => <TwoLine top={formatMoney(it.owed)} bottom={moneyToNumber(it.resettled) > 0 ? formatMoney(it.resettled) : undefined} /> },
    { key: 'st', title: T.colStatus, render: (it) => <Tag tone={PS_ITEM_TONE[it.status] ?? 'neutral'}>{it.status_text}</Tag> },
    { key: 'err', title: T.colErr, wrap: true, render: (it) => it.err_msg || '-' },
  ];
  const retCols: Column<PsReturn>[] = [
    { key: 'no', title: T.colReturnNo, mono: true, render: (r) => r.return_no },
    { key: 'amt', title: T.colAmount, align: 'right', render: (r) => formatMoney(r.amount) },
    { key: 'st', title: T.colStatus, render: (r) => <Tag tone={SEND_TONE[r.status] ?? 'neutral'}>{r.status_text}</Tag> },
    { key: 'src', title: T.colSource, render: (r) => <TwoLine top={r.source_text} bottom={r.operator || undefined} /> },
    { key: 'err', title: T.colErr, wrap: true, render: (r) => r.err_msg || '-' },
    { key: 't', title: T.colTime, render: (r) => <TwoLine top={<span className="pa-num">{formatTime(r.created_at)}</span>} bottom={<span className="pa-num">{formatTime(r.finished_at)}</span>} /> },
    {
      key: 'act',
      title: '',
      align: 'right',
      render: (r) =>
        r.status === 0 ? (
          <Can perm={P.psOperate}>
            <Button size="sm" onClick={() => void syncReturn(r)}>
              {T.sync}
            </Button>
          </Can>
        ) : null,
    },
  ];

  const ops = available(o);
  return (
    <>
      <DetailHead
        back="/profit-sharing/records"
        backLabel={T.back}
        title={o.share_no}
        mono
        copyText={o.share_no}
        copyLabel={T.shareNo}
        tags={
          <>
            <Tag tone={PS_TONE[o.status] ?? 'neutral'}>{o.status_text}</Tag>
            {o.finish_status > 0 && <Tag tone={PS_FINISH_TONE[o.finish_status] ?? 'neutral'} plain>{o.finish_status_text}</Tag>}
          </>
        }
        sub={T.sub(`${o.merchant_id} ${o.merchant_name ?? ''}`.trim(), formatTime(o.created_at))}
        actions={
          ops.length > 0 ? (
            <Can perm={P.psOperate}>
              {ops.map((op) => (
                <Button key={op} variant={op === 'submit' || op === 'query' ? 'primary' : op === 'cancel' || op === 'return' || op === 'resolve-owed' ? 'danger' : undefined} loading={busy === op} disabled={busy !== null && busy !== op} onClick={() => void run(op)}>
                  {T.ops[op].label}
                </Button>
              ))}
            </Can>
          ) : undefined
        }
      />
      {o.err_msg && <Alert tone={o.status === 3 ? 'danger' : 'warning'} title={T.err}>{o.err_msg}</Alert>}
      <Columns
        main={
          <>
            <Card title={T.info}>
              <Descriptions
                columns={2}
                items={[
                  { label: T.tradeNo, value: <OrderLink tradeNo={o.trade_no} /> },
                  { label: T.merchant, value: <MerchantLink id={o.merchant_id} name={o.merchant_name} /> },
                  { label: T.channel, value: `#${o.channel_id} ${o.channel_name ?? ''}` },
                  { label: T.subChannel, value: o.sub_channel_id ? `#${o.sub_channel_id}` : '-' },
                  { label: T.mode, value: statusLabel('channelMode', o.channel_mode) },
                  { label: T.requestNo, value: o.request_no || '-', mono: true },
                  { label: T.apiNo, value: o.api_share_no || '-', mono: true },
                  { label: T.attempt, value: String(o.attempt) },
                  { label: T.due, value: formatTime(o.due_at) },
                  { label: T.submitted, value: formatTime(o.submitted_at) },
                  { label: T.checked, value: formatTime(o.checked_at) },
                  { label: T.finished, value: formatTime(o.finished_at) },
                  { label: T.finish, value: `${o.finish_status_text}${o.finish_attempts ? `（${T.finishAttempts} ${o.finish_attempts} 次）` : ''}` },
                  { label: T.operator, value: o.operator || '-' },
                ]}
              />
            </Card>
            <Card title={T.items}>
              <Table columns={itemCols} rows={o.items ?? []} rowKey="id" caption={T.items} />
            </Card>
            <Card title={T.returns}>
              <Table columns={(o.returns ?? []).some((r) => r.status === 0) ? retCols : retCols.filter((c) => c.key !== 'act')} rows={o.returns ?? []} rowKey="return_no" empty={T.noReturns} caption={T.returns} />
            </Card>
          </>
        }
        side={
          <Card title={T.money}>
            <Descriptions
              alignRight
              items={[
                { label: T.orderAmount, value: formatMoney(o.order_amount) },
                { label: T.amount, value: <Money value={o.amount} /> },
                { label: T.reserved, value: formatMoney(o.reserved) },
                { label: T.returned, value: moneyToNumber(o.returned) > 0 ? <span className="ad-danger-text">{formatMoney(`-${o.returned}`)}</span> : formatMoney(o.returned) },
              ]}
            />
          </Card>
        }
      />
    </>
  );
}
