import {
  Button,
  Card,
  DateRangePicker,
  FilterBar,
  FormField,
  Input,
  Pagination,
  Select,
  Table,
  TableTools,
  Tag,
  TextLink,
  formatCount,
  formatDate,
  formatMoney,
  formatTime,
  toast,
  useApi,
  useList,
  usePageMeta,
  useSession,
  type Column,
} from '@goepay/ui';
import { ExportButton, MerchantLink, RefreshButton } from '../../components/Bits';
import { formDialog } from '../../components/FormDialog';
import { P } from '../../lib/perms';
import { listExtra, useInvalidate } from '../../lib/query';
import { lastDays } from './shared';

/** 支付用户统计：按买家支付账号汇总已支付订单（GET /stats/buyers，跨度不超过 31 天）。 */
const T = {
  title: '支付用户统计',
  caption: '支付用户',
  time: '支付时间',
  merchant: '商户号',
  buyer: '支付账号',
  buyerPh: '支付账号（精确匹配）',
  sort: '排序',
  sorts: [
    { value: 'amount', label: '按支付金额' },
    { value: 'count', label: '按支付笔数' },
    { value: 'last', label: '按最近支付' },
  ],
  note: '只统计已支付且记录了买家支付账号的订单；统计跨度不超过 31 天。',
  rangeText: (f: string, t: string) => `统计区间 ${f} 至 ${t}`,
  cols: { buyer: '支付账号', count: '支付笔数', amount: '支付金额', merchants: '商户数', ips: 'IP 数', last: '最近支付', act: '操作' },
  blacklisted: '已拉黑',
  orders: '查看订单',
  block: '加入黑名单',
  blockTitle: '把支付账号加入黑名单',
  blockDesc: (b: string) => `支付账号「${b}」加入黑名单后将无法在任何商户下单。`,
  fRemark: '备注',
  fExpire: '有效期',
  expireOpts: [
    { value: '0', label: '永久' },
    { value: '7', label: '7 天' },
    { value: '30', label: '30 天' },
    { value: '90', label: '90 天' },
    { value: '365', label: '1 年' },
  ],
  blockOk: '已加入黑名单',
  empty: '区间内没有带支付账号的已支付订单',
};

interface BuyerStat {
  buyer: string;
  paid_count: number;
  paid_amount: string;
  merchant_count: number;
  ip_count: number;
  last_paid_at: string;
  blacklisted: boolean;
}

export default function BuyerStats() {
  usePageMeta({ title: T.title });
  const api = useApi();
  const { can } = useSession();
  const invalidate = useInvalidate();
  const def = lastDays(7);
  const list = useList<BuyerStat>('/stats/buyers', { filters: { from: def.from, to: def.to, merchant_id: '', buyer: '', sort: 'amount' } });
  const { draft, setDraft, filters } = list;
  const extra = listExtra<{ range: { from: string; to: string } }>(list);

  const block = async (b: BuyerStat) => {
    const r = await formDialog({
      title: T.blockTitle,
      description: T.blockDesc(b.buyer),
      submitText: T.block,
      fields: [
        { name: 'remark', label: T.fRemark, maxLength: 200, value: `支付用户统计 ${filters.from} 至 ${filters.to}` },
        { name: 'expire', label: T.fExpire, type: 'select', value: '0', options: T.expireOpts },
      ],
      onSubmit: (v) => api.post('/blacklist', { kind: 0, content: b.buyer, remark: v.remark || '', expire_days: Number(v.expire) }),
    });
    if (r) {
      toast.success(T.blockOk);
      invalidate('/stats/buyers', '/blacklist');
    }
  };

  const columns: Column<BuyerStat>[] = [
    {
      key: 'buyer',
      title: T.cols.buyer,
      mono: true,
      render: (r) => (
        <span className="gp-row-actions">
          <span className="ad-break">{r.buyer}</span>
          {r.blacklisted && <Tag tone="danger">{T.blacklisted}</Tag>}
        </span>
      ),
    },
    { key: 'paid_count', title: T.cols.count, align: 'right', render: (r) => formatCount(r.paid_count) },
    { key: 'paid_amount', title: T.cols.amount, align: 'right', render: (r) => <span className="pa-money">{formatMoney(r.paid_amount)}</span> },
    { key: 'merchant_count', title: T.cols.merchants, align: 'right', render: (r) => formatCount(r.merchant_count) },
    { key: 'ip_count', title: T.cols.ips, align: 'right', render: (r) => formatCount(r.ip_count) },
    { key: 'last_paid_at', title: T.cols.last, render: (r) => formatTime(r.last_paid_at) },
    {
      key: 'act',
      title: T.cols.act,
      render: (r) => (
        <span className="gp-row-actions">
          <TextLink to={`/orders?${new URLSearchParams({ buyer: r.buyer, paid_from: filters.from, paid_to: filters.to, ...(filters.merchant_id ? { merchant_id: filters.merchant_id } : {}) }).toString()}`}>{T.orders}</TextLink>
          {can(P.risk) && !r.blacklisted && (
            <Button size="sm" variant="text" onClick={() => void block(r)} aria-label={`${T.block} ${r.buyer}`}>
              {T.block}
            </Button>
          )}
        </span>
      ),
    },
  ];

  return (
    <>
      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching}>
        <FormField layout="inline" label={T.time}>
          <DateRangePicker
            style={{ flex: 1 }}
            max={formatDate(new Date())}
            value={{ from: draft.from, to: draft.to }}
            onChange={(r) => {
              setDraft('from', r.from);
              setDraft('to', r.to);
            }}
          />
        </FormField>
        <FormField layout="inline" label={T.merchant}>
          <Input value={draft.merchant_id} inputMode="numeric" onValueChange={(v) => setDraft('merchant_id', v.replace(/\D/g, ''))} />
        </FormField>
        <FormField layout="inline" label={T.buyer}>
          <Input value={draft.buyer} placeholder={T.buyerPh} maxLength={128} onValueChange={(v) => setDraft('buyer', v)} />
        </FormField>
        <FormField layout="inline" label={T.sort}>
          <Select value={draft.sort} options={T.sorts} onChange={(v) => setDraft('sort', v)} />
        </FormField>
      </FilterBar>
      <Card>
        <TableTools
          extra={
            <>
              {filters.merchant_id && <MerchantLink id={Number(filters.merchant_id)} />}
              <RefreshButton onClick={list.refetch} busy={list.fetching} />
            </>
          }
        >
          <ExportButton path="/stats/buyers/export" params={filters} />
          <span className="ad-tools-note">
            {extra.range ? `${T.rangeText(extra.range.from, extra.range.to)}；` : ''}
            {T.note}
          </span>
        </TableTools>
        <Table columns={columns} rowKey="buyer" {...list.tableProps} empty={T.empty} caption={T.caption} />
        <Pagination {...list.pagerProps} />
      </Card>
    </>
  );
}
