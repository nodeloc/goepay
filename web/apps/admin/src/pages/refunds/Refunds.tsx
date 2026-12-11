import {
  Alert,
  Button,
  Card,
  DateRangePicker,
  FilterBar,
  FormField,
  Input,
  Pagination,
  Select,
  StatCard,
  StatGrid,
  StatusBadge,
  Table,
  TableTools,
  TextLink,
  TwoLine,
  formatCount,
  formatMoney,
  formatPercent,
  formatTime,
  statusLabel,
  statusOptions,
  useApi,
  useList,
  useSession,
  type Column,
} from '@goepay/ui';
import { useQueries } from '@tanstack/react-query';
import { useState } from 'react';
import { ExportButton, MerchantLink, OrderLink, RefreshButton, StatusTabs } from '../../components/Bits';
import { P } from '../../lib/perms';
import { listExtra } from '../../lib/query';
import type { Paged } from '@goepay/ui';
import type { Refund } from '../../lib/types';
import { useRefundSync } from './sync';

/** 文案（对应 design/admin/Refunds.dc.html）。 */
const T = {
  kAmount: '退款金额(元)',
  kAmountFoot: (n: string, d: string) => `共 ${n} 笔 · 扣商户余额 ${d}`,
  kPending: '处理中',
  kPendingFoot: '上游尚未给出结果，可在详情里向上游查询',
  kRate: '退款成功率',
  kRateFoot: (fail: string) => `失败 ${fail} 笔`,
  kDeduct: '扣商户余额(元)',
  kDeductFoot: '退款从商户余额扣回的金额',
  rangeHint: '筛选范围内',
  pendingAlert: (n: number) => `${n} 笔退款处理中`,
  pendingAlertBody: '上游异步处理的退款会由定时任务自动查询收敛；也可以打开详情手动向上游查询。',
  abnormalAlert: (n: number) => `${n} 笔退款异常待人工`,
  abnormalAlertBody: '上游返回退款异常，或通道无法查询退款结果，系统不会自动补偿。请打开详情，到上游核对后标记成功或确认失败。',
  field: '单号类型',
  keyword: '单号',
  keywordPh: '输入完整单号',
  merchant: '商户号',
  source: '发起方',
  time: '申请时间',
  tabs: '退款状态',
  all: '全部',
  colNo: '退款单号',
  colOutNo: '商户退款单号',
  colOrder: '原订单号',
  colMerchant: '商户',
  colAmount: '退款金额',
  colDeduct: '扣商户余额',
  colSource: '发起方',
  colOperator: '操作人',
  colTime: '申请时间',
  colDone: '完成时间',
  colStatus: '状态',
  colAct: '操作',
  view: '查看',
  sync: '查询',
  defaultRange: '未指定时间时默认最近 30 天',
};

const FIELDS = [
  { value: 'refund_no', label: '退款单号' },
  { value: 'out_refund_no', label: '商户退款单号' },
  { value: 'trade_no', label: '原订单号' },
] as const;
type FieldKey = (typeof FIELDS)[number]['value'];

const FILTERS = { refund_no: '', out_refund_no: '', trade_no: '', merchant_id: '', status: '', source: '', from: '', to: '' };

export default function Refunds() {
  const api = useApi();
  const { can } = useSession();
  const list = useList<Refund, typeof FILTERS>('/refunds', { filters: FILTERS });
  const extra = listExtra<{ summary: { count: number; amount: string; deduct_amount: string } }>(list);
  const sync = useRefundSync();
  const d = list.draft;
  const f = list.filters;
  const [field, setField] = useState<FieldKey>(() => FIELDS.find((x) => d[x.value] !== '')?.value ?? 'refund_no');

  // 各状态的数量（与当前筛选同范围、不含状态条件）：接口不返回 status_counts，这里各取一次 total
  const base = { refund_no: f.refund_no, out_refund_no: f.out_refund_no, trade_no: f.trade_no, merchant_id: f.merchant_id, source: f.source, from: f.from, to: f.to, page_size: 1 };
  const counts = useQueries({
    queries: [0, 1, 2, 3].map((s) => ({
      queryKey: [api.base, '/refunds', { ...base, status: s, _count: 1 }],
      queryFn: ({ signal }: { signal: AbortSignal }) => api.get<Paged<Refund>>('/refunds', { ...base, status: s }, { signal }),
      staleTime: 10_000,
    })),
  });
  const cnt = counts.map((c) => c.data?.total);
  const ready = cnt.every((n) => n !== undefined);
  const [pending, success, failed, abnormal] = cnt.map((n) => n ?? 0);

  const setKeyword = (v: string) => {
    for (const x of FIELDS) if (x.value !== field && d[x.value] !== '') list.setDraft(x.value, '');
    list.setDraft(field, v);
  };
  const changeField = (k: FieldKey) => {
    const v = d[field];
    list.setDraft(field, '');
    list.setDraft(k, v);
    setField(k);
  };

  const columns: Column<Refund>[] = [
    {
      key: 'refund_no',
      title: T.colNo,
      subTitle: T.colOutNo,
      render: (r) => <TwoLine top={<TextLink to={`/refunds/${r.refund_no}`} mono>{r.refund_no}</TextLink>} bottom={<span className="pa-mono">{r.out_refund_no || '-'}</span>} />,
    },
    { key: 'trade_no', title: T.colOrder, render: (r) => <OrderLink tradeNo={r.trade_no} /> },
    { key: 'merchant', title: T.colMerchant, render: (r) => <MerchantLink id={r.merchant_id} name={r.merchant_name} /> },
    {
      key: 'amount',
      title: T.colAmount,
      subTitle: T.colDeduct,
      align: 'right',
      render: (r) => <TwoLine top={<span className="pa-money">{formatMoney(r.amount)}</span>} bottom={formatMoney(r.deduct_amount)} />,
    },
    { key: 'source', title: T.colSource, subTitle: T.colOperator, render: (r) => <TwoLine top={r.source_text ?? statusLabel('refundSource', r.source)} bottom={r.operator || '-'} /> },
    { key: 'time', title: T.colTime, subTitle: T.colDone, render: (r) => <TwoLine top={<span className="pa-num">{formatTime(r.created_at)}</span>} bottom={<span className="pa-num">{formatTime(r.finished_at)}</span>} /> },
    {
      key: 'status',
      title: T.colStatus,
      render: (r) => (
        <TwoLine top={<StatusBadge kind="refund" value={r.status} />} bottom={(r.status === 2 || r.status === 3) && r.err_msg ? <span className="ad-danger-text ad-ellipsis" title={r.err_msg}>{r.err_msg}</span> : ''} />
      ),
    },
    {
      key: 'act',
      title: T.colAct,
      render: (r) => (
        <span className="gp-row-actions">
          <TextLink to={`/refunds/${r.refund_no}`}>{T.view}</TextLink>
          {r.status === 0 && can(P.orderRefund) && (
            <Button size="sm" variant="text" onClick={() => void sync(r.refund_no)}>
              {T.sync}
            </Button>
          )}
        </span>
      ),
    },
  ];

  const sum = extra.summary;
  const done = success + failed;
  const loadingKpi = list.loading || !ready;

  return (
    <>
      <StatGrid>
        <StatCard label={T.kAmount} loading={list.loading} value={formatMoney(sum?.amount)} foot={T.kAmountFoot(formatCount(sum?.count ?? 0), formatMoney(sum?.deduct_amount))} />
        <StatCard label={T.kPending} loading={loadingKpi} tone={pending > 0 ? 'warning' : undefined} value={formatCount(pending)} foot={T.kPendingFoot} />
        <StatCard label={T.kRate} loading={loadingKpi} value={done ? formatPercent(success / done) : '-'} foot={T.kRateFoot(formatCount(failed))} />
        <StatCard label={T.kDeduct} loading={list.loading} value={formatMoney(sum?.deduct_amount)} foot={T.kDeductFoot} />
      </StatGrid>

      {abnormal > 0 && (
        <Alert tone="danger" title={T.abnormalAlert(abnormal)}>
          {T.abnormalAlertBody}
        </Alert>
      )}
      {pending > 0 && (
        <Alert tone="warning" title={T.pendingAlert(pending)}>
          {T.pendingAlertBody}
        </Alert>
      )}

      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching}>
        <FormField layout="inline" label={T.field}>
          <Select value={field} options={FIELDS.map((x) => ({ value: x.value, label: x.label }))} onChange={(v) => changeField(v as FieldKey)} />
        </FormField>
        <FormField layout="inline" label={T.keyword}>
          <Input value={d[field]} placeholder={T.keywordPh} maxLength={64} onValueChange={setKeyword} />
        </FormField>
        <FormField layout="inline" label={T.merchant}>
          <Input value={d.merchant_id} placeholder={T.merchant} inputMode="numeric" onValueChange={(v) => list.setDraft('merchant_id', v.replace(/\D/g, ''))} />
        </FormField>
        <FormField layout="inline" label={T.source}>
          <Select value={d.source} options={statusOptions('refundSource')} onChange={(v) => list.setDraft('source', v)} />
        </FormField>
        <FormField layout="inline" label={T.time}>
          <DateRangePicker
            value={{ from: d.from, to: d.to }}
            onChange={(r) => {
              list.setDraft('from', r.from);
              list.setDraft('to', r.to);
            }}
          />
        </FormField>
      </FilterBar>

      <Card>
        <TableTools extra={<RefreshButton onClick={list.refetch} busy={list.fetching} />}>
          <StatusTabs
            label={T.tabs}
            value={f.status}
            onChange={(v) => list.setFilters({ status: v })}
            counts={ready ? [pending, success, failed, abnormal] : undefined}
            items={[{ value: '', label: T.all }, ...statusOptions('refund', false).map((o, i) => ({ value: o.value, label: o.label, countIndex: i }))]}
          />
          {!f.from && !f.to && <span className="ad-tools-note gp-hide-narrow">{T.defaultRange}</span>}
          <ExportButton path="/refunds/export" params={list.filters} />
        </TableTools>
        <Table columns={columns} rowKey="refund_no" {...list.tableProps} caption="退款记录" />
        <Pagination {...list.pagerProps} />
      </Card>
    </>
  );
}
