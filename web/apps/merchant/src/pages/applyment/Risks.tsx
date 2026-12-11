import {
  FilterBar,
  FormField,
  IconButton,
  Input,
  Pagination,
  RISK_STATUS,
  Select,
  Table,
  TableTools,
  Tag,
  TwoLine,
  formatCount,
  formatTime,
  useList,
  usePageMeta,
  type Column,
  type MchRisk,
} from '@goepay/ui';

const T = {
  title: '管控记录',
  crumbs: ['商户进件', '管控记录'],
  intro: '支付机构对你的子商户做出的风险管控与处罚通知（如限制收款、关闭支付权限）。请按「恢复方式」尽快整改，解除后状态会更新为「已解除」。',
  keyword: '关键字',
  keywordPh: '子商户号 / 主体名称',
  status: '状态',
  all: '全部',
  refresh: '刷新',
  colSub: '子商户 / 主体',
  colRisk: '风险类型',
  colPunish: '处罚',
  colPunishAt: '处罚时间',
  colRecover: '恢复方式',
  colStatus: '状态',
  recoverLink: '去处理',
  caption: '管控记录',
  empty: '没有管控记录',
  total: (n: string) => `共 ${n} 条`,
};

const FILTERS = { status: '', keyword: '' };

export default function Risks() {
  usePageMeta({ title: T.title, crumbs: T.crumbs });
  const list = useList<MchRisk, typeof FILTERS>('/mch-risks', { filters: FILTERS });
  const d = list.draft;
  const columns: Column<MchRisk>[] = [
    { key: 'sub', title: T.colSub, render: (r) => <TwoLine top={<span className="pa-mono">{r.sub_mchid || '-'}</span>} bottom={r.mch_name || '-'} /> },
    { key: 'risk', title: T.colRisk, wrap: true, render: (r) => <TwoLine top={r.risk_type || '-'} bottom={r.risk_desc || undefined} /> },
    { key: 'punish', title: T.colPunish, wrap: true, render: (r) => <TwoLine top={r.punish_type || '-'} bottom={r.punish_desc || undefined} /> },
    { key: 'at', title: T.colPunishAt, render: (r) => formatTime(r.punish_at ?? r.created_at) },
    {
      key: 'recover',
      title: T.colRecover,
      wrap: true,
      render: (r) => (
        <TwoLine
          top={r.recover_way || '-'}
          bottom={
            r.recover_url ? (
              <a className="pa-link" href={r.recover_url} target="_blank" rel="noopener noreferrer">
                {T.recoverLink}
              </a>
            ) : undefined
          }
        />
      ),
    },
    { key: 'st', title: T.colStatus, render: (r) => <Tag tone={RISK_STATUS[r.status]?.tone ?? 'neutral'}>{r.status_text || RISK_STATUS[r.status]?.label}</Tag> },
  ];
  return (
    <>
      <p className="mc-hint">{T.intro}</p>
      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching}>
        <FormField layout="inline" label={T.status}>
          <Select value={d.status} options={[{ value: '', label: T.all }, ...RISK_STATUS.map((s) => ({ value: String(s.value), label: s.label }))]} onChange={(v) => list.setDraft('status', v)} />
        </FormField>
        <FormField layout="inline" label={T.keyword}>
          <Input value={d.keyword} maxLength={64} placeholder={T.keywordPh} onValueChange={(v) => list.setDraft('keyword', v)} />
        </FormField>
      </FilterBar>
      <div className="pa-card">
        <TableTools extra={<IconButton icon="refresh" size="sm" label={T.refresh} onClick={list.refetch} />}>
          <span className="mc-summary">{T.total(formatCount(list.total))}</span>
        </TableTools>
        <Table caption={T.caption} columns={columns} rowKey="id" empty={T.empty} {...list.tableProps} />
        <Pagination {...list.pagerProps} />
      </div>
    </>
  );
}
