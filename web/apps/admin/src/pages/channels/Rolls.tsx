import {
  Alert,
  Button,
  Can,
  Card,
  Chip,
  FormField,
  IconButton,
  Input,
  Modal,
  PageHeader,
  PayMethod,
  RadioGroup,
  Segmented,
  Select,
  StatusBadge,
  Switch,
  Table,
  TableTools,
  confirm,
  errorMessage,
  toast,
  useApi,
  useSession,
  type Column,
} from '@goepay/ui';
import { useState, type FormEvent } from 'react';
import { RefreshButton } from '../../components/Bits';
import { channelOptions, payTypeOf, payTypeOptions } from '../../lib/options';
import { P } from '../../lib/perms';
import { useAction, useDict, useGet, useInvalidate } from '../../lib/query';
import type { Roll } from '../../lib/types';
import './channels.css';

const T = {
  title: '轮询组',
  sub: '同一支付方式下多个通道轮流接单；在商户组支付规则里选择「轮询组」后生效，关闭的通道自动跳过',
  add: '添加轮询组',
  all: '全部',
  payType: '支付方式',
  name: '名称',
  kind: '轮询方式',
  kinds: [
    { value: '0', label: '顺序轮询' },
    { value: '1', label: '权重随机' },
  ],
  kindHelp: '顺序轮询：按列表顺序依次分配；权重随机：按权重比例随机分配',
  items: '参与通道与权重',
  channel: '通道',
  weight: '权重',
  addItem: '添加通道',
  removeItem: (n: number) => `移除第 ${n} 个通道`,
  status: '状态',
  enabled: '启用',
  actions: '操作',
  edit: '编辑',
  remove: '删除',
  addTitle: '添加轮询组',
  editTitle: (n: string) => `编辑轮询组「${n}」`,
  saved: '已保存',
  removed: '已删除',
  removeTitle: (n: string) => `删除轮询组「${n}」？`,
  removeBody: '被商户组支付规则指定的轮询组不能删除。',
  empty: '还没有轮询组',
  closed: '已关闭',
  needName: '请填写名称',
  needPay: '请选择支付方式',
  needItems: '请至少添加一个通道',
  dupItem: '同一个通道不能重复添加',
  badWeight: '权重为 1 ~ 10000 的整数',
  noChannel: '该支付方式下还没有通道',
  share: (p: string) => `约 ${p}`,
  cancel: '取消',
  save: '保存',
};

interface ItemDraft {
  channel_id: string;
  weight: string;
}

export default function Rolls() {
  const api = useApi();
  const dict = useDict();
  const { can } = useSession();
  const invalidate = useInvalidate();
  const [payType, setPayType] = useState('');
  const q = useGet<{ items: Roll[] }>('/rolls', payType ? { pay_type_id: payType } : undefined);
  const [editing, setEditing] = useState<Roll | 'new' | null>(null);
  const editable = can(P.channelEdit);
  const refresh = () => invalidate('/rolls', '/channels');
  const [remove] = useAction((r: Roll) => api.delete(`/rolls/${r.id}`), { success: T.removed, onSuccess: refresh });

  const cols: Column<Roll>[] = [
    { key: 'id', title: 'ID', width: 64, render: (r) => <span className="pa-num">{r.id}</span> },
    { key: 'name', title: T.name, render: (r) => r.name },
    { key: 'pay', title: T.payType, render: (r) => <PayMethod name={payTypeOf(dict, r.pay_type_id)?.name} showName={r.pay_type_show_name} /> },
    { key: 'kind', title: T.kind, render: (r) => <StatusBadge kind="channelGroupKind" value={r.kind} plain /> },
    {
      key: 'items',
      title: T.items,
      wrap: true,
      render: (r) => {
        const sum = r.items.reduce((a, it) => a + (it.channel_status === 0 ? 0 : it.weight), 0);
        return (
          <span className="ch-chips">
            {r.items.map((it) => (
              <Chip key={it.channel_id} className={it.channel_status === 0 ? 'ch-chip-off' : undefined} title={r.kind === 1 && sum > 0 && it.channel_status !== 0 ? T.share(`${Math.round((it.weight / sum) * 100)}%`) : undefined}>
                {it.channel_name ?? '-'} #{it.channel_id}
                {r.kind === 1 ? ` · ${it.weight}` : ''}
                {it.channel_status === 0 ? ` ${T.closed}` : ''}
              </Chip>
            ))}
          </span>
        );
      },
    },
    { key: 'status', title: T.status, render: (r) => <StatusBadge kind="enabled" value={r.status} /> },
    {
      key: 'act',
      title: T.actions,
      align: 'right',
      hidden: !editable,
      render: (r) => (
        <span className="gp-row-actions">
          <IconButton icon="edit" size="sm" variant="ghost" label={`${T.edit} ${r.name}`} onClick={() => setEditing(r)} />
          <IconButton
            icon="trash"
            size="sm"
            variant="ghost"
            label={`${T.remove} ${r.name}`}
            onClick={async () => {
              if (await confirm({ title: T.removeTitle(r.name), content: T.removeBody, tone: 'danger', confirmText: T.remove })) void remove(r);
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
            <Button variant="primary" icon="plus" onClick={() => setEditing('new')}>
              {T.add}
            </Button>
          </Can>
        }
      />
      <Card>
        <TableTools extra={<RefreshButton onClick={() => void q.refetch()} busy={q.isFetching} />}>
          <Segmented aria-label={T.payType} value={payType} onChange={setPayType} options={payTypeOptions(dict, T.all).filter((o) => o.value === '' || dict?.channels.some((c) => String(c.pay_type_id) === o.value) || o.value === payType)} />
        </TableTools>
        <Table columns={cols} rows={q.data?.items} rowKey="id" loading={q.isPending} fetching={q.isFetching} error={q.error} onRetry={() => void q.refetch()} empty={T.empty} caption={T.title} />
      </Card>
      {editing !== null && (
        <RollDialog
          roll={editing === 'new' ? null : editing}
          defaultPayType={payType}
          onClose={(saved) => {
            setEditing(null);
            if (saved) refresh();
          }}
        />
      )}
    </>
  );
}

function RollDialog({ roll, defaultPayType, onClose }: { roll: Roll | null; defaultPayType: string; onClose: (saved: boolean) => void }) {
  const api = useApi();
  const dict = useDict();
  const [name, setName] = useState(roll?.name ?? '');
  const [payType, setPayType] = useState(roll ? String(roll.pay_type_id) : defaultPayType);
  const [kind, setKind] = useState(roll ? String(roll.kind) : '0');
  const [status, setStatus] = useState(roll ? roll.status === 1 : true);
  const [items, setItems] = useState<ItemDraft[]>(roll ? roll.items.map((it) => ({ channel_id: String(it.channel_id), weight: String(it.weight) })) : [{ channel_id: '', weight: '1' }]);
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const chOpts = channelOptions(dict, false, payType);

  const setItem = (i: number, patch: Partial<ItemDraft>) => setItems((s) => s.map((it, j) => (j === i ? { ...it, ...patch } : it)));

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (busy) return;
    const errs: Record<string, string> = {};
    if (!name.trim()) errs.name = T.needName;
    if (!payType) errs.pay = T.needPay;
    const picked = items.filter((it) => it.channel_id);
    if (picked.length === 0) errs.items = T.needItems;
    else if (new Set(picked.map((it) => it.channel_id)).size !== picked.length) errs.items = T.dupItem;
    else if (picked.some((it) => !/^\d+$/.test(it.weight) || Number(it.weight) < 1 || Number(it.weight) > 10000)) errs.items = T.badWeight;
    setErrors(errs);
    if (Object.keys(errs).length) return;
    const body = { name: name.trim(), pay_type_id: Number(payType), kind: Number(kind), status: status ? 1 : 0, items: picked.map((it) => ({ channel_id: Number(it.channel_id), weight: Number(it.weight) })) };
    setBusy(true);
    setError(null);
    try {
      if (roll) await api.put(`/rolls/${roll.id}`, body);
      else await api.post('/rolls', body);
      toast.success(T.saved);
      onClose(true);
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Modal
      open
      title={roll ? T.editTitle(roll.name) : T.addTitle}
      width={560}
      busy={busy}
      closeOnScrim={false}
      onClose={() => onClose(false)}
      footer={
        <>
          <Button onClick={() => onClose(false)} disabled={busy}>
            {T.cancel}
          </Button>
          <Button type="submit" form="roll-form" variant="primary" loading={busy}>
            {T.save}
          </Button>
        </>
      }
    >
      <form id="roll-form" className="ad-form" onSubmit={submit} noValidate>
        <FormField label={T.name} required error={errors.name}>
          <Input value={name} maxLength={64} onValueChange={setName} data-autofocus />
        </FormField>
        <FormField label={T.payType} required error={errors.pay}>
          <Select
            value={payType}
            options={payTypeOptions(dict, false)}
            onChange={(v) => {
              setPayType(v);
              setItems([{ channel_id: '', weight: '1' }]);
            }}
          />
        </FormField>
        <FormField label={T.kind} help={T.kindHelp}>
          <RadioGroup aria-label={T.kind} value={kind} options={T.kinds} onChange={setKind} />
        </FormField>
        <FormField label={T.items} required error={errors.items} help={payType && chOpts.length === 0 ? T.noChannel : undefined}>
          <div className="ch-roll-items">
            {items.map((it, i) => (
              <div key={i} className="ch-roll-item">
                <Select aria-label={`${T.channel} ${i + 1}`} value={it.channel_id} options={chOpts} disabled={!payType} onChange={(v) => setItem(i, { channel_id: v })} />
                <Input aria-label={`${T.weight} ${i + 1}`} value={it.weight} inputMode="numeric" prefix={T.weight} disabled={kind !== '1'} onValueChange={(v) => setItem(i, { weight: v.replace(/\D/g, '') })} />
                <IconButton icon="trash" size="sm" variant="ghost" label={T.removeItem(i + 1)} disabled={items.length <= 1} onClick={() => setItems((s) => s.filter((_, j) => j !== i))} />
              </div>
            ))}
            <div>
              <Button size="sm" icon="plus" disabled={!payType || items.length >= 100} onClick={() => setItems((s) => [...s, { channel_id: '', weight: '1' }])}>
                {T.addItem}
              </Button>
            </div>
          </div>
        </FormField>
        <Switch label={T.enabled} checked={status} onCheckedChange={setStatus} />
        {error && <Alert tone="danger">{error}</Alert>}
      </form>
    </Modal>
  );
}
