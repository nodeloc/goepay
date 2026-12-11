import {
  APPLY_STATUS,
  ApplyStatusTag,
  ButtonLink,
  Can,
  Card,
  FilterBar,
  FormField,
  Input,
  Pagination,
  RowActions,
  Select,
  Table,
  TableTools,
  Tag,
  TextLink,
  TwoLine,
  applyActions,
  applyQueryable,
  formatCount,
  formatMoney,
  formatTime,
  useApi,
  useList,
  usePageMeta,
  useSession,
  type Applyment,
  type Column,
  type MenuEntry,
} from '@goepay/ui';
import { MerchantLink, RefreshButton, StatusTabs } from '../../components/Bits';
import { digits } from '../../lib/ext';
import { P } from '../../lib/perms';
import { listExtra, useGet, useInvalidate } from '../../lib/query';
import type { ApplyChannel } from './types';

const T = {
  title: '进件商户',
  crumbs: ['进件管理', '进件商户'],
  merchant: '商户号',
  channel: '进件渠道',
  keyword: '关键字',
  keywordPh: '申请单号 / 主体名称 / 子商户号',
  all: '全部',
  add: '代商户填写',
  colNo: '申请单号',
  colChannel: '进件渠道',
  colMerchant: '商户',
  colSubject: '主体',
  colStatus: '状态',
  colSub: '子商户号',
  colFee: '进件费',
  colTime: '创建时间',
  colUpdated: '更新时间',
  colAct: '操作',
  view: '查看',
  query: '查询进度',
  del: '删除',
  more: '更多操作',
  paid: '已扣费',
  unpaid: '未扣费',
  free: '免费',
  empty: '没有进件申请',
  total: (n: string) => `共 ${n} 条申请`,
  statusLabel: '进件状态',
};

const FILTERS = { status: '', merchant_id: '', apply_channel_id: '', keyword: '' };

export default function Applyments() {
  usePageMeta({ title: T.title, crumbs: T.crumbs });
  const api = useApi();
  const invalidate = useInvalidate();
  const { can } = useSession();
  const canOp = can(P.applymentOperate);
  const list = useList<Applyment, typeof FILTERS>('/applyments', { filters: FILTERS });
  const channels = useGet<{ items: ApplyChannel[] }>('/apply-channels', undefined, { staleTime: 5 * 60_000 });
  const counts = listExtra<{ status_counts: number[] }>(list).status_counts;
  const d = list.draft;
  const refresh = () => invalidate('/applyments');

  const channelOptions = [{ value: '', label: T.all }, ...(channels.data?.items ?? []).map((c) => ({ value: String(c.id), label: c.name }))];

  const actions = (a: Applyment): MenuEntry[] => [
    ...(applyQueryable(a.status, a.submitting) ? [{ key: 'q', label: T.query, icon: 'refresh' as const, onSelect: () => void applyActions.query(api, a).then((ok) => ok && refresh()) }] : []),
    { key: 'del', label: T.del, icon: 'trash', danger: true, onSelect: () => void applyActions.remove(api, a).then((ok) => ok && refresh()) },
  ];

  const columns: Column<Applyment>[] = [
    {
      key: 'no',
      title: T.colNo,
      subTitle: T.colChannel,
      render: (a) => (
        <TwoLine
          top={
            <TextLink to={`/applyments/${a.id}`} mono>
              {a.apply_no}
            </TextLink>
          }
          bottom={a.apply_channel_name}
        />
      ),
    },
    { key: 'm', title: T.colMerchant, render: (a) => <MerchantLink id={a.merchant_id} name={a.merchant_name} /> },
    { key: 'subject', title: T.colSubject, render: (a) => <TwoLine top={a.mch_name || '-'} bottom={a.mch_type_text} /> },
    {
      key: 'status',
      title: T.colStatus,
      render: (a) => <TwoLine top={<ApplyStatusTag a={a} />} bottom={a.reason ? <span className="ad-ellipsis" title={a.reason}>{a.reason}</span> : undefined} />,
    },
    { key: 'sub', title: T.colSub, render: (a) => <span className="pa-mono">{a.sub_mchid || '-'}</span> },
    {
      key: 'fee',
      title: T.colFee,
      align: 'right',
      render: (a) => (Number(a.price) > 0 ? <TwoLine top={<span className="pa-num">{formatMoney(a.price)}</span>} bottom={a.paid ? T.paid : T.unpaid} /> : <Tag tone="success" plain>{T.free}</Tag>),
    },
    { key: 't', title: T.colTime, subTitle: T.colUpdated, render: (a) => <TwoLine top={formatTime(a.created_at)} bottom={formatTime(a.updated_at)} /> },
    {
      key: 'act',
      title: T.colAct,
      align: 'right',
      width: 120,
      render: (a) => (
        <span className="gp-row-actions">
          <ButtonLink size="sm" to={`/applyments/${a.id}`}>
            {T.view}
          </ButtonLink>
          {canOp && <RowActions items={actions(a)} label={T.more} />}
        </span>
      ),
    },
  ];

  return (
    <>
      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching && !list.loading}>
        <FormField layout="inline" label={T.merchant}>
          <Input value={d.merchant_id} inputMode="numeric" placeholder={T.merchant} onValueChange={(v) => list.setDraft('merchant_id', digits(v))} />
        </FormField>
        <FormField layout="inline" label={T.channel}>
          <Select value={d.apply_channel_id} options={channelOptions} onChange={(v) => list.setDraft('apply_channel_id', v)} />
        </FormField>
        <FormField layout="inline" label={T.keyword}>
          <Input value={d.keyword} maxLength={64} placeholder={T.keywordPh} onValueChange={(v) => list.setDraft('keyword', v)} />
        </FormField>
      </FilterBar>
      <Card>
        <TableTools extra={<RefreshButton onClick={list.refetch} busy={list.fetching} />}>
          <Can perm={P.applymentOperate}>
            <ButtonLink size="sm" variant="primary" icon="plus" to="/applyments/new">
              {T.add}
            </ButtonLink>
          </Can>
          <StatusTabs
            label={T.statusLabel}
            value={list.filters.status}
            counts={counts}
            onChange={(v) => list.setFilters({ status: v })}
            items={[{ value: '', label: T.all }, ...APPLY_STATUS.map((s) => ({ value: String(s.value), label: s.label, countIndex: s.value }))]}
          />
        </TableTools>
        <Table columns={columns} rowKey="id" empty={T.empty} caption={T.total(formatCount(list.total))} {...list.tableProps} />
        <Pagination {...list.pagerProps} summary={T.total(formatCount(list.total))} />
      </Card>
    </>
  );
}
