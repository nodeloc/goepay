import { useRef, useState, type KeyboardEvent, type ReactNode, type Ref } from 'react';
import { Link } from 'react-router';
import { cx } from '../cx';
import { focusableIn } from '../hooks/overlay';
import { Icon, type IconName } from '../icons/Icon';
import { IconButton } from './Button';
import { Popover } from './Popover';
import { M } from '../locale';

export type MenuEntry =
  | {
      type?: 'item';
      key: string;
      label: ReactNode;
      icon?: IconName;
      /** 破坏性操作（红色） */
      danger?: boolean;
      disabled?: boolean;
      /** 右侧勾选标记（单选菜单） */
      checked?: boolean;
      onSelect?: () => void;
      /** 站内跳转（与 onSelect 可并用） */
      to?: string;
    }
  | { type: 'separator'; key?: string }
  | { type: 'label'; key?: string; label: ReactNode };

/** 传给触发器的属性：原样展开到按钮上即可。 */
export interface DropdownTriggerProps {
  ref: Ref<HTMLButtonElement>;
  'aria-haspopup': 'menu';
  'aria-expanded': boolean;
  onClick: () => void;
  onKeyDown: (e: KeyboardEvent) => void;
}

export interface DropdownProps {
  items: MenuEntry[];
  /** 渲染触发按钮：`trigger={(p) => <Button {...p} iconRight="chevron-down">批量操作</Button>}` */
  trigger: (props: DropdownTriggerProps) => ReactNode;
  /** 菜单与触发器的对齐边 */
  align?: 'start' | 'end';
  /** 菜单的无障碍名称 */
  'aria-label'?: string;
  menuClassName?: string;
}

/** 下拉菜单（.pa-menu）。键盘：↑↓/Home/End 移动，Enter 选择，Esc 关闭并把焦点还给触发器。 */
export function Dropdown({ items, trigger, align = 'start', menuClassName, ...aria }: DropdownProps) {
  const [open, setOpen] = useState(false);
  const btnRef = useRef<HTMLButtonElement>(null);
  const menuRef = useRef<HTMLDivElement>(null);
  const close = () => setOpen(false);

  const move = (dir: 1 | -1 | 'first' | 'last') => {
    const menu = menuRef.current;
    if (!menu) return;
    const els = focusableIn(menu);
    if (els.length === 0) return;
    const i = els.indexOf(document.activeElement as HTMLElement);
    const next = dir === 'first' ? 0 : dir === 'last' ? els.length - 1 : (i + dir + els.length) % els.length;
    els[next].focus();
  };

  const onMenuKey = (e: KeyboardEvent) => {
    if (e.key === 'ArrowDown') {
      e.preventDefault();
      move(1);
    } else if (e.key === 'ArrowUp') {
      e.preventDefault();
      move(-1);
    } else if (e.key === 'Home') {
      e.preventDefault();
      move('first');
    } else if (e.key === 'End') {
      e.preventDefault();
      move('last');
    } else if (e.key === 'Tab') {
      close();
    }
  };

  return (
    <>
      {trigger({
        ref: btnRef,
        'aria-haspopup': 'menu',
        'aria-expanded': open,
        onClick: () => setOpen((o) => !o),
        onKeyDown: (e) => {
          if (e.key === 'ArrowDown' && !open) {
            e.preventDefault();
            setOpen(true);
          }
        },
      })}
      <Popover open={open} onClose={close} anchorRef={btnRef} align={align}>
        <div ref={menuRef} className={cx('pa-menu', menuClassName)} role="menu" onKeyDown={onMenuKey} {...aria}>
          {items.map((it, i) => {
            if (it.type === 'separator') return <div key={it.key ?? `sep-${i}`} className="pa-menu-sep" role="separator" />;
            if (it.type === 'label')
              return (
                <div key={it.key ?? `label-${i}`} className="pa-menu-label">
                  {it.label}
                </div>
              );
            const cls = cx('pa-menu-item', it.danger && 'pa-menu-item--danger');
            const body = (
              <>
                {it.icon && <Icon name={it.icon} />}
                {it.label}
                {it.checked && <Icon name="check" className="pa-option-check" />}
              </>
            );
            const select = () => {
              close();
              it.onSelect?.();
            };
            return it.to && !it.disabled ? (
              <Link key={it.key} to={it.to} role="menuitem" className={cls} onClick={select}>
                {body}
              </Link>
            ) : (
              <button key={it.key} type="button" role="menuitem" className={cls} disabled={it.disabled} onClick={select}>
                {body}
              </button>
            );
          })}
        </div>
      </Popover>
    </>
  );
}

export interface RowActionsProps {
  items: MenuEntry[];
  /** 按钮的无障碍名称 */
  label?: string;
}

/** 表格行「更多操作」：⋯ 按钮 + 下拉菜单。 */
export function RowActions({ items, label = M.common.more }: RowActionsProps) {
  return <Dropdown items={items} align="end" aria-label={label} trigger={(p) => <IconButton {...p} icon="more" variant="more" label={label} />} />;
}
