import {
  BarChart,
  ButtonLink,
  Card,
  Delta,
  DonutChart,
  Empty,
  ErrorState,
  GaugeChart,
  Icon,
  IconButton,
  Legend,
  LineChart,
  Money,
  PageHeader,
  PayMethod,
  Segmented,
  Skeleton,
  Sparkline,
  StatCard,
  StatusBadge,
  Table,
  Tag,
  TextLink,
  formatCount,
  formatDay,
  formatCompact,
  formatMoney,
  formatRate,
  formatTime,
  moneyToNumber,
  useSession,
  type Column,
  type IconName,
} from '@goepay/ui';
import { useState } from 'react';
import { Link } from 'react-router';
import { MerchantLink, OrderLink } from '../components/Bits';
import { merchantText } from '../lib/options';
import { P } from '../lib/perms';
import { useGet } from '../lib/query';
import type { Dashboard as DashboardData, RecentOrder, SystemInfo, Trend } from '../lib/types';
import { roleName, type AdminSession } from '../session';
import './dashboard/dashboard.css';

/** 文案（对应 design/admin/Main.dc.html）。 */
const T = {
  overview: '今日概览',
  todayAmount: '今日交易额(元)',
  todayOrders: '今日订单',
  successRate: '支付成功率',
  todaySettle: '今日结算(元)',
  vsYesterday: '较昨日',
  paidCount: (paid: string, y: string) => (
    <>
      已支付 <b>{paid}</b> 笔 · 昨日 {y} 笔
    </>
  ),
  pendingSettle: (amount: string, n: string) => (
    <>
      待结算 <b>{amount}</b> · {n} 笔
    </>
  ),
  income: '支付方式收入统计',
  incomeHelp: '按支付方式统计已支付订单的成交金额（按支付日期汇总）',
  incomeSub: (r: string) => `${r}各支付方式的成功交易额，单位：元`,
  range: '时间范围',
  rangeLabel: { '1': '今日', '7': '近7日', '30': '近30日' } as Record<string, string>,
  total: '总计',
  refresh: '刷新',
  share: '今日交易统计',
  shareSub: '各支付方式的交易额占比',
  shareCenter: '今日交易额',
  noTrade: '今日暂无成交',
  quick: '快捷操作',
  todo: { complaints: '未处理投诉', merchants: '待审核商户', settlements: '待处理结算', transfers: '处理中代付' },
  links: { orders: '订单管理', merchants: '商户管理', channels: '支付通道', complaints: '投诉处理' },
  profit: '支付方式手续费利润',
  profitSub: '近7日，已扣除通道成本，单位：元',
  rate: '支付成功率',
  rateSub: '今日已支付 ÷ 已创建，低于 80% 告警',
  rateLabel: (p: string, o: string) => `${p} / ${o} 笔`,
  paid: '已支付',
  unpaid: '未支付',
  refunded: '今日退款',
  recent: '最新订单',
  recentSub: '最近 6 笔，点击订单号查看详情',
  allOrders: '全部订单',
  cols: { trade: '系统订单号', merchant: '商户', name: '商品名称', amount: '金额', type: '支付方式', created: '创建时间', status: '状态' },
  closed: '已关闭',
  server: '服务器信息',
  version: 'GoePay 版本',
  goVersion: 'Go 版本',
  pg: 'PostgreSQL',
  redis: 'Redis',
  serverTime: '服务器时间',
  latency: (ms: number) => `正常 · ${ms} ms`,
  down: '连接异常',
  healthOk: '系统运行正常',
  healthBad: '系统需要关注',
  uptime: (s: string) => `已运行 ${s}`,
  migrations: (n: number) => (n > 0 ? `${n} 个数据库迁移待执行` : '数据库迁移已全部执行'),
  jobsFailed: (n: number, total: number) => (n > 0 ? `${n} 个定时任务最近一次运行失败` : `定时任务 ${total} 个，运行正常`),
  details: '查看详情',
  welcome: '欢迎使用 GoePay 管理后台',
  welcomeSub: (name: string, role: string) => `${name}（${role}），你的账号没有查看仪表盘的权限，请从左侧菜单进入有权限的功能。`,
};

const SERIES_COLORS = ['chart-1', 'chart-2', 'chart-3', 'chart-4', 'chart-5', 'chart-6'];

/** 金额刻度：¥ + 紧凑数字（1.2万）。配合 yMinTop=MONEY_MIN_TOP，刻度步长不会小于 0.01 元，避免出现重复刻度。 */
const moneyTick = (n: number) => `¥${formatCompact(n)}`;
const MONEY_MIN_TOP = 0.04;

/** 带符号的百分比字符串 → Delta；空串（昨日为 0 无法比较）显示「-」。 */
function change(v: string | undefined, upIsGood = true) {
  if (!v) return <span>-</span>;
  const n = Number(v);
  const s = `${n > 0 ? '+' : ''}${formatRate(v.replace(/^\+/, ''))}`;
  const up = n >= 0;
  return <Delta value={s} dir={up === upIsGood ? 'up' : 'down'} />;
}

function uptime(sec: number): string {
  const d = Math.floor(sec / 86400);
  const h = Math.floor((sec % 86400) / 3600);
  const m = Math.floor((sec % 3600) / 60);
  if (d > 0) return `${d} 天 ${h} 小时`;
  if (h > 0) return `${h} 小时 ${m} 分`;
  return `${m} 分钟`;
}

export default function Dashboard() {
  const { can, session } = useSession<AdminSession>();
  if (!can(P.dashboard)) {
    return <PageHeader title={T.welcome} sub={T.welcomeSub(session?.user?.username ?? '-', roleName(session))} />;
  }
  return <DashboardView />;
}

function DashboardView() {
  const { can } = useSession();
  const q = useGet<DashboardData>('/dashboard', undefined, { refetchInterval: 60_000 });
  const d = q.data;

  if (q.isError && !d) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;

  const days = d?.trend.total ?? [];
  const loading = !d;
  const pending = d?.pending_settle;

  return (
    <>
      <section className="db-kpis" aria-label={T.overview}>
        <StatCard
          label={T.todayAmount}
          icon="coin"
          loading={loading}
          value={formatMoney(d?.today.paid_amount)}
          foot={
            <>
              {T.vsYesterday} {change(d?.amount_change)}
            </>
          }
        >
          <Sparkline data={days.map((x) => moneyToNumber(x.paid_amount))} color="chart-1" />
        </StatCard>
        <StatCard label={T.todayOrders} icon="order" loading={loading} value={formatCount(d?.today.order_count)} foot={T.paidCount(formatCount(d?.today.paid_count ?? 0), formatCount(d?.yesterday.order_count ?? 0))}>
          <Sparkline data={days.map((x) => x.order_count)} color="chart-6" />
        </StatCard>
        <StatCard
          label={T.successRate}
          icon="check-circle"
          loading={loading}
          value={d && d.today.order_count > 0 ? formatRate(d.today.success_rate) : '-'}
          foot={
            <>
              {T.vsYesterday} {change(d?.rate_change)}
            </>
          }
        >
          <Sparkline data={days.map((x) => Number(x.success_rate) || 0)} color="chart-2" />
        </StatCard>
        <StatCard label={T.todaySettle} icon="wallet" loading={loading} value={formatMoney(d?.settled_today.amount)} foot={T.pendingSettle(formatMoney(pending?.amount), formatCount(pending?.count ?? 0))}>
          <Sparkline data={[]} />
        </StatCard>
      </section>

      <section className="db-row">
        <IncomeCard dashboard={d} onRefresh={() => void q.refetch()} refreshing={q.isFetching} />
        <ShareCard dashboard={d} onRefresh={() => void q.refetch()} refreshing={q.isFetching} />
      </section>

      <section className="db-grid3">
        <QuickCard dashboard={d} />
        <ProfitCard trend={d?.trend} />
        <RateCard dashboard={d} />
      </section>

      <section className="db-row">
        <RecentCard dashboard={d} />
        <div className="db-side">{can(P.systemConfig) && <ServerCards />}</div>
      </section>
    </>
  );
}

// ---------- 收入折线 ----------

function IncomeCard({ dashboard, onRefresh, refreshing }: { dashboard?: DashboardData; onRefresh: () => void; refreshing: boolean }) {
  const [range, setRange] = useState<'1' | '7' | '30'>('7');
  const other = useGet<Trend>(range === '7' ? null : '/dashboard/trend', { days: range });
  const trend = range === '7' ? dashboard?.trend : other.data;
  const labels = (trend?.days ?? []).map((x) => formatDay(`${x}T00:00:00`));
  const series = (trend?.series ?? []).map((s, i) => ({ name: s.show_name || s.name, data: s.paid_amount.map(moneyToNumber), color: SERIES_COLORS[i % SERIES_COLORS.length] }));
  // 只有一种支付方式时，总计与该序列完全重合，不再画；多种时画成底层的灰色虚线，不遮挡各支付方式
  const total = { name: T.total, data: (trend?.total ?? []).map((x) => moneyToNumber(x.paid_amount)), color: 'ink-muted', dashed: true };
  const lines = series.length >= 2 ? [...series, total] : series.map((s) => ({ ...s, area: true }));
  const refresh = () => {
    onRefresh();
    if (range !== '7') void other.refetch();
  };
  const error = range === '7' ? null : other.error;
  return (
    <Card
      className="db-wide"
      title={
        <span className="db-title-help">
          {T.income}
          <span title={T.incomeHelp} aria-label={T.incomeHelp} role="img">
            <Icon name="help" />
          </span>
        </span>
      }
      sub={T.incomeSub(T.rangeLabel[range])}
      tools={
        <>
          <Segmented
            aria-label={T.range}
            value={range}
            onChange={setRange}
            options={[
              { value: '1', label: T.rangeLabel['1'] },
              { value: '7', label: T.rangeLabel['7'] },
              { value: '30', label: T.rangeLabel['30'] },
            ]}
          />
          <IconButton icon="refresh" label={T.refresh} variant="ghost" size="sm" onClick={refresh} disabled={refreshing || other.isFetching} />
        </>
      }
    >
      {error ? (
        <ErrorState error={error} onRetry={() => void other.refetch()} />
      ) : !trend ? (
        <Skeleton height={280} />
      ) : range === '1' ? (
        <BarChart title={`${T.income}（${T.rangeLabel[range]}）`} labels={labels} series={series} height={280} yFormat={moneyTick} yMinTop={MONEY_MIN_TOP} valueFormat={(n) => formatMoney(n)} />
      ) : (
        <LineChart title={`${T.income}（${T.rangeLabel[range]}）`} labels={labels} series={lines} height={280} yFormat={moneyTick} yMinTop={MONEY_MIN_TOP} valueFormat={(n) => formatMoney(n)} maxXLabels={range === '30' ? 10 : 7} />
      )}
    </Card>
  );
}

// ---------- 今日占比 ----------

function ShareCard({ dashboard, onRefresh, refreshing }: { dashboard?: DashboardData; onRefresh: () => void; refreshing: boolean }) {
  const rows = (dashboard?.pay_types ?? []).filter((r) => moneyToNumber(r.paid_amount) > 0);
  const amount = dashboard?.today.paid_amount;
  const center = moneyToNumber(amount) >= 10000 ? formatMoney(amount, { digits: 0 }) : formatMoney(amount);
  return (
    <Card className="db-narrow" title={T.share} sub={T.shareSub} tools={<IconButton icon="refresh" label={T.refresh} variant="ghost" size="sm" onClick={onRefresh} disabled={refreshing} />}>
      {!dashboard ? (
        <Skeleton height={300} />
      ) : rows.length === 0 ? (
        <Empty>{T.noTrade}</Empty>
      ) : (
        <DonutChart
          title={T.share}
          centerValue={center}
          centerLabel={T.shareCenter}
          valueFormat={(n) => formatMoney(n)}
          data={rows.map((r, i) => ({ name: r.label || r.name, value: moneyToNumber(r.paid_amount), color: SERIES_COLORS[i % SERIES_COLORS.length] }))}
        />
      )}
    </Card>
  );
}

// ---------- 快捷操作 ----------

function QuickCard({ dashboard }: { dashboard?: DashboardData }) {
  const { can } = useSession();
  const todo = dashboard?.todo;
  const items: { key: keyof typeof T.todo; to: string; perm: string; tone?: string }[] = [
    { key: 'complaints', to: '/complaints?status=0', perm: P.complaintView, tone: 'db-danger' },
    { key: 'merchants', to: '/merchants?status=2', perm: P.merchantView, tone: 'db-warning' },
    { key: 'settlements', to: '/settlements?status=0', perm: P.settleView, tone: 'db-warning' },
    { key: 'transfers', to: '/transfers?status=0', perm: P.transferView },
  ];
  const links: { key: keyof typeof T.links; to: string; perm: string; icon: IconName; tone: string }[] = [
    { key: 'orders', to: '/orders', perm: P.orderView, icon: 'order', tone: 'blue' },
    { key: 'merchants', to: '/merchants', perm: P.merchantView, icon: 'merchant', tone: 'green' },
    { key: 'channels', to: '/channels', perm: P.channelView, icon: 'api', tone: 'amber' },
    { key: 'complaints', to: '/complaints', perm: P.complaintView, icon: 'complaint', tone: 'red' },
  ];
  return (
    <Card title={T.quick}>
      <div className="db-todo">
        {items.map((it) => {
          const n = todo?.[it.key];
          const body = (
            <>
              <b className={n ? it.tone : undefined}>{n === undefined ? '-' : formatCount(n)}</b>
              <small>{T.todo[it.key]}</small>
            </>
          );
          return can(it.perm) ? (
            <Link key={it.key} to={it.to}>
              {body}
            </Link>
          ) : (
            <span key={it.key} className="db-todo-item">
              {body}
            </span>
          );
        })}
      </div>
      <div className="pa-quick-grid db-quick">
        {links
          .filter((l) => can(l.perm))
          .map((l) => (
            <Link key={l.key} to={l.to} className={`pa-quick pa-quick--${l.tone}`}>
              <Icon name={l.icon} />
              {T.links[l.key]}
            </Link>
          ))}
      </div>
    </Card>
  );
}

// ---------- 手续费利润 ----------

function ProfitCard({ trend }: { trend?: Trend }) {
  const labels = (trend?.days ?? []).map((x) => formatDay(`${x}T00:00:00`));
  const series = (trend?.series ?? []).map((s, i) => ({ name: s.show_name || s.name, data: s.profit.map(moneyToNumber), color: SERIES_COLORS[i % SERIES_COLORS.length] }));
  return (
    <Card title={T.profit} sub={T.profitSub}>
      {!trend ? (
        <Skeleton height={200} />
      ) : series.length === 0 ? (
        <Empty />
      ) : (
        <>
          <Legend align="left" items={series.map((s) => ({ name: s.name, color: s.color }))} />
          <BarChart title={T.profit} labels={labels} series={series} legend={false} valueFormat={(n) => formatMoney(n)} yFormat={moneyTick} yMinTop={MONEY_MIN_TOP} />
        </>
      )}
    </Card>
  );
}

// ---------- 成功率 ----------

function RateCard({ dashboard }: { dashboard?: DashboardData }) {
  const t = dashboard?.today;
  const value = t && t.order_count > 0 ? Number(t.success_rate) / 100 : null;
  return (
    <Card title={T.rate} sub={T.rateSub}>
      {!t ? (
        <Skeleton height={180} />
      ) : (
        <>
          <GaugeChart title={T.rate} value={value} warnBelow={0.8} marks={[0.6, 0.8]} label={T.rateLabel(formatCount(t.paid_count), formatCount(t.order_count))} />
          <div className="db-gauge-stats">
            <div>
              <b className="ad-success-text">{formatCount(t.paid_count)}</b>
              <span>{T.paid}</span>
            </div>
            <div>
              <b>{formatCount(Math.max(0, t.order_count - t.paid_count))}</b>
              <span>{T.unpaid}</span>
            </div>
            <div>
              <b className={t.refund_count ? 'ad-danger-text' : undefined}>{formatCount(t.refund_count)}</b>
              <span>{T.refunded}</span>
            </div>
          </div>
        </>
      )}
    </Card>
  );
}

// ---------- 最新订单 ----------

function RecentCard({ dashboard }: { dashboard?: DashboardData }) {
  const { can } = useSession();
  const cols: Column<RecentOrder>[] = [
    { key: 'trade_no', title: T.cols.trade, render: (r) => (can(P.orderView) ? <OrderLink tradeNo={r.trade_no} /> : <span className="pa-mono">{r.trade_no}</span>) },
    { key: 'merchant', title: T.cols.merchant, render: (r) => <span className="db-ellipsis" title={merchantText(r.merchant_id, r.merchant_name)}>{can(P.merchantView) ? <MerchantLink id={r.merchant_id} name={r.merchant_name} /> : merchantText(r.merchant_id, r.merchant_name)}</span> },
    { key: 'name', title: T.cols.name, render: (r) => <span className="db-ellipsis" title={r.name}>{r.name || '-'}</span> },
    { key: 'amount', title: T.cols.amount, align: 'right', render: (r) => <Money value={r.amount} /> },
    { key: 'type', title: T.cols.type, render: (r) => <PayMethod name={r.pay_type_name} showName={r.pay_type_show_name} /> },
    { key: 'created', title: T.cols.created, render: (r) => <span className="pa-num">{formatTime(r.created_at).slice(0, 16)}</span> },
    { key: 'status', title: T.cols.status, render: (r) => (r.closed ? <Tag tone="neutral">{T.closed}</Tag> : <StatusBadge kind="order" value={r.status} />) },
  ];
  return (
    <Card
      className="db-table"
      title={T.recent}
      sub={T.recentSub}
      tools={
        can(P.orderView) ? (
          <ButtonLink to="/orders" size="sm" variant="text">
            {T.allOrders}
          </ButtonLink>
        ) : undefined
      }
    >
      <Table columns={cols} rows={dashboard?.recent_orders.slice(0, 6)} rowKey="trade_no" loading={!dashboard} skeletonRows={6} caption={T.recent} />
    </Card>
  );
}

// ---------- 服务器信息 ----------

function ServerCards() {
  const q = useGet<SystemInfo>('/system/info', undefined, { refetchInterval: 60_000 });
  const s = q.data;
  const db = (ok: boolean | undefined, ms: number | undefined) => (ok === undefined ? '-' : ok ? T.latency(ms ?? 0) : T.down);
  const tiles: { icon: IconName; cls: string; value: string; label: string; mono?: boolean }[] = s
    ? [
        { icon: 'code', cls: 'db-info-ic1', value: `${s.version} · ${s.go_version.replace(/^go/, 'Go ')}`, label: T.version, mono: true },
        { icon: 'db', cls: 'db-info-ic2', value: db(s.postgres.ok, s.postgres.latency_ms), label: T.pg },
        { icon: 'server', cls: 'db-info-ic3', value: db(s.redis.ok, s.redis.latency_ms), label: T.redis },
        { icon: 'clock', cls: 'db-info-ic4', value: formatTime(s.server_time).slice(0, 16), label: T.serverTime, mono: true },
      ]
    : [];
  const healthy = s ? s.healthy && s.migrations.pending === 0 && s.jobs_failed === 0 : true;
  return (
    <>
      <Card title={T.server}>
        {q.isError && !s ? (
          <ErrorState error={q.error} onRetry={() => void q.refetch()} />
        ) : !s ? (
          <Skeleton height={120} />
        ) : (
          <div className="db-info">
            {tiles.map((t) => (
              <div key={t.label} className="pa-info" title={t.value}>
                <span className={t.cls}>
                  <Icon name={t.icon} />
                </span>
                <div style={{ minWidth: 0 }}>
                  <div className={`pa-info-value${t.mono ? ' pa-num' : ''}`}>{t.value}</div>
                  <div className="pa-info-label">{t.label}</div>
                </div>
              </div>
            ))}
          </div>
        )}
      </Card>
      {s && (
        <Card>
          <div className={`db-health ${healthy ? 'db-health--ok' : 'db-health--bad'}`}>
            <span className="db-health-ring" aria-hidden="true">
              <Icon name={healthy ? 'check' : 'warning'} />
            </span>
            <div className="db-health-body">
              <p className="db-health-title">{healthy ? T.healthOk : T.healthBad}</p>
              <p>
                {T.uptime(uptime(s.uptime_seconds))} · {s.os_arch}
              </p>
              <p>{T.migrations(s.migrations.pending)}</p>
              <p>{T.jobsFailed(s.jobs_failed, s.jobs_total)}</p>
              <div>
                <TextLink to="/system-info">{T.details}</TextLink>
              </div>
            </div>
          </div>
        </Card>
      )}
    </>
  );
}

