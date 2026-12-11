import {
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
  TwoLine,
  formatCount,
  formatMoney,
  formatRate,
  formatTime,
  moneyToNumber,
  toast,
  useApi,
  useList,
  useSession,
  type Column,
} from '@goepay/ui';
import { MerchantLink, OrderLink, RefreshButton } from '../../components/Bits';
import { formDialog } from '../../components/FormDialog';
import { usePageTab } from '../../components/PageTabs';
import type { InviteRebate, InviteRelation } from '../../lib/ext-types';
import { REBATE_TONE, digits, optOptions, useGrowthDict } from '../../lib/ext';
import { P } from '../../lib/perms';
import { listExtra, useInvalidate } from '../../lib/query';
import { GT, inviterDialog } from './ops';

const T = {
  tabs: '邀请返利',
  tabRelations: '邀请关系',
  tabRebates: '返利明细',
  inviter: '邀请人',
  invitee: '被邀请商户',
  colInvitee: '被邀请商户',
  colInviter: '邀请人',
  colSource: '来源',
  colRegistered: '注册时间',
  colBound: '有效期起点',
  colTotal: '累计返利',
  colAct: '操作',
  adjust: '调整',
  setRelation: '指定邀请关系',
  setRelationDesc: '为商户指定（或解除）邀请人；邀请关系变化后返利有效期从现在重新起算。',
  relNote: '列出全部有邀请人的商户；「累计返利」是该被邀请商户累计产生的返利净额（用于封顶）。',
  // 返利
  kind: '类型',
  status: '状态',
  tradeNo: '订单号',
  time: '时间',
  summary: (p: string, s: string) => (
    <>
      待入账 <b>{p}</b>，已入账 <b>{s}</b>（净额）
    </>
  ),
  colTime: '登记时间',
  colKind: '类型',
  colTrade: '来源单号',
  colBase: '基数 × 比例',
  colAmount: '返利',
  colReversed: '冲回',
  colNet: '净额',
  colStatus: '状态',
  colSettle: '入账时间',
  cancel: '取消',
  cancelTitle: (id: number) => `取消返利 #${id}`,
  cancelDesc: '只能取消待入账的返利，取消后不再入账；已入账的请用「调整余额」处理。',
  cancelled: '已取消返利',
  reason: '原因',
  relEmpty: '没有邀请关系',
  rebEmpty: '没有返利记录',
};

export default function Invites() {
  const [tab, bar] = usePageTab(
    [
      { key: 'relations', label: T.tabRelations },
      { key: 'rebates', label: T.tabRebates },
    ],
    T.tabs,
  );
  return (
    <>
      {bar}
      {tab === 'relations' ? <Relations /> : <Rebates />}
    </>
  );
}

const REL_FILTERS = { inviter_id: '', invitee_id: '' };

function Relations() {
  const api = useApi();
  const invalidate = useInvalidate();
  const { can } = useSession();
  const canEdit = can(P.inviteEdit);
  const list = useList<InviteRelation, typeof REL_FILTERS>('/invites', { filters: REL_FILTERS });
  const d = list.draft;
  const done = (r: unknown) => {
    if (!r) return;
    toast.success(GT.done.inviter);
    invalidate('/invites', '/merchants');
  };
  const setRelation = () =>
    void formDialog({
      title: T.setRelation,
      description: T.setRelationDesc,
      fields: [
        { name: 'invitee', label: T.invitee, type: 'number', required: true },
        { name: 'inviter', label: '邀请人商户号', type: 'number', placeholder: '留空或 0 表示解除' },
      ],
      onSubmit: (v) => api.put(`/merchants/${Number(v.invitee)}/inviter`, { inviter_id: Number(v.inviter || 0) }),
    }).then(done);

  const columns: Column<InviteRelation>[] = [
    { key: 'invitee', title: T.colInvitee, render: (r) => <MerchantLink id={r.invitee_id} name={r.invitee_name} /> },
    { key: 'inviter', title: T.colInviter, render: (r) => <MerchantLink id={r.inviter_id} name={r.inviter_name} /> },
    { key: 'source', title: T.colSource, render: (r) => <Tag tone={r.source === 3 ? 'info' : 'neutral'} plain>{r.source_name}</Tag> },
    { key: 'reg', title: T.colRegistered, subTitle: T.colBound, render: (r) => <TwoLine top={<span className="pa-num">{formatTime(r.registered_at)}</span>} bottom={<span className="pa-num">{formatTime(r.bound_at)}</span>} /> },
    { key: 'total', title: T.colTotal, align: 'right', render: (r) => <Money value={r.rebate_total} /> },
    {
      key: 'act',
      title: T.colAct,
      align: 'right',
      hidden: !canEdit,
      render: (r) => (
        <Button size="sm" onClick={() => void inviterDialog(api, r.invitee_id, r.inviter_id).then(done)}>
          {T.adjust}
        </Button>
      ),
    },
  ];

  return (
    <>
      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching && !list.loading}>
        <FormField layout="inline" label={T.inviter}>
          <Input value={d.inviter_id} inputMode="numeric" placeholder="商户号" onValueChange={(v) => list.setDraft('inviter_id', digits(v))} />
        </FormField>
        <FormField layout="inline" label={T.invitee}>
          <Input value={d.invitee_id} inputMode="numeric" placeholder="商户号" onValueChange={(v) => list.setDraft('invitee_id', digits(v))} />
        </FormField>
      </FilterBar>
      <Card>
        <TableTools extra={<RefreshButton onClick={list.refetch} busy={list.fetching} />}>
          {canEdit && (
            <Button size="sm" variant="primary" icon="plus" onClick={setRelation}>
              {T.setRelation}
            </Button>
          )}
          <span className="ad-tools-note">
            共 <b>{formatCount(list.total)}</b> 个被邀请商户
          </span>
        </TableTools>
        <p className="ad-hint">{T.relNote}</p>
        <Table columns={columns} rowKey="invitee_id" empty={T.relEmpty} caption={T.tabRelations} {...list.tableProps} />
        <Pagination {...list.pagerProps} />
      </Card>
    </>
  );
}

const REB_FILTERS = { inviter_id: '', invitee_id: '', kind: '', status: '', trade_no: '', from: '', to: '' };

function Rebates() {
  const api = useApi();
  const invalidate = useInvalidate();
  const gd = useGrowthDict();
  const { can } = useSession();
  const canEdit = can(P.inviteEdit);
  const list = useList<InviteRebate, typeof REB_FILTERS>('/invite-rebates', { filters: REB_FILTERS });
  const extra = listExtra<{ summary: { pending: string; settled: string } }>(list);
  const d = list.draft;

  const cancel = async (r: InviteRebate) => {
    const ok = await formDialog({
      title: T.cancelTitle(r.id),
      tone: 'danger',
      submitText: T.cancel,
      description: T.cancelDesc,
      fields: [{ name: 'reason', label: T.reason, type: 'textarea', required: true, maxLength: 200, rows: 2 }],
      onSubmit: (v) => api.post(`/invite-rebates/${r.id}/cancel`, { reason: v.reason }),
    });
    if (ok !== undefined) {
      toast.success(T.cancelled);
      invalidate('/invite-rebates', '/invites');
    }
  };

  const columns: Column<InviteRebate>[] = [
    { key: 't', title: T.colTime, render: (r) => <span className="pa-num">{formatTime(r.created_at)}</span> },
    { key: 'inviter', title: T.colInviter, subTitle: T.colInvitee, render: (r) => <TwoLine top={<MerchantLink id={r.inviter_id} name={r.inviter_name} />} bottom={<MerchantLink id={r.invitee_id} name={r.invitee_name} />} /> },
    { key: 'kind', title: T.colKind, subTitle: T.colTrade, render: (r) => <TwoLine top={r.kind_name} bottom={r.kind === 1 ? <OrderLink tradeNo={r.trade_no} /> : <span className="pa-mono">{r.trade_no}</span>} /> },
    { key: 'base', title: T.colBase, align: 'right', render: (r) => <TwoLine top={formatMoney(r.base_amount)} bottom={`× ${formatRate(r.rate_bp)}`} /> },
    { key: 'amt', title: T.colAmount, align: 'right', render: (r) => <span className="pa-num">{formatMoney(r.amount)}</span> },
    { key: 'rev', title: T.colReversed, align: 'right', render: (r) => (moneyToNumber(r.reversed) > 0 ? <span className="ad-danger-text pa-num" title={`已扣回 ${formatMoney(r.reversed_applied)}`}>-{formatMoney(r.reversed)}</span> : '-') },
    { key: 'net', title: T.colNet, align: 'right', render: (r) => <Money value={r.net} /> },
    { key: 'st', title: T.colStatus, subTitle: T.colSettle, render: (r) => <TwoLine top={<Tag tone={REBATE_TONE[r.status] ?? 'neutral'}>{r.status_name}</Tag>} bottom={<span className="pa-num">{formatTime(r.settled_at ?? r.settle_at)}</span>} /> },
    {
      key: 'act',
      title: '',
      align: 'right',
      hidden: !canEdit,
      render: (r) =>
        r.status === 0 ? (
          <Button size="sm" variant="text" onClick={() => void cancel(r)}>
            {T.cancel}
          </Button>
        ) : null,
    },
  ];

  return (
    <>
      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching && !list.loading}>
        <FormField layout="inline" label={T.inviter}>
          <Input value={d.inviter_id} inputMode="numeric" placeholder="商户号" onValueChange={(v) => list.setDraft('inviter_id', digits(v))} />
        </FormField>
        <FormField layout="inline" label={T.invitee}>
          <Input value={d.invitee_id} inputMode="numeric" placeholder="商户号" onValueChange={(v) => list.setDraft('invitee_id', digits(v))} />
        </FormField>
        <FormField layout="inline" label={T.kind}>
          <Select value={d.kind} options={optOptions(gd?.rebate_kind)} onChange={(v) => list.setDraft('kind', v)} />
        </FormField>
        <FormField layout="inline" label={T.status}>
          <Select value={d.status} options={optOptions(gd?.rebate_status)} onChange={(v) => list.setDraft('status', v)} />
        </FormField>
        <FormField layout="inline" label={T.tradeNo}>
          <Input value={d.trade_no} maxLength={64} placeholder={T.tradeNo} onValueChange={(v) => list.setDraft('trade_no', v.trim())} />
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
          {extra.summary && (
            <span className="ad-tools-note" style={{ marginLeft: 0 }}>
              {T.summary(formatMoney(extra.summary.pending), formatMoney(extra.summary.settled))}
            </span>
          )}
        </TableTools>
        <Table columns={columns} rowKey="id" empty={T.rebEmpty} caption={T.tabRebates} {...list.tableProps} />
        <Pagination {...list.pagerProps} />
      </Card>
    </>
  );
}
