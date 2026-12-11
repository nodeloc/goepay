import { Button, Can, Card, FilterBar, FormField, Input, Pagination, Table, TableTools, StatusBadge, confirm, errorMessage, formatCount, formatTime, toast, useApi, useList, useSession, type Column } from '@goepay/ui';
import { MerchantLink, RefreshButton, StatusTabs } from '../../components/Bits';
import { formDialog } from '../../components/FormDialog';
import { P } from '../../lib/perms';
import { useInvalidate } from '../../lib/query';
import type { MerchantDomain, PagedExtra } from '../../lib/types';

const T = {
  tabs: '审核状态',
  all: '全部',
  pending: '待审核',
  approved: '已通过',
  rejected: '已拒绝',
  merchant: '商户号',
  keyword: '域名',
  keywordPh: '域名关键字',
  add: '为商户添加域名',
  addMerchant: '商户号',
  addDomain: '域名',
  addHelp: '如 shop.example.com；会规范化为小写，管理员添加的域名直接通过',
  added: '域名已添加',
  approve: '通过',
  reject: '拒绝',
  del: '删除',
  approveTitle: (d: string) => `通过域名 ${d} 的授权申请？`,
  approveContent: '通过后，来自该域名的支付请求视为已授权。',
  rejectTitle: (d: string) => `拒绝域名 ${d}？`,
  rejectContent: '拒绝后商户可以重新提交申请。',
  delTitle: (d: string) => `删除授权域名 ${d}？`,
  delContent: '删除后该域名发起的支付请求将不再被视为已授权。',
  approved2: '已通过',
  rejected2: '已拒绝',
  deleted: '已删除',
  colId: 'ID',
  colDomain: '域名',
  colMerchant: '商户',
  colStatus: '状态',
  colCreated: '提交时间',
  colAct: '操作',
  total: (n: string) => `共 ${n} 个域名`,
  badMerchant: '请输入商户号',
};

const FILTERS = { status: '', merchant_id: '', keyword: '' };

export default function Domains() {
  const api = useApi();
  const list = useList<MerchantDomain, typeof FILTERS>('/domains', { filters: FILTERS });
  const invalidate = useInvalidate();
  const { can } = useSession();
  const canEdit = can(P.merchantEdit);
  const extra = (list.query.data ?? {}) as Partial<PagedExtra<MerchantDomain, { status_counts: number[] }>>;
  const d = list.draft;

  const act = async (dm: MerchantDomain, kind: 'approve' | 'reject' | 'delete') => {
    const conf =
      kind === 'approve'
        ? { title: T.approveTitle(dm.domain), content: T.approveContent, confirmText: T.approve, tone: 'primary' as const }
        : kind === 'reject'
          ? { title: T.rejectTitle(dm.domain), content: T.rejectContent, confirmText: T.reject, tone: 'danger' as const }
          : { title: T.delTitle(dm.domain), content: T.delContent, confirmText: T.del, tone: 'danger' as const };
    if (!(await confirm(conf))) return;
    try {
      if (kind === 'delete') await api.delete(`/domains/${dm.id}`);
      else await api.post(`/domains/${dm.id}/${kind}`);
      toast.success(kind === 'approve' ? T.approved2 : kind === 'reject' ? T.rejected2 : T.deleted);
      invalidate('/domains', '/badges', '/merchants');
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const add = async () => {
    const r = await formDialog({
      title: T.add,
      submitText: T.add,
      fields: [
        { name: 'merchant_id', label: T.addMerchant, type: 'number', required: true, value: list.filters.merchant_id },
        { name: 'domain', label: T.addDomain, required: true, maxLength: 255, placeholder: 'shop.example.com', help: T.addHelp },
      ],
      onSubmit: (v) => api.post<MerchantDomain>('/domains', { merchant_id: Number(v.merchant_id), domain: v.domain }),
    });
    if (r) {
      toast.success(T.added);
      invalidate('/domains', '/merchants');
    }
  };

  const columns: Column<MerchantDomain>[] = [
    { key: 'id', title: T.colId, mono: true, width: 70, render: (r) => r.id },
    { key: 'domain', title: T.colDomain, mono: true, render: (r) => r.domain },
    { key: 'm', title: T.colMerchant, render: (r) => <MerchantLink id={r.merchant_id} name={r.merchant_name} /> },
    { key: 'st', title: T.colStatus, render: (r) => <StatusBadge kind="domain" value={r.status} /> },
    { key: 'ct', title: T.colCreated, render: (r) => <span className="pa-num">{formatTime(r.created_at)}</span> },
    {
      key: 'act',
      title: T.colAct,
      align: 'right',
      hidden: !canEdit,
      render: (r) => (
        <span className="gp-row-actions">
          {r.status !== 1 && (
            <Button size="sm" variant="primary" onClick={() => void act(r, 'approve')}>
              {T.approve}
            </Button>
          )}
          {r.status === 0 && (
            <Button size="sm" onClick={() => void act(r, 'reject')}>
              {T.reject}
            </Button>
          )}
          <Button size="sm" variant="text" onClick={() => void act(r, 'delete')}>
            {T.del}
          </Button>
        </span>
      ),
    },
  ];

  return (
    <>
      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching && !list.loading}>
        <FormField layout="inline" label={T.merchant}>
          <Input value={d.merchant_id} inputMode="numeric" placeholder={T.merchant} onValueChange={(v) => list.setDraft('merchant_id', v.replace(/\D/g, ''))} />
        </FormField>
        <FormField layout="inline" label={T.keyword}>
          <Input value={d.keyword} placeholder={T.keywordPh} maxLength={64} onValueChange={(v) => list.setDraft('keyword', v)} />
        </FormField>
      </FilterBar>
      <Card>
        <StatusTabs
          label={T.tabs}
          value={list.filters.status}
          counts={extra.status_counts}
          onChange={(v) => list.setFilters({ status: v })}
          items={[
            { value: '', label: T.all },
            { value: '0', label: T.pending, countIndex: 0 },
            { value: '1', label: T.approved, countIndex: 1 },
            { value: '2', label: T.rejected, countIndex: 2 },
          ]}
        />
        <TableTools extra={<RefreshButton onClick={list.refetch} busy={list.fetching} />}>
          <Can perm={P.merchantEdit}>
            <Button size="sm" variant="primary" icon="plus" onClick={() => void add()}>
              {T.add}
            </Button>
          </Can>
        </TableTools>
        <Table columns={columns} rowKey="id" caption={T.total(formatCount(list.total))} {...list.tableProps} />
        <Pagination {...list.pagerProps} />
      </Card>
    </>
  );
}
