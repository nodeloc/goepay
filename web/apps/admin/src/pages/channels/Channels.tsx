import {
  Alert,
  ButtonLink,
  Button,
  Can,
  Card,
  Chip,
  Empty,
  ErrorState,
  FilterBar,
  FormField,
  Input,
  Pagination,
  PayMethod,
  ProgressBar,
  RowActions,
  Segmented,
  Select,
  Skeleton,
  StatusBadge,
  Switch,
  Table,
  Tag,
  TextLink,
  formatCount,
  formatMoney,
  formatRate,
  formatTime,
  moneyToNumber,
  statusLabel,
  statusOptions,
  useApi,
  useList,
  useSession,
  type Column,
  type MenuEntry,
} from '@goepay/ui';
import { useNavigate } from 'react-router';
import { useDict, useGet, useInvalidate } from '../../lib/query';
import { payTypeOf } from '../../lib/options';
import { P } from '../../lib/perms';
import type { Channel, PayType, Plugin, Roll } from '../../lib/types';
import { channelBalance, copyChannel, deleteChannel, toggleChannel, useTestChannel } from './actions';
import './channels.css';

/** 文案（对应 design/admin/Channels.dc.html）。 */
const T = {
  title: '全部通道',
  payType: '支付方式',
  all: '全部',
  add: '添加通道',
  plugin: '插件',
  status: '状态',
  mode: '模式',
  keyword: '关键字',
  keywordPh: '通道名称 / ID',
  todayAmount: '今日交易',
  successRate: '今日成功率',
  cost: '通道成本',
  totalLine: (amount: string, count: string, rate: string) => `累计成交 ${amount} · ${count} 笔 · 商户分成 ${rate}`,
  dayLimit: '今日限额',
  unlimited: '不限',
  orders: (used: number, max: number) => `${formatCount(used)} / ${max ? formatCount(max) : '不限'} 笔`,
  payRange: (min: string, max: string) => `单笔 ${min} ~ ${max}`,
  timeRange: (a: number, b: number) => `可用时段 ${a}:00 – ${b}:00`,
  pluginMissing: '插件未注册（例如生产环境未启用测试通道），通道无法开启',
  edit: '编辑',
  test: '测试',
  copy: '复制',
  balance: '查询上游余额',
  remove: '删除',
  more: '更多操作',
  updated: (t: string) => `更新于 ${t}`,
  switchLabel: (name: string) => `开启通道 ${name}`,
  on: '已开启',
  off: '已关闭',
  missing: '插件缺失',
  empty: '没有符合条件的通道',
  missingAlertTitle: (n: number) => `${n} 个通道的插件未注册`,
  missingAlert: '这些通道无法开启，也不能发起测试。若是测试通道，说明当前环境未开启 GOEPAY_ENABLE_MOCK_CHANNEL。',
  rolls: '通道轮询',
  rollsSub: '同一支付方式有多个通道时，按轮询组分配订单；关闭的通道自动跳过',
  manageRolls: '管理轮询组',
  rollName: '轮询组',
  rollKind: '轮询模式',
  rollItems: '参与通道与权重',
  rollStatus: '状态',
  rollsEmpty: '还没有轮询组',
  closed: '已关闭',
};

type Filters = { pay_type_id: string; plugin: string; status: string; mode: string; keyword: string };

export default function Channels() {
  const api = useApi();
  const navigate = useNavigate();
  const { can } = useSession();
  const invalidate = useInvalidate();
  const test = useTestChannel(api);
  const list = useList<Channel, Filters>('/channels', { filters: { pay_type_id: '', plugin: '', status: '', mode: '', keyword: '' }, pageSize: 50 });
  const payTypes = useGet<{ items: PayType[] }>('/pay-types', undefined, { enabled: can(P.channelView) }).data?.items ?? [];
  const plugins = useGet<{ items: Plugin[] }>('/plugins', undefined, { staleTime: 10 * 60_000 }).data?.items ?? [];

  const segOptions = [{ value: '', label: T.all }, ...payTypes.filter((p) => (p.channel_count ?? 0) > 0 || String(p.id) === list.filters.pay_type_id).map((p) => ({ value: String(p.id), label: p.show_name }))];
  const refresh = () => invalidate('/channels', '/dict', '/rolls');
  const missing = list.items.filter((c) => c.plugin_missing);

  const menuFor = (c: Channel): MenuEntry[] => {
    const items: MenuEntry[] = [];
    if (can(P.channelEdit)) items.push({ key: 'copy', label: T.copy, icon: 'copy', onSelect: () => void copyChannel(api, c.id, c.name).then((d) => d && (refresh(), navigate(`/channels/${d.channel.id}`))) });
    if (can(P.transferOperate) && c.capabilities?.transfer) items.push({ key: 'balance', label: T.balance, icon: 'wallet', onSelect: () => void channelBalance(api, c.id) });
    if (can(P.channelEdit)) items.push({ type: 'separator', key: 'sep' }, { key: 'delete', label: T.remove, icon: 'trash', danger: true, onSelect: () => void deleteChannel(api, c.id, c.name).then((ok) => ok && refresh()) });
    return items;
  };

  return (
    <>
      {missing.length > 0 && <Alert tone="warning" title={T.missingAlertTitle(missing.length)}>{T.missingAlert}</Alert>}

      <div className="ch-bar">
        <h2>
          {T.title} <span>{list.loading ? '' : formatCount(list.total)}</span>
        </h2>
        <Segmented aria-label={T.payType} options={segOptions} value={list.filters.pay_type_id} onChange={(v) => list.setFilters({ pay_type_id: v })} />
        <div className="ch-bar-end">
          <Can perm={P.channelEdit}>
            <ButtonLink to="/channels/new" variant="primary" icon="plus">
              {T.add}
            </ButtonLink>
          </Can>
        </div>
      </div>

      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching} minItemWidth={220} actionsFullRow>
        <FormField layout="inline" label={T.plugin}>
          <Select value={list.draft.plugin} onChange={(v) => list.setDraft('plugin', v)} options={[{ value: '', label: T.all }, ...plugins.map((p) => ({ value: p.name, label: `${p.title}（${p.name}）` }))]} />
        </FormField>
        <FormField layout="inline" label={T.status}>
          <Select value={list.draft.status} onChange={(v) => list.setDraft('status', v)} options={statusOptions('channel')} />
        </FormField>
        <FormField layout="inline" label={T.mode}>
          <Select value={list.draft.mode} onChange={(v) => list.setDraft('mode', v)} options={statusOptions('channelMode')} />
        </FormField>
        <FormField layout="inline" label={T.keyword}>
          <Input value={list.draft.keyword} placeholder={T.keywordPh} maxLength={64} onValueChange={(v) => list.setDraft('keyword', v)} />
        </FormField>
      </FilterBar>

      {list.loading ? (
        <section className="ch-grid" aria-busy="true">
          {Array.from({ length: 3 }, (_, i) => (
            <div key={i} className="pa-card ch-card">
              <Skeleton width="60%" height={20} />
              <Skeleton width="100%" height={40} />
              <Skeleton width="100%" height={10} />
            </div>
          ))}
        </section>
      ) : list.error && list.items.length === 0 ? (
        <Card>
          <ErrorState error={list.error} onRetry={list.refetch} />
        </Card>
      ) : list.items.length === 0 ? (
        <Card>
          <Empty
            action={
              <Can perm={P.channelEdit}>
                <ButtonLink to="/channels/new" variant="primary" icon="plus">
                  {T.add}
                </ButtonLink>
              </Can>
            }
          >
            {T.empty}
          </Empty>
        </Card>
      ) : (
        <section className="ch-grid" aria-busy={list.fetching || undefined} aria-label={T.title}>
          {list.items.map((c) => (
            <ChannelCard
              key={c.id}
              c={c}
              canEdit={can(P.channelEdit)}
              menu={menuFor(c)}
              onToggle={(on) => void toggleChannel(api, c.id, c.name, on).then((ok) => ok && refresh())}
              onTest={() => void test.run(c.id, c.name)}
            />
          ))}
        </section>
      )}
      {list.total > list.pageSize && (
        <Card>
          <Pagination {...list.pagerProps} />
        </Card>
      )}

      <Can perm={P.channelView}>
        <RollsCard />
      </Can>
      {test.modal}
    </>
  );
}

function ChannelCard({ c, canEdit, menu, onToggle, onTest }: { c: Channel; canEdit: boolean; menu: MenuEntry[]; onToggle: (on: boolean) => void; onTest: () => void }) {
  const today = c.today;
  const rate = today && today.order_count > 0 ? Number(today.success_rate) : null;
  const limit = moneyToNumber(c.day_limit);
  const used = moneyToNumber(c.day_used_amount);
  const notes: string[] = [];
  if (c.pay_min || c.pay_max) notes.push(T.payRange(c.pay_min ? formatMoney(c.pay_min) : '-', c.pay_max ? formatMoney(c.pay_max) : T.unlimited));
  if (c.time_start !== null && c.time_stop !== null) notes.push(T.timeRange(c.time_start, c.time_stop));
  if (c.day_max_orders) notes.push(T.orders(c.day_used_orders, c.day_max_orders));
  return (
    <article className="pa-card ch-card">
      <div className="ch-card-head">
        <PayMethod name={c.pay_type_name} showName={c.pay_type_show_name} markOnly size="lg" />
        <div className="ch-card-name">
          <TextLink to={`/channels/${c.id}`}>{c.name}</TextLink>
          <span className="pa-mono">
            {c.plugin} · 通道 #{c.id} · {statusLabel('channelMode', c.mode)}
          </span>
        </div>
        {c.plugin_missing ? <Tag tone="danger">{T.missing}</Tag> : <Tag tone={c.status ? 'success' : 'neutral'}>{c.status ? T.on : T.off}</Tag>}
        <Switch aria-label={T.switchLabel(c.name)} checked={c.status === 1} disabled={!canEdit || (c.plugin_missing && c.status !== 1)} onCheckedChange={onToggle} />
      </div>
      <div className="ch-kpis">
        <div>
          <span>{T.todayAmount}</span>
          <span>{formatMoney(today?.paid_amount)}</span>
          <small>{formatCount(today?.paid_count ?? 0)} 笔</small>
        </div>
        <div>
          <span>{T.successRate}</span>
          <span style={{ color: rate === null ? 'var(--ink-muted)' : rate >= 80 ? 'var(--success-text)' : 'var(--warning-text)' }}>{rate === null ? '-' : formatRate(today?.success_rate)}</span>
          <small>{formatCount(today?.order_count ?? 0)} 笔下单</small>
        </div>
        <div>
          <span>{T.cost}</span>
          <span>{formatRate(c.cost_bp)}</span>
          <small>分成 {formatRate(c.rate_bp)}</small>
        </div>
      </div>
      <div className="ch-limit">
        <div className="ch-limit-head">
          <span>{T.dayLimit}</span>
          <span className="pa-num">
            {formatMoney(c.day_used_amount)} / {limit > 0 ? formatMoney(c.day_limit) : T.unlimited}
          </span>
        </div>
        <ProgressBar value={limit > 0 ? used / limit : 0} label={T.dayLimit} color={limit > 0 && used / limit > 0.9 ? 'danger' : 'chart-1'} />
      </div>
      {notes.length > 0 && (
        <div className="ch-note">
          {notes.map((n) => (
            <span key={n}>{n}</span>
          ))}
        </div>
      )}
      {c.total && c.total.paid_count > 0 && <div className="ch-note">{T.totalLine(formatMoney(c.total.paid_amount), formatCount(c.total.paid_count), formatRate(c.rate_bp))}</div>}
      {c.plugin_missing && <div className="ch-error">{T.pluginMissing}</div>}
      <div className="ch-card-foot">
        <ButtonLink size="sm" icon="edit" to={`/channels/${c.id}`}>
          {T.edit}
        </ButtonLink>
        {canEdit && !c.plugin_missing && (
          <Button size="sm" icon="bolt" onClick={onTest}>
            {T.test}
          </Button>
        )}
        {menu.length > 0 && <RowActions items={menu} label={T.more} />}
        <span className="ch-updated">{T.updated(formatTime(c.updated_at).slice(5, 16))}</span>
      </div>
    </article>
  );
}

/** 「通道轮询」：轮询组一览（编辑在轮询组页面）。 */
function RollsCard() {
  const q = useGet<{ items: Roll[] }>('/rolls');
  const dict = useDict();
  const cols: Column<Roll>[] = [
    { key: 'pay', title: T.payType, render: (r) => <PayMethod name={payTypeOf(dict, r.pay_type_id)?.name} showName={r.pay_type_show_name} /> },
    { key: 'name', title: T.rollName, render: (r) => r.name },
    { key: 'kind', title: T.rollKind, render: (r) => <StatusBadge kind="channelGroupKind" value={r.kind} plain /> },
    {
      key: 'items',
      title: T.rollItems,
      wrap: true,
      render: (r) => (
        <span className="ch-chips">
          {r.items.map((it) => (
            <Chip key={it.channel_id} className={it.channel_status === 0 ? 'ch-chip-off' : undefined}>
              {it.channel_name ?? `#${it.channel_id}`} #{it.channel_id}
              {r.kind === 1 ? ` · ${it.weight}` : ''}
              {it.channel_status === 0 ? ` ${T.closed}` : ''}
            </Chip>
          ))}
        </span>
      ),
    },
    { key: 'status', title: T.rollStatus, render: (r) => <StatusBadge kind="enabled" value={r.status} /> },
  ];
  return (
    <Card
      title={T.rolls}
      sub={T.rollsSub}
      tools={
        <ButtonLink size="sm" to="/channel-groups" variant="primary">
          {T.manageRolls}
        </ButtonLink>
      }
    >
      <Table columns={cols} rows={q.data?.items} rowKey="id" loading={q.isPending} error={q.error} onRetry={() => void q.refetch()} empty={T.rollsEmpty} skeletonRows={3} />
    </Card>
  );
}
