import {
  Button,
  Card,
  DateRangePicker,
  Dropdown,
  FilterBar,
  FormField,
  IconButton,
  Input,
  Pagination,
  PayMethod,
  RowActions,
  Select,
  Table,
  TableTools,
  TextLink,
  TwoLine,
  formatCount,
  formatMoney,
  formatTime,
  statusOptions,
  confirm,
  toast,
  useApi,
  useList,
  useSession,
  type Column,
  type MenuEntry,
  type RowKey,
  type SortState,
} from '@goepay/ui';
import { useState } from 'react';
import { ExportButton } from '../../components/Bits';
import { channelOptions, enumOptions, merchantText, payTypeOptions } from '../../lib/options';
import { P } from '../../lib/perms';
import { listExtra, useDict } from '../../lib/query';
import type { Order, OrderSummary } from '../../lib/types';
import { OrderStatus, useOrderActions, OT } from './actions';

/** 文案（对应 design/admin/Orders.dc.html）。 */
const T = {
  field: '搜索字段',
  keyword: '搜索内容',
  keywordPh: '订单号 / 商品名称',
  merchant: '商户号',
  payType: '支付方式',
  status: '支付状态',
  created: '创建时间',
  channel: '支付通道',
  bizType: '业务类型',
  amount: '订单金额',
  amountMin: '最低',
  amountMax: '最高',
  paid: '支付时间',
  more: '更多条件',
  less: '收起',
  stats: '统计',
  batch: '批量操作',
  batchSync: '批量补单',
  batchRenotify: '批量重新通知',
  selected: '已选',
  items: '项',
  resultCount: '筛选结果',
  resultAmount: '成交',
  defaultRange: '未指定时间时默认最近 7 天',
  cappedHint: '结果较多，只计数到 1 万笔；点「统计」查看完整合计，或缩小时间范围',
  cappedPager: (total: string) => `共 ${total} 条（超过 1 万条只显示前 1 万条，请缩小筛选范围）`,
  refresh: '刷新',
  sort: '排序',
  columns: '列设置',
  colTradeNo: '系统订单号',
  colOutTradeNo: '商户订单号',
  colMerchant: '商户号',
  colDomain: '网站域名',
  colName: '商品名称',
  colAmount: '订单金额',
  colPay: '实际支付',
  colShare: '商户分成',
  colMethod: '支付方式',
  colPlugin: '插件名称',
  colCreated: '创建时间',
  colPaid: '完成时间',
  colStatus: '支付状态',
  colAct: '操作',
  view: '查看详情',
  closed: '已关闭',
  sumTitle: '筛选结果统计',
  sumCount: '订单笔数',
  sumAmount: '订单金额',
  sumPay: '实际支付',
  sumMerchant: '商户分成',
  sumRefunded: '已退款',
  batchDone: (ok: number, fail: number) => `完成 ${ok} 笔${fail ? `，失败 ${fail} 笔` : ''}`,
  batchNone: '所选订单中没有可执行该操作的订单',
  sortCreated: '按创建时间',
  sortPaid: '按支付时间',
  sortAmount: '按订单金额',
  asc: '升序',
  desc: '降序',
};

/** 搜索字段 → 对应的查询参数。 */
const FIELDS = [
  { value: 'q', label: '订单号（自动识别）' },
  { value: 'trade_no', label: '系统订单号' },
  { value: 'out_trade_no', label: '商户订单号' },
  { value: 'api_trade_no', label: '接口订单号' },
  { value: 'name', label: '商品名称' },
  { value: 'buyer', label: '买家账号' },
] as const;
type FieldKey = (typeof FIELDS)[number]['value'];

const FILTERS = {
  q: '',
  trade_no: '',
  out_trade_no: '',
  api_trade_no: '',
  name: '',
  buyer: '',
  merchant_id: '',
  pay_type_id: '',
  channel_id: '',
  status: '',
  closed: '',
  biz_type: '',
  amount_min: '',
  amount_max: '',
  from: '',
  to: '',
  paid_from: '',
  paid_to: '',
  sort: '',
};

/** 状态下拉：「已关闭」是未支付订单的附加状态（closed=1），「未支付」只看未关闭的。 */
const STATE_OPTIONS = [...statusOptions('order'), { value: 'closed', label: T.closed }];

const COLS_KEY = 'goepay-admin-order-cols';
const OPTIONAL_COLS = [
  { key: 'merchant', label: `${T.colMerchant} / ${T.colDomain}` },
  { key: 'pay', label: `${T.colPay} / ${T.colShare}` },
  { key: 'method', label: `${T.colMethod} / ${T.colPlugin}` },
  { key: 'created_at', label: `${T.colCreated} / ${T.colPaid}` },
];

function readHidden(): string[] {
  try {
    const v: unknown = JSON.parse(localStorage.getItem(COLS_KEY) ?? '[]');
    return Array.isArray(v) ? v.filter((x): x is string => typeof x === 'string') : [];
  } catch {
    return [];
  }
}

function parseSort(s: string): SortState {
  if (!s) return { key: 'created_at', order: 'desc' };
  return s.startsWith('-') ? { key: s.slice(1), order: 'desc' } : { key: s, order: 'asc' };
}

export default function Orders() {
  const dict = useDict();
  const api = useApi();
  const { can } = useSession();
  const acts = useOrderActions();
  const [showSum, setShowSum] = useState(false);
  // 命中行数超过上限时后端默认不算合计；打开「统计」才请求完整合计（summary=1）
  const list = useList<Order, typeof FILTERS>('/orders', { filters: FILTERS, params: showSum ? { summary: 1 } : undefined });
  const extra = listExtra<{ summary: OrderSummary | null; total_capped: boolean; range: { from: string | null; to: string | null } }>(list);
  const capped = extra.total_capped === true;
  const totalText = `${formatCount(list.total)}${capped ? '+' : ''}`;
  const d = list.draft;

  const activeField = (FIELDS.find((f) => d[f.value] !== '')?.value ?? 'q') as FieldKey;
  const [field, setField] = useState<FieldKey>(activeField);
  const curField = d[field] !== '' || FIELDS.every((f) => d[f.value] === '') ? field : activeField;
  const [expanded, setExpanded] = useState(() => Boolean(d.channel_id || d.biz_type || d.amount_min || d.amount_max || d.paid_from || d.paid_to));
  const [selected, setSelected] = useState<RowKey[]>([]);
  const [hidden, setHidden] = useState<string[]>(readHidden);
  const [batchBusy, setBatchBusy] = useState(false);

  const setKeyword = (v: string) => {
    for (const f of FIELDS) if (f.value !== curField && d[f.value] !== '') list.setDraft(f.value, '');
    list.setDraft(curField, v);
  };
  const changeField = (f: FieldKey) => {
    const v = d[curField];
    if (v !== '') {
      list.setDraft(curField, '');
      list.setDraft(f, v);
    }
    setField(f);
  };
  const state = d.closed === '1' ? 'closed' : d.status;
  const setState = (v: string) => {
    if (v === 'closed') {
      list.setDraft('status', '');
      list.setDraft('closed', '1');
    } else {
      list.setDraft('status', v);
      list.setDraft('closed', v === '0' ? '0' : '');
    }
  };
  const toggleCol = (key: string) => {
    const next = hidden.includes(key) ? hidden.filter((k) => k !== key) : [...hidden, key];
    setHidden(next);
    try {
      localStorage.setItem(COLS_KEY, JSON.stringify(next));
    } catch {
      /* 存储不可用时只在本次会话生效 */
    }
  };
  const sort = parseSort(list.filters.sort);
  const setSort = (s: SortState | null) => list.setFilters({ sort: !s || (s.key === 'created_at' && s.order === 'desc') ? '' : `${s.order === 'desc' ? '-' : ''}${s.key}` });

  const rowActions = (o: Order): MenuEntry[] => {
    const items: MenuEntry[] = [{ key: 'view', label: T.view, icon: 'eye', to: `/orders/${o.trade_no}` }];
    if (can(P.orderOperate)) {
      if (o.status === 0 && !o.closed) items.push({ key: 'sync', label: OT.sync, icon: 'refresh', onSelect: () => void acts.sync(o) });
      if (o.status !== 0) items.push({ key: 'renotify', label: OT.renotify, icon: 'bell', onSelect: () => void acts.renotify(o) });
    }
    if (can(P.orderRefund) && o.status !== 0 && Number(o.refundable) > 0) items.push({ key: 'refund', label: OT.refund, icon: 'undo', onSelect: () => void acts.refund(o) });
    if (can(P.orderOperate)) {
      if (o.status === 1 && o.channel_mode === 0) items.push({ type: 'separator', key: 's1' }, { key: 'freeze', label: OT.freeze, icon: 'lock', danger: true, onSelect: () => void acts.freeze(o) });
      if (o.status === 3) items.push({ type: 'separator', key: 's1' }, { key: 'unfreeze', label: OT.unfreeze, icon: 'key', onSelect: () => void acts.unfreeze(o) });
      if (o.status === 0 && !o.closed) items.push({ type: 'separator', key: 's2' }, { key: 'close', label: OT.close, icon: 'x-circle', danger: true, onSelect: () => void acts.close(o) });
    }
    return items;
  };

  const runBatch = async (op: 'sync' | 'renotify') => {
    const rows = list.items.filter((o) => selected.includes(o.trade_no) && (op === 'sync' ? o.status === 0 && !o.closed : o.status !== 0));
    if (rows.length === 0) {
      toast.warning(T.batchNone);
      return;
    }
    setBatchBusy(true);
    let ok = 0;
    let fail = 0;
    try {
      // 逐笔调用（后端没有批量接口）；每笔各自确认太繁琐，这里统一确认一次
      const title = op === 'sync' ? T.batchSync : T.batchRenotify;
      if (!(await confirm({ title, content: `将对 ${rows.length} 笔订单执行「${op === 'sync' ? OT.sync : OT.renotify}」。` }))) return;
      for (const o of rows) {
        try {
          await api.post(`/orders/${o.trade_no}/${op}`);
          ok++;
        } catch {
          fail++;
        }
      }
      (fail ? toast.warning : toast.success)(T.batchDone(ok, fail));
      setSelected([]);
      list.refetch();
    } finally {
      setBatchBusy(false);
    }
  };

  const columns: Column<Order>[] = [
    {
      key: 'trade_no',
      title: T.colTradeNo,
      subTitle: T.colOutTradeNo,
      render: (o) => (
        <TwoLine
          top={
            <TextLink to={`/orders/${o.trade_no}`} mono>
              {o.trade_no}
            </TextLink>
          }
          bottom={<span className="pa-mono">{o.out_trade_no || '-'}</span>}
        />
      ),
    },
    {
      key: 'merchant',
      title: T.colMerchant,
      subTitle: T.colDomain,
      hidden: hidden.includes('merchant'),
      render: (o) => (
        <TwoLine
          top={<TextLink to={`/merchants/${o.merchant_id}`} className="ad-ellipsis ad-w-180" title={merchantText(o.merchant_id, o.merchant_name)}>{merchantText(o.merchant_id, o.merchant_name)}</TextLink>}
          bottom={<span className="ad-ellipsis ad-w-180" title={o.domain}>{o.domain || '-'}</span>}
        />
      ),
    },
    {
      key: 'amount',
      title: T.colName,
      subTitle: T.colAmount,
      sortable: true,
      render: (o) => (
        <TwoLine
          top={<span className="ad-ellipsis ad-w-200" title={o.name}>{o.name || '-'}</span>}
          bottom={<span className="pa-money pa-money--accent">{formatMoney(o.amount)}</span>}
        />
      ),
    },
    {
      key: 'pay',
      title: T.colPay,
      subTitle: T.colShare,
      align: 'right',
      hidden: hidden.includes('pay'),
      render: (o) => (o.status === 0 ? <TwoLine top="-" bottom="-" /> : <TwoLine top={<span className="pa-money">{formatMoney(o.pay_amount)}</span>} bottom={formatMoney(o.merchant_amount)} />),
    },
    {
      key: 'method',
      title: T.colMethod,
      subTitle: T.colPlugin,
      hidden: hidden.includes('method'),
      render: (o) => <TwoLine top={<PayMethod name={o.pay_type_name} showName={o.pay_type_show_name} />} bottom={o.plugin || '-'} />,
    },
    {
      key: 'created_at',
      title: T.colCreated,
      subTitle: T.colPaid,
      sortable: true,
      hidden: hidden.includes('created_at'),
      render: (o) => <TwoLine top={<span className="pa-num">{formatTime(o.created_at)}</span>} bottom={<span className="pa-num">{formatTime(o.paid_at)}</span>} />,
    },
    { key: 'status', title: T.colStatus, render: (o) => <OrderStatus o={o} /> },
    { key: 'act', title: T.colAct, actions: true, render: (o) => <RowActions items={rowActions(o)} label={`${T.colAct} ${o.trade_no}`} /> },
  ];

  const sum = extra.summary;
  const sortItems: MenuEntry[] = [
    ...(['created_at', 'paid_at', 'amount'] as const).flatMap((k) =>
      (['desc', 'asc'] as const).map((ord) => ({
        key: `${k}-${ord}`,
        label: `${k === 'created_at' ? T.sortCreated : k === 'paid_at' ? T.sortPaid : T.sortAmount} · ${ord === 'desc' ? T.desc : T.asc}`,
        checked: sort.key === k && sort.order === ord,
        onSelect: () => setSort({ key: k, order: ord }),
      })),
    ),
  ];

  return (
    <>
      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching} actionsFullRow extra={
        <Button variant="text" className="ad-filter-toggle" iconRight="chevron-down" aria-expanded={expanded} onClick={() => setExpanded((e) => !e)}>
          {expanded ? T.less : T.more}
        </Button>
      }>
        <FormField layout="inline" label={T.field}>
          <Select value={curField} options={FIELDS.map((f) => ({ value: f.value, label: f.label }))} onChange={(v) => changeField(v as FieldKey)} />
        </FormField>
        <FormField layout="inline" label={T.keyword}>
          <Input value={d[curField]} placeholder={T.keywordPh} maxLength={64} onValueChange={setKeyword} />
        </FormField>
        <FormField layout="inline" label={T.merchant}>
          <Input value={d.merchant_id} placeholder={T.merchant} inputMode="numeric" onValueChange={(v) => list.setDraft('merchant_id', v.replace(/\D/g, ''))} />
        </FormField>
        <FormField layout="inline" label={T.payType}>
          <Select value={d.pay_type_id} options={payTypeOptions(dict)} onChange={(v) => list.setDraft('pay_type_id', v)} />
        </FormField>
        <FormField layout="inline" label={T.status}>
          <Select value={state} options={STATE_OPTIONS} onChange={setState} />
        </FormField>
        <FormField layout="inline" label={T.created}>
          <DateRangePicker value={{ from: d.from, to: d.to }} onChange={(r) => {
            list.setDraft('from', r.from);
            list.setDraft('to', r.to);
          }} />
        </FormField>
        {expanded && (
          <>
            <FormField layout="inline" label={T.channel}>
              <Select value={d.channel_id} options={channelOptions(dict, true, d.pay_type_id)} onChange={(v) => list.setDraft('channel_id', v)} />
            </FormField>
            <FormField layout="inline" label={T.bizType}>
              <Select value={d.biz_type} options={enumOptions(dict, 'biz_type')} onChange={(v) => list.setDraft('biz_type', v)} />
            </FormField>
            <FormField layout="inline" label={T.amount}>
              <div className="ad-range">
                <Input value={d.amount_min} prefix="¥" inputMode="decimal" placeholder={T.amountMin} aria-label={`${T.amount}${T.amountMin}`} onValueChange={(v) => list.setDraft('amount_min', v.replace(/[^\d.]/g, ''))} />
                <span className="pa-sep">-</span>
                <Input value={d.amount_max} prefix="¥" inputMode="decimal" placeholder={T.amountMax} aria-label={`${T.amount}${T.amountMax}`} onValueChange={(v) => list.setDraft('amount_max', v.replace(/[^\d.]/g, ''))} />
              </div>
            </FormField>
            <FormField layout="inline" label={T.paid}>
              <DateRangePicker value={{ from: d.paid_from, to: d.paid_to }} onChange={(r) => {
                list.setDraft('paid_from', r.from);
                list.setDraft('paid_to', r.to);
              }} />
            </FormField>
          </>
        )}
      </FilterBar>

      <Card>
        <TableTools
          extra={
            <>
              <IconButton icon="refresh" label={T.refresh} size="sm" onClick={list.refetch} disabled={list.fetching} />
              <Dropdown align="end" aria-label={T.sort} items={sortItems} trigger={(p) => <IconButton {...p} icon="sort" label={T.sort} size="sm" />} />
              <Dropdown
                align="end"
                aria-label={T.columns}
                items={OPTIONAL_COLS.map((c) => ({ key: c.key, label: c.label, checked: !hidden.includes(c.key), onSelect: () => toggleCol(c.key) }))}
                trigger={(p) => <IconButton {...p} icon="columns" label={T.columns} size="sm" />}
              />
            </>
          }
        >
          <Button size="sm" variant="soft" icon="cart" aria-pressed={showSum} onClick={() => setShowSum((s) => !s)}>
            {T.stats}
          </Button>
          <ExportButton path="/orders/export" params={list.filters} />
          {can(P.orderOperate) && (
            <Dropdown
              aria-label={T.batch}
              items={[
                { key: 'sync', label: T.batchSync, icon: 'refresh', disabled: selected.length === 0, onSelect: () => void runBatch('sync') },
                { key: 'renotify', label: T.batchRenotify, icon: 'bell', disabled: selected.length === 0, onSelect: () => void runBatch('renotify') },
              ]}
              trigger={(p) => (
                <Button {...p} size="sm" iconRight="chevron-down" loading={batchBusy}>
                  {T.batch}
                </Button>
              )}
            />
          )}
          <span className="ad-tools-note">
            {selected.length > 0 && (
              <>
                {T.selected} <b>{selected.length}</b> {T.items} ·{' '}
              </>
            )}
            {T.resultCount} {totalText} 笔，{T.resultAmount} <b>{sum ? formatMoney(sum.pay_amount) : '—'}</b>
            {capped && !sum && <span className="gp-hide-narrow"> · {T.cappedHint}</span>}
            {!list.filters.from && !list.filters.to && !list.filters.paid_from && !list.filters.paid_to && <span className="gp-hide-narrow"> · {T.defaultRange}</span>}
          </span>
        </TableTools>
        {showSum && sum && (
          <div className="ad-mini-stats" role="region" aria-label={T.sumTitle}>
            <div className="ad-mini-stat"><span>{T.sumCount}</span><b>{formatCount(sum.count)}</b></div>
            <div className="ad-mini-stat"><span>{T.sumAmount}</span><b>{formatMoney(sum.amount)}</b></div>
            <div className="ad-mini-stat"><span>{T.sumPay}</span><b>{formatMoney(sum.pay_amount)}</b></div>
            <div className="ad-mini-stat"><span>{T.sumMerchant}</span><b>{formatMoney(sum.merchant_amount)}</b></div>
            <div className="ad-mini-stat"><span>{T.sumRefunded}</span><b>{formatMoney(sum.refunded)}</b></div>
          </div>
        )}
        <Table
          columns={columns}
          rowKey="trade_no"
          {...list.tableProps}
          sort={sort}
          onSortChange={setSort}
          selection={can(P.orderOperate) ? { selected, onChange: setSelected } : undefined}
          caption="订单列表"
        />
        <Pagination {...list.pagerProps} summary={capped ? T.cappedPager(totalText) : undefined} />
      </Card>
    </>
  );
}
