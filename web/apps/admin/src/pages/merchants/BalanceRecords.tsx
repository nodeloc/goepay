import { Card, DateRangePicker, FilterBar, FormField, Input, Pagination, Select, Table, TableTools, TextLink, formatCount, formatMoney, formatTime, useList, useSession, type Column } from '@goepay/ui';
import { ExportButton, MerchantLink, RefreshButton, BalanceBiz } from '../../components/Bits';
import { enumOptions } from '../../lib/options';
import { P } from '../../lib/perms';
import { useDict } from '../../lib/query';
import type { BalanceRecord, PagedExtra } from '../../lib/types';

const T = {
  merchant: '商户号',
  tradeNo: '关联单号',
  biz: '业务类型',
  direction: '收支方向',
  time: '时间',
  colId: '流水号',
  colMerchant: '商户',
  colBiz: '业务类型',
  colAmount: '变动金额',
  colBefore: '变动前',
  colAfter: '变动后',
  colRef: '关联单号',
  colRemark: '备注',
  colTime: '时间',
  colEntry: '凭证',
  total: (n: string) => `共 ${n} 条流水`,
  summary: (i: string, e: string) => (
    <>
      该商户在时间范围内收入 <b>{i}</b>，支出 <b>{e}</b>
    </>
  ),
  rangeNote: '未选时间时默认最近 7 天',
};

const FILTERS = { merchant_id: '', trade_no: '', biz_type: '', direction: '', from: '', to: '' };

/** 关联单号的去向：订单类流水 → 订单详情；结算 → 结算单；代付 → 代付单。 */
function refLink(r: BalanceRecord) {
  if (!r.trade_no) return '-';
  if (r.biz_type.startsWith('order') || r.biz_type.startsWith('refund'))
    return (
      <TextLink to={`/orders/${r.trade_no}`} mono>
        {r.trade_no}
      </TextLink>
    );
  if (r.biz_type.startsWith('settle') && /^\d+$/.test(r.trade_no))
    return (
      <TextLink to={`/settlements/${r.trade_no}`} mono>
        {r.trade_no}
      </TextLink>
    );
  if (r.biz_type.startsWith('transfer'))
    return (
      <TextLink to={`/transfers/${r.trade_no}`} mono>
        {r.trade_no}
      </TextLink>
    );
  return <span className="pa-mono">{r.trade_no}</span>;
}

export default function BalanceRecords() {
  const list = useList<BalanceRecord, typeof FILTERS>('/balance-records', { filters: FILTERS });
  const dict = useDict();
  const { can } = useSession();
  const d = list.draft;
  const extra = (list.query.data ?? {}) as Partial<PagedExtra<BalanceRecord, { summary: { income?: string; expense?: string } }>>;

  const columns: Column<BalanceRecord>[] = [
    { key: 'id', title: T.colId, mono: true, render: (r) => r.id },
    { key: 'm', title: T.colMerchant, render: (r) => <MerchantLink id={r.merchant_id} name={r.merchant_name} /> },
    { key: 'biz', title: T.colBiz, render: (r) => <BalanceBiz type={r.biz_type} direction={r.direction} /> },
    {
      key: 'amount',
      title: T.colAmount,
      align: 'right',
      render: (r) => <span className={`pa-money ${r.direction === 1 ? 'ad-success-text' : 'ad-danger-text'}`}>{formatMoney(r.direction === 1 ? r.amount : `-${r.amount}`, { sign: true })}</span>,
    },
    { key: 'before', title: T.colBefore, align: 'right', render: (r) => <span className="pa-num">{formatMoney(r.balance_before)}</span> },
    { key: 'after', title: T.colAfter, align: 'right', render: (r) => <span className="pa-num">{formatMoney(r.balance_after)}</span> },
    { key: 'ref', title: T.colRef, render: refLink },
    { key: 'remark', title: T.colRemark, wrap: true, render: (r) => r.remark || '-' },
    { key: 'ct', title: T.colTime, render: (r) => <span className="pa-num">{formatTime(r.created_at)}</span> },
    {
      key: 'entry',
      title: T.colEntry,
      hidden: !can(P.ledgerView),
      render: (r) => (r.entry_id ? <TextLink to={`/ledger/entries/${r.entry_id}`} mono>{`#${r.entry_id}`}</TextLink> : '-'),
    },
  ];

  const params = { ...list.filters };
  return (
    <>
      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching && !list.loading}>
        <FormField layout="inline" label={T.merchant}>
          <Input value={d.merchant_id} inputMode="numeric" placeholder={T.merchant} onValueChange={(v) => list.setDraft('merchant_id', v.replace(/\D/g, ''))} />
        </FormField>
        <FormField layout="inline" label={T.tradeNo}>
          <Input value={d.trade_no} maxLength={64} placeholder={T.tradeNo} onValueChange={(v) => list.setDraft('trade_no', v.trim())} />
        </FormField>
        <FormField layout="inline" label={T.biz}>
          <Select value={d.biz_type} options={enumOptions(dict, 'balance_biz')} onChange={(v) => list.setDraft('biz_type', v)} />
        </FormField>
        <FormField layout="inline" label={T.direction}>
          <Select value={d.direction} options={enumOptions(dict, 'direction')} onChange={(v) => list.setDraft('direction', v)} />
        </FormField>
        <FormField layout="inline" label={T.time} help={d.from || d.to ? undefined : T.rangeNote}>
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
          <ExportButton path="/balance-records/export" params={params} />
          {extra.summary && list.filters.merchant_id && <span className="ad-tools-note">{T.summary(formatMoney(extra.summary.income ?? '0'), formatMoney(extra.summary.expense ?? '0'))}</span>}
        </TableTools>
        <Table columns={columns} rowKey="id" caption={T.total(formatCount(list.total))} {...list.tableProps} />
        <Pagination {...list.pagerProps} />
      </Card>
    </>
  );
}
