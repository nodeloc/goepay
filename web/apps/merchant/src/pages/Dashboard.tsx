import {
  Alert,
  Button,
  ButtonLink,
  Card,
  Delta,
  DonutChart,
  Empty,
  ErrorState,
  Icon,
  IconButton,
  LineChart,
  Modal,
  Money,
  PayMethod,
  Segmented,
  Skeleton,
  StatCard,
  StatGrid,
  Table,
  TextLink,
  TwoLine,
  formatCompact,
  formatCount,
  formatDay,
  formatMoney,
  formatRate,
  formatRelative,
  formatTime,
  moneyToNumber,
  type Column,
  type IconName,
} from '@goepay/ui';
import { useState, type ReactNode } from 'react';
import { Link } from 'react-router';
import { OrderStatus } from '../components/OrderStatus';
import { isZeroAmount } from '../lib/format';
import { useGet } from '../lib/query';
import type { Announcement, Order, Overview } from '../types';

const T = {
  banned: '账号已被停用，暂时无法收款与结算。如有疑问请联系平台。',
  review: '账号正在等待平台审核。审核期间可以查看概览、完善账户资料与安全设置、提交实名认证；收款、结算、API 接入等其它功能在审核通过后开放。',
  balance: '账户余额',
  settle: '申请结算',
  records: '资金明细',
  pendingSettle: (n: number, v: string) => `${n} 笔结算待打款，合计 ${v}`,
  todayPaid: '今日成交金额',
  todayOrders: '今日成交笔数',
  todayRefund: '今日退款',
  week: '近 7 日成交金额',
  yesterday: '昨日',
  vsYesterday: '较昨日',
  ordersOf: (paid: string, all: string) => `成交 ${paid} 笔 / 下单 ${all} 笔`,
  successRate: '成功率',
  refundCount: (n: string) => `${n} 笔`,
  merchantAmount: '商户实收',
  trend: '交易趋势',
  trendSub: (d: number) => `最近 ${d} 日的成交金额与商户实收，单位：元`,
  range: '统计区间',
  d7: '近 7 日',
  d30: '近 30 日',
  refresh: '刷新',
  seriesPaid: '成交金额',
  seriesMerchant: '商户实收',
  trendTitle: (d: number) => `近 ${d} 日交易趋势`,
  payTypes: '支付方式占比',
  payTypesSub: (d: number) => `最近 ${d} 日各支付方式的成交金额`,
  payTypesTitle: '各支付方式成交金额占比',
  payTypesEmpty: '该区间内还没有成交订单',
  centerLabel: '成交金额',
  todo: '待办事项',
  todoEmpty: '没有需要处理的事项',
  go: '去处理',
  goSet: '去设置',
  goView: '去查看',
  tComplaints: (n: number) => `${n} 条交易投诉待处理`,
  tNotify: (n: number) => `近 7 天有 ${n} 笔订单的异步通知投递失败并已放弃`,
  tDomains: (n: number) => `${n} 个授权域名正在等待审核`,
  tSettle: (n: number, v: string) => `${n} 笔结算待打款，合计 ${v}`,
  tPassword: '尚未设置登录密码，退款、查看密钥等敏感操作不可用',
  tSettleAccount: '尚未填写结算账户，无法结算',
  tEmail: '尚未绑定邮箱，无法通过邮箱找回密码',
  tTotp: '尚未开启二次验证，建议开启以保护账户安全',
  announcements: '平台公告',
  annEmpty: '暂无公告',
  annAll: '全部公告',
  quick: '快捷入口',
  qOrders: '订单管理',
  qSettle: '结算管理',
  qKeys: '密钥信息',
  qPaycode: '收款码',
  qTest: '测试支付',
  qDocs: '开发文档',
  recent: '最近订单',
  allOrders: '全部订单',
  recentEmpty: '还没有订单',
  colNo: '平台订单号',
  colOutNo: '商户订单号',
  colName: '商品名称',
  colAmount: '订单金额',
  colMethod: '支付方式',
  colCreated: '创建时间',
  colStatus: '状态',
  updated: (t: string) => `数据更新于 ${t}`,
  close: '关闭',
};

type Days = 7 | 30;

/** 概览：余额、今日/昨日、趋势、支付方式占比、待办、公告、最近订单（GET /overview）。 */
export default function Dashboard() {
  const [days, setDays] = useState<Days>(7);
  const q = useGet<Overview>('/overview', { days });
  // 切换区间时沿用上一份数据的余额、今日等（它们与区间无关），避免整页闪烁
  const base = useGet<Overview>('/overview', { days: 7 }, { enabled: days !== 7 });
  const o = q.data ?? (days !== 7 ? base.data : undefined);
  const [annOpen, setAnnOpen] = useState(false);

  if (!o) {
    if (q.isError) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
    return <DashboardSkeleton />;
  }

  const todayNum = moneyToNumber(o.today.paid_amount);
  const yNum = moneyToNumber(o.yesterday.paid_amount);
  const delta = yNum > 0 ? ((todayNum - yNum) / yNum) * 100 : null;

  const trend = q.data?.trend ?? [];
  const payTypes = q.data?.pay_types ?? [];
  const totalPaid = trend.reduce((s, d) => s + moneyToNumber(d.paid_amount), 0);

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
      render: (r) => (
        <span className="mc-ellipsis" title={r.name}>
          {r.name || '-'}
        </span>
      ),
    },
    { key: 'amount', title: T.colAmount, align: 'right', render: (r) => <Money value={r.amount} accent /> },
    { key: 'pay_type', title: T.colMethod, render: (r) => (r.pay_type ? <PayMethod name={r.pay_type} showName={r.pay_type_name} /> : '-') },
    { key: 'created_at', title: T.colCreated, render: (r) => formatTime(r.created_at) },
    { key: 'status', title: T.colStatus, render: (r) => <OrderStatus order={r} /> },
  ];

  return (
    <>
      {o.status === 0 && <Alert tone="danger">{T.banned}</Alert>}
      {(o.status === 2 || o.todo.pending_review) && <Alert tone="warning">{T.review}</Alert>}

      <StatGrid>
        <StatCard label={T.balance} value={formatMoney(o.balance)} icon="wallet" foot={o.todo.settle_pending_count > 0 ? T.pendingSettle(o.todo.settle_pending_count, formatMoney(o.todo.settle_pending_amount)) : undefined}>
          <div className="mc-form-actions" style={{ marginTop: 8 }}>
            <ButtonLink to="/settlements" size="sm" variant="primary">
              {T.settle}
            </ButtonLink>
            <ButtonLink to="/balance-records" size="sm">
              {T.records}
            </ButtonLink>
          </div>
        </StatCard>
        <StatCard
          label={T.todayPaid}
          value={formatMoney(o.today.paid_amount)}
          icon="coin"
          foot={
            <>
              {T.yesterday} <b>{formatMoney(o.yesterday.paid_amount)}</b>
              {delta !== null && (
                <>
                  {' · '}
                  {T.vsYesterday} <Delta value={`${delta >= 0 ? '+' : ''}${delta.toFixed(1)}%`} dir={delta >= 0 ? 'up' : 'down'} />
                </>
              )}
            </>
          }
        />
        <StatCard
          label={T.todayOrders}
          value={formatCount(o.today.paid_count)}
          icon="order"
          foot={
            <>
              {T.ordersOf(formatCount(o.today.paid_count), formatCount(o.today.order_count))} · {T.successRate} <b>{formatRate(o.today.success_rate)}</b>
            </>
          }
        />
        <StatCard
          label={T.week}
          value={formatMoney(o.last_7_days.paid_amount)}
          icon="chart"
          foot={
            <>
              {T.merchantAmount} <b>{formatMoney(o.last_7_days.merchant_amount)}</b>
              {!isZeroAmount(o.today.refund_amount) && (
                <>
                  {' · '}
                  {T.todayRefund} <b>{formatMoney(o.today.refund_amount)}</b>
                </>
              )}
            </>
          }
        />
      </StatGrid>

      <section className="gp-split" style={{ alignItems: 'stretch' }}>
        <Card
          style={{ flex: '2 1 520px' }}
          title={T.trend}
          sub={T.trendSub(days)}
          tools={
            <>
              <Segmented<Days>
                aria-label={T.range}
                value={days}
                onChange={setDays}
                options={[
                  { value: 7, label: T.d7 },
                  { value: 30, label: T.d30 },
                ]}
              />
              <IconButton icon="refresh" variant="ghost" size="sm" label={T.refresh} onClick={() => void q.refetch()} />
            </>
          }
        >
          {q.data ? (
            <LineChart
              title={T.trendTitle(days)}
              labels={trend.map((d) => formatDay(`${d.day}T00:00:00`))}
              series={[
                { name: T.seriesPaid, data: trend.map((d) => moneyToNumber(d.paid_amount)), area: true },
                { name: T.seriesMerchant, data: trend.map((d) => moneyToNumber(d.merchant_amount)), dashed: true },
              ]}
              valueFormat={(n) => formatMoney(n)}
              yFormat={axisMoney}
              maxXLabels={days === 7 ? 7 : 8}
            />
          ) : (
            <Skeleton height={240} />
          )}
        </Card>
        <Card style={{ flex: '1 1 300px' }} title={T.payTypes} sub={T.payTypesSub(days)}>
          {!q.data ? (
            <Skeleton height={240} />
          ) : payTypes.length === 0 ? (
            <Empty>{T.payTypesEmpty}</Empty>
          ) : (
            <DonutChart
              title={T.payTypesTitle}
              data={payTypes.map((p) => ({ name: p.show_name || p.name, value: moneyToNumber(p.paid_amount) }))}
              centerValue={formatMoney(totalPaid.toFixed(2))}
              centerLabel={T.centerLabel}
              valueFormat={(n) => formatMoney(n)}
            />
          )}
        </Card>
      </section>

      <section className="mc-grid-3">
        <Card title={T.todo}>
          <TodoList todo={o.todo} />
        </Card>
        <Card
          title={T.announcements}
          tools={
            o.announcements.length > 0 ? (
              <Button size="sm" variant="text" onClick={() => setAnnOpen(true)}>
                {T.annAll}
              </Button>
            ) : undefined
          }
        >
          {o.announcements.length === 0 ? <Empty>{T.annEmpty}</Empty> : <AnnouncementList items={o.announcements.slice(0, 3)} clamp />}
        </Card>
        <Card title={T.quick}>
          <div className="pa-quick-grid">
            <QuickLink to="/orders" icon="order" tone="blue" label={T.qOrders} />
            <QuickLink to="/settlements" icon="settle" tone="green" label={T.qSettle} />
            <QuickLink to="/developer/keys" icon="key" tone="amber" label={T.qKeys} />
            <QuickLink to="/tools/qrcode" icon="qrcode" tone="blue" label={T.qPaycode} />
            <QuickLink to="/tools/test-pay" icon="bolt" tone="green" label={T.qTest} />
            <QuickLink to="/developer/docs" icon="book" tone="red" label={T.qDocs} />
          </div>
        </Card>
      </section>

      <Card title={T.recent} sub={T.updated(formatRelative(o.generated_at))} tools={<TextLink to="/orders">{T.allOrders}</TextLink>}>
        <Table caption={T.recent} columns={columns} rows={o.recent_orders} rowKey="trade_no" empty={T.recentEmpty} />
      </Card>

      <Modal open={annOpen} onClose={() => setAnnOpen(false)} title={T.announcements} width={560} footer={<Button onClick={() => setAnnOpen(false)}>{T.close}</Button>}>
        {annOpen && <AllAnnouncements fallback={o.announcements} />}
      </Modal>
    </>
  );
}

/**
 * 趋势图纵轴刻度：金额很小（不足 1 元）时刻度步长可能是 0.005，按两位小数显示会出现重复刻度，
 * 这时保留到三位有效小数；其余沿用紧凑格式（万 / 亿）。
 */
function axisMoney(n: number): string {
  const abs = Math.abs(n);
  if (abs > 0 && abs < 1) return String(Math.round(n * 1000) / 1000);
  return formatCompact(n);
}

function DashboardSkeleton() {
  return (
    <>
      <StatGrid>
        {[0, 1, 2, 3].map((i) => (
          <StatCard key={i} label={<Skeleton width={80} />} value="" loading />
        ))}
      </StatGrid>
      <Card>
        <Skeleton height={240} />
      </Card>
      <Card>
        <Skeleton height={160} />
      </Card>
    </>
  );
}

function QuickLink({ to, icon, tone, label }: { to: string; icon: IconName; tone: 'blue' | 'green' | 'amber' | 'red'; label: string }) {
  return (
    <Link className={`pa-quick pa-quick--${tone}`} to={to}>
      <Icon name={icon} />
      {label}
    </Link>
  );
}

interface TodoItem {
  key: string;
  tone: 'danger' | 'warning' | 'info';
  icon: IconName;
  text: string;
  to: string;
  action: string;
}

function TodoList({ todo }: { todo: Overview['todo'] }) {
  const items: TodoItem[] = [];
  if (todo.complaints_pending > 0) items.push({ key: 'complaints', tone: 'danger', icon: 'complaint', text: T.tComplaints(todo.complaints_pending), to: '/complaints?status=0', action: T.go });
  if (todo.need_password) items.push({ key: 'password', tone: 'danger', icon: 'lock', text: T.tPassword, to: '/account/security', action: T.goSet });
  if (todo.notify_abandoned > 0) items.push({ key: 'notify', tone: 'warning', icon: 'send', text: T.tNotify(todo.notify_abandoned), to: '/notify-tasks?status=2', action: T.goView });
  if (todo.need_settle_account) items.push({ key: 'settle-account', tone: 'warning', icon: 'settle', text: T.tSettleAccount, to: '/account/profile', action: T.goSet });
  if (todo.settle_pending_count > 0) items.push({ key: 'settle', tone: 'info', icon: 'clock', text: T.tSettle(todo.settle_pending_count, formatMoney(todo.settle_pending_amount)), to: '/settlements?status=0', action: T.goView });
  if (todo.domains_pending > 0) items.push({ key: 'domains', tone: 'info', icon: 'globe', text: T.tDomains(todo.domains_pending), to: '/developer/domains', action: T.goView });
  if (todo.need_email) items.push({ key: 'email', tone: 'info', icon: 'mail', text: T.tEmail, to: '/account/security', action: T.goSet });
  if (todo.totp_disabled) items.push({ key: 'totp', tone: 'info', icon: 'shield', text: T.tTotp, to: '/account/security', action: T.goSet });
  if (items.length === 0) return <Empty>{T.todoEmpty}</Empty>;
  return (
    <ul className="mc-todo">
      {items.map((it) => (
        <li key={it.key}>
          <Icon name={it.icon} className={`mc-tone-${it.tone}`} />
          <span>{it.text}</span>
          <Link className="pa-link" to={it.to}>
            {it.action}
          </Link>
        </li>
      ))}
    </ul>
  );
}

/** 公告颜色只接受十六进制色值，其余忽略（后端给的是管理员填写的任意字符串）。 */
function annColor(color: string): string | undefined {
  return /^#[0-9a-fA-F]{3,8}$/.test(color) ? color : undefined;
}

function AnnouncementList({ items, clamp }: { items: Announcement[]; clamp?: boolean }): ReactNode {
  return (
    <ul className="mc-ann">
      {items.map((a) => (
        <li key={a.id} style={{ borderLeftColor: annColor(a.color) }}>
          <p className={clamp ? 'mc-clamp' : undefined}>{a.content}</p>
          <time dateTime={a.created_at}>{formatTime(a.created_at)}</time>
        </li>
      ))}
    </ul>
  );
}

function AllAnnouncements({ fallback }: { fallback: Announcement[] }) {
  const q = useGet<{ items: Announcement[] }>('/announcements');
  if (q.isError) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  return <AnnouncementList items={q.data?.items ?? fallback} />;
}
