import {
  Avatar,
  BarChart,
  Button,
  ButtonLink,
  Can,
  Card,
  CopyButton,
  Delta,
  Descriptions,
  Dropdown,
  IconButton,
  IconLink,
  Money,
  Pagination,
  PayMethod,
  StatCard,
  StatGrid,
  StatusBadge,
  Table,
  Tabs,
  Tag,
  TextLink,
  confirm,
  formatCount,
  formatDate,
  formatDay,
  formatMoney,
  formatRate,
  formatTime,
  maskEmail,
  maskName,
  maskPhone,
  moneyToNumber,
  statusLabel,
  toast,
  errorMessage,
  useApi,
  useList,
  usePageMeta,
  useSession,
  type Column,
  type MenuEntry,
} from '@goepay/ui';
import { useParams } from 'react-router';
import './merchants.css';
import { Masked, BalanceBiz } from '../../components/Bits';
import { formDialog } from '../../components/FormDialog';
import { Async, Columns } from '../../components/Layout';
import { P } from '../../lib/perms';
import { useGet, useInvalidate } from '../../lib/query';
import type { AuditLog, BalanceRecord, Group, GroupRule, MerchantDetail as Detail, MerchantDomain, PagedExtra, RecentOrder, Settlement } from '../../lib/types';
import { useIsSuper } from '../../session';
import { actionLabel } from './labels';
import { GrowthCard, IdentitiesCard, SubChannelsCard } from './MerchantExt';
import { OT, useMerchantOps } from './ops';

const T = {
  title: '商户详情',
  crumbs: ['商户管理', '商户列表', '商户详情'],
  back: '返回商户列表',
  registered: '注册于',
  lastLogin: '最近登录',
  never: '从未登录',
  edit: '编辑',
  more: '更多操作',
  balance: '可用余额(元)',
  pending: (n: number, a: string) => (
    <>
      待结算 <b>{formatCount(n)}</b> 笔 · <b>{formatMoney(a)}</b>
    </>
  ),
  today: '今日交易(元)',
  todayFoot: (n: number) => (
    <>
      成功 <b>{formatCount(n)}</b> 笔，较昨日{' '}
    </>
  ),
  month: '本月交易(元)',
  vsLastMonth: '较上月 ',
  total: '累计交易(元)',
  totalFoot: (n: number) => (
    <>
      共 <b>{formatCount(n)}</b> 笔成功交易
    </>
  ),
  rules: '通道与费率',
  rulesSub: '按所属用户组的支付规则选路；分成比例 = 商户实收 / 订单金额',
  editRules: '编辑分组规则',
  payType: '支付方式',
  ruleMode: '规则',
  channel: '使用通道',
  rate: '分成比例',
  channelRate: '通道默认',
  rollPrefix: '轮询：',
  recentOrders: '最近订单',
  allOrders: '全部订单',
  tradeNo: '系统订单号',
  goods: '商品名称',
  amount: '金额',
  status: '状态',
  created: '创建时间',
  recentSettle: '最近结算',
  allSettle: '全部结算',
  settleId: '结算单',
  settleAmount: '结算金额',
  fee: '手续费',
  account: '到账账户',
  balanceRecords: '最近资金流水',
  allRecords: '全部流水',
  bizType: '类型',
  change: '变动金额',
  after: '变动后余额',
  remark: '备注',
  time: '时间',
  logs: '登录与操作日志',
  logsTabs: '日志类型',
  loginLogs: '登录日志',
  allLogs: '全部操作',
  action: '动作',
  ip: 'IP',
  detail: '详情',
  trend: '近7日交易额',
  trendSub: '成功金额，单位：元',
  api: '接口信息',
  apiSub: '重置密钥后旧密钥立即失效',
  mid: '商户 ID',
  key: '商户密钥',
  noKey: '未设置',
  resetKey: '重置密钥',
  keyType: '签名方式',
  publicKey: 'RSA 公钥',
  pkSet: '已配置',
  pkUnset: '未配置',
  setPk: '设置公钥',
  keyLogin: '密钥登录',
  payCode: '收款码地址',
  settle: '结算账户',
  settleType: '结算方式',
  settleName: '收款人',
  settleAccount: '收款账号',
  settleStatus: '结算权限',
  security: '账户与安全',
  email: '邮箱',
  phone: '手机号',
  qq: 'QQ',
  password: '登录密码',
  hasPwd: '已设置',
  noPwd: '未设置',
  totp: '二次验证',
  totpOn: '已开启',
  totpOff: '未开启',
  sessions: '在线会话',
  sessionsN: (n: number) => `${n} 个`,
  settings: '商户设置',
  payStatus: '收款权限',
  refund: 'API 退款',
  transfer: '代付',
  feeMode: '手续费承担',
  limit: '单笔限额',
  limitDefault: '沿用系统 / 通道设置',
  noLimit: '不限',
  group: '用户组',
  parent: '上级商户',
  domains: '授权域名',
  addDomain: '添加域名',
  domainLabel: '域名',
  domainHelp: '如 shop.example.com；管理员添加的域名直接通过',
  domainAdded: '域名已添加',
  delDomain: '删除',
  delDomainTitle: (d: string) => `删除授权域名 ${d}？`,
  delDomainContent: '删除后该域名发起的支付请求将不再被视为已授权。',
  domainDeleted: '域名已删除',
  noDomain: '暂无授权域名',
  on: '开启',
  off: '关闭',
  yes: '是',
  no: '否',
};

export default function MerchantDetail() {
  const { id = '' } = useParams();
  usePageMeta({ title: `${T.title} ${id}`, crumbs: T.crumbs });
  const q = useGet<Detail>(`/merchants/${id}`);
  return <Async query={q}>{(d) => <View d={d} />}</Async>;
}

function headName(d: Detail): string {
  const m = d.merchant;
  return m.site_url?.replace(/^https?:\/\//, '').replace(/\/.*$/, '') || (m.email ? maskEmail(m.email) : m.phone ? maskPhone(m.phone) : `商户 ${m.id}`);
}

function View({ d }: { d: Detail }) {
  const m = d.merchant;
  const { can } = useSession();
  const isSuper = useIsSuper();
  const ops = useMerchantOps();
  const canEdit = can(P.merchantEdit);
  const canSecurity = can(P.merchantSecurity);
  const stats = d.stats;
  const sessionCount = d.session_count ?? 0;

  const moreItems: MenuEntry[] = [];
  if (canSecurity) {
    moreItems.push(
      { key: 'pwd', label: OT.resetPwd, icon: 'lock', onSelect: () => void ops.resetPassword(m) },
      { key: 'key', label: OT.resetKey, icon: 'key', onSelect: () => void ops.resetKey(m) },
      { key: 'pk', label: OT.publicKey, icon: 'code', onSelect: () => void ops.setPublicKey(m) },
      { key: 'totp', label: OT.resetTotp, icon: 'x-circle', danger: true, disabled: !m.totp_enabled, onSelect: () => void ops.resetTotp(m) },
    );
  }
  if (canEdit) {
    if (moreItems.length > 0) moreItems.push({ type: 'separator', key: 's1' });
    moreItems.push(
      { key: 'unlock', label: OT.unlock, icon: 'shield', onSelect: () => void ops.unlock(m) },
      { key: 'kick', label: OT.kick, icon: 'logout', onSelect: () => void ops.kick(m) },
      { type: 'separator', key: 's2' },
      m.pay_status === 1 ? { key: 'payoff', label: OT.payOff, icon: 'minus', onSelect: () => void ops.setPay(m, false) } : { key: 'payon', label: OT.payOn, icon: 'plus', onSelect: () => void ops.setPay(m, true) },
    );
  }

  const name = headName(d);
  return (
    <>
      <div className="pa-card ad-head">
        <IconLink to="/merchants" icon="chevron-left" label={T.back} />
        <Avatar name={name} size="lg" />
        <div className="ad-head-main">
          <div className="ad-head-title">
            <h1>{name}</h1>
            <span className="pa-mono ad-muted">#{m.id}</span>
            <Tag tone={m.group_id === 0 ? 'neutral' : 'info'} plain>
              {m.group_name}
            </Tag>
            <StatusBadge kind="merchant" value={m.status} />
            {m.pay_status === 0 && <StatusBadge kind="merchantPay" value={0} />}
          </div>
          <span className="ad-head-sub">
            {[m.email && maskEmail(m.email) !== name ? maskEmail(m.email) : null, m.phone && maskPhone(m.phone) !== name ? maskPhone(m.phone) : null, `${T.registered} ${formatDate(m.created_at)}`, `${T.lastLogin} ${m.last_login_at ? formatTime(m.last_login_at) : T.never}`].filter(Boolean).join(' · ')}
          </span>
        </div>
        <div className="ad-head-actions">
          {isSuper && m.status === 1 && (
            <Button icon="login" onClick={() => void ops.impersonate(m)}>
              {OT.impersonate}
            </Button>
          )}
          <Can perm={P.merchantEdit}>
            <ButtonLink to={`/merchants/${m.id}/edit`} icon="edit">
              {T.edit}
            </ButtonLink>
          </Can>
          <Can perm={P.merchantBalance}>
            <Button icon="wallet" onClick={() => void ops.adjustBalance(m)}>
              {OT.balance}
            </Button>
          </Can>
          {moreItems.length > 0 && <Dropdown items={moreItems} align="end" aria-label={T.more} trigger={(p) => <Button {...p} iconRight="chevron-down">{T.more}</Button>} />}
          {canEdit && m.status === 2 && (
            <Button variant="primary" icon="check" onClick={() => void ops.approve(m)}>
              {OT.approve}
            </Button>
          )}
          {canEdit && m.status !== 0 && (
            <Button variant="danger" icon="lock" onClick={() => void ops.ban(m)}>
              {OT.ban}
            </Button>
          )}
          {canEdit && m.status === 0 && (
            <Button variant="primary" icon="undo" onClick={() => void ops.unban(m)}>
              {OT.unban}
            </Button>
          )}
        </div>
      </div>

      <StatGrid>
        <StatCard label={T.balance} value={formatMoney(m.balance)} tone={moneyToNumber(m.balance) < 0 ? 'danger' : undefined} foot={T.pending(d.pending_settle.count, d.pending_settle.amount)} />
        <StatCard
          label={T.today}
          value={formatMoney(stats.today.paid_amount)}
          foot={
            <>
              {T.todayFoot(stats.today.paid_count)}
              <ChangeDelta cur={stats.today.paid_amount} prev={stats.yesterday.paid_amount} />
            </>
          }
        />
        <StatCard
          label={T.month}
          value={formatMoney(stats.month.paid_amount)}
          foot={
            <>
              {T.vsLastMonth}
              <ChangeDelta cur={stats.month.paid_amount} prev={stats.last_month.paid_amount} />
            </>
          }
        />
        <StatCard label={T.total} value={formatMoney(stats.total.paid_amount)} foot={T.totalFoot(stats.total.paid_count)} />
      </StatGrid>

      <Columns
        main={
          <>
            <RulesCard groupId={m.group_id} />
            <RecentOrders orders={d.recent_orders} mid={m.id} />
            <Can perm={P.settleView}>
              <RecentSettlements mid={m.id} />
            </Can>
            {d.balance_records && <RecentRecords records={d.balance_records} mid={m.id} />}
            <Can perm={P.subchannelView}>
              <SubChannelsCard mid={m.id} />
            </Can>
            <LogsCard mid={m.id} />
          </>
        }
        side={
          <>
            <Card title={T.trend} sub={T.trendSub}>
              <BarChart
                title={T.trend}
                labels={stats.trend.map((t) => formatDay(t.day))}
                series={[{ name: T.trend, data: stats.trend.map((t) => moneyToNumber(t.paid_amount)) }]}
                width={320}
                height={124}
                yAxis={false}
                legend={false}
                labelMax
                valueFormat={(n) => formatMoney(n)}
              />
            </Card>
            <GrowthCard mid={m.id} />
            <Card title={T.api} sub={T.apiSub}>
              <Descriptions
                items={[
                  {
                    label: T.mid,
                    value: (
                      <span className="gp-copy">
                        <span className="pa-mono">{m.id}</span>
                        <CopyButton text={String(m.id)} label={T.mid} />
                      </span>
                    ),
                  },
                  {
                    label: T.key,
                    value: (
                      <span className="gp-copy">
                        <span className="pa-mono">{m.has_key ? d.api_key_masked : T.noKey}</span>
                        {canSecurity && <IconButton icon="refresh" label={T.resetKey} variant="ghost" size="sm" onClick={() => void ops.resetKey(m)} />}
                      </span>
                    ),
                  },
                  { label: T.keyType, value: statusLabel('keyType', m.key_type) },
                  {
                    label: T.publicKey,
                    value: (
                      <span className="gp-copy">
                        <span>{m.public_key ? T.pkSet : T.pkUnset}</span>
                        {canSecurity && <IconButton icon="edit" label={T.setPk} variant="ghost" size="sm" onClick={() => void ops.setPublicKey(m)} />}
                      </span>
                    ),
                  },
                  { label: T.keyLogin, value: m.key_login ? T.on : T.off },
                  {
                    label: T.payCode,
                    value: d.pay_code_url ? (
                      <span className="gp-copy">
                        <a className="pa-link pa-mono ad-break" href={d.pay_code_url} target="_blank" rel="noreferrer">
                          {d.pay_code_url}
                        </a>
                        <CopyButton text={d.pay_code_url} label={T.payCode} />
                      </span>
                    ) : (
                      '-'
                    ),
                  },
                ]}
              />
            </Card>
            <Card title={T.settle}>
              <Descriptions
                items={[
                  { label: T.settleType, value: statusLabel('settleType', m.settle_type) },
                  { label: T.settleName, value: <Masked value={m.settle_name} mask={(v) => maskName(v)} /> },
                  { label: T.settleAccount, value: <Masked value={m.settle_account} mask={(v) => (v.includes('@') ? maskEmail(v) : v.length > 4 ? `**** ${v.slice(-4)}` : v)} mono /> },
                  { label: T.settleStatus, value: <StatusBadge kind="merchantSettle" value={m.settle_status} /> },
                ]}
              />
            </Card>
            <Card title={T.security}>
              <Descriptions
                items={[
                  { label: T.email, value: <Masked value={m.email} mask={(v) => maskEmail(v)} /> },
                  { label: T.phone, value: <Masked value={m.phone} mask={(v) => maskPhone(v)} mono /> },
                  { label: T.qq, value: m.qq || '-' },
                  { label: T.password, value: m.has_password ? T.hasPwd : T.noPwd },
                  { label: T.totp, value: m.totp_enabled ? <Tag tone="success">{T.totpOn}</Tag> : T.totpOff },
                  {
                    label: T.sessions,
                    value: (
                      <span className="gp-copy">
                        <span>{T.sessionsN(sessionCount)}</span>
                        {canEdit && sessionCount > 0 && (
                          <Button size="sm" variant="text" onClick={() => void ops.kick(m)}>
                            {OT.kick}
                          </Button>
                        )}
                      </span>
                    ),
                  },
                ]}
              />
            </Card>
            <Card title={T.settings}>
              <Descriptions
                items={[
                  { label: T.payStatus, value: <StatusBadge kind="merchantPay" value={m.pay_status} /> },
                  { label: T.refund, value: m.refund_enabled ? T.on : T.off },
                  { label: T.transfer, value: m.transfer_enabled ? T.on : T.off },
                  { label: T.feeMode, value: statusLabel('feeMode', m.fee_mode) },
                  { label: T.limit, value: m.pay_min === null && m.pay_max === null ? T.limitDefault : `${m.pay_min === null ? '-' : formatMoney(m.pay_min)} ~ ${m.pay_max === null ? '-' : m.pay_max === '0' || m.pay_max === '0.00' ? T.noLimit : formatMoney(m.pay_max)}` },
                  { label: T.group, value: <TextLink to={`/merchant-groups/${m.group_id}`}>{m.group_name}</TextLink> },
                  { label: T.parent, value: m.parent_id ? <TextLink to={`/merchants/${m.parent_id}`}>{m.parent_id}</TextLink> : '-', hidden: !m.parent_id },
                ]}
              />
            </Card>
            <IdentitiesCard mid={m.id} />
            <DomainsCard mid={m.id} domains={d.domains} />
          </>
        }
      />
    </>
  );
}

/** 环比：正为绿、负为红；上期为 0 时不显示。 */
function ChangeDelta({ cur, prev }: { cur: string; prev: string }) {
  const p = moneyToNumber(prev);
  if (p === 0) return <span>-</span>;
  const r = (moneyToNumber(cur) - p) / p;
  const s = `${r >= 0 ? '+' : ''}${(r * 100).toFixed(1)}%`;
  return <Delta value={s} dir={r >= 0 ? 'up' : 'down'} />;
}

function RulesCard({ groupId }: { groupId: number }) {
  const q = useGet<{ group: Group; rules: GroupRule[] }>(`/groups/${groupId}`);
  const cols: Column<GroupRule>[] = [
    { key: 'pt', title: T.payType, render: (r) => <PayMethod name={r.pay_type_name} showName={r.pay_type_show_name} /> },
    { key: 'mode', title: T.ruleMode, render: (r) => <StatusBadge kind="groupRuleMode" value={r.mode} plain={r.mode !== 0} /> },
    { key: 'ch', title: T.channel, render: (r) => (r.mode === 2 ? r.channel_name || `#${r.channel_id}` : r.mode === 3 ? `${T.rollPrefix}${r.roll_name || `#${r.roll_id}`}` : '-') },
    { key: 'rate', title: T.rate, align: 'right', render: (r) => (r.rate_bp === null ? <span className="ad-muted">{T.channelRate}</span> : formatRate(r.rate_bp)) },
  ];
  return (
    <Card
      title={T.rules}
      sub={T.rulesSub}
      tools={
        <ButtonLink size="sm" variant="text" to={`/merchant-groups/${groupId}`}>
          {T.editRules}
        </ButtonLink>
      }
    >
      <Table columns={cols} rowKey="pay_type_id" rows={q.data?.rules} loading={q.isPending} error={q.error} onRetry={() => void q.refetch()} skeletonRows={3} />
    </Card>
  );
}

function RecentOrders({ orders, mid }: { orders: RecentOrder[]; mid: number }) {
  const cols: Column<RecentOrder>[] = [
    {
      key: 'no',
      title: T.tradeNo,
      render: (o) => (
        <TextLink to={`/orders/${o.trade_no}`} mono>
          {o.trade_no}
        </TextLink>
      ),
    },
    { key: 'name', title: T.goods, render: (o) => o.name },
    { key: 'amount', title: T.amount, align: 'right', render: (o) => <Money value={o.amount} /> },
    { key: 'pt', title: T.payType, render: (o) => <PayMethod name={o.pay_type_name} showName={o.pay_type_show_name} /> },
    { key: 'st', title: T.status, render: (o) => (o.closed ? <Tag tone="neutral">已关闭</Tag> : <StatusBadge kind="order" value={o.status} />) },
    { key: 'ct', title: T.created, render: (o) => <span className="pa-num">{formatTime(o.created_at)}</span> },
  ];
  return (
    <Card
      title={T.recentOrders}
      tools={
        <ButtonLink size="sm" variant="text" to={`/orders?merchant_id=${mid}`}>
          {T.allOrders}
        </ButtonLink>
      }
    >
      <Table columns={cols} rowKey="trade_no" rows={orders} />
    </Card>
  );
}

function RecentSettlements({ mid }: { mid: number }) {
  const q = useGet<PagedExtra<Settlement>>('/settlements', { merchant_id: mid, page_size: 5 });
  const cols: Column<Settlement>[] = [
    { key: 'id', title: T.settleId, render: (s) => <TextLink to={`/settlements/${s.id}`} mono>{s.id}</TextLink> },
    { key: 'amount', title: T.settleAmount, align: 'right', render: (s) => <Money value={s.amount} /> },
    { key: 'fee', title: T.fee, align: 'right', render: (s) => formatMoney(s.fee) },
    { key: 'acc', title: T.account, render: (s) => `${s.settle_type_text ?? statusLabel('settleType', s.settle_type)} ${s.account ? `尾号 ${s.account.slice(-4)}` : ''}` },
    { key: 'st', title: T.status, render: (s) => <StatusBadge kind="settlement" value={s.status} /> },
    { key: 'ct', title: T.created, render: (s) => <span className="pa-num">{formatTime(s.created_at)}</span> },
  ];
  return (
    <Card
      title={T.recentSettle}
      tools={
        <ButtonLink size="sm" variant="text" to={`/settlements?merchant_id=${mid}`}>
          {T.allSettle}
        </ButtonLink>
      }
    >
      <Table columns={cols} rowKey="id" rows={q.data?.items} loading={q.isPending} error={q.error} onRetry={() => void q.refetch()} skeletonRows={3} />
    </Card>
  );
}

function RecentRecords({ records, mid }: { records: BalanceRecord[]; mid: number }) {
  const cols: Column<BalanceRecord>[] = [
    { key: 'biz', title: T.bizType, render: (r) => <BalanceBiz type={r.biz_type} direction={r.direction} /> },
    {
      key: 'amt',
      title: T.change,
      align: 'right',
      render: (r) => <span className={r.direction === 1 ? 'ad-success-text pa-num' : 'ad-danger-text pa-num'}>{formatMoney(r.direction === 1 ? r.amount : `-${r.amount}`, { sign: true })}</span>,
    },
    { key: 'after', title: T.after, align: 'right', render: (r) => formatMoney(r.balance_after) },
    { key: 'remark', title: T.remark, wrap: true, render: (r) => r.remark || r.trade_no || '-' },
    { key: 'ct', title: T.time, render: (r) => <span className="pa-num">{formatTime(r.created_at)}</span> },
  ];
  return (
    <Card
      title={T.balanceRecords}
      tools={
        <ButtonLink size="sm" variant="text" to={`/balance-records?merchant_id=${mid}`}>
          {T.allRecords}
        </ButtonLink>
      }
    >
      <Table columns={cols} rowKey="id" rows={records} />
    </Card>
  );
}

function LogsCard({ mid }: { mid: number }) {
  const list = useList<AuditLog, { kind: string }>(`/merchants/${mid}/logs`, { filters: { kind: 'login' }, prefix: 'log_', pageSize: 10 });
  const cols: Column<AuditLog>[] = [
    { key: 'ct', title: T.time, render: (l) => <span className="pa-num">{formatTime(l.created_at)}</span> },
    { key: 'act', title: T.action, render: (l) => <Tag tone={l.action === 'login_fail' ? 'danger' : l.action === 'login' ? 'success' : 'neutral'} plain={l.action !== 'login_fail' && l.action !== 'login'}>{actionLabel(l.action)}</Tag> },
    { key: 'who', title: '操作人', render: (l) => l.actor_name || l.actor_type_name || '-' },
    { key: 'ip', title: T.ip, mono: true, render: (l) => l.ip || '-' },
    { key: 'detail', title: T.detail, wrap: true, render: (l) => <span className="pa-mono ad-break" style={{ fontSize: 12 }}>{l.detail && Object.keys(l.detail).length ? JSON.stringify(l.detail) : '-'}</span> },
  ];
  return (
    <Card title={T.logs}>
      <Tabs
        aria-label={T.logsTabs}
        value={list.filters.kind}
        onChange={(v) => list.setFilters({ kind: v })}
        items={[
          { key: 'login', label: T.loginLogs },
          { key: 'all', label: T.allLogs },
        ]}
      />
      <Table columns={cols} rowKey="id" {...list.tableProps} skeletonRows={3} />
      <Pagination {...list.pagerProps} />
    </Card>
  );
}

function DomainsCard({ mid, domains }: { mid: number; domains: MerchantDomain[] }) {
  const api = useApi();
  const invalidate = useInvalidate();
  const add = async () => {
    const r = await formDialog({
      title: T.addDomain,
      submitText: T.addDomain,
      fields: [{ name: 'domain', label: T.domainLabel, required: true, maxLength: 255, help: T.domainHelp, placeholder: 'shop.example.com' }],
      onSubmit: (v) => api.post<MerchantDomain>('/domains', { merchant_id: mid, domain: v.domain }),
    });
    if (r) {
      toast.success(T.domainAdded);
      invalidate('/merchants', '/domains');
    }
  };
  const del = async (dm: MerchantDomain) => {
    if (!(await confirm({ title: T.delDomainTitle(dm.domain), content: T.delDomainContent, tone: 'danger', confirmText: T.delDomain }))) return;
    try {
      await api.delete(`/domains/${dm.id}`);
      toast.success(T.domainDeleted);
      invalidate('/merchants', '/domains');
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };
  return (
    <Card
      title={T.domains}
      tools={
        <Can perm={P.merchantEdit}>
          <Button size="sm" icon="plus" onClick={() => void add()}>
            {T.addDomain}
          </Button>
        </Can>
      }
    >
      {domains.length === 0 ? (
        <p className="ad-hint">{T.noDomain}</p>
      ) : (
        <ul className="mx-domain-list">
          {domains.map((dm) => (
            <li key={dm.id}>
              <span className="pa-mono ad-break">{dm.domain}</span>
              <StatusBadge kind="domain" value={dm.status} />
              <Can perm={P.merchantEdit}>
                <IconButton icon="trash" label={`${T.delDomain} ${dm.domain}`} variant="ghost" size="sm" onClick={() => void del(dm)} />
              </Can>
            </li>
          ))}
        </ul>
      )}
    </Card>
  );
}
