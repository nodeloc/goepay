import {
  Alert,
  Button,
  Descriptions,
  Drawer,
  FormField,
  Input,
  Modal,
  PasswordInput,
  RadioGroup,
  RowActions,
  Select,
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
  type Column,
  type MenuEntry,
  type Tone,
} from '@goepay/ui';
import { useState } from 'react';
import { Async } from '../../components/Async';
import { SensitiveDialog } from '../../components/SensitiveDialog';
import { cleanAmount, compareAmount, isAmount } from '../../lib/format';
import { useGet, useInvalidate } from '../../lib/query';
import type { SubChannel, SubChannelConfig, SubChannelInput } from '../../types';

const T = {
  title: '子通道',
  crumbs: ['API 接入', '子通道'],
  intro: '子通道是你自己的收款参数（如子商户号、收款密钥），挂在平台的支付通道下；该通道上的订单会用子通道的参数收款。',
  selfOn: '平台已开放自助添加子通道（仅限商户直清通道）。',
  review: '新增、修改参数或重新启用后需要平台审核，审核通过前不参与收款。',
  selfOff: '平台未开放自助添加；下方是平台为你配置的子通道，可以查看与停用。',
  add: '新增子通道',
  refresh: '刷新',
  count: (n: number) => `共 ${n} 个`,
  colName: '名称',
  colChannel: '所属通道',
  colStatus: '状态',
  colWeight: '权重',
  colRange: '金额区间',
  colSource: '来源',
  colUpdated: '更新时间',
  colAct: '操作',
  sources: ['平台添加', '自助添加'],
  rangeAny: '不限',
  weightOff: '0（不参与）',
  caption: '我的子通道',
  empty: '还没有子通道',
  view: '查看',
  edit: '编辑',
  enable: '启用',
  disable: '停用',
  del: '删除',
  delTitle: (n: string) => `删除子通道「${n}」？`,
  delContent: '已有订单使用过的子通道不能删除，可以改为停用。',
  deleted: '已删除',
  enabled: '已启用',
  disabledOk: '已停用',
  pendingAfter: '已提交，等待平台审核',
  detail: '子通道详情',
  close: '关闭',
  reviewNote: '驳回原因',
  remark: '备注',
  config: '收款参数',
  configError: '参数无法读取，请重新填写保存',
  set: '已填写',
  unset: '未填写',
  created: '创建时间',
  readonly: '该子通道当前不能自助修改（平台添加或通道未开放自助），如需调整请联系平台。',
  // 表单
  addTitle: '新增子通道',
  editTitle: (n: string) => `编辑子通道「${n}」`,
  channel: '所属通道',
  channelRequired: '请选择通道',
  name: '名称',
  nameRequired: '请输入名称（最多 30 个字）',
  weight: '权重',
  weightHelp: '0 ~ 10000；同一通道多个子通道按权重随机选择，0 表示不参与自动选择',
  weightInvalid: '权重为 0 ~ 10000 的整数',
  payMin: '单笔最小（元）',
  payMax: '单笔最大（元）',
  rangeHelp: '留空表示不限',
  rangeInvalid: '金额格式不正确',
  rangeOrder: '最大金额不能小于最小金额',
  remarkPh: '选填，最多 200 个字',
  secretKeep: (m: string) => `已设置（${m}），留空表示不修改`,
  secretUnset: '留空则沿用平台通道的值',
  optional: '留空则沿用平台通道的值',
  needOne: '请至少填写一项收款参数',
  save: '保存',
  saved: '已保存',
  created2: '已添加',
};

const STATUS_TONE: Record<number, Tone> = { 0: 'neutral', 1: 'success', 2: 'warning', 3: 'danger' };

/** 子通道（15.1）：查看平台配置的子通道；平台允许自助时新增、修改、启停、删除。 */
export default function SubChannels() {
  usePageMeta({ title: T.title, crumbs: T.crumbs });
  const api = useApi();
  const invalidate = useInvalidate();
  const cfgQ = useGet<SubChannelConfig>('/sub-channels/config');
  const listQ = useGet<{ items: SubChannel[] }>('/sub-channels');
  const cfg = cfgQ.data;
  const [view, setView] = useState<number | null>(null);
  const [form, setForm] = useState<{ id: number | null } | null>(null);

  const setStatus = async (s: SubChannel, enabled: boolean) => {
    try {
      const res = await api.post<{ sub_channel: SubChannel }>(`/sub-channels/${s.id}/status`, { enabled });
      toast.success(enabled ? (res.sub_channel.status === 2 ? T.pendingAfter : T.enabled) : T.disabledOk);
      invalidate('/sub-channels');
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const remove = async (s: SubChannel) => {
    if (!(await confirm({ title: T.delTitle(s.name), content: T.delContent, confirmText: T.del, tone: 'danger' }))) return;
    try {
      await api.delete(`/sub-channels/${s.id}`);
      toast.success(T.deleted);
      invalidate('/sub-channels');
      if (view === s.id) setView(null);
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const actions = (s: SubChannel): MenuEntry[] => [
    { key: 'view', label: T.view, icon: 'eye', onSelect: () => setView(s.id) },
    ...(s.editable ? [{ key: 'edit', label: T.edit, icon: 'edit' as const, onSelect: () => setForm({ id: s.id }) }] : []),
    // 启用中与待审核的都可以停用（待审核时相当于撤回申请），见 15.1
    ...(s.status === 1 || s.status === 2 ? [{ key: 'off', label: T.disable, icon: 'x-circle' as const, onSelect: () => void setStatus(s, false) }] : []),
    ...((s.status === 0 || s.status === 3) && s.editable ? [{ key: 'on', label: T.enable, icon: 'check-circle' as const, disabled: s.status === 3, onSelect: () => void setStatus(s, true) }] : []),
    ...(s.source === 1 ? [{ key: 'del', label: T.del, icon: 'trash' as const, danger: true, onSelect: () => void remove(s) }] : []),
  ];

  const columns: Column<SubChannel>[] = [
    {
      key: 'name',
      title: T.colName,
      render: (s) => (
        <button type="button" className="pa-link mc-linkbtn" onClick={() => setView(s.id)}>
          {s.name}
        </button>
      ),
    },
    { key: 'channel', title: T.colChannel, render: (s) => <TwoLine top={s.channel_name} bottom={s.pay_type_name} /> },
    {
      key: 'status',
      title: T.colStatus,
      render: (s) => (
        <span className="gp-copy" title={s.review_note || undefined}>
          <Tag tone={STATUS_TONE[s.status] ?? 'neutral'}>{s.status_text}</Tag>
        </span>
      ),
    },
    { key: 'weight', title: T.colWeight, align: 'right', render: (s) => (s.weight === 0 ? T.weightOff : s.weight) },
    { key: 'range', title: T.colRange, render: (s) => rangeText(s) },
    { key: 'source', title: T.colSource, render: (s) => <Tag tone={s.source === 1 ? 'info' : 'neutral'}>{T.sources[s.source] ?? s.source}</Tag> },
    { key: 'updated_at', title: T.colUpdated, render: (s) => formatTime(s.updated_at) },
    { key: 'act', title: T.colAct, actions: true, render: (s) => <RowActions label={`${T.colAct} ${s.name}`} items={actions(s)} /> },
  ];

  return (
    <>
      <p className="mc-hint">{T.intro}</p>
      {cfg && (cfg.self_service ? <Alert tone="info">{cfg.review ? `${T.selfOn}${T.review}` : T.selfOn}</Alert> : <Alert tone="info">{T.selfOff}</Alert>)}
      <div className="pa-card">
        <TableTools
          extra={
            <>
              {cfg?.self_service && (
                <Button size="sm" variant="primary" icon="plus" onClick={() => setForm({ id: null })}>
                  {T.add}
                </Button>
              )}
            </>
          }
        >
          <span className="mc-summary">{listQ.data ? T.count(listQ.data.items.length) : ''}</span>
        </TableTools>
        <Table caption={T.caption} columns={columns} rows={listQ.data?.items} rowKey="id" empty={T.empty} loading={listQ.isPending} error={listQ.isError ? listQ.error : null} onRetry={() => void listQ.refetch()} isRowActive={(s) => s.id === view} />
      </div>

      <Drawer open={view !== null} onClose={() => setView(null)} title={T.detail} width={560} footer={<Button onClick={() => setView(null)}>{T.close}</Button>}>
        {view !== null && <Detail id={view} onEdit={() => setForm({ id: view })} />}
      </Drawer>
      {form && cfg && <SubForm id={form.id} cfg={cfg} onClose={() => setForm(null)} />}
    </>
  );
}

function rangeText(s: { pay_min: string | null; pay_max: string | null }): string {
  if (!s.pay_min && !s.pay_max) return T.rangeAny;
  return `${s.pay_min ? formatMoney(s.pay_min) : T.rangeAny} – ${s.pay_max ? formatMoney(s.pay_max) : T.rangeAny}`;
}

function Detail({ id, onEdit }: { id: number; onEdit: () => void }) {
  const q = useGet<{ sub_channel: SubChannel; inputs: SubChannelInput[] }>(`/sub-channels/${id}`);
  return (
    <Async query={q}>
      {({ sub_channel: s, inputs }) => (
        <div className="mc-form">
          {s.status === 3 && s.review_note && (
            <Alert tone="danger" title={T.reviewNote}>
              {s.review_note}
            </Alert>
          )}
          {s.config_error && <Alert tone="warning">{T.configError}</Alert>}
          {!s.editable && <Alert tone="info">{T.readonly}</Alert>}
          <Descriptions
            items={[
              { label: T.colName, value: s.name },
              { label: T.colChannel, value: `${s.channel_name}（${s.pay_type_name}）` },
              { label: T.colStatus, value: <Tag tone={STATUS_TONE[s.status] ?? 'neutral'}>{s.status_text}</Tag> },
              { label: T.colWeight, value: s.weight === 0 ? T.weightOff : s.weight },
              { label: T.colRange, value: rangeText(s) },
              { label: T.colSource, value: T.sources[s.source] ?? s.source },
              { label: T.remark, value: s.remark || '-' },
              { label: T.created, value: formatTime(s.created_at) },
              { label: T.colUpdated, value: formatTime(s.updated_at) },
            ]}
          />
          <h4 className="mc-subtitle">{T.config}</h4>
          <Descriptions
            items={inputs.map((inp) => ({
              key: inp.key,
              label: inp.label,
              mono: true,
              value: inp.secret ? (s.config_set[inp.key] ? s.config_masked[inp.key] || T.set : T.unset) : s.config[inp.key] ? optionLabel(inp, s.config[inp.key]) : T.unset,
            }))}
          />
          {s.editable && (
            <div className="mc-form-actions">
              <Button variant="primary" icon="edit" onClick={onEdit}>
                {T.edit}
              </Button>
            </div>
          )}
        </div>
      )}
    </Async>
  );
}

const optionLabel = (inp: SubChannelInput, v: string) => inp.options?.find((o) => o.value === v)?.label ?? v;

/** show_if 形如 "sign_type=1"：只有该项等于给定值时才显示。 */
function visible(inp: SubChannelInput, values: Record<string, string>): boolean {
  if (!inp.show_if) return true;
  const i = inp.show_if.indexOf('=');
  if (i < 0) return true;
  const k = inp.show_if.slice(0, i).trim();
  const want = inp.show_if.slice(i + 1).trim();
  return want.split('|').includes(values[k] ?? '');
}

function SubForm({ id, cfg, onClose }: { id: number | null; cfg: SubChannelConfig; onClose: () => void }) {
  const q = useGet<{ sub_channel: SubChannel; inputs: SubChannelInput[] }>(`/sub-channels/${id ?? 0}`, undefined, { enabled: id !== null });
  if (id !== null && !q.data) {
    if (!q.isError) return null;
    return (
      <Modal open onClose={onClose} title={T.edit} footer={<Button onClick={onClose}>{T.close}</Button>}>
        <Alert tone="danger">{errorMessage(q.error)}</Alert>
      </Modal>
    );
  }
  return <SubFormBody cfg={cfg} existing={q.data ?? null} onClose={onClose} />;
}

type FErrors = Partial<Record<'channel' | 'name' | 'weight' | 'pay_min' | 'pay_max' | 'config', string>>;

function SubFormBody({ cfg, existing, onClose }: { cfg: SubChannelConfig; existing: { sub_channel: SubChannel; inputs: SubChannelInput[] } | null; onClose: () => void }) {
  const api = useApi();
  const invalidate = useInvalidate();
  const s = existing?.sub_channel;
  const [channelId, setChannelId] = useState<number | null>(s?.channel_id ?? cfg.channels[0]?.id ?? null);
  const [name, setName] = useState(s?.name ?? '');
  const [weight, setWeight] = useState(String(s?.weight ?? 1));
  const [payMin, setPayMin] = useState(s?.pay_min ?? '');
  const [payMax, setPayMax] = useState(s?.pay_max ?? '');
  const [remark, setRemark] = useState(s?.remark ?? '');
  const inputs = existing ? existing.inputs : (cfg.channels.find((c) => c.id === channelId)?.inputs ?? []);
  const [values, setValues] = useState<Record<string, string>>(() => {
    const v: Record<string, string> = {};
    for (const inp of inputs) v[inp.key] = inp.secret ? '' : (s?.config[inp.key] ?? inp.default ?? '');
    return v;
  });
  const [errors, setErrors] = useState<FErrors>({});

  const pickChannel = (cid: number) => {
    setChannelId(cid);
    const v: Record<string, string> = {};
    for (const inp of cfg.channels.find((c) => c.id === cid)?.inputs ?? []) v[inp.key] = inp.secret ? '' : (inp.default ?? '');
    setValues(v);
  };

  const validate = () => {
    const fe: FErrors = {};
    if (!s && !channelId) fe.channel = T.channelRequired;
    if (!name.trim() || [...name.trim()].length > 30) fe.name = T.nameRequired;
    if (!/^\d{1,5}$/.test(weight) || Number(weight) > 10000) fe.weight = T.weightInvalid;
    if (payMin && !isAmount(payMin)) fe.pay_min = T.rangeInvalid;
    if (payMax && !isAmount(payMax)) fe.pay_max = T.rangeInvalid;
    if (!fe.pay_min && !fe.pay_max && payMin && payMax && compareAmount(payMax, payMin) < 0) fe.pay_max = T.rangeOrder;
    // 新增时至少填一项参数；修改时可以只改名称、权重等
    if (!s && !inputs.some((inp) => visible(inp, values) && (values[inp.key] ?? '').trim())) fe.config = T.needOne;
    setErrors(fe);
    return Object.keys(fe).length === 0;
  };

  const submit = async (password: string) => {
    const config: Record<string, string> = {};
    for (const inp of inputs) {
      if (!visible(inp, values)) continue;
      const v = (values[inp.key] ?? '').trim();
      // 密钥留空表示不修改；非密钥项照实提交
      if (inp.secret && !v) continue;
      if (!s && !v) continue;
      config[inp.key] = v;
    }
    const body: Record<string, unknown> = { name: name.trim(), weight: Number(weight), pay_min: payMin || null, pay_max: payMax || null, remark: remark.trim(), password };
    if (Object.keys(config).length > 0) body.config = config;
    let res: { sub_channel: SubChannel };
    if (s) res = await api.put(`/sub-channels/${s.id}`, body);
    else res = await api.post('/sub-channels', { ...body, channel_id: channelId });
    toast.success(res.sub_channel.status === 2 ? T.pendingAfter : s ? T.saved : T.created2);
    invalidate('/sub-channels');
    onClose();
  };

  return (
    <SensitiveDialog open onClose={onClose} title={s ? T.editTitle(s.name) : T.addTitle} confirmText={T.save} width={560} validate={validate} onSubmit={submit}>
      {!s && (
        <FormField label={T.channel} required error={errors.channel}>
          <Select<number> options={cfg.channels.map((c) => ({ value: c.id, label: `${c.name}（${c.pay_type_name}）` }))} value={channelId} onChange={pickChannel} />
        </FormField>
      )}
      <FormField label={T.name} required error={errors.name}>
        <Input name="sub-name" autoComplete="off" maxLength={30} value={name} onValueChange={setName} data-autofocus />
      </FormField>
      <div className="mc-grid-2">
        <FormField label={T.payMin} error={errors.pay_min} help={T.rangeHelp}>
          <Input name="pay_min" inputMode="decimal" autoComplete="off" prefix="¥" value={payMin} onValueChange={(v) => setPayMin(cleanAmount(v))} />
        </FormField>
        <FormField label={T.payMax} error={errors.pay_max} help={T.rangeHelp}>
          <Input name="pay_max" inputMode="decimal" autoComplete="off" prefix="¥" value={payMax} onValueChange={(v) => setPayMax(cleanAmount(v))} />
        </FormField>
      </div>
      <FormField label={T.weight} required error={errors.weight} help={T.weightHelp}>
        <Input name="weight" inputMode="numeric" autoComplete="off" value={weight} onValueChange={(v) => setWeight(v.replace(/\D/g, '').slice(0, 5))} />
      </FormField>
      <fieldset className="mc-fieldset">
        <legend className="mc-subtitle">{T.config}</legend>
        {inputs.filter((inp) => visible(inp, values)).map((inp) => (
          <InputField key={inp.key} inp={inp} value={values[inp.key] ?? ''} masked={s?.config_set[inp.key] ? s.config_masked[inp.key] || T.set : ''} onChange={(v) => setValues((p) => ({ ...p, [inp.key]: v }))} />
        ))}
        {errors.config && <Alert tone="warning">{errors.config}</Alert>}
      </fieldset>
      <FormField label={T.remark}>
        <Textarea name="remark" rows={2} maxLength={200} placeholder={T.remarkPh} value={remark} onValueChange={setRemark} />
      </FormField>
      {cfg.review && <p className="mc-hint">{T.review}</p>}
    </SensitiveDialog>
  );
}

function InputField({ inp, value, masked, onChange }: { inp: SubChannelInput; value: string; masked: string; onChange: (v: string) => void }) {
  const help = inp.secret ? (masked ? T.secretKeep(masked) : T.secretUnset) : (inp.note ?? (inp.required ? undefined : T.optional));
  const label = inp.label;
  if ((inp.type === 'select' || inp.type === 'radio') && inp.options?.length) {
    return (
      <FormField label={label} help={help} required={inp.required}>
        {inp.type === 'radio' ? (
          <RadioGroup aria-label={label} options={inp.options} value={value} onChange={onChange} />
        ) : (
          <Select options={inp.options} value={value} onChange={onChange} />
        )}
      </FormField>
    );
  }
  return (
    <FormField label={label} help={help} required={inp.required && !inp.secret}>
      {inp.secret ? (
        <PasswordInput name={`cfg-${inp.key}`} autoComplete="off" spellCheck={false} value={value} onValueChange={onChange} />
      ) : inp.type === 'textarea' ? (
        <Textarea name={`cfg-${inp.key}`} rows={3} spellCheck={false} value={value} onValueChange={onChange} />
      ) : (
        <Input name={`cfg-${inp.key}`} autoComplete="off" spellCheck={false} value={value} onValueChange={onChange} />
      )}
    </FormField>
  );
}
