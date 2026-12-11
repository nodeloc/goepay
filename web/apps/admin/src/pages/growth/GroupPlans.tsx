import {
  Alert,
  ButtonLink,
  Button,
  Card,
  DateRangePicker,
  FilterBar,
  FormField,
  Input,
  Money,
  Pagination,
  Select,
  Table,
  TableTools,
  Tag,
  TextLink,
  TwoLine,
  formatCount,
  formatMoney,
  formatTime,
  toast,
  useApi,
  useList,
  useSession,
  type Column,
} from '@goepay/ui';
import { MerchantLink, RefreshButton } from '../../components/Bits';
import { formDialog } from '../../components/FormDialog';
import { usePageTab } from '../../components/PageTabs';
import type { GroupOrder, GroupPlan } from '../../lib/ext-types';
import { digits, optOptions, useGrowthDict } from '../../lib/ext';
import { groupOptions } from '../../lib/options';
import { P } from '../../lib/perms';
import { useDict, useGet, useInvalidate } from '../../lib/query';

const T = {
  tabs: '用户组套餐',
  tabPlans: '套餐设置',
  tabOrders: '购买记录',
  closed: '「用户组购买」未开放：商户中心暂时看不到可购买的用户组。',
  openSettings: '前往系统设置',
  planNote: '每个商户组一项：设为「可购买」后商户可以用余额购买（默认组不能出售）。价格为每个周期的价格，周期天数为 0 表示永久。修改只影响之后的购买。',
  colGroup: '商户组',
  colBuyable: '可购买',
  colPrice: '每周期价格',
  colDays: '周期',
  colSort: '排序',
  colDesc: '说明',
  colUpdated: '更新时间',
  colAct: '操作',
  edit: '编辑',
  yes: '可购买',
  no: '不出售',
  notSet: '未配置',
  forever: '永久',
  days: (n: number) => `${n} 天`,
  editTitle: (n: string) => `编辑「${n}」的售卖设置`,
  buyable: '允许商户购买',
  price: '每周期价格',
  duration: '每周期天数',
  durationHelp: '0 ~ 36500，0 表示买一次永久有效',
  sort: '排序',
  sortHelp: '数字越小越靠前',
  desc: '套餐说明',
  descHelp: '展示给商户，可多行，最长 2000 字',
  saved: '已保存',
  badDays: '请输入 0 ~ 36500 的整数',
  rules: '支付规则',
  // 购买记录
  merchant: '商户号',
  group: '用户组',
  kind: '类型',
  time: '时间',
  colNo: '购买单号',
  colMerchant: '商户',
  colKind: '类型',
  colTarget: '用户组',
  colPeriods: '周期',
  colAmount: '实付',
  colCredit: '折抵',
  colExpire: '到期时间',
  colExpireBefore: '原到期',
  colTime: '时间',
  periods: (n: number, d: number) => `${n} × ${d ? `${d} 天` : '永久'}`,
  fromGroup: (n: string) => `原组：${n}`,
  orderEmpty: '没有购买记录',
};

export default function GroupPlans() {
  const [tab, bar] = usePageTab(
    [
      { key: 'plans', label: T.tabPlans },
      { key: 'orders', label: T.tabOrders },
    ],
    T.tabs,
  );
  return (
    <>
      {bar}
      {tab === 'plans' ? <Plans /> : <Orders />}
    </>
  );
}

function Plans() {
  const api = useApi();
  const invalidate = useInvalidate();
  const { can } = useSession();
  const canEdit = can(P.merchantEdit);
  const q = useGet<{ open: boolean; items: GroupPlan[] }>('/group-plans');

  const edit = async (g: GroupPlan) => {
    const r = await formDialog({
      title: T.editTitle(g.group_name),
      width: 520,
      fields: [
        { name: 'buyable', label: T.buyable, type: 'switch', value: g.buyable },
        { name: 'price', label: T.price, type: 'money', required: true, value: g.price },
        { name: 'duration_days', label: T.duration, type: 'number', suffix: '天', required: true, value: String(g.duration_days), help: T.durationHelp, validate: (v) => (Number(v) >= 0 && Number(v) <= 36500 ? undefined : T.badDays) },
        { name: 'sort', label: T.sort, type: 'number', value: String(g.sort), help: T.sortHelp },
        { name: 'description', label: T.desc, type: 'textarea', rows: 4, maxLength: 2000, value: g.description, help: T.descHelp },
      ],
      onSubmit: (v) =>
        api.put<GroupPlan>(`/group-plans/${g.group_id}`, {
          buyable: v.buyable === true,
          price: v.price,
          duration_days: Number(v.duration_days),
          sort: Number(v.sort || 0),
          description: v.description,
        }),
    });
    if (r) {
      toast.success(T.saved);
      invalidate('/group-plans');
    }
  };

  const columns: Column<GroupPlan>[] = [
    {
      key: 'g',
      title: T.colGroup,
      render: (g) => (
        <TwoLine
          top={<TextLink to={`/merchant-groups/${g.group_id}`}>{g.group_name}</TextLink>}
          bottom={<span className="pa-mono">#{g.group_id}</span>}
        />
      ),
    },
    { key: 'b', title: T.colBuyable, render: (g) => (!g.configured ? <Tag tone="neutral" plain>{T.notSet}</Tag> : g.buyable ? <Tag tone="success">{T.yes}</Tag> : <Tag tone="neutral">{T.no}</Tag>) },
    { key: 'p', title: T.colPrice, align: 'right', render: (g) => (g.configured ? <Money value={g.price} /> : '-') },
    { key: 'd', title: T.colDays, render: (g) => (g.configured ? (g.duration_days ? T.days(g.duration_days) : T.forever) : '-') },
    { key: 's', title: T.colSort, align: 'right', render: (g) => g.sort },
    { key: 'desc', title: T.colDesc, render: (g) => <span className="ad-ellipsis" title={g.description || undefined}>{g.description || '-'}</span> },
    { key: 'u', title: T.colUpdated, render: (g) => <span className="pa-num">{formatTime(g.updated_at)}</span> },
    {
      key: 'act',
      title: T.colAct,
      align: 'right',
      hidden: !canEdit,
      render: (g) =>
        g.group_id === 0 ? (
          <span className="ad-hint">默认组不出售</span>
        ) : (
          <Button size="sm" onClick={() => void edit(g)}>
            {T.edit}
          </Button>
        ),
    },
  ];

  return (
    <>
      {q.data && !q.data.open && (
        <Alert
          tone="warning"
          action={
            can(P.systemConfig) ? (
              <ButtonLink size="sm" to={`/settings?tab=${encodeURIComponent('用户组购买')}`}>
                {T.openSettings}
              </ButtonLink>
            ) : undefined
          }
        >
          {T.closed}
        </Alert>
      )}
      <Card>
        <TableTools extra={<RefreshButton onClick={() => void q.refetch()} busy={q.isFetching} />}>
          <span className="ad-tools-note" style={{ marginLeft: 0 }}>
            {T.planNote}
          </span>
        </TableTools>
        <Table columns={columns} rowKey="group_id" rows={q.data?.items} loading={q.isPending} error={q.error} onRetry={() => void q.refetch()} caption={T.tabPlans} />
      </Card>
    </>
  );
}

const ORDER_FILTERS = { merchant_id: '', group_id: '', kind: '', from: '', to: '' };

function Orders() {
  const dict = useDict();
  const gd = useGrowthDict();
  const list = useList<GroupOrder, typeof ORDER_FILTERS>('/group-orders', { filters: ORDER_FILTERS });
  const d = list.draft;
  const groupName = (id: number) => dict?.groups.find((g) => g.id === id)?.name ?? `#${id}`;
  const kindTone = (k: number) => (k === 4 ? 'warning' : k === 3 ? 'info' : 'neutral') as 'warning' | 'info' | 'neutral';

  const columns: Column<GroupOrder>[] = [
    { key: 'no', title: T.colNo, mono: true, render: (o) => o.order_no },
    { key: 'm', title: T.colMerchant, render: (o) => <MerchantLink id={o.merchant_id} name={o.merchant_name} /> },
    { key: 'k', title: T.colKind, render: (o) => <Tag tone={kindTone(o.kind)} plain={o.kind !== 4}>{o.kind_name}</Tag> },
    { key: 'g', title: T.colTarget, render: (o) => <TwoLine top={o.group_name || groupName(o.group_id)} bottom={o.kind === 3 || o.kind === 4 ? T.fromGroup(groupName(o.from_group_id)) : undefined} /> },
    { key: 'p', title: T.colPeriods, render: (o) => (o.kind === 4 ? '-' : T.periods(o.periods, o.duration_days)) },
    { key: 'a', title: T.colAmount, subTitle: T.colCredit, align: 'right', render: (o) => <TwoLine top={<Money value={o.amount} />} bottom={Number(o.credit) ? `-${formatMoney(o.credit)}` : undefined} /> },
    { key: 'e', title: T.colExpire, subTitle: T.colExpireBefore, render: (o) => <TwoLine top={<span className="pa-num">{o.expire_after ? formatTime(o.expire_after) : o.kind === 4 ? '-' : T.forever}</span>} bottom={<span className="pa-num">{formatTime(o.expire_before)}</span>} /> },
    { key: 't', title: T.colTime, render: (o) => <span className="pa-num">{formatTime(o.created_at)}</span> },
  ];

  return (
    <>
      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching && !list.loading}>
        <FormField layout="inline" label={T.merchant}>
          <Input value={d.merchant_id} inputMode="numeric" placeholder={T.merchant} onValueChange={(v) => list.setDraft('merchant_id', digits(v))} />
        </FormField>
        <FormField layout="inline" label={T.group}>
          <Select value={d.group_id} options={groupOptions(dict)} onChange={(v) => list.setDraft('group_id', v)} />
        </FormField>
        <FormField layout="inline" label={T.kind}>
          <Select value={d.kind} options={optOptions(gd?.group_order_kind)} onChange={(v) => list.setDraft('kind', v)} />
        </FormField>
        <FormField layout="inline" label={T.time}>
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
          <span className="ad-tools-note" style={{ marginLeft: 0 }}>
            共 <b>{formatCount(list.total)}</b> 条
          </span>
        </TableTools>
        <Table columns={columns} rowKey="order_no" empty={T.orderEmpty} caption={T.tabOrders} {...list.tableProps} />
        <Pagination {...list.pagerProps} />
      </Card>
    </>
  );
}

