import { DateRangePicker, FilterBar, FormField, IconButton, Input, Money, Pagination, Select, StatusBadge, Table, TableTools, TextLink, TwoLine, formatCount, formatMoney, formatTime, statusLabel, statusOptions, useList, type Column } from '@goepay/ui';
import { toRange } from '../../lib/format';
import type { Refund } from '../../types';

const T = {
  refundNo: '退款单号',
  outRefundNo: '商户退款单号',
  tradeNo: '订单号',
  status: '退款状态',
  created: '申请时间',
  exact: '精确匹配',
  refresh: '刷新',
  total: (n: string) => `共 ${n} 笔退款`,
  rangeHint: '未选择时间范围时，默认查询最近 90 天',
  colNo: '退款单号',
  colOutNo: '商户退款单号',
  colTrade: '所属订单',
  colAmount: '退款金额',
  colDeduct: '扣减余额',
  colStatus: '状态',
  colSource: '来源',
  colCreated: '申请时间',
  colFinished: '完成时间',
  colErr: '失败原因',
  caption: '退款记录',
  empty: '没有符合条件的退款',
};

const FILTERS = { created_from: '', created_to: '', refund_no: '', out_refund_no: '', trade_no: '', status: '' };

/** 退款记录（GET /refunds）。发起退款在订单详情页。 */
export default function Refunds() {
  const list = useList<Refund, typeof FILTERS>('/refunds', { filters: FILTERS });
  const d = list.draft;

  const columns: Column<Refund>[] = [
    {
      key: 'refund_no',
      title: T.colNo,
      subTitle: T.colOutNo,
      render: (r) => (
        <TwoLine
          top={
            <TextLink to={`/refunds/${r.refund_no}`} mono>
              {r.refund_no}
            </TextLink>
          }
          bottom={<span className="pa-mono mc-ellipsis">{r.out_refund_no || '-'}</span>}
        />
      ),
    },
    {
      key: 'trade_no',
      title: T.colTrade,
      render: (r) => (
        <TextLink to={`/orders/${r.trade_no}`} mono>
          {r.trade_no}
        </TextLink>
      ),
    },
    { key: 'amount', title: T.colAmount, subTitle: T.colDeduct, align: 'right', render: (r) => <TwoLine top={<Money value={r.amount} accent />} bottom={formatMoney(r.deduct_amount)} /> },
    { key: 'status', title: T.colStatus, render: (r) => <StatusBadge kind="refund" value={r.status} /> },
    { key: 'source', title: T.colSource, render: (r) => statusLabel('refundSource', r.source) },
    { key: 'created_at', title: T.colCreated, subTitle: T.colFinished, render: (r) => <TwoLine top={formatTime(r.created_at)} bottom={formatTime(r.finished_at)} /> },
    { key: 'err_msg', title: T.colErr, wrap: true, render: (r) => r.err_msg || '-' },
  ];

  return (
    <>
      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching} actionsFullRow>
        <FormField layout="inline" label={T.refundNo}>
          <Input name="refund_no" autoComplete="off" spellCheck={false} placeholder={T.exact} value={d.refund_no} onValueChange={(v) => list.setDraft('refund_no', v.trim())} />
        </FormField>
        <FormField layout="inline" label={T.outRefundNo}>
          <Input name="out_refund_no" autoComplete="off" spellCheck={false} placeholder={T.exact} value={d.out_refund_no} onValueChange={(v) => list.setDraft('out_refund_no', v.trim())} />
        </FormField>
        <FormField layout="inline" label={T.tradeNo}>
          <Input name="trade_no" autoComplete="off" spellCheck={false} placeholder={T.exact} value={d.trade_no} onValueChange={(v) => list.setDraft('trade_no', v.trim())} />
        </FormField>
        <FormField layout="inline" label={T.status}>
          <Select options={statusOptions('refund').filter((o) => o.value !== '3') /* 异常待人工只在管理后台出现，商户侧显示为处理中 */} value={d.status} onChange={(v) => list.setDraft('status', v)} />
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
            {!list.filters.created_from && !list.filters.created_to && <span>{T.rangeHint}</span>}
          </span>
        </TableTools>
        <Table caption={T.caption} columns={columns} rowKey="refund_no" empty={T.empty} {...list.tableProps} />
        <Pagination {...list.pagerProps} />
      </div>
    </>
  );
}
