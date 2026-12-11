import {
  Button,
  DateRangePicker,
  Dropdown,
  FilterBar,
  FormField,
  IconButton,
  Input,
  Money,
  Pagination,
  PayMethod,
  RowActions,
  Select,
  Table,
  TableTools,
  TextLink,
  TwoLine,
  errorMessage,
  formatCount,
  formatMoney,
  formatTime,
  statusLabel,
  statusOptions,
  toast,
  useApi,
  useList,
  type Column,
  type MenuEntry,
  type Paged,
  type SortState,
} from '@goepay/ui';
import { useMemo, useState } from 'react';
import { OrderStatus } from '../../components/OrderStatus';
import { downloadFile } from '../../lib/download';
import { cleanAmount, isZeroAmount, toRange } from '../../lib/format';
import { useDict } from '../../lib/query';
import type { Order, OrderSummary } from '../../types';

const T = {
  field: '搜索字段',
  keyword: '搜索内容',
  keywordPlaceholder: '输入后回车查询',
  payType: '支付方式',
  status: '订单状态',
  bizType: '订单类型',
  closed: '关闭状态',
  closedAll: '全部',
  closedNo: '未关闭',
  closedYes: '已关闭',
  created: '创建时间',
  amount: '订单金额',
  amountMin: '最低',
  amountMax: '最高',
  more: '更多筛选',
  less: '收起',
  all: '全部',
  export: '导出',
  exporting: '正在生成导出文件…',
  exported: '导出文件已开始下载',
  refresh: '刷新',
  sort: '排序',
  summary: (n: string) => `共 ${n} 笔`,
  sumAmount: '订单金额',
  sumPaid: '买家实付',
  sumMerchant: '商户应得',
  sumRefunded: '已退款',
  rangeHint: '未选择时间范围时，默认查询最近 90 天',
  colNo: '平台订单号',
  colOutNo: '商户订单号',
  colName: '商品名称',
  colBiz: '订单类型',
  colAmount: '订单金额',
  colMerchant: '商户应得',
  colMethod: '支付方式',
  colCreated: '创建时间',
  colPaid: '支付时间',
  colStatus: '状态',
  colAct: '操作',
  refunded: (v: string) => `已退 ${v}`,
  detail: '查看详情',
  refund: '发起退款',
  caption: '订单列表',
  empty: '没有符合条件的订单',
};

const SEARCH_FIELDS = [
  { value: 'trade_no', label: '平台订单号' },
  { value: 'out_trade_no', label: '商户订单号' },
  { value: 'api_trade_no', label: '上游交易号' },
  { value: 'name', label: '商品名称' },
  { value: 'buyer', label: '买家账号' },
] as const;
type SearchField = (typeof SEARCH_FIELDS)[number]['value'];

const SORTS: { value: string; label: string }[] = [
  { value: '', label: '创建时间：从新到旧' },
  { value: 'created_at', label: '创建时间：从旧到新' },
  { value: '-paid_at', label: '支付时间：从新到旧' },
  { value: 'paid_at', label: '支付时间：从旧到新' },
  { value: '-amount', label: '订单金额：从高到低' },
  { value: 'amount', label: '订单金额：从低到高' },
];

const FILTERS = {
  created_from: '',
  created_to: '',
  trade_no: '',
  out_trade_no: '',
  api_trade_no: '',
  name: '',
  buyer: '',
  pay_type_id: '',
  status: '',
  biz_type: '',
  closed: '',
  amount_min: '',
  amount_max: '',
  sort: '',
};

/** 订单管理：筛选、分页、汇总、导出（GET /orders、/orders/export）。 */
export default function Orders() {
  const api = useApi();
  const dict = useDict();
  const list = useList<Order, typeof FILTERS>('/orders', { filters: FILTERS });
  const [fieldState, setFieldState] = useState<SearchField>('trade_no');
  const [exporting, setExporting] = useState(false);
  const d = list.draft;
  // 当前搜索字段：草稿里已有值的那个优先（顶栏搜索、外部链接带参进入时保持一致）
  const field = SEARCH_FIELDS.find((f) => d[f.value])?.value ?? fieldState;
  const advancedActive = Boolean(d.biz_type || d.closed || d.amount_min || d.amount_max);
  const [moreState, setMoreState] = useState(false);
  const more = moreState || advancedActive;

  const changeField = (next: SearchField) => {
    const cur = d[field];
    if (next !== field) {
      list.setDraft(field, '');
      list.setDraft(next, cur);
    }
    setFieldState(next);
  };

  const payTypeOptions = useMemo(() => [{ value: '', label: T.all }, ...(dict?.pay_types ?? []).map((p) => ({ value: String(p.id), label: p.show_name || p.name }))], [dict]);

  const summary = (list.query.data as (Paged<Order> & { summary?: OrderSummary }) | undefined)?.summary;

  const sortValue = list.filters.sort;
  const sort: SortState | null = sortValue ? { key: sortValue.replace(/^-/, ''), order: sortValue.startsWith('-') ? 'desc' : 'asc' } : { key: 'created_at', order: 'desc' };
  const onSortChange = (s: SortState | null) => {
    const v = !s ? '' : `${s.order === 'desc' ? '-' : ''}${s.key}`;
    list.setFilters({ sort: v === '-created_at' ? '' : v });
  };

  const onExport = async () => {
    if (exporting) return;
    setExporting(true);
    const tip = toast.info(T.exporting, 0);
    try {
      await downloadFile(api, '/orders/export', { ...list.filters }, 'orders.csv');
      toast.success(T.exported);
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      toast.dismiss(tip);
      setExporting(false);
    }
  };

  const columns: Column<Order>[] = [
    {
      key: 'trade_no',
      title: T.colNo,
      subTitle: T.colOutNo,
      render: (r) => (
        <TwoLine
          top={
            <TextLink to={`/orders/${r.trade_no}`} mono>
              {r.trade_no}
            </TextLink>
          }
          bottom={<span className="pa-mono mc-ellipsis">{r.out_trade_no || '-'}</span>}
        />
      ),
    },
    {
      key: 'name',
      title: T.colName,
      subTitle: T.colBiz,
      render: (r) => (
        <TwoLine
          top={
            <span className="mc-ellipsis" title={r.name}>
              {r.name || '-'}
            </span>
          }
          bottom={statusLabel('orderBiz', r.biz_type)}
        />
      ),
    },
    {
      key: 'amount',
      title: T.colAmount,
      subTitle: T.colMerchant,
      align: 'right',
      sortable: true,
      render: (r) => <TwoLine top={<Money value={r.amount} accent />} bottom={formatMoney(r.merchant_amount)} />,
    },
    { key: 'pay_type', title: T.colMethod, render: (r) => (r.pay_type ? <PayMethod name={r.pay_type} showName={r.pay_type_name} /> : '-') },
    {
      key: 'created_at',
      title: T.colCreated,
      subTitle: T.colPaid,
      sortable: true,
      render: (r) => <TwoLine top={formatTime(r.created_at)} bottom={formatTime(r.paid_at)} />,
    },
    {
      key: 'status',
      title: T.colStatus,
      render: (r) => (isZeroAmount(r.refunded) ? <OrderStatus order={r} /> : <TwoLine top={<OrderStatus order={r} />} bottom={T.refunded(formatMoney(r.refunded))} />),
    },
    {
      key: 'act',
      title: T.colAct,
      actions: true,
      render: (r) => {
        const items: MenuEntry[] = [{ key: 'detail', label: T.detail, icon: 'eye', to: `/orders/${r.trade_no}` }];
        if (r.status === 1 || r.status === 2) items.push({ key: 'refund', label: T.refund, icon: 'undo', to: `/orders/${r.trade_no}?action=refund` });
        return <RowActions items={items} />;
      },
    },
  ];

  return (
    <>
      <FilterBar
        onSubmit={list.submit}
        onReset={() => {
          setMoreState(false);
          list.reset();
        }}
        loading={list.fetching}
        actionsFullRow
        extra={
          <Button variant="text" iconRight={more ? 'chevron-up' : 'chevron-down'} aria-expanded={more} disabled={advancedActive} onClick={() => setMoreState((m) => !m)}>
            {more ? T.less : T.more}
          </Button>
        }
      >
        <FormField layout="inline" label={T.field}>
          <Select<SearchField> options={[...SEARCH_FIELDS]} value={field} onChange={changeField} />
        </FormField>
        <FormField layout="inline" label={T.keyword}>
          <Input name="keyword" autoComplete="off" spellCheck={false} placeholder={T.keywordPlaceholder} value={d[field]} onValueChange={(v) => list.setDraft(field, v.trim())} />
        </FormField>
        <FormField layout="inline" label={T.payType}>
          <Select options={payTypeOptions} value={d.pay_type_id} onChange={(v) => list.setDraft('pay_type_id', v)} />
        </FormField>
        <FormField layout="inline" label={T.status}>
          <Select options={statusOptions('order')} value={d.status} onChange={(v) => list.setDraft('status', v)} />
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
        {more && (
          <>
            <FormField layout="inline" label={T.bizType}>
              <Select options={statusOptions('orderBiz')} value={d.biz_type} onChange={(v) => list.setDraft('biz_type', v)} />
            </FormField>
            <FormField layout="inline" label={T.closed}>
              <Select
                options={[
                  { value: '', label: T.closedAll },
                  { value: '0', label: T.closedNo },
                  { value: '1', label: T.closedYes },
                ]}
                value={d.closed}
                onChange={(v) => list.setDraft('closed', v)}
              />
            </FormField>
            <FormField layout="inline" label={T.amount}>
              <div className="mc-amount-range">
                <Input inputMode="decimal" aria-label={`${T.amount}${T.amountMin}`} placeholder={T.amountMin} prefix="¥" value={d.amount_min} onValueChange={(v) => list.setDraft('amount_min', cleanAmount(v))} />
                <span className="pa-muted" aria-hidden="true">
                  –
                </span>
                <Input inputMode="decimal" aria-label={`${T.amount}${T.amountMax}`} placeholder={T.amountMax} prefix="¥" value={d.amount_max} onValueChange={(v) => list.setDraft('amount_max', cleanAmount(v))} />
              </div>
            </FormField>
          </>
        )}
      </FilterBar>

      <div className="pa-card">
        <TableTools
          extra={
            <>
              <IconButton icon="refresh" size="sm" label={T.refresh} onClick={list.refetch} />
              <Dropdown
                align="end"
                aria-label={T.sort}
                items={SORTS.map((s) => ({ key: s.value || 'default', label: s.label, checked: s.value === sortValue, onSelect: () => list.setFilters({ sort: s.value }) }))}
                trigger={(p) => <IconButton {...p} icon="sort" size="sm" label={T.sort} />}
              />
            </>
          }
        >
          <Button size="sm" variant="success" icon="export" loading={exporting} onClick={() => void onExport()}>
            {T.export}
          </Button>
          <span className="mc-summary" aria-live="polite">
            {summary ? (
              <>
                <span>{T.summary(formatCount(summary.count))}</span>
                <span>
                  {T.sumAmount} <b>{formatMoney(summary.amount)}</b>
                </span>
                <span>
                  {T.sumPaid} <b>{formatMoney(summary.pay_amount)}</b>
                </span>
                <span>
                  {T.sumMerchant} <b>{formatMoney(summary.merchant_amount)}</b>
                </span>
                {!isZeroAmount(summary.refunded) && (
                  <span>
                    {T.sumRefunded} <b>{formatMoney(summary.refunded)}</b>
                  </span>
                )}
              </>
            ) : null}
            {!list.filters.created_from && !list.filters.created_to && <span>{T.rangeHint}</span>}
          </span>
        </TableTools>
        <Table caption={T.caption} columns={columns} rowKey="trade_no" sort={sort} onSortChange={onSortChange} empty={T.empty} {...list.tableProps} />
        <Pagination {...list.pagerProps} />
      </div>
    </>
  );
}
