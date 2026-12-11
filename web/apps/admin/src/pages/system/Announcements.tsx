import { Button, Can, Card, RowActions, StatusBadge, Switch, Table, TableTools, confirm, formatTime, toast, useApi, type Column } from '@goepay/ui';
import { formDialog, type FormValues } from '../../components/FormDialog';
import { RefreshButton } from '../../components/Bits';
import { useAction, useGet, useInvalidate } from '../../lib/query';
import { P } from '../../lib/perms';
import type { Announcement } from '../../lib/types';
import './system.css';

const T = {
  title: '公告管理',
  sub: '公告展示在商户中心首页，按排序值从小到大显示；隐藏的公告商户看不到。',
  add: '新增公告',
  edit: '编辑公告',
  content: '公告内容',
  contentHelp: '最长 5000 字',
  color: '文字颜色',
  colorHelp: '十六进制色值（如 #ff5500）或颜色名，留空使用默认颜色',
  colorBad: '颜色格式不正确',
  sort: '排序',
  sortHelp: '数字越小越靠前',
  status: '显示',
  colStatus: '状态',
  created: '创建时间',
  actions: '操作',
  del: '删除',
  delTitle: '删除这条公告？',
  delDesc: '删除后商户中心不再显示，且无法恢复。',
  saved: '公告已保存',
  deleted: '公告已删除',
  shown: '已显示',
  hidden: '已隐藏',
  count: (n: number) => `共 ${n} 条公告`,
  empty: '还没有公告',
  toggleLabel: (on: boolean) => (on ? '隐藏这条公告' : '显示这条公告'),
};

const COLOR = /^(#([0-9a-fA-F]{3}|[0-9a-fA-F]{4}|[0-9a-fA-F]{6}|[0-9a-fA-F]{8})|[a-zA-Z]{3,20})$/;

export default function Announcements() {
  const api = useApi();
  const invalidate = useInvalidate();
  const q = useGet<{ items: Announcement[] }>('/announcements');
  const rows = q.data?.items ?? [];

  const open = (a?: Announcement) =>
    void formDialog({
      title: a ? T.edit : T.add,
      width: 560,
      fields: [
        { name: 'content', label: T.content, type: 'textarea', rows: 5, required: true, maxLength: 5000, help: T.contentHelp, value: a?.content ?? '' },
        { name: 'color', label: T.color, placeholder: '#ff5500', help: T.colorHelp, value: a?.color ?? '', validate: (v) => (typeof v === 'string' && v.trim() && !COLOR.test(v.trim()) ? T.colorBad : undefined) },
        { name: 'sort', label: T.sort, type: 'number', help: T.sortHelp, value: String(a?.sort ?? 0) },
        { name: 'status', label: T.status, type: 'switch', value: a ? a.status === 1 : true },
      ],
      onSubmit: (v: FormValues) => {
        const body = { content: v.content, color: v.color, sort: Number(v.sort || 0), status: v.status ? 1 : 0 };
        return a ? api.put<Announcement>(`/announcements/${a.id}`, body) : api.post<Announcement>('/announcements', body);
      },
    }).then((r) => {
      if (r) {
        toast.success(T.saved);
        invalidate('/announcements');
      }
    });

  const [toggle] = useAction((a: Announcement) => api.put<Announcement>(`/announcements/${a.id}`, { status: a.status === 1 ? 0 : 1 }), {
    success: (r) => (r.status === 1 ? T.shown : T.hidden),
    onSuccess: () => invalidate('/announcements'),
  });
  const [remove] = useAction((a: Announcement) => api.delete(`/announcements/${a.id}`), { success: T.deleted, onSuccess: () => invalidate('/announcements') });

  const columns: Column<Announcement>[] = [
    { key: 'id', title: 'ID', width: 64, render: (r) => <span className="pa-num">{r.id}</span> },
    {
      key: 'content',
      title: T.content,
      render: (r) => (
        <div className="sys-announce">
          {r.color && <i className="sys-color-dot" style={{ background: r.color }} aria-hidden="true" />}
          <span style={r.color ? { color: r.color } : undefined}>{r.content}</span>
        </div>
      ),
    },
    { key: 'sort', title: T.sort, align: 'right', width: 72, render: (r) => <span className="pa-num">{r.sort}</span> },
    {
      key: 'status',
      title: T.colStatus,
      width: 120,
      render: (r) => (
        <Can perm={P.systemConfig} fallback={<StatusBadge kind="enabled" value={r.status} />}>
          <Switch checked={r.status === 1} aria-label={T.toggleLabel(r.status === 1)} onCheckedChange={() => void toggle(r)} />
        </Can>
      ),
    },
    { key: 'created_at', title: T.created, width: 180, render: (r) => <span className="pa-num">{formatTime(r.created_at)}</span> },
    {
      key: 'act',
      title: T.actions,
      actions: true,
      render: (r) => (
        <RowActions
          items={[
            { key: 'edit', label: T.edit, icon: 'edit', onSelect: () => open(r) },
            {
              key: 'del',
              label: T.del,
              icon: 'trash',
              danger: true,
              onSelect: () =>
                void confirm({ title: T.delTitle, content: T.delDesc, tone: 'danger', confirmText: T.del }).then((ok) => {
                  if (ok) void remove(r);
                }),
            },
          ]}
        />
      ),
    },
  ];

  return (
    <Card title={T.title} sub={T.sub}>
      <TableTools
        extra={<RefreshButton onClick={() => void q.refetch()} busy={q.isFetching} />}
      >
        <Button size="sm" variant="primary" icon="plus" onClick={() => open()}>
          {T.add}
        </Button>
        <span className="ad-tools-note">{T.count(rows.length)}</span>
      </TableTools>
      <Table columns={columns} rows={rows} rowKey="id" loading={q.isPending} fetching={q.isFetching} error={q.isError ? q.error : null} onRetry={() => void q.refetch()} empty={T.empty} caption={T.title} />
    </Card>
  );
}
