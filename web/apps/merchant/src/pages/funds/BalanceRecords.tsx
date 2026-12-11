import { DateRangePicker, FilterBar, FormField, IconButton, Input, Money, Pagination, Select, StatCard, StatGrid, Table, TableTools, Tag, TextLink, formatCount, formatMoney, formatTime, statusMeta, statusOptions, useList, type Column, type Paged } from '@goepay/ui';
import { useMemo } from 'react';
import { toRange } from '../../lib/format';
import { useBalance, useDict } from '../../lib/query';
import type { BalanceRecord } from '../../types';

const T = {
  balance: '当前余额',
  income: '收入合计',
  expense: '支出合计',
  rangeAll: '最近 90 天',
  rangeOf: (a: string, b: string) => `${a || '…'} 至 ${b || '…'}`,
  bizType: '业务类型',
  direction: '收支方向',
  tradeNo: '关联单号',
  exact: '精确匹配',
  created: '发生时间',
  all: '全部',
  refresh: '刷新',
  total: (n: string) => `共 ${n} 条`,
  colTime: '时间',
  colType: '类型',
  colAmount: '变动金额',
  colBefore: '变动前余额',
  colAfter: '变动后余额',
  colTrade: '关联单号',
  colRemark: '备注',
  caption: '资金明细',
  empty: '没有符合条件的资金变动',
};

const FILTERS = { created_from: '', created_to: '', biz_type: '', direction: '', trade_no: '' };

/** 与订单直接关联、可以跳到订单详情的业务类型 */
const ORDER_BIZ = new Set(['order_income', 'order_fee', 'refund', 'refund_fee_return', 'recharge']);

/** 资金明细（GET /balance-records）：余额的每一笔变动。 */
export default function BalanceRecords() {
  const dict = useDict();
  const balance = useBalance();
  const list = useList<BalanceRecord, typeof FILTERS>('/balance-records', { filters: FILTERS });
  const d = list.draft;
  const summary = (list.query.data as (Paged<BalanceRecord> & { summary?: { income: string; expense: string } }) | undefined)?.summary;
  const bizOptions = useMemo(() => [{ value: '', label: T.all }, ...(dict?.balance_biz_type ?? []).map((o) => ({ value: o.value, label: o.label }))], [dict]);
  const f = list.filters;
  const rangeText = f.created_from || f.created_to ? T.rangeOf(f.created_from, f.created_to) : T.rangeAll;

  const columns: Column<BalanceRecord>[] = [
    { key: 'created_at', title: T.colTime, render: (r) => formatTime(r.created_at) },
    {
      key: 'biz_type',
      title: T.colType,
      render: (r) => (
        <Tag tone={statusMeta('balanceBiz', r.biz_type).tone} plain>
          {r.biz_type_name || statusMeta('balanceBiz', r.biz_type).label}
        </Tag>
      ),
    },
    {
      key: 'amount',
      title: T.colAmount,
      align: 'right',
      render: (r) => <span className={`pa-money ${r.direction === 1 ? 'mc-tone-success' : 'mc-tone-danger'}`}>{formatMoney(r.direction === 1 ? r.amount : `-${r.amount}`, { sign: true })}</span>,
    },
    { key: 'balance_before', title: T.colBefore, align: 'right', render: (r) => formatMoney(r.balance_before) },
    { key: 'balance_after', title: T.colAfter, align: 'right', render: (r) => <Money value={r.balance_after} plain /> },
    {
      key: 'trade_no',
      title: T.colTrade,
      render: (r) =>
        !r.trade_no ? (
          '-'
        ) : ORDER_BIZ.has(r.biz_type) ? (
          <TextLink to={`/orders/${r.trade_no}`} mono>
            {r.trade_no}
          </TextLink>
        ) : (
          <span className="pa-mono">{r.trade_no}</span>
        ),
    },
    {
      key: 'remark',
      title: T.colRemark,
      render: (r) => (
        <span className="mc-ellipsis mc-ellipsis--wide" title={r.remark}>
          {r.remark || '-'}
        </span>
      ),
    },
  ];

  return (
    <>
      <StatGrid>
        <StatCard label={T.balance} value={formatMoney(balance)} icon="wallet" loading={balance === undefined} />
        <StatCard label={T.income} value={formatMoney(summary?.income)} foot={rangeText} icon="arrow-down" tone="success" loading={list.loading} />
        <StatCard label={T.expense} value={formatMoney(summary?.expense)} foot={rangeText} icon="arrow-up" loading={list.loading} />
      </StatGrid>

      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching} actionsFullRow>
        <FormField layout="inline" label={T.bizType}>
          <Select options={bizOptions} value={d.biz_type} onChange={(v) => list.setDraft('biz_type', v)} />
        </FormField>
        <FormField layout="inline" label={T.direction}>
          <Select options={statusOptions('balanceDirection')} value={d.direction} onChange={(v) => list.setDraft('direction', v)} />
        </FormField>
        <FormField layout="inline" label={T.tradeNo}>
          <Input name="trade_no" autoComplete="off" spellCheck={false} placeholder={T.exact} value={d.trade_no} onValueChange={(v) => list.setDraft('trade_no', v.trim())} />
        </FormField>
        <FormField layout="inline" label={T.created}>
          <DateRangePicker
            style={{ flex: 1 }}
            value={toRange(d)}
            onChange={(r) => {
              list.setDraft('created_from', r.from);
              list.setDraft('created_to', r.to);
            }}
          />
        </FormField>
      </FilterBar>

      <div className="pa-card">
        <TableTools extra={<IconButton icon="refresh" size="sm" label={T.refresh} onClick={list.refetch} />}>
          <span className="mc-summary" aria-live="polite">
            {!list.loading && !list.error && <span>{T.total(formatCount(list.total))}</span>}
          </span>
        </TableTools>
        <Table caption={T.caption} columns={columns} rowKey="id" empty={T.empty} {...list.tableProps} />
        <Pagination {...list.pagerProps} />
      </div>
    </>
  );
}
