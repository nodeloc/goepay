import { useMemo, useState, type FormEvent, type ReactNode } from 'react';
import { ApiError } from '../api/client';
import { cx } from '../cx';
import { Button } from '../components/Button';
import { Alert } from '../components/Display';
import { FormField } from '../components/Field';
import { Input, Textarea } from '../components/Input';
import { Select } from '../components/Select';
import { toast } from '../components/Toast';
import { RadioGroup } from '../components/Toggles';
import { Icon } from '../icons/Icon';
import { CheckboxGroup, PeriodField, RegionField, RemoteSelect, UploadField } from './fields';
import { collectInfo, fieldVisible, indexFields, initialInfo, isDecor, isEmptyValue, sameValue, validateField } from './schema';
import type { ApplyBankValue, ApplyField, ApplyFormSchema, ApplyInfo, ApplyPeriodValue, ApplyRegionValue } from './types';

export interface ApplyFormProps {
  /** 插件给出的表单结构 */
  schema: ApplyFormSchema;
  /**
   * 初始值：新建时为后端给的默认值，编辑时为脱敏后的已填值（敏感字段是掩码，原样提交 = 不修改）。
   * 只在挂载时读取一次；要换一份表单请换 `key`。
   */
  initial?: ApplyInfo | null;
  /** 进件渠道 ID（上传、银行 / 支行 / 地区查询都要带） */
  channelId: number;
  /** 后台代商户填写时的商户 ID（上传接口需要） */
  merchantId?: number;
  /**
   * 保存：`submit=false` 保存草稿（只校验已填字段的格式），`submit=true` 提交（校验全部步骤的必填与格式）。
   * `info` 只包含当前显示且有值的字段。抛错时表单保持原样；错误提示由调用方负责。
   * 错误里带 `data.field`（字段 key）时会定位到该字段。
   */
  onSave: (info: ApplyInfo, submit: boolean) => Promise<unknown>;
  /** 用户修改了任一字段（用于脏标记） */
  onEdit?: () => void;
  /** 显示「保存草稿」按钮，默认 true */
  allowDraft?: boolean;
  submitText?: string;
  draftText?: string;
  /** 每一步上方的附加内容（主体类型、费用说明…） */
  header?: ReactNode;
  /** 底栏左侧的附加按钮（如「取消」） */
  extraActions?: ReactNode;
  /** 整个表单禁用（提交确认中等） */
  disabled?: boolean;
}

const SPAN_ALL = new Set(['textarea', 'images', 'checkbox', 'region', 'idcard_valid_period', 'title', 'tips']);

/**
 * 进件动态表单：按插件 schema 渲染分步表单。
 * - 分步：「下一步」校验当前步的必填、max_len、pattern；「提交」校验全部步骤并定位到第一个错误；
 * - show_if：隐藏字段不校验、不提交；
 * - 字段类型：text / textarea / number / date / select / radio / checkbox / image / images / file /
 *   bank / branch / region / idcard_valid_period / title / tips；
 * - bank 依赖 account_type_field，branch 依赖 bank_field 与 region_field：依赖变化时自动清空下游字段。
 */
export function ApplyForm({ schema, initial, channelId, merchantId, onSave, onEdit, allowDraft = true, submitText = '提交审核', draftText = '保存草稿', header, extraActions, disabled }: ApplyFormProps) {
  const steps = schema.steps ?? [];
  const byKey = useMemo(() => indexFields(schema), [schema]);
  const [origin] = useState<ApplyInfo>(() => ({ ...(initial ?? {}) }));
  const [info, setInfo] = useState<ApplyInfo>(() => initialInfo(schema, initial));
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [step, setStep] = useState(0);
  const [reached, setReached] = useState(0);
  const [busy, setBusy] = useState<'draft' | 'submit' | null>(null);
  const cur = steps[Math.min(step, Math.max(0, steps.length - 1))];
  const last = step >= steps.length - 1;

  const untouchedMask = (f: ApplyField, v: unknown) => f.sensitive === true && !isEmptyValue(f, origin[f.key]) && sameValue(v, origin[f.key]);

  const set = (key: string, v: unknown) => {
    setInfo((prev) => {
      if (sameValue(prev[key], v)) return prev;
      const next: ApplyInfo = { ...prev, [key]: v };
      if (v === undefined) delete next[key];
      // 依赖变化：清空下游（branch 依赖 bank / region；bank 依赖账户类型）
      const queue = [key];
      while (queue.length) {
        const k = queue.shift() as string;
        for (const f of byKey.values()) {
          const dep = (f.type === 'branch' && (f.bank_field === k || f.region_field === k)) || (f.type === 'bank' && f.account_type_field === k);
          if (dep && next[f.key] !== undefined) {
            delete next[f.key];
            queue.push(f.key);
          }
        }
      }
      return next;
    });
    onEdit?.();
    setErrors((e) => {
      if (!e[key]) return e;
      const n = { ...e };
      delete n[key];
      return n;
    });
  };

  /** 校验若干步；返回错误表与第一个出错的步骤下标。 */
  const check = (idx: number[], required: boolean): [Record<string, string>, number] => {
    const out: Record<string, string> = {};
    let first = -1;
    for (const i of idx) {
      for (const f of steps[i]?.fields ?? []) {
        if (isDecor(f) || !fieldVisible(f, info, byKey)) continue;
        const v = info[f.key];
        const msg = validateField(f, v, required, untouchedMask(f, v));
        if (msg) {
          out[f.key] = msg;
          if (first < 0) first = i;
        }
      }
    }
    return [out, first];
  };

  const focusFirstError = (errs: Record<string, string>) => {
    const k = Object.keys(errs)[0];
    if (!k) return;
    requestAnimationFrame(() => {
      const el = document.querySelector<HTMLElement>(`[data-af-key="${CSS.escape(k)}"]`);
      el?.scrollIntoView({ block: 'center', behavior: 'smooth' });
      el?.querySelector<HTMLElement>('input:not([type=hidden]),textarea,button')?.focus({ preventScroll: true });
    });
  };

  const goto = (i: number) => {
    setStep(i);
    setReached((r) => Math.max(r, i));
    requestAnimationFrame(() => document.querySelector('.gp-af')?.scrollIntoView({ block: 'start', behavior: 'smooth' }));
  };

  const next = () => {
    const [errs] = check([step], true);
    setErrors(errs);
    if (Object.keys(errs).length) {
      toast.error('请先完善本步骤的信息');
      focusFirstError(errs);
      return;
    }
    goto(step + 1);
  };

  const save = async (submit: boolean) => {
    if (busy || disabled) return;
    const [errs, first] = check(
      steps.map((_, i) => i),
      submit,
    );
    setErrors(errs);
    if (first >= 0) {
      toast.error(submit ? '还有未填写或格式不正确的信息' : '有字段格式不正确，请修正后再保存');
      if (first !== step) setStep(first);
      focusFirstError(errs);
      return;
    }
    setBusy(submit ? 'submit' : 'draft');
    try {
      await onSave(collectInfo(schema, info), submit);
    } catch (err) {
      const k = err instanceof ApiError && err.data && typeof err.data === 'object' ? (err.data as { field?: unknown }).field : undefined;
      if (typeof k === 'string' && byKey.has(k)) {
        const e = { [k]: err instanceof ApiError ? err.msg : '请检查' };
        setErrors(e);
        const at = steps.findIndex((s) => s.fields.some((f) => f.key === k));
        if (at >= 0 && at !== step) setStep(at);
        focusFirstError(e);
      }
    } finally {
      setBusy(null);
    }
  };

  const onSubmit = (e: FormEvent) => {
    e.preventDefault();
    if (last) void save(true);
    else next();
  };

  if (!cur) return <Alert tone="warning">该渠道没有可填写的表单。</Alert>;

  const fields = cur.fields.filter((f) => fieldVisible(f, info, byKey));
  return (
    <form className="gp-af" onSubmit={onSubmit} noValidate>
      {steps.length > 1 && (
        <ol className="gp-af-stepbar" aria-label="填写步骤">
          {steps.map((s, i) => {
            const state = i === step ? 'current' : i < step || i <= reached ? 'done' : 'todo';
            const can = i !== step && i <= reached;
            return (
              <li key={i} className={cx('gp-af-stepbar-item', `is-${state}`)} aria-current={i === step ? 'step' : undefined}>
                <button type="button" disabled={!can} onClick={() => can && goto(i)}>
                  <span className="gp-af-stepbar-dot" aria-hidden="true">
                    {state === 'done' ? <Icon name="check" size={12} /> : i + 1}
                  </span>
                  <span className="gp-af-stepbar-name">{s.title}</span>
                </button>
              </li>
            );
          })}
        </ol>
      )}
      {header}
      <div className="gp-af-body">
        {steps.length > 1 && <h3 className="gp-af-step-title">{cur.title}</h3>}
        {cur.note && <Alert tone="info">{cur.note}</Alert>}
        <div className="gp-af-grid">
          {fields.map((f) => (
            <FieldRow
              key={f.key}
              field={f}
              value={info[f.key]}
              error={errors[f.key]}
              masked={untouchedMask(f, info[f.key])}
              info={info}
              channelId={channelId}
              merchantId={merchantId}
              disabled={disabled || busy !== null}
              onChange={(v) => set(f.key, v)}
            />
          ))}
        </div>
      </div>
      <div className="gp-af-actions">
        {extraActions}
        <span className="gp-af-actions-gap" />
        {step > 0 && (
          <Button icon="chevron-left" onClick={() => goto(step - 1)} disabled={busy !== null}>
            上一步
          </Button>
        )}
        {allowDraft && (
          <Button onClick={() => void save(false)} loading={busy === 'draft'} disabled={disabled || busy === 'submit'}>
            {draftText}
          </Button>
        )}
        {last ? (
          <Button type="submit" variant="primary" loading={busy === 'submit'} disabled={disabled || busy === 'draft'}>
            {submitText}
          </Button>
        ) : (
          <Button type="submit" variant="primary" iconRight="chevron-right" disabled={busy !== null}>
            下一步
          </Button>
        )}
      </div>
    </form>
  );
}

interface FieldRowProps {
  field: ApplyField;
  value: unknown;
  error?: string;
  /** 敏感字段仍是后端给的掩码 */
  masked: boolean;
  info: ApplyInfo;
  channelId: number;
  merchantId?: number;
  disabled?: boolean;
  onChange: (v: unknown) => void;
}

function FieldRow({ field: f, value, error, masked, info, channelId, merchantId, disabled, onChange }: FieldRowProps) {
  if (f.type === 'title') {
    return (
      <h4 className="gp-af-title" data-af-key={f.key}>
        {f.label}
      </h4>
    );
  }
  if (f.type === 'tips') {
    return (
      <div className="gp-af-span" data-af-key={f.key}>
        <Alert tone="info">{f.label}</Alert>
      </div>
    );
  }
  const off = disabled || f.readonly === true;
  const str = typeof value === 'string' ? value : value === undefined || value === null ? '' : String(value);
  const help = masked ? '已隐藏显示；不修改请保持原样，如需修改请清空后重新填写' : f.note;
  let control: ReactNode;
  switch (f.type) {
    case 'textarea':
      control = <Textarea value={str} rows={3} maxLength={f.max_len || undefined} placeholder={f.placeholder} disabled={off} onValueChange={onChange} onFocus={masked ? (e) => e.currentTarget.select() : undefined} />;
      break;
    case 'number':
      control = <Input value={str} inputMode="decimal" maxLength={f.max_len || undefined} placeholder={f.placeholder} disabled={off} onValueChange={(v) => onChange(v.replace(/[^\d.-]/g, ''))} />;
      break;
    case 'date':
      control = <Input type="date" value={str} disabled={off} onValueChange={onChange} />;
      break;
    case 'select':
      control = <Select value={str || undefined} options={(f.options ?? []).map((o) => ({ value: o.value, label: o.label }))} placeholder={f.placeholder || `请选择${f.label}`} disabled={off} onChange={onChange} />;
      break;
    case 'radio':
      control = <RadioGroup aria-label={f.label} value={str || undefined} options={f.options ?? []} disabled={off} onChange={onChange} />;
      break;
    case 'checkbox':
      control = <CheckboxGroup label={f.label} options={f.options ?? []} value={Array.isArray(value) ? (value as string[]) : []} disabled={off} onChange={onChange} />;
      break;
    case 'image':
    case 'images':
    case 'file':
      control = <UploadField type={f.type} label={f.label} value={value as string | string[] | undefined} onChange={onChange} channelId={channelId} merchantId={merchantId} maxCount={f.max_count} disabled={off} />;
      break;
    case 'bank': {
      const at = f.account_type_field ? info[f.account_type_field] : undefined;
      const atStr = typeof at === 'string' ? at : '';
      const blocked = Boolean(f.account_type_field) && !atStr;
      control = (
        <RemoteSelect
          path="/applyments/banks"
          params={{ apply_channel_id: channelId, account_type: atStr || undefined }}
          value={value as ApplyBankValue | undefined}
          onChange={onChange}
          label={f.label}
          placeholder={f.placeholder || `请选择${f.label}`}
          disabled={off || blocked}
          blockedText={blocked ? '请先选择账户类型' : undefined}
        />
      );
      break;
    }
    case 'branch': {
      const bank = f.bank_field ? (info[f.bank_field] as ApplyBankValue | undefined) : undefined;
      const region = f.region_field ? (info[f.region_field] as ApplyRegionValue | undefined) : undefined;
      const city = region?.codes?.length ? region.codes[region.codes.length - 1] : '';
      const blocked = (Boolean(f.bank_field) && !bank?.value) || (Boolean(f.region_field) && !city);
      control = (
        <RemoteSelect
          path="/applyments/branches"
          params={{ apply_channel_id: channelId, bank: bank?.value, city: city || undefined }}
          value={value as ApplyBankValue | undefined}
          onChange={onChange}
          label={f.label}
          placeholder={f.placeholder || `请选择${f.label}`}
          disabled={off || blocked}
          blockedText={blocked ? '请先选择开户银行与所在城市' : undefined}
        />
      );
      break;
    }
    case 'region':
      control = <RegionField channelId={channelId} levels={f.levels} value={value as ApplyRegionValue | undefined} onChange={onChange} disabled={off} />;
      break;
    case 'idcard_valid_period':
      control = <PeriodField label={f.label} value={value as ApplyPeriodValue | undefined} onChange={onChange} disabled={off} />;
      break;
    default:
      control = <Input value={str} maxLength={f.max_len || undefined} placeholder={f.placeholder} disabled={off} autoComplete="off" onValueChange={onChange} onFocus={masked ? (e) => e.currentTarget.select() : undefined} />;
  }
  return (
    <div className={cx(SPAN_ALL.has(f.type) && 'gp-af-span')} data-af-key={f.key}>
      <FormField label={f.label} required={f.required} error={error} help={help}>
        {control}
      </FormField>
    </div>
  );
}
