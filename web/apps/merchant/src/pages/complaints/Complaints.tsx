import { DateRangePicker, FilterBar, FormField, IconButton, Input, Money, Pagination, Segmented, StatusBadge, Table, TableTools, TextLink, TwoLine, formatCount, formatTime, useList, type Column, type Paged } from '@goepay/ui';
import { toRange } from '../../lib/format';
import type { Complaint } from '../../types';

const T = {
  status: '处理状态',
  all: '全部',
  s0: '待处理',
  s1: '处理中',
  s2: '已完成',
  tradeNo: '订单号',
  exact: '精确匹配',
  created: '投诉时间',
  refresh: '刷新',
  pending: (n: string) => `当前有 ${n} 条投诉待处理`,
  noPending: '当前没有待处理的投诉',
  colTitle: '投诉标题',
  colKind: '类型',
  colThird: '投诉单号',
  colTrade: '关联订单',
  colAmount: '涉及金额',
  colStatus: '状态',
  colCreated: '投诉时间',
  colUpdated: '最近更新',
  colAct: '操作',
  handle: '处理',
  view: '查看',
  caption: '交易投诉',
  empty: '没有符合条件的投诉',
};

const FILTERS = { status: '', trade_no: '', created_from: '', created_to: '' };

/** 交易投诉列表（GET /complaints）。 */
export default function Complaints() {
  const list = useList<Complaint, typeof FILTERS>('/complaints', { filters: FILTERS });
  const d = list.draft;
  const pending = (list.query.data as (Paged<Complaint> & { pending?: number }) | undefined)?.pending;

  const columns: Column<Complaint>[] = [
    {
      key: 'title',
      title: T.colTitle,
      subTitle: T.colKind,
      render: (r) => (
        <TwoLine
          top={
            <TextLink to={`/complaints/${r.id}`} className="mc-ellipsis mc-ellipsis--wide" title={r.title}>
              {r.title || `#${r.id}`}
            </TextLink>
          }
          bottom={r.kind || '-'}
        />
      ),
    },
    {
      key: 'third_id',
      title: T.colThird,
      subTitle: T.colTrade,
      render: (r) => (
        <TwoLine
          top={<span className="pa-mono">{r.third_id || '-'}</span>}
          bottom={
            r.trade_no ? (
              <TextLink to={`/orders/${r.trade_no}`} mono>
                {r.trade_no}
              </TextLink>
            ) : (
              '-'
            )
          }
        />
      ),
    },
    { key: 'amount', title: T.colAmount, align: 'right', render: (r) => <Money value={r.amount} /> },
    { key: 'status', title: T.colStatus, render: (r) => <StatusBadge kind="complaint" value={r.status} /> },
    { key: 'created_at', title: T.colCreated, subTitle: T.colUpdated, render: (r) => <TwoLine top={formatTime(r.created_at)} bottom={formatTime(r.updated_at)} /> },
    { key: 'act', title: T.colAct, render: (r) => <TextLink to={`/complaints/${r.id}`}>{r.status === 2 ? T.view : T.handle}</TextLink> },
  ];

  return (
    <>
      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching}>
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
          <Segmented
            aria-label={T.status}
            value={list.filters.status}
            onChange={(v) => list.setFilters({ status: v })}
            options={[
              { value: '', label: T.all },
              { value: '0', label: T.s0 },
              { value: '1', label: T.s1 },
              { value: '2', label: T.s2 },
            ]}
          />
          <span className="mc-summary" aria-live="polite">
            {pending != null && <span className={pending > 0 ? 'mc-tone-danger' : undefined}>{pending > 0 ? T.pending(formatCount(pending)) : T.noPending}</span>}
          </span>
        </TableTools>
        <Table caption={T.caption} columns={columns} rowKey="id" empty={T.empty} {...list.tableProps} />
        <Pagination {...list.pagerProps} />
      </div>
    </>
  );
}
