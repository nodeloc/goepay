import { Button, Can, Card, IconButton, PageHeader, Segmented, StatusBadge, Table, TableTools, Tag, confirm, formatTime, statusLabel, useApi, useSession, type Column } from '@goepay/ui';
import { useState } from 'react';
import { RefreshButton } from '../../components/Bits';
import { formDialog, type FormValues } from '../../components/FormDialog';
import { P } from '../../lib/perms';
import { useAction, useGet, useInvalidate } from '../../lib/query';
import type { WxAccount } from '../../lib/types';

const T = {
  title: '公众号 / 小程序',
  sub: '微信 JSAPI 支付使用的公众号或小程序；在通道编辑页绑定后，微信内下单会先取 openid',
  add: '添加',
  all: '全部',
  kind: '类型',
  kinds: [
    { value: '0', label: '公众号' },
    { value: '1', label: '小程序' },
  ],
  name: '名称',
  appid: 'AppID',
  secret: 'AppSecret',
  secretSet: (m: string) => `已设置（${m}）`,
  secretUnset: '未设置',
  secretHelpEdit: '不回显；留空表示不修改',
  secretReenter: '修改了 AppID：请重新填写 AppSecret',
  status: '状态',
  enabled: '启用',
  created: '添加时间',
  actions: '操作',
  edit: '编辑',
  remove: '删除',
  addTitle: '添加公众号 / 小程序',
  editTitle: (n: string) => `编辑「${n}」`,
  saved: '已保存',
  removed: '已删除',
  removeTitle: (n: string) => `删除「${n}」？`,
  removeBody: '仍有通道绑定时不能删除，请先在通道编辑页解除绑定。',
  empty: '还没有公众号或小程序',
};

export default function WxAccounts() {
  const api = useApi();
  const { can } = useSession();
  const invalidate = useInvalidate();
  const [kind, setKind] = useState('');
  const q = useGet<{ items: WxAccount[] }>('/wx-accounts', kind ? { kind } : undefined);
  const editable = can(P.channelEdit);
  const refresh = () => invalidate('/wx-accounts');
  const [remove] = useAction((a: WxAccount) => api.delete(`/wx-accounts/${a.id}`), { success: T.removed, onSuccess: refresh });

  const openForm = async (a?: WxAccount) => {
    const r = await formDialog({
      title: a ? T.editTitle(a.name) : T.addTitle,
      submitText: a ? '保存' : '添加',
      fields: [
        { name: 'kind', label: T.kind, type: 'radio', value: String(a?.kind ?? (kind || 0)), options: T.kinds },
        { name: 'name', label: T.name, required: true, maxLength: 64, value: a?.name ?? '' },
        { name: 'appid', label: T.appid, required: true, maxLength: 64, value: a?.appid ?? '' },
        {
          name: 'appsecret',
          label: T.secret,
          type: 'password',
          required: !a,
          autoComplete: 'new-password',
          placeholder: a ? T.secretHelpEdit : undefined,
          help: a ? (a.appsecret_set ? `${T.secretSet(a.appsecret_masked)}，${T.secretHelpEdit}` : T.secretUnset) : undefined,
          // 换 AppID 等于换了一个公众号 / 小程序：旧的 AppSecret 不能沿用（后端同样校验）
          validate: (v, all) => (a && a.appsecret_set && String(all.appid).trim() !== a.appid && !String(v).trim() ? T.secretReenter : undefined),
        },
        { name: 'status', label: T.enabled, type: 'switch', value: a ? a.status === 1 : true },
      ],
      onSubmit: (v: FormValues) => {
        const body: Record<string, unknown> = { kind: Number(v.kind), name: v.name, appid: v.appid, status: v.status ? 1 : 0 };
        if (typeof v.appsecret === 'string' && v.appsecret.trim()) body.appsecret = v.appsecret.trim();
        return a ? api.put(`/wx-accounts/${a.id}`, body) : api.post('/wx-accounts', body);
      },
    });
    if (r !== undefined) refresh();
  };

  const cols: Column<WxAccount>[] = [
    { key: 'id', title: 'ID', width: 64, render: (a) => <span className="pa-num">{a.id}</span> },
    { key: 'name', title: T.name, render: (a) => a.name },
    { key: 'kind', title: T.kind, render: (a) => <Tag plain>{statusLabel('wxAccountKind', a.kind)}</Tag> },
    { key: 'appid', title: T.appid, mono: true, render: (a) => a.appid },
    { key: 'secret', title: T.secret, render: (a) => (a.appsecret_set ? <span className="pa-mono">{a.appsecret_masked}</span> : <span className="ad-danger-text">{T.secretUnset}</span>) },
    { key: 'status', title: T.status, render: (a) => <StatusBadge kind="enabled" value={a.status} /> },
    { key: 'created', title: T.created, render: (a) => <span className="pa-num">{formatTime(a.created_at)}</span> },
    {
      key: 'act',
      title: T.actions,
      align: 'right',
      hidden: !editable,
      render: (a) => (
        <span className="gp-row-actions">
          <IconButton icon="edit" size="sm" variant="ghost" label={`${T.edit} ${a.name}`} onClick={() => void openForm(a)} />
          <IconButton
            icon="trash"
            size="sm"
            variant="ghost"
            label={`${T.remove} ${a.name}`}
            onClick={async () => {
              if (await confirm({ title: T.removeTitle(a.name), content: T.removeBody, tone: 'danger', confirmText: T.remove })) void remove(a);
            }}
          />
        </span>
      ),
    },
  ];

  return (
    <>
      <PageHeader
        title={T.title}
        sub={T.sub}
        actions={
          <Can perm={P.channelEdit}>
            <Button variant="primary" icon="plus" onClick={() => void openForm()}>
              {T.add}
            </Button>
          </Can>
        }
      />
      <Card>
        <TableTools extra={<RefreshButton onClick={() => void q.refetch()} busy={q.isFetching} />}>
          <Segmented aria-label={T.kind} value={kind} onChange={setKind} options={[{ value: '', label: T.all }, ...T.kinds]} />
        </TableTools>
        <Table columns={cols} rows={q.data?.items} rowKey="id" loading={q.isPending} fetching={q.isFetching} error={q.error} onRetry={() => void q.refetch()} empty={T.empty} caption={T.title} />
      </Card>
    </>
  );
}
