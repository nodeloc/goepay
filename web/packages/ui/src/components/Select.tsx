import { useEffect, useId, useRef, useState, type CSSProperties, type KeyboardEvent, type ReactNode } from 'react';
import { cx } from '../cx';
import { Icon } from '../icons/Icon';
import { useFieldControl } from './Field';
import { Popover } from './Popover';
import { M } from '../locale';

export interface SelectOption<V extends string | number = string> {
  value: V;
  label: ReactNode;
  disabled?: boolean;
}

export interface SelectProps<V extends string | number = string> {
  options: SelectOption<V>[];
  /** 当前值；`undefined` / `null` / 不在选项里时显示 placeholder */
  value: V | null | undefined;
  onChange: (value: V) => void;
  placeholder?: string;
  disabled?: boolean;
  invalid?: boolean;
  id?: string;
  name?: string;
  'aria-label'?: string;
  'aria-describedby'?: string;
  /** 宽度由内容/`style.width` 决定，而不是撑满（表格内、分页器内用） */
  inline?: boolean;
  className?: string;
  style?: CSSProperties;
}

/**
 * 下拉单选（设计系统 .pa-select + .pa-menu）。
 * 键盘：↑↓ 移动、Home/End、Enter/空格 选中、Esc 关闭；下拉层渲染在 body，不会被表格或弹窗裁剪。
 * 「全部」这类空选项请显式放进 options（value 用空字符串）。
 */
export function Select<V extends string | number = string>({ options, value, onChange, placeholder = M.common.selectPlaceholder, disabled, invalid, inline, className, style, name, ...rest }: SelectProps<V>) {
  const field = useFieldControl(rest);
  const bad = invalid ?? field.invalid;
  const auto = useId();
  const listId = `sl${auto}`;
  const btnRef = useRef<HTMLButtonElement>(null);
  const [open, setOpen] = useState(false);
  const [active, setActive] = useState(-1);
  const selectedIndex = options.findIndex((o) => o.value === value);
  const selected = selectedIndex >= 0 ? options[selectedIndex] : undefined;

  const firstEnabled = (from: number, step: 1 | -1): number => {
    for (let i = from; i >= 0 && i < options.length; i += step) if (!options[i].disabled) return i;
    return -1;
  };

  const show = () => {
    if (disabled) return;
    setActive(selectedIndex >= 0 ? selectedIndex : firstEnabled(0, 1));
    setOpen(true);
  };
  const hide = () => setOpen(false);
  const pick = (i: number) => {
    const o = options[i];
    if (!o || o.disabled) return;
    hide();
    if (o.value !== value) onChange(o.value);
  };

  useEffect(() => {
    if (open && active >= 0) document.getElementById(`${listId}-${active}`)?.scrollIntoView({ block: 'nearest' });
  }, [open, active, listId]);

  const onKeyDown = (e: KeyboardEvent<HTMLButtonElement>) => {
    if (!open) {
      if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
        e.preventDefault();
        show();
      }
      return;
    }
    switch (e.key) {
      case 'ArrowDown': {
        e.preventDefault();
        const n = firstEnabled(active + 1, 1);
        if (n >= 0) setActive(n);
        break;
      }
      case 'ArrowUp': {
        e.preventDefault();
        const n = firstEnabled(active - 1, -1);
        if (n >= 0) setActive(n);
        break;
      }
      case 'Home':
        e.preventDefault();
        setActive(firstEnabled(0, 1));
        break;
      case 'End':
        e.preventDefault();
        setActive(firstEnabled(options.length - 1, -1));
        break;
      case 'Enter':
      case ' ':
        e.preventDefault();
        pick(active);
        break;
      case 'Tab':
        hide();
        break;
    }
  };

  return (
    <div className={cx('pa-select', inline && 'pa-select--inline', className)} style={style}>
      <button
        ref={btnRef}
        type="button"
        id={field.id}
        className="pa-select-trigger"
        role="combobox"
        aria-haspopup="listbox"
        aria-expanded={open}
        aria-controls={open ? listId : undefined}
        aria-activedescendant={open && active >= 0 ? `${listId}-${active}` : undefined}
        aria-label={rest['aria-label']}
        aria-describedby={field['aria-describedby']}
        aria-invalid={bad || undefined}
        aria-required={field['aria-required']}
        disabled={disabled}
        onClick={() => (open ? hide() : show())}
        onKeyDown={onKeyDown}
      >
        <span className={cx('gp-select-value', !selected && 'gp-select-value--placeholder')}>{selected ? selected.label : placeholder}</span>
        <Icon name="chevron-down" />
      </button>
      {name && <input type="hidden" name={name} value={selected ? String(selected.value) : ''} />}
      <Popover open={open} onClose={hide} anchorRef={btnRef} matchWidth autoFocus={false}>
        <div className="pa-menu" role="listbox" id={listId} aria-label={rest['aria-label']}>
          {options.map((o, i) => (
            <div
              key={String(o.value)}
              id={`${listId}-${i}`}
              role="option"
              aria-selected={i === selectedIndex}
              aria-disabled={o.disabled || undefined}
              className={cx('pa-menu-item', i === active && 'is-active')}
              onPointerEnter={() => !o.disabled && setActive(i)}
              onPointerDown={(e) => e.preventDefault()}
              onClick={() => pick(i)}
            >
              <span className="gp-select-value">{o.label}</span>
              {i === selectedIndex && <Icon name="check" className="pa-option-check" />}
            </div>
          ))}
          {options.length === 0 && <div className="pa-menu-label">{M.common.noOptions}</div>}
        </div>
      </Popover>
    </div>
  );
}
