import {
  Button,
  Can,
  Card,
  DateRangePicker,
  FilterBar,
  FormField,
  Input,
  Money,
  Pagination,
  RowActions,
  Select,
  StatusBadge,
  Switch,
  Table,
  TableTools,
  Tag,
  TextLink,
  TwoLine,
  formatCount,
  formatDate,
  formatMoney,
  formatTime,
  maskEmail,
  maskPhone,
  statusLabel,
  statusOptions,
  useList,
  useSession,
  type Column,
  type MenuEntry,
  type SortState,
} from '@goepay/ui';
import { useNavigate } from 'react-router';
import { ExportButton, RefreshButton, StatusTabs } from '../../components/Bits';
import { P } from '../../lib/perms';
import { groupOptions } from '../../lib/options';
import { useDict } from '../../lib/query';
import type { Merchant, PagedExtra } from '../../lib/types';
import { useIsSuper } from '../../session';
import { OT, useMerchantOps } from './ops';

const T = {
  keyword: '商户',
  keywordPh: '商户号 / 邮箱 / 手机号 / 网站 / 结算账号',
  id: '商户号',
  status: '商户状态',
  group: '用户组',
  created: '注册时间',
  add: '新增商户',
  statusTabs: '商户状态',
  all: '全部',
  pending: '待审核',
  normal: '正常',
  banned: '已封禁',
  summary: (n: string, b: string) => (
    <>
      筛选结果 <b>{n}</b> 个商户，余额合计 <b>{b}</b>
    </>
  ),
  colId: '商户号',
  colRemark: '备注',
  colEmail: '邮箱',
  colPhone: '手机号',
  colSite: '网站域名',
  colGroup: '用户组',
  colBalance: '可用余额',
  colSettle: '结算方式',
  colCreated: '注册时间',
  colLogin: '最近登录',
  colStatus: '状态',
  colPay: '收款',
  colAct: '操作',
  review: '审核',
  detail: '查看详情',
  edit: '编辑资料',
  more: '商户操作',
  payAria: (id: number) => `商户 ${id} 收款开关`,
  footTotal: (n: string) => `共 ${n} 个商户`,
};

const FILTERS = { keyword: '', id: '', group_id: '', status: '', from: '', to: '', sort: '' };

function parseSort(s: string): SortState | null {
  if (!s) return null;
  return s.startsWith('-') ? { key: s.slice(1), order: 'desc' } : { key: s, order: 'asc' };
}

export default function Merchants() {
  const list = useList<Merchant, typeof FILTERS>('/merchants', { filters: FILTERS });
  const dict = useDict();
  const { can } = useSession();
  const isSuper = useIsSuper();
  const ops = useMerchantOps();
  const navigate = useNavigate();
  const extra = (list.query.data ?? {}) as Partial<PagedExtra<Merchant, { summary: { count: number; balance_total: string }; status_counts: number[] }>>;
  const d = list.draft;
  const canEdit = can(P.merchantEdit);

  const actions = (m: Merchant): MenuEntry[] => {
    const items: MenuEntry[] = [{ key: 'detail', label: T.detail, icon: 'eye', to: `/merchants/${m.id}` }];
    if (canEdit) {
      items.push({ key: 'edit', label: T.edit, icon: 'edit', to: `/merchants/${m.id}/edit` });
      if (m.status === 2) items.push({ key: 'approve', label: OT.approve, icon: 'check-circle', onSelect: () => void ops.approve(m) });
    }
    if (can(P.merchantBalance)) items.push({ key: 'balance', label: OT.balance, icon: 'wallet', onSelect: () => void ops.adjustBalance(m) });
    if (canEdit) {
      items.push(
        { type: 'separator', key: 's1' },
        { key: 'kick', label: OT.kick, icon: 'logout', onSelect: () => void ops.kick(m) },
        { key: 'unlock', label: OT.unlock, icon: 'lock', onSelect: () => void ops.unlock(m) },
      );
    }
    if (isSuper && m.status === 1) items.push({ key: 'imp', label: OT.impersonate, icon: 'login', onSelect: () => void ops.impersonate(m) });
    if (canEdit) {
      items.push({ type: 'separator', key: 's2' });
      if (m.status === 0) items.push({ key: 'unban', label: OT.unban, icon: 'undo', onSelect: () => void ops.unban(m) });
      else items.push({ key: 'ban', label: OT.ban, icon: 'x-circle', danger: true, onSelect: () => void ops.ban(m) });
    }
    return items;
  };

  const columns: Column<Merchant>[] = [
    {
      key: 'id',
      title: T.colId,
      subTitle: T.colRemark,
      sortable: true,
      render: (m) => (
        <TwoLine
          top={
            <TextLink to={`/merchants/${m.id}`} mono>
              {m.id}
            </TextLink>
          }
          bottom={<span title={m.remark || undefined}>{m.remark ? (m.remark.length > 14 ? `${m.remark.slice(0, 14)}…` : m.remark) : '-'}</span>}
        />
      ),
    },
    { key: 'email', title: T.colEmail, subTitle: T.colPhone, render: (m) => <TwoLine top={maskEmail(m.email)} bottom={<span className="pa-mono">{maskPhone(m.phone)}</span>} /> },
    { key: 'site', title: T.colSite, render: (m) => m.site_url || '-' },
    {
      key: 'group',
      title: T.colGroup,
      render: (m) => (
        <Tag tone={m.group_id === 0 ? 'neutral' : 'info'} plain>
          {m.group_name || dict?.groups.find((g) => g.id === m.group_id)?.name || m.group_id}
        </Tag>
      ),
    },
    {
      key: 'balance',
      title: T.colBalance,
      subTitle: T.colSettle,
      align: 'right',
      sortable: true,
      render: (m) => <TwoLine top={<Money value={m.balance} />} bottom={statusLabel('settleType', m.settle_type)} />,
    },
    { key: 'created_at', title: T.colCreated, subTitle: T.colLogin, sortable: true, render: (m) => <TwoLine top={<span className="pa-num">{formatDate(m.created_at)}</span>} bottom={<span className="pa-num">{formatTime(m.last_login_at)}</span>} /> },
    { key: 'status', title: T.colStatus, render: (m) => <StatusBadge kind="merchant" value={m.status} /> },
    {
      key: 'pay',
      title: T.colPay,
      render: (m) => <Switch aria-label={T.payAria(m.id)} checked={m.pay_status === 1} disabled={!canEdit} onChange={(e) => void ops.setPay(m, e.target.checked)} />,
    },
    {
      key: 'act',
      title: T.colAct,
      align: 'right',
      width: 110,
      render: (m) => (
        <span className="gp-row-actions">
          {m.status === 2 && canEdit && (
            <Button size="sm" variant="primary" onClick={() => void ops.approve(m)}>
              {T.review}
            </Button>
          )}
          <RowActions items={actions(m)} label={T.more} />
        </span>
      ),
    },
  ];

  const statusTab = list.filters.status;

  return (
    <>
      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching && !list.loading}>
        <FormField layout="inline" label={T.keyword}>
          <Input value={d.keyword} placeholder={T.keywordPh} maxLength={64} onValueChange={(v) => list.setDraft('keyword', v)} />
        </FormField>
        <FormField layout="inline" label={T.id}>
          <Input value={d.id} inputMode="numeric" placeholder={T.id} onValueChange={(v) => list.setDraft('id', v.replace(/\D/g, ''))} />
        </FormField>
        <FormField layout="inline" label={T.status}>
          <Select value={d.status} options={statusOptions('merchant')} onChange={(v) => list.setDraft('status', v)} />
        </FormField>
        <FormField layout="inline" label={T.group}>
          <Select value={d.group_id} options={groupOptions(dict)} onChange={(v) => list.setDraft('group_id', v)} />
        </FormField>
        <FormField layout="inline" label={T.created}>
          <DateRangePicker
            value={{ from: d.from, to: d.to }}
            onChange={(r) => {
              list.setDraft('from', r.from);
              list.setDraft('to', r.to);
            }}
          />
        </FormField>
      </FilterBar>

      <Card>
        <TableTools extra={<RefreshButton onClick={list.refetch} busy={list.fetching} />}>
          <Can perm={P.merchantEdit}>
            <Button size="sm" variant="primary" icon="plus" onClick={() => navigate('/merchants/new')}>
              {T.add}
            </Button>
          </Can>
          <Can perm={P.merchantExport}>
            <ExportButton path="/merchants/export" params={list.filters} />
          </Can>
          <StatusTabs
            label={T.statusTabs}
            value={statusTab}
            counts={extra.status_counts}
            onChange={(v) => list.setFilters({ status: v })}
            items={[
              { value: '', label: T.all },
              { value: '1', label: T.normal, countIndex: 1 },
              { value: '2', label: T.pending, countIndex: 2 },
              { value: '0', label: T.banned, countIndex: 0 },
            ]}
          />
          {extra.summary && <span className="ad-tools-note">{T.summary(formatCount(extra.summary.count), formatMoney(extra.summary.balance_total))}</span>}
        </TableTools>
        <Table
          columns={columns}
          rowKey="id"
          caption={T.footTotal(formatCount(list.total))}
          sort={parseSort(list.filters.sort)}
          onSortChange={(s) => list.setFilters({ sort: s ? (s.order === 'desc' ? `-${s.key}` : s.key) : '' })}
          {...list.tableProps}
        />
        <Pagination {...list.pagerProps} summary={T.footTotal(formatCount(list.total))} />
      </Card>
    </>
  );
}
