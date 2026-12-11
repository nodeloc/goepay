import { createContext, useContext, useId, type CSSProperties, type ReactNode } from 'react';
import { cx } from '../cx';

interface FieldCtx {
  id: string;
  describedBy?: string;
  invalid: boolean;
  required: boolean;
}

const Ctx = createContext<FieldCtx | null>(null);

/** 控件内部使用：取得所属 FormField 注入的 id / aria 属性。 */
export function useFieldControl(own?: { id?: string; 'aria-describedby'?: string; 'aria-invalid'?: boolean | 'true' | 'false' | 'grammar' | 'spelling' }) {
  const ctx = useContext(Ctx);
  const invalid = own?.['aria-invalid'] ?? (ctx?.invalid || undefined);
  return {
    id: own?.id ?? ctx?.id,
    'aria-describedby': own?.['aria-describedby'] ?? ctx?.describedBy,
    'aria-invalid': invalid,
    'aria-required': ctx?.required || undefined,
    invalid: invalid === true || invalid === 'true',
  };
}

export interface FormFieldProps {
  label?: ReactNode;
  /** 标签前显示红色 * */
  required?: boolean;
  /** 错误文案；存在时控件进入错误态并被读屏朗读 */
  error?: ReactNode;
  /** 辅助说明（错误存在时被错误替代） */
  help?: ReactNode;
  /** stack：标签在上（表单页）；inline：标签在左（筛选栏） */
  layout?: 'stack' | 'inline';
  /** 指定控件 id；默认自动生成并注入到 Input / Select / Textarea 等基座控件 */
  htmlFor?: string;
  className?: string;
  style?: CSSProperties;
  children: ReactNode;
}

/**
 * 表单项：标签 + 控件 + 错误/提示。
 * 内部的基座控件（Input、Textarea、Select、DateRangePicker…）会自动拿到 id、aria-describedby、aria-invalid。
 */
export function FormField({ label, required = false, error, help, layout = 'stack', htmlFor, className, style, children }: FormFieldProps) {
  const auto = useId();
  const id = htmlFor ?? `f${auto}`;
  const msgId = `${id}-msg`;
  const hasMsg = Boolean(error || help);
  const stack = layout === 'stack';
  const msg = hasMsg && (
    <span id={msgId} className={cx('pa-help', error ? 'pa-help--error' : undefined)} role={error ? 'alert' : undefined}>
      {error || help}
    </span>
  );
  return (
    <Ctx.Provider value={{ id, describedBy: hasMsg ? msgId : undefined, invalid: Boolean(error), required }}>
      <div className={cx('pa-field', stack && 'pa-field--stack', className)} style={style}>
        {label != null && (
          <label className={cx('pa-label', required && 'pa-label--req')} htmlFor={id}>
            {label}
          </label>
        )}
        {stack ? (
          <>
            {children}
            {msg}
          </>
        ) : hasMsg ? (
          <div style={{ flex: 1, minWidth: 0, display: 'flex', flexDirection: 'column', gap: 4 }}>
            <div style={{ display: 'flex' }}>{children}</div>
            {msg}
          </div>
        ) : (
          children
        )}
      </div>
    </Ctx.Provider>
  );
}
