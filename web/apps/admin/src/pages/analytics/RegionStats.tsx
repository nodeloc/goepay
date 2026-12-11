import { Alert, Card, ErrorState, StatCard, Table, formatCount, formatMoney, formatRate, moneyToNumber, usePageMeta, useSession, type Column } from '@goepay/ui';
import { ExportButton, MerchantLink } from '../../components/Bits';
import { P } from '../../lib/perms';
import { useGet } from '../../lib/query';
import type { Metrics } from '../../lib/types';
import { Bars, CommitInput, QueryBox, StatHead, lastDays, useUrlState } from './shared';

/** 地区数据统计：按买家下单 IP 的归属省份汇总（GET /stats/region）。 */
const T = {
  title: '地区数据统计',
  merchant: '商户号',
  export: '导出报表',
  amount: '成交额(元)',
  paid: '成功订单',
  regions: '覆盖省份',
  unknown: '未知地区占比',
  unknownFoot: '无法识别归属地或升级前的订单',
  regionFoot: '有成交的省级地区数',
  merchantFoot: (id: string) => `仅商户 ${id}`,
  allMerchants: '全部商户',
  bars: '成交额分布',
  barsSub: '区间内各省份成功交易额与占比（前 12 名）',
  table: '地区明细',
  tableSub: '成交净额 = 成交金额 − 退款金额；下单数在每日汇总后补齐，当天的数字可能偏小',
  note: '省份取自买家下单时的 IP 归属地（离线 ip2region 数据库）；未配置数据库、内网 IP 或境外 IP 计入「未知」。',
  noData: '区间内暂无交易',
  total: '合计',
  cols: {
    name: '省份',
    orders: '下单数',
    paid: '成功笔数',
    rate: '成功率',
    amount: '成交金额',
    refund: '退款金额',
    net: '成交净额',
    profit: '平台利润',
    share: '占比',
  },
};

interface RegionRow extends Metrics {
  province: number;
  name: string;
  share: string;
  net_amount: string;
}

interface RegionReport {
  from: string;
  to: string;
  total: Metrics;
  rows: RegionRow[];
}

export default function RegionStats() {
  usePageMeta({ title: T.title });
  const { can } = useSession();
  const def = lastDays(7);
  const [p, patch] = useUrlState({ from: def.from, to: def.to, merchant_id: '' });
  const q = useGet<RegionReport>('/stats/region', p);
  const data = q.data;
  const paid = data?.rows.filter((r) => moneyToNumber(r.paid_amount) > 0) ?? [];
  const unknown = data?.rows.find((r) => r.province === 0);

  const cols: Column<RegionRow>[] = [
    { key: 'name', title: T.cols.name, render: (r) => (r.province === -1 ? <b>{T.total}</b> : r.name) },
    { key: 'order_count', title: T.cols.orders, align: 'right', render: (r) => formatCount(r.order_count) },
    { key: 'paid_count', title: T.cols.paid, align: 'right', render: (r) => formatCount(r.paid_count) },
    { key: 'rate', title: T.cols.rate, align: 'right', render: (r) => (r.order_count ? formatRate(r.success_rate) : '-') },
    { key: 'paid_amount', title: T.cols.amount, align: 'right', render: (r) => <span className="pa-money">{formatMoney(r.paid_amount)}</span> },
    { key: 'refund_amount', title: T.cols.refund, align: 'right', render: (r) => formatMoney(r.refund_amount) },
    { key: 'net_amount', title: T.cols.net, align: 'right', render: (r) => formatMoney(r.net_amount) },
    { key: 'profit', title: T.cols.profit, align: 'right', render: (r) => formatMoney(r.profit) },
    { key: 'share', title: T.cols.share, align: 'right', render: (r) => (r.province === -1 ? '-' : formatRate(r.share)) },
  ];
  const rows: RegionRow[] | undefined = data
    ? data.rows.length
      ? [
          ...data.rows,
          {
            ...data.total,
            province: -1,
            name: T.total,
            share: '',
            net_amount: ((Math.round(moneyToNumber(data.total.paid_amount) * 100) - Math.round(moneyToNumber(data.total.refund_amount) * 100)) / 100).toFixed(2),
          },
        ]
      : []
    : undefined;

  return (
    <div className="gp-stack an-page">
      <StatHead
        title={T.title}
        range={{ from: p.from, to: p.to }}
        onRange={(r) => patch(r)}
        actions={<ExportButton path="/stats/region/export" params={p} label={T.export} size="md" />}
      >
        <CommitInput label={T.merchant} numeric value={p.merchant_id} onCommit={(v) => patch({ merchant_id: v })} />
      </StatHead>

      <Alert tone="info">{T.note}</Alert>

      {q.isError ? (
        <ErrorState error={q.error} onRetry={() => void q.refetch()} />
      ) : (
        <section className="gp-stat-grid" aria-label={T.title}>
          <StatCard
            label={T.amount}
            loading={!data}
            value={formatMoney(data?.total.paid_amount)}
            foot={p.merchant_id ? (can(P.merchantView) ? <MerchantLink id={Number(p.merchant_id)} /> : T.merchantFoot(p.merchant_id)) : T.allMerchants}
          />
          <StatCard label={T.paid} loading={!data} value={formatCount(data?.total.paid_count)} foot={`${data?.from ?? ''} 至 ${data?.to ?? ''}`} />
          <StatCard label={T.regions} loading={!data} value={formatCount(paid.filter((r) => r.province !== 0).length)} foot={T.regionFoot} />
          <StatCard label={T.unknown} loading={!data} value={unknown ? formatRate(unknown.share) : formatRate('0')} foot={T.unknownFoot} />
        </section>
      )}

      <section className="db-row">
        <Card className="db-narrow" title={T.bars} sub={T.barsSub} style={{ flex: '1 1 360px' }}>
          <QueryBox q={q} height={240}>
            {() => (
              <Bars
                label={T.bars}
                empty={T.noData}
                items={paid.slice(0, 12).map((r) => ({
                  key: String(r.province),
                  label: r.name,
                  sub: `${formatCount(r.paid_count)} 笔`,
                  value: `${formatMoney(r.paid_amount)} · ${formatRate(r.share)}`,
                  pct: Number(r.share) || 0,
                }))}
              />
            )}
          </QueryBox>
        </Card>
        <Card className="db-wide" title={T.table} sub={T.tableSub} style={{ flex: '2 1 560px' }}>
          <Table columns={cols} rows={rows} rowKey="province" loading={q.isPending} fetching={q.isFetching} error={q.isError ? q.error : null} onRetry={() => void q.refetch()} empty={T.noData} maxHeight={560} caption={T.table} />
        </Card>
      </section>
    </div>
  );
}
