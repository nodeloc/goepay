import { BarChart, Card, Empty, ErrorState, Select, StatCard, Table, TextLink, formatCount, formatDay, formatMoney, formatRate, usePageMeta, useSession, type Column } from '@goepay/ui';
import { MerchantLink } from '../../components/Bits';
import { channelOptions } from '../../lib/options';
import { P } from '../../lib/perms';
import { useDict, useGet } from '../../lib/query';
import { Bars, CommitInput, QueryBox, StatHead, lastDays, useUrlState } from './shared';

/** 投诉统计：按投诉时间汇总（GET /stats/complaints，跨度不超过 366 天）。 */
const T = {
  title: '投诉统计',
  merchant: '商户号',
  channel: '通道',
  allChannels: '全部通道',
  count: '投诉数',
  amount: '涉及金额(元)',
  pending: '待处理',
  done: '已完结',
  countFoot: (f: string, t: string) => `${f} 至 ${t}`,
  amountFoot: '投诉单记录的涉及金额合计',
  pendingFoot: (n: number) => `另有处理中 ${formatCount(n)} 单`,
  doneFoot: '已完结占比',
  daily: '每日投诉',
  dailySub: '按投诉创建日期，按处理状态堆叠',
  kinds: '投诉类型',
  kindsSub: '各投诉类型的数量与占比',
  channels: '通道投诉',
  channelsSub: '各支付通道的投诉数与处理情况',
  merchants: '投诉商户排行',
  merchantsSub: '投诉数前 20 名商户',
  noData: '区间内没有投诉',
  cols: { channel: '通道', merchant: '商户', count: '投诉数', amount: '涉及金额', pending: '待处理', processing: '处理中', done: '已完结', share: '占比', act: '操作' },
  list: '查看投诉',
  stack: { pending: '待处理', processing: '处理中', done: '已完结' },
};

interface ComplaintSums {
  count: number;
  amount: string;
  pending_count: number;
  processing_count: number;
  done_count: number;
}

interface ComplaintItem extends ComplaintSums {
  id: number;
  key: string;
  label: string;
  share: string;
}

interface ComplaintReport {
  from: string;
  to: string;
  total: ComplaintSums;
  days: ComplaintItem[];
  channels: ComplaintItem[];
  merchants: ComplaintItem[];
  kinds: ComplaintItem[];
}

const day = (s: string) => formatDay(`${s}T00:00:00`);

export default function ComplaintStats() {
  usePageMeta({ title: T.title });
  const dict = useDict();
  const { can } = useSession();
  const def = lastDays(30);
  const [p, patch] = useUrlState({ from: def.from, to: def.to, merchant_id: '', channel_id: '' });
  const q = useGet<ComplaintReport>('/stats/complaints', p);
  const d = q.data;
  const t = d?.total;

  const listLink = (extra: Record<string, string>) => `/complaints?${new URLSearchParams({ from: p.from, to: p.to, ...extra }).toString()}`;
  const num = (k: keyof ComplaintSums, title: string): Column<ComplaintItem> => ({ key: k, title, align: 'right', render: (r) => (k === 'amount' ? formatMoney(r.amount) : formatCount(r[k])) });
  const tail: Column<ComplaintItem>[] = [num('count', T.cols.count), num('amount', T.cols.amount), num('pending_count', T.cols.pending), num('processing_count', T.cols.processing), num('done_count', T.cols.done), { key: 'share', title: T.cols.share, align: 'right', render: (r) => formatRate(r.share) }];
  const channelCols: Column<ComplaintItem>[] = [
    { key: 'label', title: T.cols.channel, render: (r) => (r.id ? `#${r.id} ${r.label}` : r.label) },
    ...tail,
    { key: 'act', title: T.cols.act, render: (r) => (can(P.complaintView) && r.id ? <TextLink to={listLink({ channel_id: String(r.id) })}>{T.list}</TextLink> : null) },
  ];
  const merchantCols: Column<ComplaintItem>[] = [
    { key: 'label', title: T.cols.merchant, render: (r) => (r.id && can(P.merchantView) ? <MerchantLink id={r.id} name={r.label} /> : r.label) },
    ...tail,
    { key: 'act', title: T.cols.act, render: (r) => (can(P.complaintView) && r.id ? <TextLink to={listLink({ merchant_id: String(r.id) })}>{T.list}</TextLink> : null) },
  ];

  return (
    <div className="gp-stack an-page">
      <StatHead title={T.title} range={{ from: p.from, to: p.to }} onRange={(r) => patch(r)}>
        <Select className="an-filter" aria-label={T.channel} value={p.channel_id} options={channelOptions(dict, T.allChannels)} onChange={(v) => patch({ channel_id: v })} />
        <CommitInput label={T.merchant} numeric value={p.merchant_id} onCommit={(v) => patch({ merchant_id: v })} />
      </StatHead>

      {q.isError ? (
        <ErrorState error={q.error} onRetry={() => void q.refetch()} />
      ) : (
        <section className="gp-stat-grid" aria-label={T.title}>
          <StatCard label={T.count} loading={!t} value={formatCount(t?.count)} foot={d ? T.countFoot(d.from, d.to) : null} />
          <StatCard label={T.amount} loading={!t} value={formatMoney(t?.amount)} foot={T.amountFoot} />
          <StatCard label={T.pending} tone={t && t.pending_count ? 'warning' : undefined} loading={!t} value={formatCount(t?.pending_count)} foot={t ? T.pendingFoot(t.processing_count) : null} />
          <StatCard label={T.done} loading={!t} value={formatCount(t?.done_count)} foot={t && t.count ? `${T.doneFoot} ${formatRate(((t.done_count / t.count) * 100).toFixed(2))}` : T.doneFoot} />
        </section>
      )}

      <section className="db-row">
        <Card className="db-wide" title={T.daily} sub={T.dailySub} style={{ flex: '2 1 560px' }}>
          <QueryBox q={q} height={240}>
            {(r) =>
              r.total.count === 0 ? (
                <Empty>{T.noData}</Empty>
              ) : (
                <BarChart
                  title={T.daily}
                  stacked
                  legend="left"
                  labels={r.days.map((x) => day(x.key))}
                  series={[
                    { name: T.stack.done, data: r.days.map((x) => x.done_count), color: 'chart-2' },
                    { name: T.stack.processing, data: r.days.map((x) => x.processing_count), color: 'chart-1' },
                    { name: T.stack.pending, data: r.days.map((x) => x.pending_count), color: 'chart-4' },
                  ]}
                />
              )
            }
          </QueryBox>
        </Card>
        <Card className="db-narrow" title={T.kinds} sub={T.kindsSub} style={{ flex: '1 1 320px' }}>
          <QueryBox q={q} height={240}>
            {(r) => (
              <Bars
                label={T.kinds}
                empty={T.noData}
                items={r.kinds.map((k) => ({ key: k.key || '_', label: k.label, sub: `${formatCount(k.count)} 单`, value: formatRate(k.share), pct: Number(k.share) || 0 }))}
              />
            )}
          </QueryBox>
        </Card>
      </section>

      <Card title={T.channels} sub={T.channelsSub}>
        <Table columns={channelCols} rows={d?.channels} rowKey="key" loading={q.isPending} fetching={q.isFetching} error={q.isError ? q.error : null} onRetry={() => void q.refetch()} empty={T.noData} skeletonRows={4} caption={T.channels} />
      </Card>
      <Card title={T.merchants} sub={T.merchantsSub}>
        <Table columns={merchantCols} rows={d?.merchants} rowKey="key" loading={q.isPending} fetching={q.isFetching} error={q.isError ? q.error : null} onRetry={() => void q.refetch()} empty={T.noData} skeletonRows={4} caption={T.merchants} />
      </Card>
    </div>
  );
}
