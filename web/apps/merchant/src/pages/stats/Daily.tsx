import {
  Button,
  Card,
  DateRangePicker,
  ErrorState,
  IconButton,
  LineChart,
  Skeleton,
  StatCard,
  StatGrid,
  Table,
  errorMessage,
  formatCount,
  formatDay,
  formatMoney,
  formatRate,
  moneyToNumber,
  toast,
  useApi,
  usePageMeta,
  type Column,
} from '@goepay/ui';
import { useState } from 'react';
import { downloadFile } from '../../lib/download';
import { useGet } from '../../lib/query';
import { axisMoney, today, useStatRange, type MerchantMetrics } from './shared';

/** 每日交易统计（GET /stats/daily）：每天的下单、成交、退款与商户实收，可导出 CSV。 */
const T = {
  title: '每日交易统计',
  range: '统计区间',
  refresh: '刷新',
  export: '导出',
  exported: '导出文件已开始下载',
  paid: '成交金额(元)',
  merchant: '商户实收(元)',
  count: '成交笔数',
  refund: '退款金额(元)',
  countFoot: (all: string, rate: string) => `下单 ${all} 笔，成功率 ${rate}`,
  refundFoot: (n: string) => `${n} 笔`,
  netFoot: (v: string) => `成交净额 ${v}`,
  trend: '每日趋势',
  trendSub: '成交金额与商户实收，单位：元',
  seriesPaid: '成交金额',
  seriesMerchant: '商户实收',
  table: '每日明细',
  tableSub: '成交净额 = 成交金额 − 退款金额；下单数在每日汇总后补齐，当天的数字可能偏小',
  total: '合计',
  empty: '区间内暂无交易',
  cols: { day: '日期', orders: '下单数', paid: '成交笔数', rate: '成功率', amount: '成交金额', merchant: '商户实收', refund: '退款金额', net: '成交净额' },
};

interface DailyRow extends MerchantMetrics {
  day: string;
}

interface Daily {
  from: string;
  to: string;
  total: MerchantMetrics;
  items: DailyRow[];
}

const TOTAL = '__total';

export default function StatsDaily() {
  usePageMeta({ title: T.title });
  const api = useApi();
  const [range, setRange] = useStatRange();
  const q = useGet<Daily>('/stats/daily', { ...range });
  const [busy, setBusy] = useState(false);
  const d = q.data;
  const t = d?.total;

  const onExport = async () => {
    if (busy) return;
    setBusy(true);
    try {
      await downloadFile(api, '/stats/daily/export', { ...range }, 'stats-daily.csv');
      toast.success(T.exported);
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  const cols: Column<DailyRow>[] = [
    { key: 'day', title: T.cols.day, render: (r) => (r.day === TOTAL ? <b>{T.total}</b> : <span className="pa-num">{r.day}</span>) },
    { key: 'order_count', title: T.cols.orders, align: 'right', render: (r) => formatCount(r.order_count) },
    { key: 'paid_count', title: T.cols.paid, align: 'right', render: (r) => formatCount(r.paid_count) },
    { key: 'rate', title: T.cols.rate, align: 'right', render: (r) => (r.order_count ? formatRate(r.success_rate) : '-') },
    { key: 'paid_amount', title: T.cols.amount, align: 'right', render: (r) => <span className="pa-money">{formatMoney(r.paid_amount)}</span> },
    { key: 'merchant_amount', title: T.cols.merchant, align: 'right', render: (r) => formatMoney(r.merchant_amount) },
    { key: 'refund_amount', title: T.cols.refund, align: 'right', render: (r) => formatMoney(r.refund_amount) },
    { key: 'net_amount', title: T.cols.net, align: 'right', render: (r) => formatMoney(r.net_amount) },
  ];
  // 最新的日期在上，末行合计
  const rows = d ? (d.items.some((r) => r.paid_count || r.order_count || r.refund_count) ? [...[...d.items].reverse(), { ...d.total, day: TOTAL }] : []) : undefined;

  return (
    <div className="gp-stack">
      <Card
        title={T.title}
        tools={
          <>
            <DateRangePicker value={range} max={today()} onChange={(r) => r.from && r.to && setRange(r)} />
            <Button size="sm" variant="success" icon="export" loading={busy} onClick={() => void onExport()}>
              {T.export}
            </Button>
            <IconButton icon="refresh" variant="ghost" size="sm" label={T.refresh} onClick={() => void q.refetch()} />
          </>
        }
      >
        {q.isError ? (
          <ErrorState error={q.error} onRetry={() => void q.refetch()} />
        ) : (
          <StatGrid>
            <StatCard label={T.paid} loading={!t} value={formatMoney(t?.paid_amount)} foot={t ? T.netFoot(formatMoney(t.net_amount)) : null} />
            <StatCard label={T.merchant} loading={!t} value={formatMoney(t?.merchant_amount)} foot={d ? `${d.from} 至 ${d.to}` : null} />
            <StatCard label={T.count} loading={!t} value={formatCount(t?.paid_count)} foot={t ? T.countFoot(formatCount(t.order_count), t.order_count ? formatRate(t.success_rate) : '-') : null} />
            <StatCard label={T.refund} loading={!t} value={formatMoney(t?.refund_amount)} foot={t ? T.refundFoot(formatCount(t.refund_count)) : null} />
          </StatGrid>
        )}
      </Card>

      <Card title={T.trend} sub={T.trendSub}>
        {q.isError ? (
          <ErrorState error={q.error} onRetry={() => void q.refetch()} />
        ) : !d ? (
          <Skeleton height={240} />
        ) : (
          <LineChart
            title={T.trend}
            labels={d.items.map((r) => formatDay(`${r.day}T00:00:00`))}
            series={[
              { name: T.seriesPaid, data: d.items.map((r) => moneyToNumber(r.paid_amount)), area: true },
              { name: T.seriesMerchant, data: d.items.map((r) => moneyToNumber(r.merchant_amount)), dashed: true },
            ]}
            valueFormat={(n) => formatMoney(n)}
            yFormat={axisMoney}
            maxXLabels={8}
          />
        )}
      </Card>

      <Card title={T.table} sub={T.tableSub}>
        <Table columns={cols} rows={rows} rowKey="day" loading={q.isPending} fetching={q.isFetching} error={q.isError ? q.error : null} onRetry={() => void q.refetch()} empty={T.empty} maxHeight={560} caption={T.table} />
      </Card>
    </div>
  );
}
