import { Button, Can, Card, Copyable, IconButton, Modal, Pagination, StatusBadge, Table, TableTools, confirm, errorMessage, formatCount, formatTime, toast, useApi, useList, useSession, CopyButton, type Column } from '@goepay/ui';
import { useState } from 'react';
import { MerchantLink, RefreshButton, StatusTabs } from '../../components/Bits';
import { formDialog } from '../../components/FormDialog';
import { P } from '../../lib/perms';
import { useInvalidate } from '../../lib/query';
import type { InviteCode, PagedExtra } from '../../lib/types';
import './merchants.css';

const T = {
  tabs: '使用状态',
  all: '全部',
  unused: '未使用',
  used: '已使用',
  gen: '生成邀请码',
  genCount: '生成数量',
  genHelp: '一次最多 100 个；注册时是否必须填写邀请码在「系统设置 → 注册与登录」里配置',
  genDone: (n: number) => `已生成 ${n} 个邀请码`,
  genTitle: '新生成的邀请码',
  copyAll: '复制全部',
  close: '关闭',
  del: '删除',
  delTitle: (c: string) => `删除邀请码 ${c}？`,
  delContent: '删除后该邀请码不能再用于注册。',
  deleted: '已删除',
  colCode: '邀请码',
  colStatus: '状态',
  colUsedBy: '使用商户',
  colCreated: '生成时间',
  colUsed: '使用时间',
  colAct: '操作',
  total: (n: string) => `共 ${n} 个邀请码`,
  badCount: '请输入 1 ~ 100 之间的整数',
};

const FILTERS = { status: '' };

export default function InviteCodes() {
  const api = useApi();
  const list = useList<InviteCode, typeof FILTERS>('/invite-codes', { filters: FILTERS });
  const invalidate = useInvalidate();
  const { can } = useSession();
  const [fresh, setFresh] = useState<InviteCode[] | null>(null);
  const extra = (list.query.data ?? {}) as Partial<PagedExtra<InviteCode, { status_counts: number[] }>>;

  const gen = async () => {
    const r = await formDialog<{ items: InviteCode[] }>({
      title: T.gen,
      submitText: T.gen,
      fields: [
        {
          name: 'count',
          label: T.genCount,
          type: 'number',
          required: true,
          value: '1',
          help: T.genHelp,
          validate: (v) => {
            const n = Number(v);
            return Number.isInteger(n) && n >= 1 && n <= 100 ? undefined : T.badCount;
          },
        },
      ],
      onSubmit: (v) => api.post<{ items: InviteCode[] }>('/invite-codes', { count: Number(v.count) }),
    });
    if (r) {
      toast.success(T.genDone(r.items.length));
      invalidate('/invite-codes');
      setFresh(r.items);
    }
  };

  const del = async (c: InviteCode) => {
    if (!(await confirm({ title: T.delTitle(c.code), content: T.delContent, tone: 'danger', confirmText: T.del }))) return;
    try {
      await api.delete(`/invite-codes/${c.id}`);
      toast.success(T.deleted);
      invalidate('/invite-codes');
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const columns: Column<InviteCode>[] = [
    { key: 'code', title: T.colCode, render: (c) => <Copyable text={c.code} mono label={`${T.colCode} ${c.code}`} /> },
    { key: 'st', title: T.colStatus, render: (c) => <StatusBadge kind="inviteCode" value={c.status} /> },
    { key: 'by', title: T.colUsedBy, render: (c) => (c.used_by ? <MerchantLink id={c.used_by} /> : '-') },
    { key: 'ct', title: T.colCreated, render: (c) => <span className="pa-num">{formatTime(c.created_at)}</span> },
    { key: 'ut', title: T.colUsed, render: (c) => <span className="pa-num">{formatTime(c.used_at)}</span> },
    {
      key: 'act',
      title: T.colAct,
      actions: true,
      hidden: !can(P.merchantEdit),
      render: (c) => <IconButton icon="trash" variant="ghost" size="sm" label={`${T.del} ${c.code}`} onClick={() => void del(c)} />,
    },
  ];

  return (
    <Card>
      <StatusTabs
        label={T.tabs}
        value={list.filters.status}
        counts={extra.status_counts}
        onChange={(v) => list.setFilters({ status: v })}
        items={[
          { value: '', label: T.all },
          { value: '0', label: T.unused, countIndex: 0 },
          { value: '1', label: T.used, countIndex: 1 },
        ]}
      />
      <TableTools extra={<RefreshButton onClick={list.refetch} busy={list.fetching} />}>
        <Can perm={P.merchantEdit}>
          <Button size="sm" variant="primary" icon="plus" onClick={() => void gen()}>
            {T.gen}
          </Button>
        </Can>
      </TableTools>
      <Table columns={columns} rowKey="id" caption={T.total(formatCount(list.total))} {...list.tableProps} />
      <Pagination {...list.pagerProps} />
      <Modal
        open={fresh !== null}
        title={T.genTitle}
        onClose={() => setFresh(null)}
        footer={
          <>
            {fresh && <CopyButton text={fresh.map((c) => c.code).join('\n')} label={T.copyAll} />}
            <Button variant="primary" onClick={() => setFresh(null)}>
              {T.close}
            </Button>
          </>
        }
      >
        <div className="mx-codes">
          {fresh?.map((c) => (
            <Copyable key={c.id} text={c.code} mono />
          ))}
        </div>
      </Modal>
    </Card>
  );
}
