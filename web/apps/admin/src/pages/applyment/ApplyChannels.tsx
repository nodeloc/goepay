import {
  Alert,
  Button,
  Can,
  Card,
  Checkbox,
  FormField,
  Input,
  Loading,
  ErrorState,
  Modal,
  PasswordInput,
  RadioGroup,
  RowActions,
  Select,
  Switch,
  Table,
  TableTools,
  Tag,
  Textarea,
  TwoLine,
  confirm,
  errorMessage,
  formatMoney,
  formatTime,
  toast,
  useApi,
  usePageMeta,
  useSession,
  type ApiClient,
  type Column,
  type MenuEntry,
  type SelectOption,
} from '@goepay/ui';
import { useState, type FormEvent, type ReactNode } from 'react';
import { RefreshButton } from '../../components/Bits';
import { MONEY_RE, digits } from '../../lib/ext';
import { P } from '../../lib/perms';
import { useDict, useGet, useInvalidate } from '../../lib/query';
import type { Dict, PluginInput } from '../../lib/types';
import type { ApplyChannel, ApplyChannelDetail, ApplyPlugin } from './types';

const T = {
  title: '进件渠道',
  crumbs: ['进件管理', '进件渠道'],
  intro: '进件渠道决定商户可以向哪个上游提交入网申请：选择进件插件并填写服务商参数，关联进件完成后用于收款的支付通道。商户提交申请时按「进件费」从余额扣费（0 表示免费，驳回后重新提交不再收费）。',
  add: '新增进件渠道',
  edit: '编辑',
  colName: '渠道',
  colChannel: '关联支付通道',
  colPrice: '进件费',
  colGroups: '可见商户组',
  colSort: '排序',
  colStatus: '状态',
  colUpdated: '更新时间',
  colAct: '操作',
  allGroups: '全部',
  free: '免费',
  empty: '还没有进件渠道',
  more: '更多操作',
  del: '删除',
  delTitle: (n: string) => `删除进件渠道「${n}」？`,
  delBody: '已有进件申请的渠道不能删除，可以改为停用。',
  deleted: '已删除',
  enable: (n: string) => `启用进件渠道「${n}」？`,
  disable: (n: string) => `停用进件渠道「${n}」？`,
  enableBody: '启用后，可见商户组内的商户可以通过该渠道提交进件申请。',
  disableBody: '停用后商户不能再通过该渠道新建申请；已提交的申请不受影响，仍会继续查询进度。',
  enabled: '已启用',
  disabled: '已停用',
  switchLabel: (n: string) => `启用 ${n}`,
};

export default function ApplyChannels() {
  usePageMeta({ title: T.title, crumbs: T.crumbs });
  const api = useApi();
  const dict = useDict();
  const invalidate = useInvalidate();
  const { can } = useSession();
  const canOp = can(P.applymentOperate);
  const q = useGet<{ items: ApplyChannel[] }>('/apply-channels');
  const [editing, setEditing] = useState<number | 'new' | null>(null);
  const refresh = () => invalidate('/apply-channels');

  const toggle = async (c: ApplyChannel, on: boolean) => {
    const ok = await confirm({ title: on ? T.enable(c.name) : T.disable(c.name), content: on ? T.enableBody : T.disableBody, tone: on ? 'primary' : 'danger', confirmText: on ? '启用' : '停用' });
    if (!ok) return;
    try {
      await api.post(`/apply-channels/${c.id}/status`, { enabled: on });
      toast.success(on ? T.enabled : T.disabled);
      refresh();
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const remove = async (c: ApplyChannel) => {
    if (!(await confirm({ title: T.delTitle(c.name), content: T.delBody, tone: 'danger', confirmText: T.del }))) return;
    try {
      await api.delete(`/apply-channels/${c.id}`);
      toast.success(T.deleted);
      refresh();
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const groupNames = (ids: number[] | null) => {
    if (!ids?.length) return T.allGroups;
    return ids.map((id) => dict?.groups.find((g) => g.id === id)?.name ?? `#${id}`).join('、');
  };

  const columns: Column<ApplyChannel>[] = [
    { key: 'name', title: T.colName, render: (c) => <TwoLine top={c.name} bottom={`${c.plugin_title || c.plugin} · #${c.id}`} /> },
    { key: 'ch', title: T.colChannel, render: (c) => (c.channel_id ? `#${c.channel_id} ${c.channel_name}` : '-') },
    { key: 'price', title: T.colPrice, align: 'right', render: (c) => (Number(c.price) > 0 ? <span className="pa-num">{formatMoney(c.price)}</span> : <Tag tone="success" plain>{T.free}</Tag>) },
    { key: 'groups', title: T.colGroups, render: (c) => <span className="ad-ellipsis" title={groupNames(c.group_ids)}>{groupNames(c.group_ids)}</span> },
    { key: 'sort', title: T.colSort, align: 'right', render: (c) => <span className="pa-num">{c.sort}</span> },
    {
      key: 'status',
      title: T.colStatus,
      render: (c) => (canOp ? <Switch aria-label={T.switchLabel(c.name)} checked={c.status === 1} onCheckedChange={(on) => void toggle(c, on)} /> : <Tag tone={c.status === 1 ? 'success' : 'neutral'}>{c.status === 1 ? '启用' : '停用'}</Tag>),
    },
    { key: 'u', title: T.colUpdated, render: (c) => <span className="pa-num">{formatTime(c.updated_at)}</span> },
    {
      key: 'act',
      title: T.colAct,
      align: 'right',
      width: 120,
      hidden: !canOp,
      render: (c) => {
        const items: MenuEntry[] = [{ key: 'del', label: T.del, icon: 'trash', danger: true, onSelect: () => void remove(c) }];
        return (
          <span className="gp-row-actions">
            <Button size="sm" onClick={() => setEditing(c.id)}>
              {T.edit}
            </Button>
            <RowActions items={items} label={T.more} />
          </span>
        );
      },
    },
  ];

  const rows = [...(q.data?.items ?? [])].sort((a, b) => a.sort - b.sort || a.id - b.id);
  return (
    <>
      <Card>
        <TableTools extra={<RefreshButton onClick={() => void q.refetch()} busy={q.isFetching} />}>
          <Can perm={P.applymentOperate}>
            <Button size="sm" variant="primary" icon="plus" onClick={() => setEditing('new')}>
              {T.add}
            </Button>
          </Can>
        </TableTools>
        <p className="ad-hint">{T.intro}</p>
        <Table columns={columns} rowKey="id" rows={rows} loading={q.isPending} fetching={q.isFetching} error={q.isError ? q.error : null} onRetry={() => void q.refetch()} empty={T.empty} caption={T.title} />
      </Card>
      {editing !== null && (
        <ChannelEditor
          api={api}
          id={editing === 'new' ? null : editing}
          dict={dict}
          onClose={() => setEditing(null)}
          onSaved={() => {
            setEditing(null);
            refresh();
          }}
        />
      )}
    </>
  );
}

// ---------- 新增 / 编辑弹窗 ----------

const E = {
  newTitle: '新增进件渠道',
  editTitle: (n: string) => `编辑进件渠道「${n}」`,
  plugin: '进件插件',
  pluginPh: '请选择进件插件',
  pluginFixed: '创建后不能更换',
  name: '渠道名称',
  namePh: '如：微信支付特约商户',
  desc: '说明',
  descHelp: '显示在商户端的渠道卡片与申请表单上方',
  channel: '关联支付通道',
  channelHelp: '进件完成后自动为商户创建该通道下的子通道用于收款；只列出插件支持的通道',
  channelPh: '请选择支付通道',
  noChannel: '没有可关联的支付通道，请先在「支付通道」里添加对应插件的通道',
  price: '进件费',
  priceHelp: '商户首次提交时从余额扣除；0 表示免费',
  sort: '排序',
  sortHelp: '数字小的排在前面',
  groups: '可见商户组',
  groupsHelp: '不勾选表示全部商户组可见',
  status: '启用',
  params: '插件参数',
  noParams: '该插件没有需要配置的参数',
  secretSet: (mask: string) => `已设置（${mask}），留空表示不修改`,
  secretUnset: '未设置',
  secretPh: '留空表示不修改',
  actions: '渠道操作',
  actionsHelp: '插件提供的渠道级操作（如向上游登记通知地址），请在参数保存后执行',
  save: '保存',
  create: '创建',
  cancel: '取消',
  saved: '已保存',
  created: '已创建进件渠道',
  required: (l: string) => `请填写「${l}」`,
  choose: (l: string) => `请选择${l}`,
  badMoney: '请输入正确的金额（最多两位小数）',
  fixErrors: '请先修正表单中的错误',
};

interface Form {
  plugin: string;
  channel_id: string;
  name: string;
  description: string;
  price: string;
  sort: string;
  group_ids: number[];
  status: boolean;
  config: Record<string, string>;
}

/** show_if：与通道插件参数相同，形如 `sign_type=1`（引用字段缺省时取其默认值）；兼容 `{field, values}`。 */
function inputVisible(input: PluginInput, cfg: Record<string, string>, defs: PluginInput[]): boolean {
  const cond = input.show_if as unknown;
  if (!cond) return true;
  const refOf = (k: string) => cfg[k] ?? defs.find((d) => d.key === k)?.default ?? '';
  if (typeof cond === 'string') {
    const [k, v] = cond.split('=').map((s) => s.trim());
    if (v === undefined) return true;
    return refOf(k) === v;
  }
  if (typeof cond === 'object') {
    const c = cond as { field?: string; values?: string[] };
    return !c.field || (c.values ?? []).includes(refOf(c.field));
  }
  return true;
}

function ChannelEditor({ api, id, dict, onClose, onSaved }: { api: ApiClient; id: number | null; dict: Dict | undefined; onClose: () => void; onSaved: () => void }) {
  const plugins = useGet<{ items: ApplyPlugin[] }>('/applyment-plugins', undefined, { staleTime: 10 * 60_000 });
  const detail = useGet<ApplyChannelDetail>(id === null ? null : `/apply-channels/${id}`);
  if (plugins.data && (id === null || detail.data)) {
    return <EditorForm api={api} detail={detail.data ?? null} plugins={plugins.data.items ?? []} dict={dict} onClose={onClose} onSaved={onSaved} />;
  }
  const failed = plugins.isError ? plugins : detail.isError ? detail : null;
  return (
    <Modal open onClose={onClose} title={id === null ? E.newTitle : E.editTitle(detail.data?.apply_channel.name ?? `#${id}`)} width={760}>
      {failed ? <ErrorState error={failed.error} onRetry={() => void failed.refetch()} /> : <Loading />}
    </Modal>
  );
}

function initialForm(d: ApplyChannelDetail | null): Form {
  if (!d) return { plugin: '', channel_id: '', name: '', description: '', price: '0.00', sort: '0', group_ids: [], status: true, config: {} };
  const c = d.apply_channel;
  return {
    plugin: c.plugin,
    channel_id: c.channel_id ? String(c.channel_id) : '',
    name: c.name,
    description: c.description ?? '',
    price: c.price,
    sort: String(c.sort ?? 0),
    group_ids: c.group_ids ?? [],
    status: c.status === 1,
    config: { ...(d.config ?? {}) },
  };
}

function EditorForm({ api, detail, plugins, dict, onClose, onSaved }: { api: ApiClient; detail: ApplyChannelDetail | null; plugins: ApplyPlugin[]; dict: Dict | undefined; onClose: () => void; onSaved: () => void }) {
  const isNew = detail === null;
  const [f, setF] = useState<Form>(() => initialForm(detail));
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);
  const [actionBusy, setActionBusy] = useState<string | null>(null);
  const plugin = plugins.find((p) => p.name === f.plugin);
  const inputs: PluginInput[] = (isNew ? plugin?.inputs : (detail.inputs ?? plugin?.inputs)) ?? [];
  const set = <K extends keyof Form>(k: K, v: Form[K]) => setF((s) => ({ ...s, [k]: v }));
  const setCfg = (k: string, v: string) => setF((s) => ({ ...s, config: { ...s.config, [k]: v } }));
  const isSet = (k: string) => detail?.config_set?.[k] === true;

  const pickPlugin = (name: string) => {
    const p = plugins.find((x) => x.name === name);
    const cfg: Record<string, string> = {};
    for (const i of p?.inputs ?? []) cfg[i.key] = i.default ?? '';
    setF((s) => ({ ...s, plugin: name, config: cfg, channel_id: '', name: s.name || p?.title || '' }));
  };

  const allowed = plugin?.channel_plugins ?? [];
  const channelChoices: SelectOption[] = (dict?.channels ?? [])
    .filter((c) => allowed.includes(c.plugin) || String(c.id) === f.channel_id)
    .map((c) => ({ value: String(c.id), label: `#${c.id} ${c.name}${c.status ? '' : '（已关闭）'}` }));

  const validate = () => {
    const e: Record<string, string> = {};
    if (!f.plugin) e.plugin = E.choose(E.plugin);
    if (!f.name.trim()) e.name = E.required(E.name);
    if (!f.channel_id) e.channel_id = E.choose(E.channel);
    if (!MONEY_RE.test(f.price)) e.price = E.badMoney;
    for (const i of inputs) {
      if (!i.required || !inputVisible(i, f.config, inputs)) continue;
      if ((f.config[i.key] ?? '').trim()) continue;
      if (i.secret && isSet(i.key)) continue;
      e[`cfg.${i.key}`] = E.required(i.label);
    }
    return e;
  };

  const submit = async (ev: FormEvent) => {
    ev.preventDefault();
    if (busy) return;
    const e = validate();
    setErrors(e);
    if (Object.keys(e).length) {
      toast.error(E.fixErrors);
      return;
    }
    const cfg: Record<string, string> = {};
    for (const i of inputs) {
      const v = f.config[i.key] ?? '';
      if (i.secret && v.trim() === '') continue;
      cfg[i.key] = i.type === 'textarea' ? v : v.trim();
    }
    const body = {
      plugin: f.plugin,
      channel_id: Number(f.channel_id),
      name: f.name.trim(),
      description: f.description.trim(),
      price: f.price,
      sort: Number(f.sort || 0),
      group_ids: f.group_ids,
      status: f.status ? 1 : 0,
      config: cfg,
    };
    setBusy(true);
    try {
      if (isNew) await api.post('/apply-channels', body);
      else await api.put(`/apply-channels/${detail.apply_channel.id}`, body);
      toast.success(isNew ? E.created : E.saved);
      onSaved();
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  const runAction = async (a: { key: string; label: string; confirm?: string }) => {
    if (!detail) return;
    if (!(await confirm({ title: `${a.label}？`, content: a.confirm ?? '将使用已保存的参数调用上游接口。', confirmText: '执行' }))) return;
    setActionBusy(a.key);
    try {
      const r = await api.post<{ msg?: string } | null>(`/apply-channels/${detail.apply_channel.id}/action`, { action: a.key });
      toast.success(r?.msg || `已执行：${a.label}`, 8000);
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setActionBusy(null);
    }
  };

  const err = (k: string) => errors[k];
  const visibleInputs = inputs.filter((i) => inputVisible(i, f.config, inputs));
  return (
    <Modal
      open
      onClose={onClose}
      busy={busy}
      closeOnScrim={false}
      width={760}
      title={isNew ? E.newTitle : E.editTitle(detail.apply_channel.name)}
      footer={
        <>
          <Button onClick={onClose} disabled={busy}>
            {E.cancel}
          </Button>
          <Button variant="primary" type="submit" form="apply-channel-form" loading={busy}>
            {isNew ? E.create : E.save}
          </Button>
        </>
      }
    >
      <form id="apply-channel-form" className="ad-form" onSubmit={(e) => void submit(e)} noValidate>
        <div className="ad-form-grid">
          <FormField label={E.plugin} required error={err('plugin')} help={!isNew ? E.pluginFixed : undefined}>
            <Select
              value={f.plugin || undefined}
              placeholder={E.pluginPh}
              disabled={!isNew}
              options={plugins.length ? plugins.map((p) => ({ value: p.name, label: `${p.title}（${p.name}）` })) : detail ? [{ value: detail.apply_channel.plugin, label: detail.apply_channel.plugin_title || detail.apply_channel.plugin }] : []}
              onChange={pickPlugin}
            />
          </FormField>
          <FormField label={E.name} required error={err('name')}>
            <Input value={f.name} maxLength={64} placeholder={E.namePh} onValueChange={(v) => set('name', v)} />
          </FormField>
          <FormField label={E.channel} required error={err('channel_id') ?? (f.plugin && channelChoices.length === 0 ? E.noChannel : undefined)} help={E.channelHelp} className="ad-span-all">
            <Select value={f.channel_id || undefined} placeholder={E.channelPh} options={channelChoices} disabled={!f.plugin} onChange={(v) => set('channel_id', v)} />
          </FormField>
          <FormField label={E.price} required error={err('price')} help={E.priceHelp}>
            <Input value={f.price} prefix="¥" inputMode="decimal" onValueChange={(v) => set('price', v.replace(/[^\d.]/g, ''))} />
          </FormField>
          <FormField label={E.sort} help={E.sortHelp}>
            <Input value={f.sort} inputMode="numeric" onValueChange={(v) => set('sort', digits(v))} />
          </FormField>
          <FormField label={E.desc} help={E.descHelp} className="ad-span-all">
            <Textarea value={f.description} rows={2} maxLength={500} onValueChange={(v) => set('description', v)} />
          </FormField>
          <FormField label={E.groups} help={E.groupsHelp} className="ad-span-all">
            <div className="ad-chips" role="group" aria-label={E.groups}>
              {(dict?.groups ?? []).map((g) => (
                <Checkbox key={g.id} label={g.name} checked={f.group_ids.includes(g.id)} onCheckedChange={(on) => set('group_ids', on ? [...f.group_ids, g.id] : f.group_ids.filter((x) => x !== g.id))} />
              ))}
            </div>
          </FormField>
          <div className="ad-span-all">
            <Switch label={E.status} checked={f.status} onCheckedChange={(v) => set('status', v)} />
          </div>
        </div>

        <div className="ad-form-section">
          <h4>{E.params}</h4>
          {plugin?.note && <Alert tone="info">{plugin.note}</Alert>}
          {!f.plugin ? (
            <p className="ad-hint">{E.pluginPh}</p>
          ) : visibleInputs.length === 0 ? (
            <p className="ad-hint">{E.noParams}</p>
          ) : (
            <div className="ad-form-grid">
              {visibleInputs.map((i) => (
                <ConfigField key={i.key} input={i} value={f.config[i.key] ?? ''} error={err(`cfg.${i.key}`)} masked={detail?.config_masked?.[i.key]} isSet={isSet(i.key)} onChange={(v) => setCfg(i.key, v)} />
              ))}
            </div>
          )}
        </div>

        {!isNew && (detail.actions ?? []).length > 0 && (
          <div className="ad-form-section">
            <h4>{E.actions}</h4>
            <p className="ad-hint">{E.actionsHelp}</p>
            <div className="ad-chips">
              {(detail.actions ?? []).map((a) => (
                <Button key={a.key} size="sm" loading={actionBusy === a.key} disabled={actionBusy !== null || busy} onClick={() => void runAction(a)}>
                  {a.label}
                </Button>
              ))}
            </div>
          </div>
        )}
      </form>
    </Modal>
  );
}

function ConfigField({ input: i, value, error, masked, isSet, onChange }: { input: PluginInput; value: string; error?: string; masked?: string; isSet: boolean; onChange: (v: string) => void }) {
  const help: ReactNode = i.secret ? (
    <>
      {isSet ? E.secretSet(masked || '••••') : E.secretUnset}
      {i.note ? ` · ${i.note}` : ''}
    </>
  ) : (
    i.note
  );
  let control: ReactNode;
  if (i.type === 'select') control = <Select value={value} options={(i.options ?? []).map((o) => ({ value: o.value, label: o.label }))} onChange={onChange} />;
  else if (i.type === 'radio') control = <RadioGroup aria-label={i.label} value={value} options={i.options ?? []} onChange={onChange} />;
  else if (i.type === 'textarea') control = <Textarea value={value} rows={4} mono placeholder={i.secret && isSet ? E.secretPh : undefined} autoComplete="off" spellCheck={false} onValueChange={onChange} />;
  else if (i.secret) control = <PasswordInput value={value} placeholder={isSet ? E.secretPh : undefined} autoComplete="new-password" onValueChange={onChange} />;
  else control = <Input value={value} autoComplete="off" spellCheck={false} onValueChange={onChange} />;
  return (
    <FormField label={i.label} required={i.required && !(i.secret && isSet)} error={error} help={help} className={i.type === 'textarea' ? 'ad-span-all' : undefined}>
      {control}
    </FormField>
  );
}
