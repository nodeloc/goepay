import {
  Card,
  DateRangePicker,
  FilterBar,
  FormField,
  Input,
  Pagination,
  Select,
  StatCard,
  Table,
  TableTools,
  TextLink,
  TwoLine,
  formatCount,
  formatDate,
  formatMoney,
  formatRate,
  formatTime,
  maskAccount,
  maskName,
  useList,
  usePageMeta,
  useSession,
  type Column,
} from '@goepay/ui';
import { ExportButton, MerchantLink, RefreshButton } from '../../components/Bits';
import { enumLabel, enumOptions } from '../../lib/options';
import { P } from '../../lib/perms';
import { listExtra, useDict } from '../../lib/query';
import { transferChannelOptions, useTransferChannels } from '../settlements/shared';
import { lastDays } from './shared';
import '../dashboard/dashboard.css';

/**
 * 代付统计（GET /stats/transfers）：同一组件按维度挂在三个菜单下——
 * 付款账号统计（account：按收款方式 + 收款账号）、通道代付统计（channel）、商户代付统计（merchant）。
 * 统计按申请时间，跨度不超过 366 天。
 */
export type TransferDim = 'account' | 'channel' | 'merchant';

const T = {
  titles: { account: '付款账号统计', channel: '通道代付统计', merchant: '商户代付统计' } as Record<TransferDim, string>,
  time: '申请时间',
  merchant: '商户号',
  channel: '代付通道',
  allChannels: '全部通道',
  payType: '收款方式',
  account: '收款账号',
  accountPh: '收款账号（精确匹配）',
  note: '按代付申请时间统计（跨度不超过 366 天），按成功金额降序；成功扣款含手续费。',
  sum: {
    amount: '申请金额(元)',
    success: '成功金额(元)',
    rate: '成功率',
    failed: '失败金额(元)',
    count: (n: number) => `共 ${formatCount(n)} 笔`,
    successFoot: (n: number, cost: string) => `${formatCount(n)} 笔，扣款 ${formatMoney(cost)}`,
    processing: (n: number, a: string) => `处理中 ${formatCount(n)} 笔 / ${formatMoney(a)}`,
    failedFoot: (n: number) => `${formatCount(n)} 笔`,
  },
  cols: {
    account: '收款方',
    channel: '通道',
    merchant: '商户',
    count: '总笔数',
    amount: '申请金额',
    success: '成功',
    rate: '成功率',
    processing: '处理中',
    failed: '失败',
    merchants: '商户数',
    last: '最近申请',
    act: '操作',
  },
  platform: '平台发起',
  records: '代付记录',
  empty: '区间内没有代付',
};

interface TransferSums {
  count: number;
  amount: string;
  success_count: number;
  success_amount: string;
  success_cost: string;
  processing_count: number;
  processing_amount: string;
  failed_count: number;
  failed_amount: string;
  merchant_count: number;
  last_created_at: string | null;
  last_paid_at: string | null;
}

interface TransferItem extends TransferSums {
  key: number;
  pay_type: string;
  account: string;
  name: string;
  label: string;
  success_rate: string;
}

interface Extra {
  dim: TransferDim;
  summary: TransferSums;
  success_rate: string;
  range: { from: string; to: string };
}

export default function TransferStats({ dim }: { dim: TransferDim }) {
  usePageMeta({ title: T.titles[dim] });
  const dict = useDict();
  const { can } = useSession();
  const channels = useTransferChannels();
  const def = lastDays(30);
  const list = useList<TransferItem>('/stats/transfers', {
    params: { dim },
    filters: { from: def.from, to: def.to, merchant_id: '', channel_id: '', pay_type: '', account: '' },
  });
  const { draft, setDraft, filters } = list;
  const extra = listExtra<Extra>(list);
  const s = extra.summary;
  const typeName = (t: string) => enumLabel(dict, 'transfer_type', t);

  // 代付记录列表按收款账号 / 通道 / 商户 + 申请时间筛选
  const recordsLink = (r: TransferItem) => {
    const q = new URLSearchParams({ from: filters.from, to: filters.to });
    if (dim === 'account') {
      q.set('account', r.account);
      q.set('pay_type', r.pay_type);
    } else if (dim === 'channel') q.set('channel_id', String(r.key));
    else if (r.key) q.set('merchant_id', String(r.key));
    if (filters.merchant_id && dim !== 'merchant') q.set('merchant_id', filters.merchant_id);
    return `/transfers?${q.toString()}`;
  };

  const lead: Column<TransferItem> =
    dim === 'account'
      ? { key: 'account', title: T.cols.account, render: (r) => <TwoLine top={`${typeName(r.pay_type)} ${maskAccount(r.account)}`} bottom={maskName(r.name)} /> }
      : dim === 'channel'
        ? { key: 'key', title: T.cols.channel, render: (r) => (r.key ? `#${r.key} ${r.label}` : r.label || '-') }
        : { key: 'key', title: T.cols.merchant, render: (r) => (r.key ? can(P.merchantView) ? <MerchantLink id={r.key} name={r.label} /> : r.label : T.platform) };

  const columns: Column<TransferItem>[] = [
    lead,
    { key: 'count', title: T.cols.count, align: 'right', render: (r) => formatCount(r.count) },
    { key: 'amount', title: T.cols.amount, align: 'right', render: (r) => formatMoney(r.amount) },
    { key: 'success', title: T.cols.success, align: 'right', render: (r) => <TwoLine top={<span className="pa-money">{formatMoney(r.success_amount)}</span>} bottom={`${formatCount(r.success_count)} 笔`} /> },
    { key: 'rate', title: T.cols.rate, align: 'right', render: (r) => (r.count ? formatRate(r.success_rate) : '-') },
    { key: 'processing', title: T.cols.processing, align: 'right', render: (r) => (r.processing_count ? <TwoLine top={formatMoney(r.processing_amount)} bottom={`${formatCount(r.processing_count)} 笔`} /> : '-') },
    { key: 'failed', title: T.cols.failed, align: 'right', render: (r) => (r.failed_count ? <TwoLine top={formatMoney(r.failed_amount)} bottom={`${formatCount(r.failed_count)} 笔`} /> : '-') },
    ...(dim === 'merchant' ? [] : [{ key: 'merchant_count', title: T.cols.merchants, align: 'right' as const, render: (r: TransferItem) => formatCount(r.merchant_count) }]),
    { key: 'last', title: T.cols.last, render: (r) => formatTime(r.last_created_at) },
    { key: 'act', title: T.cols.act, render: (r) => <TextLink to={recordsLink(r)}>{T.records}</TextLink> },
  ];

  return (
    <div className="gp-stack">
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
        <FormField layout="inline" label={T.channel}>
          <Select value={draft.channel_id} options={transferChannelOptions(channels, null, T.allChannels)} onChange={(v) => setDraft('channel_id', v)} />
        </FormField>
        <FormField layout="inline" label={T.payType}>
          <Select value={draft.pay_type} options={enumOptions(dict, 'transfer_type')} onChange={(v) => setDraft('pay_type', v)} />
        </FormField>
        <FormField layout="inline" label={T.account}>
          <Input value={draft.account} placeholder={T.accountPh} maxLength={128} onValueChange={(v) => setDraft('account', v)} />
        </FormField>
      </FilterBar>

      <section className="gp-stat-grid" aria-label={T.titles[dim]}>
        <StatCard label={T.sum.amount} loading={!s} value={formatMoney(s?.amount)} foot={s ? T.sum.count(s.count) : null} />
        <StatCard label={T.sum.success} tone="success" loading={!s} value={formatMoney(s?.success_amount)} foot={s ? T.sum.successFoot(s.success_count, s.success_cost) : null} />
        <StatCard label={T.sum.rate} loading={!s} value={s && s.count ? formatRate(extra.success_rate) : '-'} foot={s ? T.sum.processing(s.processing_count, s.processing_amount) : null} />
        <StatCard label={T.sum.failed} tone={s && s.failed_count ? 'danger' : undefined} loading={!s} value={formatMoney(s?.failed_amount)} foot={s ? T.sum.failedFoot(s.failed_count) : null} />
      </section>

      <Card>
        <TableTools extra={<RefreshButton onClick={list.refetch} busy={list.fetching} />}>
          <ExportButton path="/stats/transfers/export" params={{ ...filters, dim }} />
          <span className="ad-tools-note">{T.note}</span>
        </TableTools>
        <Table columns={columns} rowKey={(r) => (dim === 'account' ? `${r.pay_type}:${r.account}` : String(r.key))} {...list.tableProps} empty={T.empty} caption={T.titles[dim]} />
        <Pagination {...list.pagerProps} />
      </Card>
    </div>
  );
}
