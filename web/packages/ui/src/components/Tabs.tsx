import { useRef, type KeyboardEvent, type ReactNode } from 'react';
import { cx } from '../cx';

export interface TabItem<K extends string = string> {
  key: K;
  label: ReactNode;
  /** 标签后的计数 */
  count?: number | string;
  disabled?: boolean;
}

export interface TabsProps<K extends string = string> {
  items: TabItem<K>[];
  value: K;
  onChange: (key: K) => void;
  /** line：下划线页签（详情页分区）；vertical：纵向导航（设置页左侧分类，用 .pa-nav-item） */
  variant?: 'line' | 'vertical';
  /** 无障碍名称 */
  'aria-label': string;
  /** 用于关联 TabPanel：tab 的 id 为 `${idBase}-tab-${key}`，面板为 `${idBase}-panel-${key}` */
  idBase?: string;
  className?: string;
}

/** 页签（role=tablist）。键盘：←→（纵向为 ↑↓）切换，Home/End 跳到首尾。内容区用 `<TabPanel>` 或自行条件渲染。 */
export function Tabs<K extends string = string>({ items, value, onChange, variant = 'line', idBase, className, ...aria }: TabsProps<K>) {
  const ref = useRef<HTMLDivElement>(null);
  const vertical = variant === 'vertical';
  const onKeyDown = (e: KeyboardEvent) => {
    const enabled = items.filter((t) => !t.disabled);
    const i = enabled.findIndex((t) => t.key === value);
    const prev = vertical ? 'ArrowUp' : 'ArrowLeft';
    const next = vertical ? 'ArrowDown' : 'ArrowRight';
    let n = -1;
    if (e.key === next) n = (i + 1) % enabled.length;
    else if (e.key === prev) n = (i - 1 + enabled.length) % enabled.length;
    else if (e.key === 'Home') n = 0;
    else if (e.key === 'End') n = enabled.length - 1;
    if (n < 0 || !enabled[n]) return;
    e.preventDefault();
    onChange(enabled[n].key);
    requestAnimationFrame(() => ref.current?.querySelector<HTMLElement>('[aria-selected="true"]')?.focus());
  };
  return (
    <div ref={ref} role="tablist" aria-orientation={vertical ? 'vertical' : 'horizontal'} className={cx('gp-tabs', vertical && 'gp-tabs--vertical', className)} onKeyDown={onKeyDown} {...aria}>
      {items.map((t) => {
        const selected = t.key === value;
        return (
          <button
            key={t.key}
            type="button"
            role="tab"
            id={idBase ? `${idBase}-tab-${t.key}` : undefined}
            aria-controls={idBase ? `${idBase}-panel-${t.key}` : undefined}
            aria-selected={selected}
            aria-current={vertical && selected ? 'page' : undefined}
            tabIndex={selected ? 0 : -1}
            disabled={t.disabled}
            className={vertical ? 'pa-nav-item' : 'gp-tab'}
            onClick={() => !selected && onChange(t.key)}
          >
            {t.label}
            {t.count != null && <span className="gp-tab-count">{t.count}</span>}
          </button>
        );
      })}
    </div>
  );
}

export interface TabPanelProps {
  idBase: string;
  tabKey: string;
  /** 当前选中的 key；不等于 tabKey 时不渲染 */
  value: string;
  children: ReactNode;
  className?: string;
}

/** 与 `<Tabs idBase>` 配套的内容面板。 */
export function TabPanel({ idBase, tabKey, value, children, className }: TabPanelProps) {
  if (tabKey !== value) return null;
  return (
    <div role="tabpanel" id={`${idBase}-panel-${tabKey}`} aria-labelledby={`${idBase}-tab-${tabKey}`} className={className}>
      {children}
    </div>
  );
}
