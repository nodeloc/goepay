import { Alert, Card, DateRangePicker, IconButton, ProgressBar, StatCard, StatGrid, Table, formatCount, formatMoney, formatRate, moneyToNumber, usePageMeta, type Column } from '@goepay/ui';
import { useGet } from '../../lib/query';
import { today, useStatRange, type MerchantMetrics } from './shared';

/** 地区数据统计（GET /stats/region）：本商户订单按买家 IP 归属省份汇总。 */
const T = {
  title: '地区数据统计',
  refresh: '刷新',
  note: '省份按买家下单时的 IP 归属地统计；无法识别的 IP（内网、境外等）计入「未知」。',
  paid: '成交金额(元)',
  count: '成交笔数',
  regions: '覆盖省份',
  regionsFoot: '有成交的省级地区数',
  top: '成交最多',
  empty: '区间内暂无交易',
  total: '合计',
  cols: { name: '省份', share: '成交占比', orders: '下单数', paid: '成交笔数', rate: '成功率', amount: '成交金额', merchant: '商户实收', refund: '退款金额', net: '成交净额' },
};

interface RegionRow extends MerchantMetrics {
  province: number;
  name: string;
  share: string;
}

interface RegionReport {
  from: string;
  to: string;
  total: MerchantMetrics;
  items: RegionRow[];
}

export default function StatsRegion() {
  usePageMeta({ title: T.title });
  const [range, setRange] = useStatRange();
  const q = useGet<RegionReport>('/stats/region', { ...range });
  const d = q.data;
  const t = d?.total;
  const known = d?.items.filter((r) => r.province !== 0 && moneyToNumber(r.paid_amount) > 0) ?? [];

  const cols: Column<RegionRow>[] = [
    { key: 'name', title: T.cols.name, render: (r) => (r.province === -1 ? <b>{T.total}</b> : r.name) },
    {
      key: 'share',
      title: T.cols.share,
      render: (r) =>
        r.province === -1 ? (
          '-'
        ) : (
          <span className="gp-row-actions" style={{ minWidth: 160 }}>
            <span style={{ flex: 1 }}>
              <ProgressBar value={Math.min(1, (Number(r.share) || 0) / 100)} label={`${r.name} ${formatRate(r.share)}`} />
            </span>
            <span className="pa-num">{formatRate(r.share)}</span>
          </span>
        ),
    },
    { key: 'order_count', title: T.cols.orders, align: 'right', render: (r) => formatCount(r.order_count) },
    { key: 'paid_count', title: T.cols.paid, align: 'right', render: (r) => formatCount(r.paid_count) },
    { key: 'rate', title: T.cols.rate, align: 'right', render: (r) => (r.order_count ? formatRate(r.success_rate) : '-') },
    { key: 'paid_amount', title: T.cols.amount, align: 'right', render: (r) => <span className="pa-money">{formatMoney(r.paid_amount)}</span> },
    { key: 'merchant_amount', title: T.cols.merchant, align: 'right', render: (r) => formatMoney(r.merchant_amount) },
    { key: 'refund_amount', title: T.cols.refund, align: 'right', render: (r) => formatMoney(r.refund_amount) },
    { key: 'net_amount', title: T.cols.net, align: 'right', render: (r) => formatMoney(r.net_amount) },
  ];
  const rows = d ? (d.items.length ? [...d.items, { ...d.total, province: -1, name: T.total, share: '' }] : []) : undefined;

  return (
    <div className="gp-stack">
      <Card
        title={T.title}
        tools={
          <>
            <DateRangePicker value={range} max={today()} onChange={(r) => r.from && r.to && setRange(r)} />
            <IconButton icon="refresh" variant="ghost" size="sm" label={T.refresh} onClick={() => void q.refetch()} />
          </>
        }
      >
        <StatGrid>
          <StatCard label={T.paid} loading={!t} value={formatMoney(t?.paid_amount)} foot={d ? `${d.from} 至 ${d.to}` : null} />
          <StatCard label={T.count} loading={!t} value={formatCount(t?.paid_count)} />
          <StatCard label={T.regions} loading={!d} value={formatCount(known.length)} foot={T.regionsFoot} />
          <StatCard label={T.top} loading={!d} value={known[0]?.name ?? '-'} foot={known[0] ? `${formatMoney(known[0].paid_amount)} · ${formatRate(known[0].share)}` : null} />
        </StatGrid>
      </Card>
      <Alert tone="info">{T.note}</Alert>
      <Card>
        <Table columns={cols} rows={rows} rowKey="province" loading={q.isPending} fetching={q.isFetching} error={q.isError ? q.error : null} onRetry={() => void q.refetch()} empty={T.empty} maxHeight={640} caption={T.title} />
      </Card>
    </div>
  );
}
