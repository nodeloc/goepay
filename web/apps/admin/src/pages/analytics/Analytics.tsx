import {
  BarChart,
  Button,
  Card,
  DateRangePicker,
  Delta,
  Empty,
  ErrorState,
  Input,
  LineChart,
  Segmented,
  Select,
  Skeleton,
  StatCard,
  Table,
  TextLink,
  formatCount,
  formatDate,
  formatDay,
  formatMoney,
  formatRate,
  moneyToNumber,
  presetRange,
  toast,
  useApi,
  usePageMeta,
  useSession,
  type Column,
  type DateRange,
  type QueryParams,
} from '@goepay/ui';
import { useState } from 'react';
import { useSearchParams } from 'react-router';
import { ExportButton, MerchantLink } from '../../components/Bits';
import { formDialog } from '../../components/FormDialog';
import { channelOptions, payTypeOptions } from '../../lib/options';
import { P } from '../../lib/perms';
import { useDict, useGet, useInvalidate } from '../../lib/query';
import type { Metrics, Trend } from '../../lib/types';
import '../dashboard/dashboard.css';

/** 文案（对应 design/admin/Analytics.dc.html）。 */
const T = {
  title: '交易统计',
  range: '时间范围',
  presets: { last7: '近7日', last30: '近30日', month: '本月', custom: '自定义' } as Record<Preset, string>,
  payType: '支付方式',
  channel: '通道',
  allPayTypes: '全部支付方式',
  allChannels: '全部通道',
  merchant: '商户号',
  merchantPh: '商户号',
  export: '导出报表',
  recalc: '重算统计',
  amount: '成交额(元)',
  paid: '成功订单',
  avg: '客单价(元)',
  rate: '支付成功率',
  vsPrev: '较上一周期',
  prevRange: (f: string, t: string) => `上一周期 ${f} 至 ${t}`,
  trend: '交易额趋势',
  trendSub: (r: string) => `${r}每日成功交易额，虚线为上一周期`,
  current: '本期',
  previous: '上一周期',
  status: '订单状态分布',
  statusSub: '区间内每日创建的订单，按支付状态',
  paidLabel: '已支付',
  unpaidLabel: '未支付（含已关闭）',
  composition: '支付方式构成',
  compositionSub: '区间内各支付方式的成功交易额与占比',
  channels: '通道表现',
  channelsSub: '区间内各通道的下单数、成功率与成交额',
  rank: '商户交易排行',
  rankSub: '区间内成功交易额前 8 名',
  report: '统计报表',
  reportSub: '按维度汇总；成交净额 = 成交金额 − 退款金额',
  dims: { day: '按日', merchant: '按商户', channel: '按通道', pay_type: '按支付方式' } as Record<Dim, string>,
  dimLabel: '报表维度',
  total: '合计',
  cols: {
    day: '日期',
    merchant: '商户',
    channel: '通道',
    pay_type: '支付方式',
    orders: '下单数',
    paidCount: '成功笔数',
    rate: '成功率',
    amount: '成交金额',
    refund: '退款金额',
    net: '成交净额',
    profit: '平台利润',
    share: '占比',
  },
  recalcTitle: '重算某天的统计',
  recalcDesc: '用订单与退款的原始记录重新计算该业务日的统计聚合，用于修复聚合偏差。不影响订单与资金数据。',
  recalcDay: '业务日期',
  recalcDayHelp: '格式 YYYY-MM-DD（北京时间）',
  recalcBadDay: '请输入 YYYY-MM-DD 格式的日期',
  recalcSubmit: '开始重算',
  recalcDone: (day: string, rows: number) => (rows > 0 ? `已重算 ${day}，修正了 ${rows} 行聚合` : `已重算 ${day}，统计与原始记录一致`),
  noData: '区间内暂无交易',
};

type Preset = 'last7' | 'last30' | 'month' | 'custom';
type Dim = 'day' | 'merchant' | 'channel' | 'pay_type';

interface Overview {
  from: string;
  to: string;
  prev_from: string;
  prev_to: string;
  current: Metrics;
  previous: Metrics;
  amount_change: string;
  count_change: string;
  profit_change: string;
  rate_change: string;
}

interface ReportRow extends Metrics {
  key: string;
  id: number;
  name: string;
  label: string;
  share: string;
  net_amount: string;
}

interface Report {
  dim: Dim;
  from: string;
  to: string;
  total: Metrics;
  rows: ReportRow[];
}

function presetOf(p: Preset): DateRange {
  if (p === 'month') {
    const now = new Date();
    return { from: formatDate(new Date(now.getFullYear(), now.getMonth(), 1)), to: formatDate(now) };
  }
  return presetRange(p === 'last7' ? 'last7' : 'last30');
}

function change(v: string | undefined) {
  if (!v) return <span>-</span>;
  const n = Number(v);
  return <Delta value={`${n > 0 ? '+' : ''}${formatRate(v.replace(/^\+/, ''))}`} dir={n >= 0 ? 'up' : 'down'} />;
}

/** 客单价的环比后端没有直接给，按两期均值换算（仅展示用）。 */
function avgChange(cur?: Metrics, prev?: Metrics): string {
  if (!cur || !prev) return '';
  const a = moneyToNumber(cur.avg_amount);
  const b = moneyToNumber(prev.avg_amount);
  if (!b) return '';
  return ((a - b) / b * 100).toFixed(2);
}

const day = (s: string) => formatDay(`${s}T00:00:00`);

export default function Analytics() {
  usePageMeta({ title: T.title });
  const dict = useDict();
  const { can } = useSession();
  const [sp, setSp] = useSearchParams();
  const preset = (['last7', 'last30', 'month', 'custom'].includes(sp.get('range') ?? '') ? sp.get('range') : 'last30') as Preset;
  const def = presetOf(preset === 'custom' ? 'last30' : preset);
  const range: DateRange = preset === 'custom' ? { from: sp.get('from') || def.from, to: sp.get('to') || def.to } : def;
  const filters = { pay_type_id: sp.get('pay_type_id') ?? '', channel_id: sp.get('channel_id') ?? '', merchant_id: sp.get('merchant_id') ?? '' };
  const dim = (['day', 'merchant', 'channel', 'pay_type'].includes(sp.get('dim') ?? '') ? sp.get('dim') : 'day') as Dim;
  const [merchantDraft, setMerchantDraft] = useState<{ base: string; v: string }>({ base: filters.merchant_id, v: filters.merchant_id });
  const merchantInput = merchantDraft.base === filters.merchant_id ? merchantDraft.v : filters.merchant_id;

  const patch = (p: Record<string, string>) =>
    setSp(
      (prev) => {
        const out = new URLSearchParams(prev);
        for (const [k, v] of Object.entries(p)) {
          if (v) out.set(k, v);
          else out.delete(k);
        }
        return out;
      },
      { replace: true },
    );

  const params: QueryParams = { from: range.from, to: range.to, ...filters };
  const overview = useGet<Overview>('/stats/overview', params);
  const trend = useGet<Trend>('/stats/trend', params);
  const ov = overview.data;
  const prevTrend = useGet<Trend>('/stats/trend', { ...params, from: ov?.prev_from, to: ov?.prev_to }, { enabled: Boolean(ov) });
  const byPayType = useGet<Report>('/stats/report', { ...params, dim: 'pay_type' });
  const byChannel = useGet<Report>('/stats/report', { ...params, dim: 'channel' });
  const byMerchant = useGet<Report>('/stats/report', { ...params, dim: 'merchant', limit: 8 });
  const report = useGet<Report>('/stats/report', { ...params, dim });

  const rangeText = preset === 'custom' ? `${range.from} 至 ${range.to}` : T.presets[preset];
  const commitMerchant = () => {
    const v = merchantInput.trim().replace(/\D/g, '');
    if (v !== filters.merchant_id) patch({ merchant_id: v });
  };

  return (
    <div className="gp-stack an-page">
      <div className="an-head">
        <h1>{T.title}</h1>
        <Segmented
          aria-label={T.range}
          value={preset}
          onChange={(v) => patch(v === 'custom' ? { range: v, from: range.from, to: range.to } : { range: v, from: '', to: '' })}
          options={(['last7', 'last30', 'month', 'custom'] as Preset[]).map((p) => ({ value: p, label: T.presets[p] }))}
        />
        <DateRangePicker value={range} max={formatDate(new Date())} onChange={(r) => r.from && r.to && patch({ range: 'custom', from: r.from, to: r.to })} />
        <Select className="an-filter" aria-label={T.payType} value={filters.pay_type_id} options={payTypeOptions(dict, T.allPayTypes)} onChange={(v) => patch({ pay_type_id: v, channel_id: '' })} />
        <Select className="an-filter" aria-label={T.channel} value={filters.channel_id} options={channelOptions(dict, T.allChannels, filters.pay_type_id)} onChange={(v) => patch({ channel_id: v })} />
        <Input
          wrapClassName="an-filter"
          aria-label={T.merchant}
          placeholder={T.merchantPh}
          inputMode="numeric"
          value={merchantInput}
          onValueChange={(v) => setMerchantDraft({ base: filters.merchant_id, v })}
          onBlur={commitMerchant}
          onKeyDown={(e) => e.key === 'Enter' && commitMerchant()}
        />
        <div className="an-actions">
          <ExportButton path="/stats/report/export" params={{ ...params, dim }} label={T.export} size="md" />
        </div>
      </div>

      {overview.isError ? (
        <ErrorState error={overview.error} onRetry={() => void overview.refetch()} />
      ) : (
        <section className="gp-stat-grid" aria-label={T.title}>
          <StatCard label={T.amount} loading={!ov} value={formatMoney(ov?.current.paid_amount)} foot={<>{T.vsPrev} {change(ov?.amount_change)}</>} />
          <StatCard label={T.paid} loading={!ov} value={formatCount(ov?.current.paid_count)} foot={<>{T.vsPrev} {change(ov?.count_change)}</>} />
          <StatCard label={T.avg} loading={!ov} value={ov && ov.current.paid_count > 0 ? formatMoney(ov.current.avg_amount) : '-'} foot={<>{T.vsPrev} {change(avgChange(ov?.current, ov?.previous))}</>} />
          <StatCard label={T.rate} loading={!ov} value={ov && ov.current.order_count > 0 ? formatRate(ov.current.success_rate) : '-'} foot={<>{T.vsPrev} {change(ov?.rate_change)}</>} />
        </section>
      )}

      <Card title={T.trend} sub={ov ? `${T.trendSub(rangeText)}（${T.prevRange(ov.prev_from, ov.prev_to)}）` : T.trendSub(rangeText)}>
        {trend.isError ? (
          <ErrorState error={trend.error} onRetry={() => void trend.refetch()} />
        ) : !trend.data ? (
          <Skeleton height={250} />
        ) : (
          <LineChart
            title={T.trend}
            width={960}
            height={250}
            legend="left"
            maxXLabels={8}
            labels={trend.data.days.map(day)}
            valueFormat={(n) => formatMoney(n)}
            series={[
              { name: T.current, data: trend.data.total.map((x) => moneyToNumber(x.paid_amount)), color: 'chart-1', area: true },
              ...(prevTrend.data ? [{ name: T.previous, data: prevTrend.data.total.map((x) => moneyToNumber(x.paid_amount)), color: 'chart-axis', dashed: true }] : []),
            ]}
          />
        )}
      </Card>

      <section className="db-row">
        <Card className="db-narrow" title={T.composition} sub={T.compositionSub} style={{ flex: '1 1 420px' }}>
          <ReportBars q={byPayType} />
        </Card>
        <Card className="db-narrow" title={T.status} sub={T.statusSub} style={{ flex: '1 1 420px' }}>
          {trend.isError ? (
            <ErrorState error={trend.error} onRetry={() => void trend.refetch()} />
          ) : !trend.data ? (
            <Skeleton height={240} />
          ) : (
            <BarChart
              title={T.status}
              stacked
              legend="left"
              labels={trend.data.days.map(day)}
              series={[
                { name: T.paidLabel, data: trend.data.total.map((x) => x.paid_count), color: 'chart-2' },
                { name: T.unpaidLabel, data: trend.data.total.map((x) => Math.max(0, x.order_count - x.paid_count)), color: 'chart-axis' },
              ]}
            />
          )}
        </Card>
      </section>

      <section className="db-row">
        <Card className="db-wide" title={T.channels} sub={T.channelsSub} style={{ flex: '3 1 560px' }}>
          <ChannelTable q={byChannel} />
        </Card>
        <Card className="db-narrow" title={T.rank} sub={T.rankSub} style={{ flex: '2 1 360px' }}>
          <MerchantRank q={byMerchant} />
        </Card>
      </section>

      <Card
        title={T.report}
        sub={T.reportSub}
        tools={
          <>
            {can(P.systemConfig) && <RecalcButton />}
            <Segmented aria-label={T.dimLabel} value={dim} onChange={(v) => patch({ dim: v === 'day' ? '' : v })} options={(['day', 'merchant', 'channel', 'pay_type'] as Dim[]).map((d) => ({ value: d, label: T.dims[d] }))} />
          </>
        }
      >
        <ReportTable q={report} dim={dim} />
      </Card>
    </div>
  );
}

type Q = ReturnType<typeof useGet<Report>>;

function ReportBars({ q }: { q: Q }) {
  if (q.isError) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  if (!q.data) return <Skeleton height={200} />;
  const rows = q.data.rows.filter((r) => moneyToNumber(r.paid_amount) > 0);
  if (rows.length === 0) return <Empty>{T.noData}</Empty>;
  return (
    <div className="an-bars">
      {rows.map((r, i) => (
        <div key={r.key} className="an-bar">
          <div className="an-bar-row">
            <span>
              {r.label || r.name} <small>{formatCount(r.paid_count)} 笔</small>
            </span>
            <span className="an-bar-val">
              {formatMoney(r.paid_amount)} · {formatRate(r.share)}
            </span>
          </div>
          <div className="an-bar-track" role="progressbar" aria-label={r.label || r.name} aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.round(Number(r.share))}>
            <i style={{ width: `${Math.min(100, Number(r.share) || 0)}%`, background: `var(--chart-${(i % 6) + 1})` }} />
          </div>
        </div>
      ))}
    </div>
  );
}

function MerchantRank({ q }: { q: Q }) {
  const { can } = useSession();
  if (q.isError) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  if (!q.data) return <Skeleton height={200} />;
  const rows = q.data.rows.filter((r) => moneyToNumber(r.paid_amount) > 0).slice(0, 8);
  if (rows.length === 0) return <Empty>{T.noData}</Empty>;
  const max = Math.max(...rows.map((r) => moneyToNumber(r.paid_amount)), 1);
  return (
    <div className="an-bars">
      {rows.map((r, i) => {
        const w = (moneyToNumber(r.paid_amount) / max) * 100;
        return (
          <div key={r.key} className="an-bar">
            <div className="an-bar-row">
              <span className="an-rank">{i + 1}</span>
              <span>{can(P.merchantView) ? <MerchantLink id={r.id} name={r.label} /> : `${r.id} ${r.label}`}</span>
              <span className="an-bar-val">{formatMoney(r.paid_amount)}</span>
            </div>
            <div className="an-bar-track an-bar-track--thin" aria-hidden="true">
              <i style={{ width: `${w}%`, opacity: 1 - i * 0.08 }} />
            </div>
          </div>
        );
      })}
    </div>
  );
}

function ChannelTable({ q }: { q: Q }) {
  const { can } = useSession();
  const cols: Column<ReportRow>[] = [
    { key: 'label', title: T.cols.channel, render: (r) => (can(P.channelView) ? <TextLink to={`/channels/${r.id}`}>{`#${r.id} ${r.label}`}</TextLink> : `#${r.id} ${r.label}`) },
    { key: 'order_count', title: T.cols.orders, align: 'right', render: (r) => formatCount(r.order_count) },
    { key: 'paid_count', title: T.cols.paidCount, align: 'right', render: (r) => formatCount(r.paid_count) },
    { key: 'rate', title: T.cols.rate, align: 'right', render: (r) => (r.order_count ? formatRate(r.success_rate) : '-') },
    { key: 'amount', title: T.cols.amount, align: 'right', render: (r) => <span className="pa-money">{formatMoney(r.paid_amount)}</span> },
    { key: 'profit', title: T.cols.profit, align: 'right', render: (r) => formatMoney(r.profit) },
  ];
  return <Table columns={cols} rows={q.data?.rows} rowKey="key" loading={q.isPending} error={q.isError ? q.error : null} onRetry={() => void q.refetch()} empty={T.noData} skeletonRows={4} caption={T.channels} />;
}

function ReportTable({ q, dim }: { q: Q; dim: Dim }) {
  const { can } = useSession();
  const keyCol: Column<ReportRow> = {
    key: 'label',
    title: T.cols[dim],
    render: (r) => {
      if (r.key === '__total') return <b>{T.total}</b>;
      if (dim === 'day') return <span className="pa-num">{r.label}</span>;
      if (dim === 'merchant') return can(P.merchantView) ? <MerchantLink id={r.id} name={r.label} /> : `${r.id} ${r.label}`;
      if (dim === 'channel') return `#${r.id} ${r.label}`;
      return r.label || r.name;
    },
  };
  const num = (k: keyof Metrics | 'net_amount' | 'share', money: boolean): Column<ReportRow> => ({
    key: k,
    title: T.cols[k === 'order_count' ? 'orders' : k === 'paid_count' ? 'paidCount' : k === 'paid_amount' ? 'amount' : k === 'refund_amount' ? 'refund' : k === 'net_amount' ? 'net' : k === 'share' ? 'share' : 'profit'],
    align: 'right',
    render: (r) => {
      const v = r[k as keyof ReportRow] as string | number;
      if (k === 'share') return r.key === '__total' ? '-' : formatRate(String(v));
      return money ? formatMoney(v) : formatCount(v);
    },
  });
  const cols: Column<ReportRow>[] = [
    keyCol,
    num('order_count', false),
    num('paid_count', false),
    { key: 'rate', title: T.cols.rate, align: 'right', render: (r) => (r.order_count ? formatRate(r.success_rate) : '-') },
    num('paid_amount', true),
    num('refund_amount', true),
    num('net_amount', true),
    num('profit', true),
    num('share', false),
  ];
  const data = q.data;
  const rows: ReportRow[] | undefined = data
    ? data.rows.length
      ? [
          ...(dim === 'day' ? [...data.rows].reverse() : data.rows),
          {
            ...data.total,
            key: '__total',
            id: 0,
            name: '',
            label: T.total,
            share: '',
            net_amount: (Math.round((moneyToNumber(data.total.paid_amount) - moneyToNumber(data.total.refund_amount)) * 100) / 100).toFixed(2),
          },
        ]
      : []
    : undefined;
  return <Table columns={cols} rows={rows} rowKey="key" loading={q.isPending} fetching={q.isFetching} error={q.isError ? q.error : null} onRetry={() => void q.refetch()} empty={T.noData} maxHeight={520} caption={T.report} />;
}

function RecalcButton() {
  const api = useApi();
  const invalidate = useInvalidate();
  const open = async () => {
    const yesterday = new Date();
    yesterday.setDate(yesterday.getDate() - 1);
    const r = await formDialog<{ day: string; rows: number }>({
      title: T.recalcTitle,
      description: T.recalcDesc,
      submitText: T.recalcSubmit,
      fields: [
        {
          name: 'day',
          label: T.recalcDay,
          required: true,
          value: formatDate(yesterday),
          help: T.recalcDayHelp,
          validate: (v) => (typeof v === 'string' && /^\d{4}-\d{2}-\d{2}$/.test(v.trim()) ? undefined : T.recalcBadDay),
        },
      ],
      onSubmit: (v) => api.post<{ day: string; rows: number }>('/stats/recalc', { day: v.day }),
    });
    if (r) {
      toast.success(T.recalcDone(r.day, r.rows));
      invalidate('/stats', '/dashboard');
    }
  };
  return (
    <Button size="sm" icon="refresh" onClick={() => void open()}>
      {T.recalc}
    </Button>
  );
}
