import {
  Alert,
  Button,
  DateRangePicker,
  Descriptions,
  Drawer,
  FilterBar,
  FormField,
  IconButton,
  Input,
  Money,
  Pagination,
  Select,
  StatCard,
  StatGrid,
  Table,
  TableTools,
  Tag,
  TextLink,
  TwoLine,
  formatCount,
  formatMoney,
  formatRate,
  formatTime,
  useList,
  usePageMeta,
  type Column,
  type Paged,
  type Tone,
} from '@goepay/ui';
import { useState } from 'react';
import { Async } from '../../components/Async';
import { isZeroAmount, toRange } from '../../lib/format';
import { useGet } from '../../lib/query';
import type { PSOrder, PSOrderItem, PSOrderSummary, PSReturn } from '../../types';

const T = {
  title: '分账记录',
  crumbs: ['分账管理', '分账记录'],
  intro: '订单支付成功后，按分账规则把实付金额的一部分分给接收方。规则在下单时确定，之后修改接收方只影响新订单。',
  count: '分账笔数',
  amount: '分账金额',
  success: '已分出',
  returned: '已回退',
  pending: (n: number) => `处理中 ${n} 笔`,
  failed: (n: number) => `失败 ${n} 笔`,
  doneCount: (n: number) => `共 ${n} 笔`,
  shareNo: '分账单号',
  tradeNo: '订单号',
  exact: '精确匹配',
  status: '状态',
  all: '全部',
  statuses: [
    { value: '0', label: '待分账' },
    { value: '1', label: '处理中' },
    { value: '2', label: '分账成功' },
    { value: '3', label: '分账失败' },
    { value: '4', label: '已取消' },
    { value: '5', label: '已回退' },
  ],
  created: '创建时间',
  refresh: '刷新',
  total: (n: string) => `共 ${n} 笔`,
  rangeHint: '未选择时间范围时，默认查询最近一段时间',
  colNo: '分账单号',
  colTrade: '订单号',
  colOrderAmount: '订单实付',
  colAmount: '分账金额',
  colReturned: '已回退',
  colReserved: '预扣未分',
  colStatus: '状态',
  colFinish: '解冻',
  colCreated: '创建时间',
  colDue: '计划发起',
  colFinished: '完成时间',
  colAct: '操作',
  detail: '分账详情',
  view: '查看',
  caption: '分账记录',
  empty: '没有符合条件的分账记录',
  close: '关闭',
  items: '分账明细',
  returns: '回退记录',
  colReceiver: '接收方',
  colOwner: '规则来源',
  colBearer: '承担方',
  colRate: '比例',
  colErr: '说明',
  colReturnNo: '回退单号',
  colSource: '来源',
  itemsCaption: '分账明细',
  returnsCaption: '回退记录',
  errMsg: '失败原因',
};

const STATUS_TONE: Record<number, Tone> = { 0: 'neutral', 1: 'info', 2: 'success', 3: 'danger', 4: 'neutral', 5: 'warning' };
const ITEM_TONE: Record<number, Tone> = { 0: 'neutral', 1: 'success', 2: 'danger', 3: 'neutral' };
const RETURN_TONE: Record<number, Tone> = { 0: 'info', 1: 'success', 2: 'danger' };

const FILTERS = { share_no: '', trade_no: '', status: '', created_from: '', created_to: '' };

/** 分账记录（15.2）：列表、汇总、详情（明细与回退）。 */
export default function Records() {
  usePageMeta({ title: T.title, crumbs: T.crumbs });
  const list = useList<PSOrder, typeof FILTERS>('/profit-share/orders', { filters: FILTERS });
  const d = list.draft;
  const summary = (list.query.data as (Paged<PSOrder> & { summary?: PSOrderSummary }) | undefined)?.summary;
  const [view, setView] = useState<string | null>(null);

  const columns: Column<PSOrder>[] = [
    {
      key: 'share_no',
      title: T.colNo,
      subTitle: T.colTrade,
      render: (r) => (
        <TwoLine
          top={
            <button type="button" className="pa-link pa-mono mc-linkbtn" onClick={() => setView(r.share_no)}>
              {r.share_no}
            </button>
          }
          bottom={
            <TextLink to={`/orders/${encodeURIComponent(r.trade_no)}`} mono>
              {r.trade_no}
            </TextLink>
          }
        />
      ),
    },
    { key: 'order_amount', title: T.colOrderAmount, align: 'right', render: (r) => <Money value={r.order_amount} /> },
    { key: 'amount', title: T.colAmount, subTitle: T.colReturned, align: 'right', render: (r) => <TwoLine top={<Money value={r.amount} accent />} bottom={isZeroAmount(r.returned) ? '-' : formatMoney(r.returned)} /> },
    { key: 'status', title: T.colStatus, subTitle: T.colFinish, render: (r) => <TwoLine top={<Tag tone={STATUS_TONE[r.status] ?? 'neutral'}>{r.status_text}</Tag>} bottom={r.finish_status_text} /> },
    { key: 'created_at', title: T.colCreated, subTitle: T.colFinished, render: (r) => <TwoLine top={formatTime(r.created_at)} bottom={formatTime(r.finished_at)} /> },
    { key: 'act', title: T.colAct, actions: true, render: (r) => <IconButton icon="eye" variant="ghost" size="sm" label={`${T.view} ${r.share_no}`} onClick={() => setView(r.share_no)} /> },
  ];

  return (
    <>
      <p className="mc-hint">{T.intro}</p>
      <StatGrid>
        <StatCard label={T.count} value={summary ? formatCount(summary.count) : '-'} icon="split" loading={!summary && list.loading} foot={summary ? `${T.pending(summary.pending_count)} · ${T.failed(summary.failed_count)}` : undefined} />
        <StatCard label={T.amount} value={formatMoney(summary?.amount)} icon="coin" loading={!summary && list.loading} />
        <StatCard label={T.success} value={formatMoney(summary?.success_amount)} icon="check-circle" loading={!summary && list.loading} foot={summary ? T.doneCount(summary.success_count) : undefined} />
        <StatCard label={T.returned} value={formatMoney(summary?.returned_amount)} icon="undo" loading={!summary && list.loading} />
      </StatGrid>

      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching} actionsFullRow>
        <FormField layout="inline" label={T.shareNo}>
          <Input name="share_no" autoComplete="off" spellCheck={false} placeholder={T.exact} value={d.share_no} onValueChange={(v) => list.setDraft('share_no', v.trim())} />
        </FormField>
        <FormField layout="inline" label={T.tradeNo}>
          <Input name="trade_no" autoComplete="off" spellCheck={false} placeholder={T.exact} value={d.trade_no} onValueChange={(v) => list.setDraft('trade_no', v.trim())} />
        </FormField>
        <FormField layout="inline" label={T.status}>
          <Select options={[{ value: '', label: T.all }, ...T.statuses]} value={d.status} onChange={(v) => list.setDraft('status', v)} />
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
        <Table caption={T.caption} columns={columns} rowKey="share_no" empty={T.empty} isRowActive={(r) => r.share_no === view} {...list.tableProps} />
        <Pagination {...list.pagerProps} />
      </div>

      <Drawer open={view !== null} onClose={() => setView(null)} title={T.detail} width={640} footer={<Button onClick={() => setView(null)}>{T.close}</Button>}>
        {view !== null && <Detail no={view} />}
      </Drawer>
    </>
  );
}

function Detail({ no }: { no: string }) {
  const q = useGet<PSOrder>(`/profit-share/orders/${encodeURIComponent(no)}`);
  const itemCols: Column<PSOrderItem>[] = [
    { key: 'account', title: T.colReceiver, render: (i) => <TwoLine top={<span className="pa-mono">{i.account_mask}</span>} bottom={`${i.account_type_text}${i.name_mask ? ` · ${i.name_mask}` : ''}`} /> },
    { key: 'owner', title: T.colOwner, subTitle: T.colBearer, render: (i) => <TwoLine top={i.owner_text} bottom={i.bearer_text} /> },
    { key: 'amount', title: T.colAmount, subTitle: T.colRate, align: 'right', render: (i) => <TwoLine top={formatMoney(i.amount)} bottom={formatRate(i.rate)} /> },
    { key: 'status', title: T.colStatus, render: (i) => <span title={i.err_msg || undefined}><Tag tone={ITEM_TONE[i.status] ?? 'neutral'}>{i.status_text}</Tag></span> },
  ];
  const retCols: Column<PSReturn>[] = [
    { key: 'return_no', title: T.colReturnNo, render: (r) => <span className="pa-mono">{r.return_no}</span> },
    { key: 'amount', title: T.colAmount, align: 'right', render: (r) => formatMoney(r.amount) },
    { key: 'status', title: T.colStatus, subTitle: T.colSource, render: (r) => <TwoLine top={<Tag tone={RETURN_TONE[r.status] ?? 'neutral'}>{r.status_text}</Tag>} bottom={r.source_text} /> },
    { key: 'created_at', title: T.colCreated, render: (r) => formatTime(r.created_at) },
  ];
  return (
    <Async query={q}>
      {(o) => (
        <div className="mc-form">
          {o.err_msg && (
            <Alert tone="danger" title={T.errMsg}>
              {o.err_msg}
            </Alert>
          )}
          <Descriptions
            items={[
              { label: T.colNo, value: o.share_no, mono: true },
              { label: T.colTrade, value: <TextLink to={`/orders/${encodeURIComponent(o.trade_no)}`} mono>{o.trade_no}</TextLink> },
              { label: T.colStatus, value: <Tag tone={STATUS_TONE[o.status] ?? 'neutral'}>{o.status_text}</Tag> },
              { label: T.colFinish, value: o.finish_status_text },
              { label: T.colOrderAmount, value: formatMoney(o.order_amount) },
              { label: T.colAmount, value: <Money value={o.amount} accent /> },
              { label: T.colReserved, value: formatMoney(o.reserved), hidden: isZeroAmount(o.reserved) },
              { label: T.colReturned, value: formatMoney(o.returned), hidden: isZeroAmount(o.returned) },
              { label: T.colDue, value: formatTime(o.due_at) },
              { label: T.colCreated, value: formatTime(o.created_at) },
              { label: T.colFinished, value: formatTime(o.finished_at) },
            ]}
          />
          <h4 className="mc-subtitle">{T.items}</h4>
          <Table caption={T.itemsCaption} columns={itemCols} rows={o.items} rowKey={(i) => `${i.receiver_id}-${i.account_mask}`} />
          {o.returns && o.returns.length > 0 && (
            <>
              <h4 className="mc-subtitle">{T.returns}</h4>
              <Table caption={T.returnsCaption} columns={retCols} rows={o.returns} rowKey="return_no" />
            </>
          )}
        </div>
      )}
    </Async>
  );
}
