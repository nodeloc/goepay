import {
  Alert,
  Button,
  Card,
  CopyButton,
  Copyable,
  IconButton,
  Money,
  Pagination,
  QRCode,
  Segmented,
  Select,
  Skeleton,
  StatCard,
  StatGrid,
  StatusBadge,
  Table,
  TableTools,
  Tabs,
  Tag,
  TwoLine,
  confirm,
  errorMessage,
  formatCount,
  formatMoney,
  formatRate,
  formatTime,
  toast,
  useApi,
  useList,
  usePageMeta,
  type Column,
  type Paged,
} from '@goepay/ui';
import { useState } from 'react';
import { isZeroAmount } from '../../lib/format';
import { useGet, useInvalidate } from '../../lib/query';
import type { InviteCode, InviteOverview, InviteRebate, Invitee } from '../../types';

const T = {
  title: '邀请返利',
  crumbs: ['账户设置', '邀请返利'],
  paused: '平台已暂停邀请返利：新的邀请关系照常记录，暂不产生返利。',
  invitees: '邀请的商户',
  pending: '待入账返利',
  settled: '已入账返利',
  link: '我的邀请链接',
  linkSub: '新商户通过此链接注册即成为你邀请的商户',
  qr: '邀请链接二维码',
  code: '推广码',
  copyLink: '复制链接',
  rules: '返利规则',
  base: { profit: '平台利润', fee: '平台手续费', amount: '订单金额' } as Record<string, string>,
  ruleRate: (r: string, base: string) => `被邀请商户的每笔订单，按${base}的 ${r} 返利给你`,
  ruleCap: '单笔返利不超过该订单的平台利润',
  ruleValid: (d: number) => (d === 0 ? '长期有效' : `自邀请关系建立起 ${d} 天内有效`),
  ruleCapAmount: (v: string) => `每个被邀请商户累计返利上限 ${v}`,
  ruleSettle: (d: number) => (d === 0 ? '返利约 1 分钟内入账' : `返利在订单完成 ${d} 天后入账`),
  ruleGroup: (r: string) => `被邀请商户购买会员等级时，按支付金额的 ${r} 返利`,
  ruleRefund: '被邀请商户的订单退款时，返利按比例冲回（已入账的从余额中扣回）。',
  // 邀请码
  codes: '一次性邀请码',
  codesSub: (n: number, q: number) => `平台要求注册时填写邀请码时使用；最多同时持有 ${q} 个未使用的邀请码（当前 ${n} 个）`,
  codesSubOpt: (n: number, q: number) => `一次性使用；最多同时持有 ${q} 个未使用的邀请码（当前 ${n} 个）`,
  codesRequired: '平台已开启「注册需要邀请码」，新商户注册时需要填写你的邀请码。',
  generate: '生成邀请码',
  generated: (c: string) => `已生成邀请码 ${c}`,
  delTitle: '删除这个邀请码？',
  del: '删除',
  deleted: '邀请码已删除',
  codeUnused: '未使用',
  codeUsed: '已使用',
  colCode: '邀请码',
  colStatus: '状态',
  colCreated: '生成时间',
  colUsed: '使用时间',
  colAct: '操作',
  codesCaption: '我的邀请码',
  codesEmpty: '还没有邀请码',
  // 列表
  tabsLabel: '邀请记录',
  tabInvitees: '邀请的商户',
  tabRebates: '返利明细',
  refresh: '刷新',
  count: (n: string) => `共 ${n} 条`,
  colMerchant: '商户',
  colAccount: '账号',
  colMStatus: '状态',
  colRegistered: '注册时间',
  colBound: '建立关系',
  colRebate: '累计返利',
  inviteesCaption: '邀请的商户',
  inviteesEmpty: '还没有邀请到商户，把邀请链接分享出去吧',
  kind: '类型',
  status: '状态',
  all: '全部',
  kinds: [
    { value: '1', label: '订单返利' },
    { value: '2', label: '会员等级返利' },
  ],
  statuses: [
    { value: '0', label: '待入账' },
    { value: '1', label: '已入账' },
    { value: '2', label: '已取消' },
  ],
  summary: (p: string, s: string) => `待入账 ${p}，已入账 ${s}`,
  colTime: '时间',
  colInvitee: '被邀请商户',
  colKind: '类型',
  colRate: '比例',
  colAmount: '返利',
  colReversed: '冲回',
  colNet: '净额',
  colSettle: '入账时间',
  colSettlePlan: '预计入账',
  rebatesCaption: '返利明细',
  rebatesEmpty: '暂无返利记录',
};

const REBATE_TONE: Record<number, 'warning' | 'success' | 'neutral'> = { 0: 'warning', 1: 'success', 2: 'neutral' };

/** 邀请返利（13.4）：邀请链接与二维码、规则、一次性邀请码、邀请的商户、返利明细。 */
export default function Invite() {
  usePageMeta({ title: T.title, crumbs: T.crumbs });
  const q = useGet<InviteOverview>('/invite');
  const v = q.data;
  const [tab, setTab] = useState<'invitees' | 'rebates'>('invitees');

  if (q.isError) {
    return (
      <Alert tone="danger" action={<Button size="sm" onClick={() => void q.refetch()}>{T.refresh}</Button>}>
        {errorMessage(q.error)}
      </Alert>
    );
  }

  return (
    <>
      {v && !v.rules.open && <Alert tone="info">{T.paused}</Alert>}
      <StatGrid>
        <StatCard label={T.invitees} value={v ? formatCount(v.invitee_count) : '-'} icon="users" loading={!v} />
        <StatCard label={T.pending} value={formatMoney(v?.rebate_pending)} icon="clock" loading={!v} />
        <StatCard label={T.settled} value={formatMoney(v?.rebate_settled)} icon="wallet" loading={!v} />
      </StatGrid>

      <div className="mc-cols">
        <div className="mc-col-main">
          <Card title={T.link} sub={T.linkSub}>
            {!v ? (
              <Skeleton height={200} />
            ) : (
              <div className="mc-invite">
                <QRCode value={v.link} size={168} label={T.qr} />
                <div className="mc-invite-text">
                  <div className="mc-secret">
                    <code>{v.link}</code>
                    <CopyButton text={v.link} label={T.copyLink} />
                  </div>
                  <span className="mc-kv-desc">
                    {T.code}：<Copyable text={v.code} mono />
                  </span>
                </div>
              </div>
            )}
          </Card>
          {v && (v.code_quota > 0 || v.code_required) && <Codes ov={v} />}
        </div>
        <div className="mc-col-side">
          <Card title={T.rules}>
            {!v ? (
              <Skeleton height={140} />
            ) : (
              <ul className="mc-ol">
                <li>{T.ruleRate(formatRate(v.rules.rate_bp), T.base[v.rules.base] ?? v.rules.base)}</li>
                {v.rules.cap_profit && v.rules.base !== 'profit' && <li>{T.ruleCap}</li>}
                <li>{T.ruleValid(v.rules.valid_days)}</li>
                {!isZeroAmount(v.rules.cap_amount) && <li>{T.ruleCapAmount(formatMoney(v.rules.cap_amount))}</li>}
                <li>{T.ruleSettle(v.rules.settle_days)}</li>
                {!isZeroAmount(v.rules.group_rate_bp) && <li>{T.ruleGroup(formatRate(v.rules.group_rate_bp))}</li>}
                <li>{T.ruleRefund}</li>
              </ul>
            )}
          </Card>
        </div>
      </div>

      <div className="pa-card">
        <Tabs
          aria-label={T.tabsLabel}
          value={tab}
          onChange={setTab}
          items={[
            { key: 'invitees', label: T.tabInvitees, count: v?.invitee_count },
            { key: 'rebates', label: T.tabRebates },
          ]}
        />
        {tab === 'invitees' ? <Invitees /> : <Rebates />}
      </div>
    </>
  );
}

function Codes({ ov }: { ov: InviteOverview }) {
  const api = useApi();
  const invalidate = useInvalidate();
  const q = useGet<Paged<InviteCode>>('/invite/codes', { page: 1, page_size: 50 });
  const [busy, setBusy] = useState(false);
  const full = ov.code_unused >= ov.code_quota;

  const generate = async () => {
    setBusy(true);
    try {
      const c = await api.post<InviteCode>('/invite/codes', {});
      toast.success(T.generated(c.code));
      invalidate('/invite');
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  const remove = async (c: InviteCode) => {
    if (!(await confirm({ title: T.delTitle, content: c.code, confirmText: T.del, tone: 'danger' }))) return;
    try {
      await api.delete(`/invite/codes/${c.id}`);
      toast.success(T.deleted);
      invalidate('/invite');
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const columns: Column<InviteCode>[] = [
    { key: 'code', title: T.colCode, render: (c) => <Copyable text={c.code} mono /> },
    { key: 'status', title: T.colStatus, render: (c) => <Tag tone={c.used ? 'neutral' : 'info'}>{c.used ? T.codeUsed : T.codeUnused}</Tag> },
    { key: 'created_at', title: T.colCreated, subTitle: T.colUsed, render: (c) => <TwoLine top={formatTime(c.created_at)} bottom={formatTime(c.used_at)} /> },
    {
      key: 'act',
      title: T.colAct,
      actions: true,
      render: (c) => (c.used ? '-' : <IconButton icon="trash" variant="ghost" size="sm" label={`${T.del} ${c.code}`} onClick={() => void remove(c)} />),
    },
  ];

  return (
    <Card
      title={T.codes}
      sub={ov.code_quota > 0 ? (ov.code_required ? T.codesSub(ov.code_unused, ov.code_quota) : T.codesSubOpt(ov.code_unused, ov.code_quota)) : undefined}
      tools={
        ov.code_quota > 0 && (
          <Button size="sm" variant="primary" icon="plus" loading={busy} disabled={full} onClick={() => void generate()}>
            {T.generate}
          </Button>
        )
      }
    >
      {ov.code_required && <Alert tone="info">{T.codesRequired}</Alert>}
      <Table caption={T.codesCaption} columns={columns} rows={q.data?.items} rowKey="id" empty={T.codesEmpty} loading={q.isPending} error={q.isError ? q.error : null} onRetry={() => void q.refetch()} skeletonRows={2} />
    </Card>
  );
}

function Invitees() {
  const list = useList<Invitee, Record<string, string>>('/invite/invitees', { filters: {}, prefix: 'i_', pageSize: 10 });
  const columns: Column<Invitee>[] = [
    { key: 'id', title: T.colMerchant, subTitle: T.colAccount, render: (r) => <TwoLine top={<span className="pa-mono">{r.id}</span>} bottom={r.account || '-'} /> },
    { key: 'status', title: T.colMStatus, render: (r) => <StatusBadge kind="merchant" value={r.status} /> },
    { key: 'registered_at', title: T.colRegistered, subTitle: T.colBound, render: (r) => <TwoLine top={formatTime(r.registered_at)} bottom={formatTime(r.bound_at)} /> },
    { key: 'rebate_total', title: T.colRebate, align: 'right', render: (r) => <Money value={r.rebate_total} /> },
  ];
  return (
    <>
      <TableTools extra={<IconButton icon="refresh" size="sm" label={T.refresh} onClick={list.refetch} />}>
        <span className="mc-summary">{!list.loading && !list.error && T.count(formatCount(list.total))}</span>
      </TableTools>
      <Table caption={T.inviteesCaption} columns={columns} rowKey="id" empty={T.inviteesEmpty} skeletonRows={3} {...list.tableProps} />
      <Pagination {...list.pagerProps} pageSizeOptions={[10, 20, 50]} />
    </>
  );
}

const REBATE_FILTERS = { kind: '', status: '' };

function Rebates() {
  const list = useList<InviteRebate, typeof REBATE_FILTERS>('/invite/rebates', { filters: REBATE_FILTERS, prefix: 'r_', pageSize: 10 });
  const summary = (list.query.data as (Paged<InviteRebate> & { summary?: { pending: string; settled: string } }) | undefined)?.summary;
  const columns: Column<InviteRebate>[] = [
    { key: 'created_at', title: T.colTime, render: (r) => formatTime(r.created_at) },
    { key: 'invitee_id', title: T.colInvitee, render: (r) => <span className="pa-mono">{r.invitee_id}</span> },
    { key: 'kind', title: T.colKind, subTitle: T.colRate, render: (r) => <TwoLine top={r.kind_name} bottom={formatRate(r.rate_bp)} /> },
    { key: 'amount', title: T.colAmount, subTitle: T.colReversed, align: 'right', render: (r) => <TwoLine top={formatMoney(r.amount)} bottom={isZeroAmount(r.reversed) ? '-' : `-${formatMoney(r.reversed)}`} /> },
    { key: 'net', title: T.colNet, align: 'right', render: (r) => <Money value={r.net} accent /> },
    { key: 'status', title: T.status, render: (r) => <Tag tone={REBATE_TONE[r.status] ?? 'neutral'}>{r.status_name}</Tag> },
    { key: 'settle', title: T.colSettle, subTitle: T.colSettlePlan, render: (r) => <TwoLine top={formatTime(r.settled_at)} bottom={formatTime(r.settle_at)} /> },
  ];
  return (
    <>
      <TableTools
        extra={
          <>
            <Select inline aria-label={T.kind} options={[{ value: '', label: `${T.kind}：${T.all}` }, ...T.kinds]} value={list.filters.kind} onChange={(x) => list.setFilters({ kind: x })} />
            <Segmented aria-label={T.status} value={list.filters.status} onChange={(x) => list.setFilters({ status: x })} options={[{ value: '', label: T.all }, ...T.statuses]} />
            <IconButton icon="refresh" size="sm" label={T.refresh} onClick={list.refetch} />
          </>
        }
      >
        <span className="mc-summary" aria-live="polite">
          {!list.loading && !list.error && <span>{T.count(formatCount(list.total))}</span>}
          {summary && <span>{T.summary(formatMoney(summary.pending), formatMoney(summary.settled))}</span>}
        </span>
      </TableTools>
      <Table caption={T.rebatesCaption} columns={columns} rowKey="id" empty={T.rebatesEmpty} skeletonRows={3} {...list.tableProps} />
      <Pagination {...list.pagerProps} pageSizeOptions={[10, 20, 50]} />
    </>
  );
}
