import { Button, Can, Card, IconButton, PageHeader, PayMethod, StatusBadge, Switch, Table, TableTools, TextLink, confirm, formatCount, statusLabel, useApi, useSession, type Column } from '@goepay/ui';
import { RefreshButton } from '../../components/Bits';
import { formDialog, type FormValues } from '../../components/FormDialog';
import { P } from '../../lib/perms';
import { useAction, useGet, useInvalidate } from '../../lib/query';
import type { PayType } from '../../lib/types';

const T = {
  title: '支付方式',
  sub: '商户下单时 type 参数的取值；每个支付方式下可以配置多个通道',
  add: '添加支付方式',
  id: 'ID',
  name: '调用值',
  nameHelp: '商户 API 的 type 参数：小写字母开头，小写字母 / 数字 / 下划线 / 点号，2 ~ 32 位，创建后尽量不要修改',
  show: '显示名称',
  device: '适用设备',
  devices: [
    { value: '0', label: '全部设备' },
    { value: '1', label: '仅电脑' },
    { value: '2', label: '仅手机' },
  ],
  sort: '排序',
  sortHelp: '数字越小越靠前',
  channels: '通道数',
  status: '状态',
  enabled: '启用',
  actions: '操作',
  edit: '编辑',
  remove: '删除',
  editTitle: (n: string) => `编辑支付方式「${n}」`,
  addTitle: '添加支付方式',
  saved: '已保存',
  created: '已添加',
  removeTitle: (n: string) => `删除支付方式「${n}」？`,
  removeBody: '其下还有通道或仍被商户组规则引用时不能删除。',
  removed: '已删除',
  toggleTitle: (n: string, on: boolean) => `${on ? '启用' : '停用'}支付方式「${n}」？`,
  toggleBody: (on: boolean) => (on ? '启用后商户可以使用这个支付方式下单。' : '停用后商户不能再用这个支付方式下单，收银台也不再显示。'),
  switchLabel: (n: string) => `启用 ${n}`,
  empty: '还没有支付方式',
  nameRule: '调用值格式不正确',
  total: (n: number) => `共 ${n} 个支付方式`,
};

const NAME_RE = /^[a-z][a-z0-9_.]{1,31}$/;

export default function PayTypes() {
  const api = useApi();
  const { can } = useSession();
  const invalidate = useInvalidate();
  const q = useGet<{ items: PayType[] }>('/pay-types');
  const refresh = () => invalidate('/pay-types', '/dict', '/channels');
  const editable = can(P.channelEdit);

  const [remove] = useAction((p: PayType) => api.delete(`/pay-types/${p.id}`), { success: T.removed, onSuccess: refresh });
  const [toggle] = useAction((p: PayType, on: boolean) => api.put(`/pay-types/${p.id}`, { status: on ? 1 : 0 }), { success: T.saved, onSuccess: refresh });

  const openForm = async (p?: PayType) => {
    const r = await formDialog({
      title: p ? T.editTitle(p.show_name) : T.addTitle,
      submitText: p ? '保存' : '添加',
      fields: [
        { name: 'name', label: T.name, required: true, value: p?.name ?? '', maxLength: 32, help: T.nameHelp, validate: (v) => (NAME_RE.test(String(v).trim()) ? undefined : T.nameRule) },
        { name: 'show_name', label: T.show, required: true, value: p?.show_name ?? '', maxLength: 32 },
        { name: 'device', label: T.device, type: 'radio', value: String(p?.device ?? 0), options: T.devices },
        { name: 'sort', label: T.sort, type: 'number', value: String(p?.sort ?? 0), help: T.sortHelp },
        { name: 'status', label: T.enabled, type: 'switch', value: p ? p.status === 1 : true },
      ],
      onSubmit: (v: FormValues) => {
        const body = { name: v.name, show_name: v.show_name, device: Number(v.device), sort: Number(v.sort || 0), status: v.status ? 1 : 0 };
        return p ? api.put(`/pay-types/${p.id}`, body) : api.post('/pay-types', body);
      },
    });
    if (r !== undefined) refresh();
  };

  const cols: Column<PayType>[] = [
    { key: 'id', title: T.id, width: 64, render: (p) => <span className="pa-num">{p.id}</span> },
    { key: 'show', title: T.show, render: (p) => <PayMethod name={p.name} showName={p.show_name} /> },
    { key: 'name', title: T.name, mono: true, render: (p) => p.name },
    { key: 'device', title: T.device, render: (p) => statusLabel('payDevice', p.device) },
    { key: 'sort', title: T.sort, align: 'right', render: (p) => p.sort },
    {
      key: 'channels',
      title: T.channels,
      align: 'right',
      render: (p) => (p.channel_count ? <TextLink to={`/channels?pay_type_id=${p.id}`}>{formatCount(p.channel_count)}</TextLink> : '0'),
    },
    {
      key: 'status',
      title: T.status,
      render: (p) =>
        editable ? (
          <span className="gp-row-actions">
            <Switch
              aria-label={T.switchLabel(p.show_name)}
              checked={p.status === 1}
              onCheckedChange={async (on) => {
                if (await confirm({ title: T.toggleTitle(p.show_name, on), content: T.toggleBody(on), tone: on ? 'primary' : 'danger' })) void toggle(p, on);
              }}
            />
            <StatusBadge kind="enabled" value={p.status} plain />
          </span>
        ) : (
          <StatusBadge kind="enabled" value={p.status} />
        ),
    },
    {
      key: 'act',
      title: T.actions,
      hidden: !editable,
      align: 'right',
      render: (p) => (
        <span className="gp-row-actions">
          <IconButton icon="edit" label={`${T.edit} ${p.show_name}`} size="sm" variant="ghost" onClick={() => void openForm(p)} />
          <IconButton
            icon="trash"
            label={`${T.remove} ${p.show_name}`}
            size="sm"
            variant="ghost"
            onClick={async () => {
              if (await confirm({ title: T.removeTitle(p.show_name), content: T.removeBody, tone: 'danger', confirmText: T.remove })) void remove(p);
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
          <span className="ad-tools-note">{q.data ? T.total(q.data.items.length) : ''}</span>
        </TableTools>
        <Table columns={cols} rows={q.data?.items} rowKey="id" loading={q.isPending} fetching={q.isFetching} error={q.error} onRetry={() => void q.refetch()} empty={T.empty} caption={T.title} />
      </Card>
    </>
  );
}
