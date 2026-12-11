import { useRef, useState, type CSSProperties, type FormEvent, type ReactNode } from 'react';
import { cx } from '../cx';
import { presetRange, type DateRange, type RangePreset } from '../format/time';
import { Icon } from '../icons/Icon';
import { M } from '../locale';
import { Button } from './Button';
import { useFieldControl } from './Field';
import { Popover } from './Popover';


export interface FilterBarProps {
  /** 点击「查询」或在输入框回车 */
  onSubmit: () => void;
  /** 点击「重置」 */
  onReset?: () => void;
  /** 查询按钮 loading */
  loading?: boolean;
  /** 「重置 / 查询」之后的额外按钮 */
  extra?: ReactNode;
  /** 筛选项较多（≥5）时传 true：操作区独占一行并右对齐（同订单管理页） */
  actionsFullRow?: boolean;
  /** 每个筛选项的最小宽度，默认 260 */
  minItemWidth?: number;
  className?: string;
  /** 若干 `<FormField layout="inline" label="…">` */
  children: ReactNode;
}

/** 筛选栏（form.pa-filter）：自适应栅格 + 「重置 / 查询」。 */
export function FilterBar({ onSubmit, onReset, loading, extra, actionsFullRow, minItemWidth, className, children }: FilterBarProps) {
  const submit = (e: FormEvent) => {
    e.preventDefault();
    onSubmit();
  };
  // bundle.css 里 .pa-filter 的 grid-template-columns 把 repeat(auto-fit, …) 与 auto 轨道混用，
  // 属于无效声明（浏览器整条丢弃，筛选项会各占一行）。设计系统文件须原样保留，所以这里始终
  // 以内联样式给出合法的列定义；操作区作为普通单元格排在末尾，或在 actionsFullRow 时独占一行。
  const style: CSSProperties = {
    gridTemplateColumns: `repeat(auto-fit, minmax(min(100%, ${minItemWidth ?? (actionsFullRow ? 280 : 260)}px), 1fr))`,
  };
  return (
    <form className={cx('pa-filter', className)} style={style} onSubmit={submit} role="search">
      {children}
      <div className={cx('pa-filter-actions', actionsFullRow && 'pa-filter-actions--full')}>
        {onReset && <Button onClick={onReset}>{M.common.reset}</Button>}
        <Button type="submit" variant="primary" loading={loading}>
          {M.common.search}
        </Button>
        {extra}
      </div>
    </form>
  );
}

export interface DateRangePickerProps {
  value: DateRange;
  onChange: (range: DateRange) => void;
  /** 可选的最小 / 最大日期（YYYY-MM-DD） */
  min?: string;
  max?: string;
  /** 是否显示快捷范围按钮，默认 true */
  presets?: boolean;
  disabled?: boolean;
  id?: string;
  className?: string;
  style?: CSSProperties;
}

const PRESETS: RangePreset[] = ['today', 'yesterday', 'last7', 'last30'];

/**
 * 日期范围（.pa-date-range）：两个原生 date 输入 + 快捷范围（今天 / 昨天 / 近7天 / 近30天）。
 * 值为本地时区的 `YYYY-MM-DD`；传给后端前用 `rangeToRFC3339()` 换算。
 */
export function DateRangePicker({ value, onChange, min, max, presets = true, disabled, className, style, ...rest }: DateRangePickerProps) {
  const field = useFieldControl(rest);
  const anchor = useRef<HTMLDivElement>(null);
  const [open, setOpen] = useState(false);
  const active = PRESETS.find((p) => {
    const r = presetRange(p);
    return r.from === value.from && r.to === value.to;
  });
  const setFrom = (from: string) => onChange({ from, to: value.to && from && value.to < from ? from : value.to });
  const setTo = (to: string) => onChange({ from: value.from && to && value.from > to ? to : value.from, to });
  return (
    <div ref={anchor} className={cx('pa-date-range gp-date-range', className)} style={style} role="group" aria-describedby={field['aria-describedby']}>
      <Icon name="calendar" />
      <input type="date" id={field.id} aria-label={M.date.start} value={value.from} min={min} max={value.to || max} disabled={disabled} onChange={(e) => setFrom(e.target.value)} />
      <span className="pa-sep" aria-hidden="true">
        {M.date.to}
      </span>
      <input type="date" aria-label={M.date.end} value={value.to} min={value.from || min} max={max} disabled={disabled} onChange={(e) => setTo(e.target.value)} />
      {presets && (
        <>
          <button type="button" className="gp-input-btn" aria-label={M.date.presets} aria-haspopup="dialog" aria-expanded={open} disabled={disabled} onClick={() => setOpen((o) => !o)}>
            <Icon name="chevron-down" />
          </button>
          <Popover open={open} onClose={() => setOpen(false)} anchorRef={anchor} align="end">
            <div className="pa-cal" role="dialog" aria-label={M.date.presets}>
              <div className="pa-cal-presets" style={{ marginTop: 0, paddingTop: 0, borderTop: 0 }}>
                {PRESETS.map((p) => (
                  <Button
                    key={p}
                    size="sm"
                    variant={active === p ? 'soft' : 'default'}
                    aria-pressed={active === p}
                    onClick={() => {
                      onChange(presetRange(p));
                      setOpen(false);
                    }}
                  >
                    {M.date[p]}
                  </Button>
                ))}
                {(value.from || value.to) && (
                  <Button
                    size="sm"
                    variant="text"
                    onClick={() => {
                      onChange({ from: '', to: '' });
                      setOpen(false);
                    }}
                  >
                    {M.date.clear}
                  </Button>
                )}
              </div>
            </div>
          </Popover>
        </>
      )}
    </div>
  );
}
