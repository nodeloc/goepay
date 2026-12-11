import {
  APPLY_STATUS,
  ApplyStatusTag,
  ButtonLink,
  FilterBar,
  FormField,
  IconButton,
  Input,
  Pagination,
  Segmented,
  Select,
  Table,
  TableTools,
  TextLink,
  TwoLine,
  formatCount,
  formatMoney,
  formatTime,
  useList,
  usePageMeta,
  type ApplyChannelBrief,
  type Applyment,
  type Column,
  type Paged,
} from '@goepay/ui';
import { useGet } from '../../lib/query';

const T = {
  title: '我的进件',
  crumbs: ['商户进件', '我的进件'],
  channel: '进件渠道',
  keyword: '关键字',
  keywordPh: '申请单号 / 主体名称',
  all: '全部',
  status: '进件状态',
  add: '新增进件',
  refresh: '刷新',
  colNo: '申请单号',
  colChannel: '进件渠道',
  colSubject: '主体',
  colStatus: '状态',
  colSub: '子商户号',
  colFee: '进件费',
  colTime: '创建时间',
  colUpdated: '更新时间',
  colAct: '操作',
  view: '查看',
  free: '免费',
  paid: '已扣费',
  unpaid: '未扣费',
  empty: '还没有进件申请',
  caption: '我的进件',
  total: (n: string) => `共 ${n} 条`,
};

const FILTERS = { status: '', apply_channel_id: '', keyword: '' };

export default function Records() {
  usePageMeta({ title: T.title, crumbs: T.crumbs });
  const list = useList<Applyment, typeof FILTERS>('/applyments', { filters: FILTERS });
  const channels = useGet<{ items: ApplyChannelBrief[] | null }>('/applyments/channels', undefined, { staleTime: 5 * 60_000 });
  const counts = (list.query.data as (Paged<Applyment> & { status_counts?: number[] }) | undefined)?.status_counts;
  const sum = counts?.reduce((a, b) => a + b, 0);
  const d = list.draft;

  const columns: Column<Applyment>[] = [
    {
      key: 'no',
      title: T.colNo,
      subTitle: T.colChannel,
      render: (a) => (
        <TwoLine
          top={
            <TextLink to={`/applyment/records/${a.id}`} mono>
              {a.apply_no}
            </TextLink>
          }
          bottom={a.apply_channel_name}
        />
      ),
    },
    { key: 'subject', title: T.colSubject, render: (a) => <TwoLine top={a.mch_name || '-'} bottom={a.mch_type_text} /> },
    { key: 'status', title: T.colStatus, render: (a) => <TwoLine top={<ApplyStatusTag a={a} />} bottom={a.reason ? <span className="mc-ellipsis" title={a.reason}>{a.reason}</span> : undefined} /> },
    { key: 'sub', title: T.colSub, render: (a) => <span className="pa-mono">{a.sub_mchid || '-'}</span> },
    { key: 'fee', title: T.colFee, align: 'right', render: (a) => (Number(a.price) > 0 ? <TwoLine top={formatMoney(a.price)} bottom={a.paid ? T.paid : T.unpaid} /> : T.free) },
    { key: 't', title: T.colTime, subTitle: T.colUpdated, render: (a) => <TwoLine top={formatTime(a.created_at)} bottom={formatTime(a.updated_at)} /> },
    {
      key: 'act',
      title: T.colAct,
      actions: true,
      render: (a) => (
        <ButtonLink size="sm" to={`/applyment/records/${a.id}`}>
          {T.view}
        </ButtonLink>
      ),
    },
  ];

  return (
    <>
      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching}>
        <FormField layout="inline" label={T.channel}>
          <Select value={d.apply_channel_id} options={[{ value: '', label: T.all }, ...(channels.data?.items ?? []).map((c) => ({ value: String(c.id), label: c.name }))]} onChange={(v) => list.setDraft('apply_channel_id', v)} />
        </FormField>
        <FormField layout="inline" label={T.keyword}>
          <Input value={d.keyword} maxLength={64} placeholder={T.keywordPh} onValueChange={(v) => list.setDraft('keyword', v)} />
        </FormField>
      </FilterBar>
      <div className="pa-card">
        <TableTools extra={<IconButton icon="refresh" size="sm" label={T.refresh} onClick={list.refetch} />}>
          <ButtonLink size="sm" variant="primary" icon="plus" to="/applyment/channels">
            {T.add}
          </ButtonLink>
          <div style={{ maxWidth: '100%', overflowX: 'auto' }}>
            <Segmented
              aria-label={T.status}
              value={list.filters.status}
              onChange={(v) => list.setFilters({ status: v })}
              options={[
                { value: '', label: sum !== undefined ? `${T.all} ${formatCount(sum)}` : T.all },
                ...APPLY_STATUS.map((s) => ({ value: String(s.value), label: counts?.[s.value] ? `${s.label} ${formatCount(counts[s.value])}` : s.label })),
              ]}
            />
          </div>
        </TableTools>
        <Table caption={T.caption} columns={columns} rowKey="id" empty={T.empty} {...list.tableProps} />
        <Pagination {...list.pagerProps} summary={T.total(formatCount(list.total))} />
      </div>
    </>
  );
}
