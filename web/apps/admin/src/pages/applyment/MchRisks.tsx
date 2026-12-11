import {
  Button,
  Card,
  FilterBar,
  FormField,
  Input,
  Pagination,
  RISK_STATUS,
  Segmented,
  Select,
  Table,
  TableTools,
  Tag,
  TwoLine,
  confirm,
  errorMessage,
  formatCount,
  formatTime,
  toast,
  useApi,
  useList,
  usePageMeta,
  useSession,
  type Column,
  type MchRisk,
} from '@goepay/ui';
import { MerchantLink, RefreshButton } from '../../components/Bits';
import { digits } from '../../lib/ext';
import { channelOptions } from '../../lib/options';
import { P } from '../../lib/perms';
import { useDict, useInvalidate } from '../../lib/query';

const T = {
  title: '管控记录',
  crumbs: ['进件管理', '管控记录'],
  intro: '上游（如微信支付）推送的商户违规与处罚通知，例如限制收款、关闭支付权限。商户按「恢复方式」整改后，上游解除管控时请在这里标记为已解除。',
  merchant: '商户号',
  channel: '通道',
  keyword: '关键字',
  keywordPh: '子商户号 / 主体名称 / 上游单号',
  status: '处理状态',
  all: '全部',
  colMerchant: '商户',
  colSub: '子商户 / 主体',
  colChannel: '通道',
  colRisk: '风险类型',
  colPunish: '处罚',
  colPunishAt: '处罚时间',
  colRecover: '恢复方式',
  colStatus: '状态',
  colAct: '操作',
  recoverLink: '去处理',
  resolve: '标记已解除',
  reopen: '改为处理中',
  resolveTitle: '标记为已解除？',
  resolveBody: '确认上游已解除对该商户的管控后再标记。',
  reopenTitle: '改回处理中？',
  done: '已更新',
  empty: '没有管控记录',
  total: (n: string) => `共 ${n} 条记录`,
};

const FILTERS = { status: '', merchant_id: '', channel_id: '', keyword: '' };

export default function MchRisks() {
  usePageMeta({ title: T.title, crumbs: T.crumbs });
  const api = useApi();
  const dict = useDict();
  const invalidate = useInvalidate();
  const { can } = useSession();
  const canOp = can(P.applymentOperate);
  const list = useList<MchRisk, typeof FILTERS>('/mch-risks', { filters: FILTERS });
  const d = list.draft;

  const setStatus = async (r: MchRisk, status: number) => {
    const ok = await confirm(status === 1 ? { title: T.resolveTitle, content: T.resolveBody, confirmText: T.resolve } : { title: T.reopenTitle, confirmText: T.reopen });
    if (!ok) return;
    try {
      await api.post(`/mch-risks/${r.id}/status`, { status });
      toast.success(T.done);
      invalidate('/mch-risks');
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const columns: Column<MchRisk>[] = [
    { key: 'm', title: T.colMerchant, render: (r) => <MerchantLink id={r.merchant_id} name={r.merchant_name} /> },
    { key: 'sub', title: T.colSub, render: (r) => <TwoLine top={<span className="pa-mono">{r.sub_mchid || '-'}</span>} bottom={r.mch_name || '-'} /> },
    { key: 'ch', title: T.colChannel, render: (r) => (r.channel_id ? `#${r.channel_id} ${r.channel_name ?? ''}` : '-') },
    { key: 'risk', title: T.colRisk, wrap: true, render: (r) => <TwoLine top={r.risk_type || '-'} bottom={r.risk_desc ? <span className="ad-ellipsis" title={r.risk_desc}>{r.risk_desc}</span> : undefined} /> },
    { key: 'punish', title: T.colPunish, wrap: true, render: (r) => <TwoLine top={r.punish_type || '-'} bottom={r.punish_desc ? <span className="ad-ellipsis" title={r.punish_desc}>{r.punish_desc}</span> : undefined} /> },
    { key: 'at', title: T.colPunishAt, render: (r) => <span className="pa-num">{formatTime(r.punish_at ?? r.created_at)}</span> },
    {
      key: 'recover',
      title: T.colRecover,
      wrap: true,
      render: (r) => (
        <TwoLine
          top={r.recover_way || '-'}
          bottom={
            r.recover_url ? (
              <a href={r.recover_url} target="_blank" rel="noopener noreferrer">
                {T.recoverLink}
              </a>
            ) : undefined
          }
        />
      ),
    },
    { key: 'st', title: T.colStatus, render: (r) => <Tag tone={RISK_STATUS[r.status]?.tone ?? 'neutral'}>{r.status_text || RISK_STATUS[r.status]?.label}</Tag> },
    {
      key: 'act',
      title: T.colAct,
      align: 'right',
      hidden: !canOp,
      render: (r) =>
        r.status === 0 ? (
          <Button size="sm" variant="primary" onClick={() => void setStatus(r, 1)}>
            {T.resolve}
          </Button>
        ) : (
          <Button size="sm" onClick={() => void setStatus(r, 0)}>
            {T.reopen}
          </Button>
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
          <Select value={d.channel_id} options={channelOptions(dict)} onChange={(v) => list.setDraft('channel_id', v)} />
        </FormField>
        <FormField layout="inline" label={T.keyword}>
          <Input value={d.keyword} maxLength={64} placeholder={T.keywordPh} onValueChange={(v) => list.setDraft('keyword', v)} />
        </FormField>
      </FilterBar>
      <Card>
        <TableTools extra={<RefreshButton onClick={list.refetch} busy={list.fetching} />}>
          <div className="ad-seg-scroll">
            <Segmented
              aria-label={T.status}
              value={list.filters.status}
              onChange={(v) => list.setFilters({ status: v })}
              options={[{ value: '', label: T.all }, ...RISK_STATUS.map((s) => ({ value: String(s.value), label: s.label }))]}
            />
          </div>
        </TableTools>
        <p className="ad-hint">{T.intro}</p>
        <Table columns={columns} rowKey="id" empty={T.empty} caption={T.total(formatCount(list.total))} {...list.tableProps} />
        <Pagination {...list.pagerProps} summary={T.total(formatCount(list.total))} />
      </Card>
    </>
  );
}
