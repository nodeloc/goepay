import { useEffect, useId, useRef, type InputHTMLAttributes, type ReactNode } from 'react';
import { cx } from '../cx';

type NativeProps = Omit<InputHTMLAttributes<HTMLInputElement>, 'type' | 'children'>;

export interface CheckboxProps extends NativeProps {
  /** 右侧文字；不传时必须提供 `aria-label` */
  label?: ReactNode;
  /** 半选（全选框用） */
  indeterminate?: boolean;
  onCheckedChange?: (checked: boolean) => void;
}

/** 复选框。 */
export function Checkbox({ label, indeterminate = false, onCheckedChange, onChange, className, ...rest }: CheckboxProps) {
  const ref = useRef<HTMLInputElement>(null);
  useEffect(() => {
    if (ref.current) ref.current.indeterminate = indeterminate;
  }, [indeterminate]);
  return (
    <label className={cx('pa-check', label == null && 'pa-check--bare', className)}>
      <input
        ref={ref}
        type="checkbox"
        {...rest}
        onChange={(e) => {
          onChange?.(e);
          onCheckedChange?.(e.target.checked);
        }}
      />
      {label}
    </label>
  );
}

export interface RadioProps extends NativeProps {
  label?: ReactNode;
}

/** 单选框（成组使用请用 RadioGroup）。 */
export function Radio({ label, className, ...rest }: RadioProps) {
  return (
    <label className={cx('pa-radio', className)}>
      <input type="radio" {...rest} />
      {label}
    </label>
  );
}

export interface RadioOption<V extends string | number = string> {
  value: V;
  label: ReactNode;
  disabled?: boolean;
}

export interface RadioGroupProps<V extends string | number = string> {
  options: RadioOption<V>[];
  value: V | undefined;
  onChange: (value: V) => void;
  name?: string;
  disabled?: boolean;
  'aria-label'?: string;
  'aria-labelledby'?: string;
  className?: string;
}

/** 单选组（横向排列，自动换行）。 */
export function RadioGroup<V extends string | number = string>({ options, value, onChange, name, disabled, className, ...aria }: RadioGroupProps<V>) {
  const auto = useId();
  const groupName = name ?? `r${auto}`;
  return (
    <div role="radiogroup" className={cx('gp-radio-group', className)} {...aria}>
      {options.map((o) => (
        <Radio
          key={String(o.value)}
          name={groupName}
          label={o.label}
          checked={o.value === value}
          disabled={disabled || o.disabled}
          onChange={() => onChange(o.value)}
        />
      ))}
    </div>
  );
}

export interface SwitchProps extends NativeProps {
  label?: ReactNode;
  onCheckedChange?: (checked: boolean) => void;
}

/** 开关（`role="switch"`）。不带文字时必须提供 `aria-label`。 */
export function Switch({ label, onCheckedChange, onChange, className, ...rest }: SwitchProps) {
  return (
    <label className={cx('pa-switch', label == null && 'pa-switch--bare', className)}>
      <input
        type="checkbox"
        role="switch"
        {...rest}
        onChange={(e) => {
          onChange?.(e);
          onCheckedChange?.(e.target.checked);
        }}
      />
      {label}
    </label>
  );
}

export interface SegmentedOption<V extends string | number = string> {
  value: V;
  label: ReactNode;
  disabled?: boolean;
}

export interface SegmentedProps<V extends string | number = string> {
  options: SegmentedOption<V>[];
  value: V;
  onChange: (value: V) => void;
  /** 组的无障碍名称，如「时间范围」「状态」 */
  'aria-label': string;
  className?: string;
}

/** 分段选择（设计稿里的时间范围、状态快捷筛选）。 */
export function Segmented<V extends string | number = string>({ options, value, onChange, className, ...aria }: SegmentedProps<V>) {
  return (
    <div className={cx('pa-segmented', className)} role="group" {...aria}>
      {options.map((o) => (
        <button key={String(o.value)} type="button" aria-pressed={o.value === value} disabled={o.disabled} onClick={() => o.value !== value && onChange(o.value)}>
          {o.label}
        </button>
      ))}
    </div>
  );
}
