import { useState, type InputHTMLAttributes, type ReactNode, type Ref, type TextareaHTMLAttributes, type CSSProperties } from 'react';
import { cx } from '../cx';
import { Icon, type IconName } from '../icons/Icon';
import { useFieldControl } from './Field';
import { M } from '../locale';

export interface InputProps extends Omit<InputHTMLAttributes<HTMLInputElement>, 'size' | 'prefix'> {
  /** 左侧图标 */
  icon?: IconName;
  /** 左侧附加文字（如 `https://`、`¥`） */
  prefix?: ReactNode;
  /** 右侧附加内容（如 `%`、`分钟`，或一个按钮） */
  suffix?: ReactNode;
  /** md = 32px；lg = 40px（登录页） */
  size?: 'md' | 'lg';
  /** 错误态（在 FormField 里有 error 时自动为 true） */
  invalid?: boolean;
  /** 便捷回调：直接拿到字符串值 */
  onValueChange?: (value: string) => void;
  /** 外层 `.pa-input` 的 className / style（宽度等布局写这里） */
  wrapClassName?: string;
  wrapStyle?: CSSProperties;
  ref?: Ref<HTMLInputElement>;
}

const addon = (node: ReactNode) => (typeof node === 'string' || typeof node === 'number' ? <span className="pa-addon">{node}</span> : node);

/** 单行输入框。`className` / 其余属性落在原生 `<input>` 上。 */
export function Input({ icon, prefix, suffix, size = 'md', invalid, onValueChange, onChange, wrapClassName, wrapStyle, disabled, ...rest }: InputProps) {
  const field = useFieldControl(rest);
  const bad = invalid ?? field.invalid;
  return (
    <span className={cx('pa-input', size === 'lg' && 'pa-input--lg', bad && 'pa-input--error', disabled && 'pa-input--disabled', wrapClassName)} style={wrapStyle}>
      {icon && <Icon name={icon} />}
      {prefix != null && addon(prefix)}
      <input
        {...rest}
        id={field.id}
        aria-describedby={field['aria-describedby']}
        aria-invalid={bad || undefined}
        aria-required={field['aria-required']}
        disabled={disabled}
        onChange={(e) => {
          onChange?.(e);
          onValueChange?.(e.target.value);
        }}
      />
      {suffix != null && addon(suffix)}
    </span>
  );
}

export type PasswordInputProps = Omit<InputProps, 'type' | 'suffix'>;

/** 密码输入：右侧带「显示/隐藏」切换。 */
export function PasswordInput(props: PasswordInputProps) {
  const [show, setShow] = useState(false);
  return (
    <Input
      {...props}
      type={show ? 'text' : 'password'}
      suffix={
        <button type="button" className="gp-input-btn" aria-label={show ? M.common.hidePassword : M.common.showPassword} aria-pressed={show} onClick={() => setShow((s) => !s)}>
          <Icon name={show ? 'eye-off' : 'eye'} />
        </button>
      }
    />
  );
}

export interface SearchInputProps extends Omit<InputProps, 'icon' | 'type' | 'suffix'> {
  /** 回车时触发 */
  onSearch?: (value: string) => void;
}

/** 搜索框：左侧放大镜，回车触发 `onSearch`，有内容时可一键清空。 */
export function SearchInput({ onSearch, onKeyDown, value, onValueChange, ...rest }: SearchInputProps) {
  const controlled = typeof value === 'string';
  return (
    <Input
      {...rest}
      value={value}
      onValueChange={onValueChange}
      type="search"
      icon="search"
      enterKeyHint="search"
      suffix={
        controlled && value !== '' && onValueChange ? (
          <button
            type="button"
            className="gp-input-btn"
            aria-label={M.common.clear}
            onClick={() => {
              onValueChange('');
              onSearch?.('');
            }}
          >
            <Icon name="close" size={12} />
          </button>
        ) : undefined
      }
      onKeyDown={(e) => {
        onKeyDown?.(e);
        if (e.key === 'Enter' && onSearch && !e.nativeEvent.isComposing) {
          e.preventDefault();
          onSearch(e.currentTarget.value);
        }
      }}
    />
  );
}

export interface TextareaProps extends TextareaHTMLAttributes<HTMLTextAreaElement> {
  invalid?: boolean;
  /** 等宽字体（密钥、IP 白名单等） */
  mono?: boolean;
  onValueChange?: (value: string) => void;
  ref?: Ref<HTMLTextAreaElement>;
}

/** 多行输入。 */
export function Textarea({ invalid, mono, onValueChange, onChange, className, rows = 3, ...rest }: TextareaProps) {
  const field = useFieldControl(rest);
  const bad = invalid ?? field.invalid;
  return (
    <textarea
      rows={rows}
      {...rest}
      id={field.id}
      aria-describedby={field['aria-describedby']}
      aria-invalid={bad || undefined}
      aria-required={field['aria-required']}
      className={cx('gp-textarea', mono && 'pa-mono', className)}
      onChange={(e) => {
        onChange?.(e);
        onValueChange?.(e.target.value);
      }}
    />
  );
}
