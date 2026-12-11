import { Alert, Button, Checkbox, FormField, Input, Modal, PasswordInput, RadioGroup, Select, Switch, Textarea, errorMessage, type ButtonVariant } from '@goepay/ui';
import { useEffect, useRef, useState, useSyncExternalStore, type FormEvent, type ReactNode } from 'react';

/**
 * 命令式表单弹窗：一次性的小表单（驳回原因、调整余额、确认密码…）不必每处都写状态。
 *
 * ```ts
 * const ok = await formDialog({
 *   title: '驳回结算', tone: 'danger', submitText: '驳回',
 *   fields: [{ name: 'reason', label: '驳回原因', type: 'textarea', required: true, maxLength: 200 }],
 *   onSubmit: (v) => api.post(`/settlements/${id}/reject`, { reason: v.reason }),
 * });
 * ```
 * `onSubmit` 抛错时弹窗保持打开，并把后端 `msg` 显示在表单底部；成功后关闭并 resolve 返回值。
 * 取消时 resolve `undefined`。需要在应用里挂一次 `<FormDialogHost />`（App.tsx 已挂）。
 */

export type FieldValue = string | boolean;
export type FormValues = Record<string, FieldValue>;

export interface DialogField {
  name: string;
  label: ReactNode;
  type?: 'text' | 'textarea' | 'password' | 'number' | 'money' | 'select' | 'radio' | 'checkbox' | 'switch';
  required?: boolean;
  placeholder?: string;
  help?: ReactNode;
  /** 默认值 */
  value?: FieldValue;
  options?: { value: string; label: ReactNode }[];
  maxLength?: number;
  /** 输入框后缀（如 `%`、`天`） */
  suffix?: string;
  autoComplete?: string;
  /** 等宽（textarea） */
  mono?: boolean;
  rows?: number;
  /** 按当前表单值决定是否显示 */
  visible?: (v: FormValues) => boolean;
  /** 自定义校验：返回错误文案 */
  validate?: (value: FieldValue, all: FormValues) => string | undefined;
}

export interface FormDialogOptions<R> {
  title: ReactNode;
  /** 表单上方的说明 */
  description?: ReactNode;
  fields: DialogField[];
  submitText?: string;
  cancelText?: string;
  tone?: Extract<ButtonVariant, 'primary' | 'danger' | 'success'>;
  width?: number;
  onSubmit: (values: FormValues) => Promise<R>;
}

interface Pending {
  id: number;
  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  opts: FormDialogOptions<any>;
  resolve: (r: unknown) => void;
}

let pending: Pending[] = [];
let seq = 0;
const subs = new Set<() => void>();
const emit = () => subs.forEach((s) => s());
const subscribe = (cb: () => void) => {
  subs.add(cb);
  return () => subs.delete(cb);
};

export function formDialog<R>(opts: FormDialogOptions<R>): Promise<R | undefined> {
  return new Promise((resolve) => {
    pending = [...pending, { id: ++seq, opts, resolve: resolve as (r: unknown) => void }];
    emit();
  });
}

function settle(id: number, r: unknown) {
  const p = pending.find((x) => x.id === id);
  if (!p) return;
  pending = pending.filter((x) => x.id !== id);
  p.resolve(r);
  emit();
}

/** 渲染命令式表单弹窗；应用根部挂一次。 */
export function FormDialogHost() {
  const list = useSyncExternalStore(subscribe, () => pending, () => pending);
  return (
    <>
      {list.map((p) => (
        <FormDialogView key={p.id} opts={p.opts} onDone={(r) => settle(p.id, r)} />
      ))}
    </>
  );
}

const MONEY = /^\d+(\.\d{1,2})?$/;

function initial(fields: DialogField[]): FormValues {
  const v: FormValues = {};
  for (const f of fields) v[f.name] = f.value ?? (f.type === 'checkbox' || f.type === 'switch' ? false : '');
  return v;
}

function FormDialogView({ opts, onDone }: { opts: FormDialogOptions<unknown>; onDone: (r: unknown) => void }) {
  const [values, setValues] = useState<FormValues>(() => initial(opts.fields));
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const errRef = useRef<HTMLDivElement>(null);
  // 长表单里后端错误显示在底部：出现时滚到可见处
  useEffect(() => {
    if (error) errRef.current?.scrollIntoView({ block: 'nearest' });
  }, [error]);
  const formId = `fd-${opts.fields.map((f) => f.name).join('-')}`;
  const shown = opts.fields.filter((f) => !f.visible || f.visible(values));
  const set = (name: string, v: FieldValue) => setValues((s) => ({ ...s, [name]: v }));

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (busy) return;
    const errs: Record<string, string> = {};
    for (const f of shown) {
      const v = values[f.name];
      const s = typeof v === 'string' ? v.trim() : v;
      if (f.required && (s === '' || s === false) && f.type !== 'switch') errs[f.name] = `请填写${typeof f.label === 'string' ? f.label : ''}`;
      else if (f.type === 'money' && typeof s === 'string' && s !== '' && !MONEY.test(s)) errs[f.name] = '请输入正确的金额（最多两位小数）';
      else if (f.type === 'number' && typeof s === 'string' && s !== '' && !/^-?\d+$/.test(s)) errs[f.name] = '请输入整数';
      else {
        const m = f.validate?.(v, values);
        if (m) errs[f.name] = m;
      }
    }
    setErrors(errs);
    if (Object.keys(errs).length) return;
    const out: FormValues = {};
    for (const f of shown) {
      const v = values[f.name];
      out[f.name] = typeof v === 'string' && f.type !== 'password' ? v.trim() : v;
    }
    setBusy(true);
    setError(null);
    try {
      const r = await opts.onSubmit(out);
      onDone(r);
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Modal
      open
      title={opts.title}
      width={opts.width ?? 460}
      busy={busy}
      closeOnScrim={false}
      onClose={() => onDone(undefined)}
      footer={
        <>
          <Button onClick={() => onDone(undefined)} disabled={busy}>
            {opts.cancelText ?? '取消'}
          </Button>
          <Button type="submit" form={formId} variant={opts.tone ?? 'primary'} loading={busy}>
            {opts.submitText ?? '确定'}
          </Button>
        </>
      }
    >
      <form id={formId} className="ad-form" onSubmit={submit} noValidate>
        {opts.description != null && (typeof opts.description === 'string' ? <p className="ad-hint" style={{ fontSize: 13 }}>{opts.description}</p> : opts.description)}
        {shown.map((f, i) => (
          <DialogFieldView key={f.name} field={f} value={values[f.name]} error={errors[f.name]} autoFocus={i === 0} onChange={(v) => set(f.name, v)} />
        ))}
        {error && (
          <div ref={errRef}>
            <Alert tone="danger">{error}</Alert>
          </div>
        )}
      </form>
    </Modal>
  );
}

function DialogFieldView({ field: f, value, error, autoFocus, onChange }: { field: DialogField; value: FieldValue; error?: string; autoFocus: boolean; onChange: (v: FieldValue) => void }) {
  const s = typeof value === 'string' ? value : '';
  if (f.type === 'checkbox') {
    return (
      <div>
        <Checkbox label={f.label} checked={value === true} onCheckedChange={onChange} />
        {f.help != null && <p className="ad-hint" style={{ marginTop: 4 }}>{f.help}</p>}
      </div>
    );
  }
  if (f.type === 'switch') {
    return (
      <div>
        <Switch label={f.label} checked={value === true} onCheckedChange={onChange} />
        {f.help != null && <p className="ad-hint" style={{ marginTop: 4 }}>{f.help}</p>}
      </div>
    );
  }
  let control: ReactNode;
  switch (f.type) {
    case 'textarea':
      control = <Textarea value={s} rows={f.rows ?? 3} mono={f.mono} maxLength={f.maxLength} placeholder={f.placeholder} autoFocus={autoFocus} onValueChange={onChange} data-autofocus={autoFocus || undefined} />;
      break;
    case 'password':
      control = <PasswordInput value={s} placeholder={f.placeholder} autoComplete={f.autoComplete ?? 'current-password'} maxLength={f.maxLength} autoFocus={autoFocus} onValueChange={onChange} data-autofocus={autoFocus || undefined} />;
      break;
    case 'select':
      control = <Select value={s} options={f.options ?? []} placeholder={f.placeholder} onChange={onChange} />;
      break;
    case 'radio':
      control = <RadioGroup value={s} options={f.options ?? []} onChange={onChange} aria-label={typeof f.label === 'string' ? f.label : undefined} />;
      break;
    case 'money':
      control = <Input value={s} prefix="¥" inputMode="decimal" placeholder={f.placeholder ?? '0.00'} autoFocus={autoFocus} onValueChange={(v) => onChange(v.replace(/[^\d.]/g, ''))} data-autofocus={autoFocus || undefined} />;
      break;
    case 'number':
      control = <Input value={s} inputMode="numeric" suffix={f.suffix} placeholder={f.placeholder} autoFocus={autoFocus} onValueChange={(v) => onChange(v.replace(/[^\d-]/g, ''))} data-autofocus={autoFocus || undefined} />;
      break;
    default:
      control = <Input value={s} suffix={f.suffix} placeholder={f.placeholder} maxLength={f.maxLength} autoComplete={f.autoComplete ?? 'off'} autoFocus={autoFocus} onValueChange={onChange} data-autofocus={autoFocus || undefined} />;
  }
  return (
    <FormField label={f.label} required={f.required} error={error} help={f.help}>
      {control}
    </FormField>
  );
}
