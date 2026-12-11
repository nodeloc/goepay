import { Alert, Button, FormField, Input, Modal, PasswordInput, RadioGroup, Select, Switch, Textarea, confirm, errorMessage, formatMoney, toast, type ApiClient } from '@goepay/ui';
import { useState, type FormEvent, type ReactNode } from 'react';
import { formDialog } from '../../components/FormDialog';
import type { SubChannel, SubInput, SubInputs } from '../../lib/ext-types';
import { MONEY_RE, digits } from '../../lib/ext';
import { useDict, useGet } from '../../lib/query';

/** 子通道的新增 / 编辑弹窗与操作（子通道列表、商户详情共用）。 */
export const SCT = {
  add: '新增子通道',
  edit: '编辑子通道',
  channel: '所属通道',
  channelHelp: '只能选择插件支持子通道的通道；创建后不能更换',
  merchant: '商户号',
  merchantHelp: '子通道属于该商户，创建后不能更换',
  name: '名称',
  namePh: '如：自有商户号',
  weight: '权重',
  weightHelp: '0 ~ 10000；同一商户同一通道下按权重随机，0 表示不参与自动选择',
  payMin: '单笔最低',
  payMax: '单笔最高',
  rangeHelp: '留空表示不限',
  enabled: '启用',
  remark: '备注',
  params: '覆盖参数',
  paramsHelp: '只能填写插件允许子通道覆盖的参数；留空的项沿用平台通道的值，至少填写一项。',
  secretSet: (m: string) => `已设置（${m}），留空表示不修改`,
  secretUnset: '未设置',
  noInputs: '该通道的插件不支持子通道',
  pick: '请先选择通道',
  save: '保存',
  create: '创建',
  cancel: '取消',
  saved: '已保存',
  created: '子通道已创建',
  required: (l: string) => `请填写${l}`,
  badMoney: '请输入正确的金额（最多两位小数）',
  badWeight: '请输入 0 ~ 10000 的整数',
  minMax: '最低金额不能大于最高金额',
  configError: '参数无法解密（主密钥可能更换过），请重新填写全部参数后保存。',
  // 操作
  enable: '启用',
  disable: '停用',
  enabledOk: '已启用',
  disabledOk: '已停用',
  review: '审核',
  reviewTitle: (n: string) => `审核子通道「${n}」`,
  reviewDesc: '商户自助提交的子通道：通过后立即参与收款；驳回时原因会展示给商户。',
  reviewResult: '审核结果',
  approve: '通过',
  reject: '驳回',
  note: '驳回原因',
  reviewed: '已审核',
  del: '删除',
  delTitle: (n: string) => `删除子通道「${n}」？`,
  delBody: '已有订单用过的子通道不能删除（之后的退款、查单还需要它的参数），请改为停用。',
  deleted: '已删除',
};

interface Props {
  /** 编辑时传入；新增时为 null */
  sub: SubChannel | null;
  /** 新增时预填的商户号 / 通道 */
  merchantId?: number;
  channelId?: number;
  onClose: () => void;
  onSaved: (s: SubChannel) => void;
  api: ApiClient;
}

type Form = { channel_id: string; merchant_id: string; name: string; weight: string; pay_min: string; pay_max: string; enabled: boolean; remark: string; config: Record<string, string> };

export function SubChannelEditor({ sub, merchantId, channelId, onClose, onSaved, api }: Props) {
  const dict = useDict();
  const isNew = sub === null;
  const [f, setF] = useState<Form>(() => ({
    channel_id: sub ? String(sub.channel_id) : channelId ? String(channelId) : '',
    merchant_id: sub ? String(sub.merchant_id) : merchantId ? String(merchantId) : '',
    name: sub?.name ?? '',
    weight: String(sub?.weight ?? 1),
    pay_min: sub?.pay_min ?? '',
    pay_max: sub?.pay_max ?? '',
    enabled: sub ? sub.status === 1 : true,
    remark: sub?.remark ?? '',
    config: sub ? Object.fromEntries(Object.entries(sub.config ?? {})) : {},
  }));
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const inputsQ = useGet<SubInputs>(f.channel_id ? `/channels/${f.channel_id}/sub-inputs` : null, undefined, { staleTime: 60_000 });
  const inputs: SubInput[] = inputsQ.data?.inputs ?? [];
  const set = <K extends keyof Form>(k: K, v: Form[K]) => setF((s) => ({ ...s, [k]: v }));

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (busy) return;
    const errs: Record<string, string> = {};
    if (isNew && !f.channel_id) errs.channel_id = T(SCT.channel);
    if (isNew && !f.merchant_id) errs.merchant_id = T(SCT.merchant);
    if (!f.name.trim()) errs.name = T(SCT.name);
    if (!/^\d+$/.test(f.weight) || Number(f.weight) > 10000) errs.weight = SCT.badWeight;
    for (const k of ['pay_min', 'pay_max'] as const) if (f[k] && !MONEY_RE.test(f[k])) errs[k] = SCT.badMoney;
    if (!errs.pay_min && !errs.pay_max && f.pay_min && f.pay_max && Number(f.pay_min) > Number(f.pay_max)) errs.pay_min = SCT.minMax;
    setErrors(errs);
    if (Object.keys(errs).length) return;
    const config: Record<string, string> = {};
    for (const i of inputs) {
      const v = f.config[i.key] ?? '';
      if (i.secret && v.trim() === '') continue;
      config[i.key] = v.trim();
    }
    const body = {
      name: f.name.trim(),
      weight: Number(f.weight),
      pay_min: f.pay_min || null,
      pay_max: f.pay_max || null,
      status: f.enabled ? 1 : 0,
      remark: f.remark.trim(),
      config,
    };
    setBusy(true);
    setError(null);
    try {
      const r = isNew
        ? await api.post<{ sub_channel: SubChannel }>('/sub-channels', { ...body, channel_id: Number(f.channel_id), merchant_id: Number(f.merchant_id) })
        : await api.put<{ sub_channel: SubChannel }>(`/sub-channels/${sub.id}`, body);
      toast.success(isNew ? SCT.created : SCT.saved);
      onSaved(r.sub_channel);
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  const channelOpts = (dict?.channels ?? []).map((c) => ({ value: String(c.id), label: `#${c.id} ${c.name}（${c.plugin}${c.mode === 1 ? ' · 商户直清' : ''}）` }));

  return (
    <Modal
      open
      title={isNew ? SCT.add : `${SCT.edit} · ${sub.name}`}
      width={640}
      busy={busy}
      closeOnScrim={false}
      onClose={onClose}
      footer={
        <>
          <Button onClick={onClose} disabled={busy}>
            {SCT.cancel}
          </Button>
          <Button type="submit" form="sub-channel-form" variant="primary" loading={busy} disabled={!inputs.length}>
            {isNew ? SCT.create : SCT.save}
          </Button>
        </>
      }
    >
      <form id="sub-channel-form" className="ad-form" onSubmit={submit} noValidate>
        {sub?.config_error && <Alert tone="danger">{SCT.configError}</Alert>}
        <div className="ad-form-grid">
          <FormField label={SCT.channel} required error={errors.channel_id} help={isNew ? SCT.channelHelp : undefined}>
            {isNew ? <Select value={f.channel_id} placeholder={SCT.pick} options={channelOpts} onChange={(v) => setF((s) => ({ ...s, channel_id: v, config: {} }))} /> : <Input value={`#${sub.channel_id} ${sub.channel_name}`} disabled />}
          </FormField>
          <FormField label={SCT.merchant} required error={errors.merchant_id} help={isNew ? SCT.merchantHelp : undefined}>
            <Input value={isNew ? f.merchant_id : `${sub.merchant_id} ${sub.merchant_name}`} inputMode="numeric" disabled={!isNew || merchantId !== undefined} onValueChange={(v) => set('merchant_id', digits(v))} />
          </FormField>
          <FormField label={SCT.name} required error={errors.name}>
            <Input value={f.name} maxLength={30} placeholder={SCT.namePh} onValueChange={(v) => set('name', v)} />
          </FormField>
          <FormField label={SCT.weight} error={errors.weight} help={SCT.weightHelp}>
            <Input value={f.weight} inputMode="numeric" onValueChange={(v) => set('weight', digits(v))} />
          </FormField>
          <FormField label={SCT.payMin} error={errors.pay_min} help={SCT.rangeHelp}>
            <Input value={f.pay_min} prefix="¥" inputMode="decimal" onValueChange={(v) => set('pay_min', v.replace(/[^\d.]/g, ''))} />
          </FormField>
          <FormField label={SCT.payMax} error={errors.pay_max} help={SCT.rangeHelp}>
            <Input value={f.pay_max} prefix="¥" inputMode="decimal" onValueChange={(v) => set('pay_max', v.replace(/[^\d.]/g, ''))} />
          </FormField>
          <div className="ad-span-all">
            <Switch label={SCT.enabled} checked={f.enabled} onCheckedChange={(v) => set('enabled', v)} />
          </div>
        </div>
        <div className="ad-form-section">
          <h4>{SCT.params}</h4>
          {!f.channel_id ? (
            <p className="ad-hint">{SCT.pick}</p>
          ) : inputsQ.isError ? (
            <Alert tone="warning">{errorMessage(inputsQ.error) || SCT.noInputs}</Alert>
          ) : (
            <>
              <p className="ad-hint">{SCT.paramsHelp}</p>
              <div className="ad-form-grid">
                {inputs.map((i) => (
                  <SubField key={i.key} input={i} value={f.config[i.key] ?? ''} masked={sub?.config_masked?.[i.key]} isSet={sub?.config_set?.[i.key] === true} onChange={(v) => setF((s) => ({ ...s, config: { ...s.config, [i.key]: v } }))} />
                ))}
              </div>
            </>
          )}
        </div>
        <FormField label={SCT.remark}>
          <Textarea value={f.remark} rows={2} maxLength={200} onValueChange={(v) => set('remark', v)} />
        </FormField>
        {error && <Alert tone="danger">{error}</Alert>}
      </form>
    </Modal>
  );
}

const T = (l: string) => SCT.required(l);

function SubField({ input: i, value, masked, isSet, onChange }: { input: SubInput; value: string; masked?: string; isSet: boolean; onChange: (v: string) => void }) {
  const help: ReactNode = i.secret ? `${isSet ? SCT.secretSet(masked || '••••') : SCT.secretUnset}${i.note ? ` · ${i.note}` : ''}` : i.note;
  let control: ReactNode;
  if (i.type === 'select') control = <Select value={value} options={[{ value: '', label: '沿用平台通道' }, ...(i.options ?? [])]} onChange={onChange} />;
  else if (i.type === 'radio') control = <RadioGroup aria-label={i.label} value={value} options={i.options ?? []} onChange={onChange} />;
  else if (i.type === 'textarea') control = <Textarea value={value} rows={3} mono autoComplete="off" spellCheck={false} placeholder={i.secret && isSet ? '留空表示不修改' : '留空沿用平台通道'} onValueChange={onChange} />;
  else if (i.secret) control = <PasswordInput value={value} autoComplete="new-password" placeholder={isSet ? '留空表示不修改' : '留空沿用平台通道'} onValueChange={onChange} />;
  else control = <Input value={value} autoComplete="off" spellCheck={false} placeholder="留空沿用平台通道" onValueChange={onChange} />;
  return (
    <FormField label={i.label} help={help} className={i.type === 'textarea' ? 'ad-span-all' : undefined}>
      {control}
    </FormField>
  );
}

/** 启用 / 停用（管理员可直接启停任何状态的子通道）。 */
export async function toggleSub(api: ApiClient, s: SubChannel, on: boolean): Promise<boolean> {
  try {
    await api.post(`/sub-channels/${s.id}/status`, { enabled: on });
    toast.success(on ? SCT.enabledOk : SCT.disabledOk);
    return true;
  } catch (err) {
    toast.error(errorMessage(err));
    return false;
  }
}

/** 审核商户自助提交的子通道。 */
export function reviewSub(api: ApiClient, s: SubChannel) {
  return formDialog({
    title: SCT.reviewTitle(s.name),
    description: SCT.reviewDesc,
    submitText: SCT.review,
    fields: [
      {
        name: 'approve',
        label: SCT.reviewResult,
        type: 'radio',
        value: '1',
        options: [
          { value: '1', label: SCT.approve },
          { value: '0', label: SCT.reject },
        ],
      },
      { name: 'note', label: SCT.note, type: 'textarea', rows: 2, maxLength: 200, required: true, visible: (v) => v.approve === '0' },
    ],
    onSubmit: (v) => api.post(`/sub-channels/${s.id}/review`, { approve: v.approve === '1', note: v.approve === '1' ? '' : v.note }),
  }).then((r) => {
    if (r !== undefined) toast.success(SCT.reviewed);
    return r !== undefined;
  });
}

export async function deleteSub(api: ApiClient, s: SubChannel): Promise<boolean> {
  if (!(await confirm({ title: SCT.delTitle(s.name), content: SCT.delBody, tone: 'danger', confirmText: SCT.del }))) return false;
  try {
    await api.delete(`/sub-channels/${s.id}`);
    toast.success(SCT.deleted);
    return true;
  } catch (err) {
    toast.error(errorMessage(err));
    return false;
  }
}

/** 金额区间展示。 */
export function subRange(s: SubChannel): string {
  if (s.pay_min === null && s.pay_max === null) return '不限';
  return `${s.pay_min === null ? '-' : formatMoney(s.pay_min)} ~ ${s.pay_max === null ? '-' : formatMoney(s.pay_max)}`;
}
