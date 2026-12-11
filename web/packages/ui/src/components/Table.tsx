import { useState, type CSSProperties, type KeyboardEvent, type ReactNode } from 'react';
import { cx } from '../cx';
import { formatCount } from '../format/money';
import { Icon } from '../icons/Icon';
import { M } from '../locale';
import { Empty, ErrorState, Skeleton } from './Display';
import { Select } from './Select';
import { Checkbox } from './Toggles';

export type RowKey = string | number;

export interface Column<T> {
  /** 列标识（唯一）；同时是排序键 */
  key: string;
  title: ReactNode;
  /** 表头第二行（设计稿的双行表头，如「系统订单号 / 商户订单号」） */
  subTitle?: ReactNode;
  /** 单元格渲染；不提供时取 `row[field ?? key]` */
  render?: (row: T, index: number) => ReactNode;
  field?: keyof T;
  /** right 用于金额/数字列（.pa-c-num） */
  align?: 'left' | 'right' | 'center';
  width?: number | string;
  /** 允许单元格内换行（默认不换行，靠横向滚动） */
  wrap?: boolean;
  /** 等宽字体（单号） */
  mono?: boolean;
  /** 操作列（居中、定宽 56） */
  actions?: boolean;
  sortable?: boolean;
  hidden?: boolean;
  className?: string;
}

export interface SortState {
  key: string;
  order: 'asc' | 'desc';
}

export interface TableSelection<T> {
  selected: RowKey[];
  onChange: (keys: RowKey[]) => void;
  /** 某些行不可选 */
  disabled?: (row: T) => boolean;
}

export interface TableProps<T> {
  columns: Column<T>[];
  rows: T[] | undefined;
  /** 行主键字段名或取值函数 */
  rowKey: (keyof T & string) | ((row: T) => RowKey);
  /** 首次加载：显示骨架行 */
  loading?: boolean;
  /** 已有数据时的刷新/翻页：表体变淡 */
  fetching?: boolean;
  /** 加载失败：显示错误与重试 */
  error?: unknown;
  onRetry?: () => void;
  /** 空状态文案或自定义节点 */
  empty?: ReactNode;
  /** 行选择（表头全选 + 每行复选框） */
  selection?: TableSelection<T>;
  sort?: SortState | null;
  onSortChange?: (sort: SortState | null) => void;
  /** 高亮行（如侧边预览打开的那一行） */
  isRowActive?: (row: T) => boolean;
  /** 限制高度后表头吸顶、表体滚动 */
  maxHeight?: number | string;
  /** 给读屏用的表格说明 */
  caption?: string;
  skeletonRows?: number;
  className?: string;
  style?: CSSProperties;
}

function cellClass<T>(c: Column<T>): string | undefined {
  return cx(c.align === 'right' && 'pa-c-num', c.align === 'center' && 'pa-c-center', c.actions && 'pa-c-act', c.wrap && 'pa-c-wrap', c.className) || undefined;
}

/**
 * 数据表格（.pa-table-wrap > table.pa-table）。内置加载 / 空 / 错误态、行选择、排序表头、横向滚动。
 * 行内操作：加一列 `{ key: 'act', title: '操作', actions: true, render: (r) => <RowActions items={…} /> }`。
 */
export function Table<T>({ columns, rows, rowKey, loading, fetching, error, onRetry, empty, selection, sort, onSortChange, isRowActive, maxHeight, caption, skeletonRows = 6, className, style }: TableProps<T>) {
  const cols = columns.filter((c) => !c.hidden);
  const data = rows ?? [];
  const keyOf = (row: T): RowKey => (typeof rowKey === 'function' ? rowKey(row) : (row[rowKey] as RowKey));
  const span = cols.length + (selection ? 1 : 0);

  const selectable = selection ? data.filter((r) => !selection.disabled?.(r)) : [];
  const selectedSet = new Set(selection?.selected ?? []);
  const allChecked = selectable.length > 0 && selectable.every((r) => selectedSet.has(keyOf(r)));
  const someChecked = selectable.some((r) => selectedSet.has(keyOf(r)));

  const toggleAll = (checked: boolean) => {
    if (!selection) return;
    const pageKeys = selectable.map(keyOf);
    const rest = selection.selected.filter((k) => !pageKeys.includes(k));
    selection.onChange(checked ? [...rest, ...pageKeys] : rest);
  };
  const toggleRow = (key: RowKey, checked: boolean) => {
    if (!selection) return;
    selection.onChange(checked ? [...selection.selected, key] : selection.selected.filter((k) => k !== key));
  };
  const cycleSort = (key: string) => {
    if (!onSortChange) return;
    if (!sort || sort.key !== key) onSortChange({ key, order: 'desc' });
    else if (sort.order === 'desc') onSortChange({ key, order: 'asc' });
    else onSortChange(null);
  };

  const showSkeleton = loading && data.length === 0 && !error;
  const showError = Boolean(error) && data.length === 0;
  const showEmpty = !showSkeleton && !showError && data.length === 0;

  return (
    <div className={cx('pa-table-wrap', className)} style={{ maxHeight, ...style }} aria-busy={loading || fetching || undefined}>
      <table className="pa-table">
        {caption && <caption className="gp-sr-only">{caption}</caption>}
        <thead>
          <tr>
            {selection && (
              <th className="pa-c-check" scope="col">
                <Checkbox aria-label={M.common.selectAll} checked={allChecked} indeterminate={!allChecked && someChecked} disabled={selectable.length === 0} onCheckedChange={toggleAll} />
              </th>
            )}
            {cols.map((c) => {
              const sorted = sort && sort.key === c.key ? sort.order : null;
              const head = c.subTitle != null ? (
                <div className="pa-two">
                  <span>{c.title}</span>
                  <span>{c.subTitle}</span>
                </div>
              ) : (
                c.title
              );
              return (
                <th key={c.key} scope="col" className={cellClass(c)} style={c.width ? { width: c.width } : undefined} aria-sort={c.sortable ? (sorted === 'asc' ? 'ascending' : sorted === 'desc' ? 'descending' : 'none') : undefined}>
                  {c.sortable && onSortChange ? (
                    <button type="button" className="pa-th-sort" onClick={() => cycleSort(c.key)}>
                      {head}
                      <Icon name={sorted === 'asc' ? 'arrow-up' : sorted === 'desc' ? 'arrow-down' : 'sort'} />
                    </button>
                  ) : (
                    head
                  )}
                </th>
              );
            })}
          </tr>
        </thead>
        <tbody>
          {showSkeleton &&
            Array.from({ length: skeletonRows }, (_, i) => (
              <tr key={`sk-${i}`} className="gp-table-state-row">
                {selection && <td className="pa-c-check" />}
                {cols.map((c, j) => (
                  <td key={c.key}>
                    <Skeleton width={`${50 + ((i * 7 + j * 13) % 40)}%`} />
                  </td>
                ))}
              </tr>
            ))}
          {showError && (
            <tr className="gp-table-state-row">
              <td className="gp-table-state" colSpan={span}>
                <ErrorState error={error} onRetry={onRetry} />
              </td>
            </tr>
          )}
          {showEmpty && (
            <tr className="gp-table-state-row">
              <td className="gp-table-state" colSpan={span}>
                {typeof empty === 'string' || empty == null ? <Empty>{empty}</Empty> : empty}
              </td>
            </tr>
          )}
          {data.map((row, i) => {
            const key = keyOf(row);
            const checked = selectedSet.has(key);
            return (
              <tr key={key} aria-selected={selection ? checked : isRowActive?.(row) || undefined}>
                {selection && (
                  <td className="pa-c-check">
                    <Checkbox aria-label={M.common.selectRow} checked={checked} disabled={selection.disabled?.(row)} onCheckedChange={(v) => toggleRow(key, v)} />
                  </td>
                )}
                {cols.map((c) => (
                  <td key={c.key} className={cx(cellClass(c), c.mono && 'pa-mono') || undefined}>
                    {c.render ? c.render(row, i) : ((row[(c.field ?? c.key) as keyof T] as ReactNode) ?? '-')}
                  </td>
                ))}
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}

/** 表格上方的工具条（.pa-table-tools）：左侧批量操作按钮，`extra` 靠右。 */
export function TableTools({ children, extra }: { children?: ReactNode; extra?: ReactNode }) {
  return (
    <div className="pa-table-tools">
      {children}
      {extra != null && <div className="pa-card-tools">{extra}</div>}
    </div>
  );
}

// ---------- Pagination ----------

export interface PaginationProps {
  /** 当前页（从 1 起） */
  page: number;
  pageSize: number;
  total: number;
  onPageChange: (page: number) => void;
  /** 提供后显示「每页条数」选择 */
  onPageSizeChange?: (size: number) => void;
  pageSizeOptions?: number[];
  /** 显示「前往 N 页」，默认页数 > 7 时显示 */
  showJump?: boolean;
  /** 左侧自定义汇总（默认「第 a–b 条，共 N 条」） */
  summary?: ReactNode;
  className?: string;
}

function pageList(page: number, pages: number): (number | 'l' | 'r')[] {
  if (pages <= 7) return Array.from({ length: pages }, (_, i) => i + 1);
  const out: (number | 'l' | 'r')[] = [1];
  let from = Math.max(2, page - 1);
  let to = Math.min(pages - 1, page + 1);
  if (page <= 3) to = 4;
  if (page >= pages - 2) from = pages - 3;
  if (from > 2) out.push('l');
  for (let i = from; i <= to; i++) out.push(i);
  if (to < pages - 1) out.push('r');
  out.push(pages);
  return out;
}

/** 表格底栏（.pa-table-foot）：左侧汇总 + 右侧分页器（.pa-pager）。 */
export function Pagination({ page, pageSize, total, onPageChange, onPageSizeChange, pageSizeOptions = [10, 20, 50, 100], showJump, summary, className }: PaginationProps) {
  const pages = Math.max(1, Math.ceil(total / Math.max(1, pageSize)));
  const cur = Math.min(Math.max(1, page), pages);
  const from = total === 0 ? 0 : (cur - 1) * pageSize + 1;
  const to = Math.min(total, cur * pageSize);
  const [jump, setJump] = useState('');
  const go = (p: number) => {
    const n = Math.min(Math.max(1, p), pages);
    if (n !== page) onPageChange(n);
  };
  const onJumpKey = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key !== 'Enter') return;
    const n = Number.parseInt(jump, 10);
    if (Number.isFinite(n)) go(n);
    setJump('');
  };
  const sizes = pageSizeOptions.includes(pageSize) ? pageSizeOptions : [...pageSizeOptions, pageSize].sort((a, b) => a - b);

  return (
    <div className={cx('pa-table-foot', className)}>
      <span>{summary ?? (total === 0 ? M.pager.total('0') : M.pager.summary(from, to, formatCount(total)))}</span>
      <nav className="pa-pager" aria-label={M.pager.label}>
        {onPageSizeChange && (
          <Select
            inline
            style={{ width: 110 }}
            aria-label={M.pager.perPageLabel}
            value={pageSize}
            onChange={onPageSizeChange}
            options={sizes.map((n) => ({ value: n, label: M.pager.perPage(n) }))}
          />
        )}
        <button type="button" className="pa-page" disabled={cur <= 1} aria-label={M.pager.prev} onClick={() => go(cur - 1)}>
          <Icon name="chevron-left" />
        </button>
        {pageList(cur, pages).map((p) =>
          typeof p === 'number' ? (
            <button key={p} type="button" className="pa-page" aria-current={p === cur ? 'page' : undefined} aria-label={M.pager.page(p)} onClick={() => go(p)}>
              {p}
            </button>
          ) : (
            <span key={p} className="pa-page pa-page--ellipsis" aria-hidden="true">
              …
            </span>
          ),
        )}
        <button type="button" className="pa-page" disabled={cur >= pages} aria-label={M.pager.next} onClick={() => go(cur + 1)}>
          <Icon name="chevron-right" />
        </button>
        {(showJump ?? pages > 7) && (
          <label className="pa-pager-jump">
            {M.pager.jumpBefore}
            <input inputMode="numeric" value={jump} aria-label={M.pager.jumpLabel} onChange={(e) => setJump(e.target.value.replace(/\D/g, ''))} onKeyDown={onJumpKey} />
            {M.pager.jumpAfter}
          </label>
        )}
      </nav>
    </div>
  );
}
