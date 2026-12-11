import { Card, DateRangePicker, FilterBar, FormField, Input, Pagination, Select, Table, TableTools, Tag, TextLink, TwoLine, formatCount, formatTime, useList, type Column } from '@goepay/ui';
import { MerchantLink, RefreshButton, StatusTabs } from '../../components/Bits';
import type { Realname as Item } from '../../lib/ext-types';
import { REALNAME_TONE, digits, optLabel, optOptions, useGrowthDict } from '../../lib/ext';
import { listExtra } from '../../lib/query';

const T = {
  tabs: '审核状态',
  all: '全部',
  merchant: '商户号',
  kind: '认证类型',
  keyword: '姓名 / 企业',
  keywordPh: '姓名或企业名称',
  time: '提交时间',
  colId: '申请',
  colMerchant: '商户',
  colKind: '类型',
  colName: '姓名 / 证件',
  colCorp: '企业 / 信用代码',
  colStatus: '状态',
  colReviewer: '审核',
  colCreated: '提交时间',
  view: '审核',
  detail: '详情',
  note: '证件号加密存储，列表只显示遮挡值；查看完整证件号需要在详情页验证登录密码，并记入操作日志。',
  total: (n: string) => `共 ${n} 条申请`,
  empty: '没有实名申请',
};

/** 实名申请状态（下标即状态值，与 status_counts 对应）。 */
const STATUS = ['待审核', '已通过', '已驳回', '已撤回', '已失效'];

const FILTERS = { status: '', merchant_id: '', kind: '', keyword: '', from: '', to: '' };

export default function Realname() {
  const gd = useGrowthDict();
  const list = useList<Item, typeof FILTERS>('/realname', { filters: FILTERS });
  const extra = listExtra<{ status_counts: number[] }>(list);
  const d = list.draft;
  const statusItems = [{ value: '', label: T.all }, ...STATUS.map((label, i) => ({ value: String(i), label, countIndex: i }))];

  const columns: Column<Item>[] = [
    {
      key: 'id',
      title: T.colId,
      render: (r) => (
        <TextLink to={`/certifications/${r.id}`} mono>
          #{r.id}
        </TextLink>
      ),
    },
    { key: 'm', title: T.colMerchant, render: (r) => <MerchantLink id={r.merchant_id} name={r.merchant_name} /> },
    { key: 'k', title: T.colKind, render: (r) => <Tag tone={r.kind === 2 ? 'info' : r.kind === 9 ? 'warning' : 'neutral'} plain>{r.kind_name}</Tag> },
    { key: 'n', title: T.colName, render: (r) => (r.kind === 9 ? '-' : <TwoLine top={r.name || '-'} bottom={<span className="pa-mono">{r.id_no_mask ? `${optLabel(gd?.id_type, r.id_type)} ${r.id_no_mask}` : '-'}</span>} />) },
    { key: 'c', title: T.colCorp, render: (r) => (r.kind === 2 ? <TwoLine top={r.corp_name} bottom={<span className="pa-mono">{r.corp_no_mask}</span>} /> : '-') },
    { key: 's', title: T.colStatus, render: (r) => <Tag tone={REALNAME_TONE[r.status] ?? 'neutral'}>{r.status_name}</Tag> },
    { key: 'rv', title: T.colReviewer, render: (r) => (r.reviewer ? <TwoLine top={r.reviewer} bottom={<span className="pa-num">{formatTime(r.reviewed_at)}</span>} /> : '-') },
    { key: 'ct', title: T.colCreated, render: (r) => <span className="pa-num">{formatTime(r.created_at)}</span> },
    {
      key: 'act',
      title: '',
      align: 'right',
      render: (r) => (
        <TextLink to={`/certifications/${r.id}`}>{r.status === 0 ? T.view : T.detail}</TextLink>
      ),
    },
  ];

  return (
    <>
      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching && !list.loading}>
        <FormField layout="inline" label={T.merchant}>
          <Input value={d.merchant_id} inputMode="numeric" placeholder={T.merchant} onValueChange={(v) => list.setDraft('merchant_id', digits(v))} />
        </FormField>
        <FormField layout="inline" label={T.kind}>
          <Select value={d.kind} options={optOptions(gd?.realname_kind)} onChange={(v) => list.setDraft('kind', v)} />
        </FormField>
        <FormField layout="inline" label={T.keyword}>
          <Input value={d.keyword} maxLength={64} placeholder={T.keywordPh} onValueChange={(v) => list.setDraft('keyword', v)} />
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
        <StatusTabs label={T.tabs} value={list.filters.status} counts={extra.status_counts} onChange={(v) => list.setFilters({ status: v })} items={statusItems} />
        <TableTools extra={<RefreshButton onClick={list.refetch} busy={list.fetching} />}>
          <span className="ad-tools-note" style={{ marginLeft: 0 }}>
            {T.note}
          </span>
        </TableTools>
        <Table columns={columns} rowKey="id" empty={T.empty} caption={T.total(formatCount(list.total))} {...list.tableProps} />
        <Pagination {...list.pagerProps} />
      </Card>
    </>
  );
}
