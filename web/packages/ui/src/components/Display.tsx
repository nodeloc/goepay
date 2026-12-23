import { useEffect, useRef, useState, type CSSProperties, type HTMLAttributes, type ReactNode } from 'react';
import { Link, type LinkProps } from 'react-router';
import { cx } from '../cx';
import { formatMoney } from '../format/money';
import { payIcon } from '../icons/pay';
import { payTypeMeta, statusMeta, type StatusKind, type Tone } from '../format/status';
import { Icon, type IconName } from '../icons/Icon';
import { M } from '../locale';
import { Button, IconButton } from './Button';
import { toast } from './Toast';
import { errorMessage } from '../api/client';

// ---------- Card ----------

export interface CardProps extends Omit<HTMLAttributes<HTMLElement>, 'title'> {
  /** 标题（渲染为 h3.pa-card-title） */
  title?: ReactNode;
  /** 标题下的说明 */
  sub?: ReactNode;
  /** 标题右侧的工具区（按钮、分段选择…） */
  tools?: ReactNode;
  /** 底部居中操作区（.pa-card-foot） */
  footer?: ReactNode;
  /** 渲染的标签，默认 div；独立区块可用 section / article */
  as?: 'div' | 'section' | 'article';
}

/** 卡片容器（.pa-card）：内部纵向排列、间距 16。 */
export function Card({ title, sub, tools, footer, as: Tag = 'div', className, children, ...rest }: CardProps) {
  return (
    <Tag className={cx('pa-card', className)} {...rest}>
      {(title != null || tools != null) && (
        <div className="pa-card-head">
          <div>
            {title != null && <h3 className="pa-card-title">{title}</h3>}
            {sub != null && <p className="pa-card-sub">{sub}</p>}
          </div>
          {tools != null && <div className="pa-card-tools">{tools}</div>}
        </div>
      )}
      {children}
      {footer != null && <div className="pa-card-foot">{footer}</div>}
    </Tag>
  );
}

// ---------- KPI ----------

export interface DeltaProps {
  /** 展示文本，如 `+8.2%` */
  value: string;
  /** up 绿色 / down 红色（表示「好/坏」而非数值方向，调用方决定） */
  dir: 'up' | 'down';
}

/** 环比变化值。 */
export function Delta({ value, dir }: DeltaProps) {
  return <span className={`pa-delta pa-delta--${dir}`}>{value}</span>;
}

export interface StatCardProps {
  label: ReactNode;
  value: ReactNode;
  /** 数值下方的说明行；强调数字用 `<b>` 包裹，环比用 `<Delta>` */
  foot?: ReactNode;
  /** 右上角图标 */
  icon?: IconName;
  /** 数值色调（待审核金额用 warning、失败数用 danger） */
  tone?: 'warning' | 'danger' | 'success';
  /** 底部迷你趋势图等（传 `<Sparkline>`） */
  children?: ReactNode;
  loading?: boolean;
  className?: string;
}

/** KPI 卡片（.pa-stat）。多张卡片放进 `<StatGrid>`。 */
export function StatCard({ label, value, foot, icon, tone, children, loading, className }: StatCardProps) {
  return (
    <div className={cx('pa-stat', className)}>
      <div className="pa-stat-body pa-stat-body--grow">
        <span className="pa-stat-label">{label}</span>
        {loading ? (
          <Skeleton width={120} height={34} />
        ) : (
          <span className="pa-stat-value" style={tone ? { color: `var(--${tone}-text)` } : undefined}>
            {value}
          </span>
        )}
        {foot != null && <span className="pa-stat-foot">{foot}</span>}
        {children}
      </div>
      {icon && (
        <span className="pa-stat-icon">
          <Icon name={icon} />
        </span>
      )}
    </div>
  );
}

/** KPI 卡片网格：自适应列，最小列宽 220。 */
export function StatGrid({ children, className, minWidth, ...rest }: HTMLAttributes<HTMLElement> & { minWidth?: number }) {
  return (
    <section className={cx('gp-stat-grid', className)} style={minWidth ? { gridTemplateColumns: `repeat(auto-fit, minmax(min(100%, ${minWidth}px), 1fr))` } : undefined} {...rest}>
      {children}
    </section>
  );
}

// ---------- Tag ----------

export interface TagProps extends HTMLAttributes<HTMLSpanElement> {
  tone?: Tone;
  /** 不显示前面的小圆点（分类标签用） */
  plain?: boolean;
  /** 描边样式 */
  outline?: boolean;
}

/** 标签（.pa-tag）。状态请优先用 StatusBadge。 */
export function Tag({ tone = 'neutral', plain, outline, className, children, ...rest }: TagProps) {
  return (
    <span className={cx('pa-tag', `pa-tag--${tone}`, plain && 'pa-tag--plain', outline && 'pa-tag--outline', className)} {...rest}>
      {children}
    </span>
  );
}

export interface StatusBadgeProps {
  /** 状态字典名，见 format/status.ts */
  kind: StatusKind;
  value: string | number | boolean | null | undefined;
  plain?: boolean;
  className?: string;
}

/** 状态徽标：按字典把状态值渲染成带色调的标签。`<StatusBadge kind="order" value={row.status} />` */
export function StatusBadge({ kind, value, plain, className }: StatusBadgeProps) {
  const meta = statusMeta(kind, value);
  return (
    <Tag tone={meta.tone} plain={plain} className={className}>
      {meta.label}
    </Tag>
  );
}

export function Chip({ className, children, ...rest }: HTMLAttributes<HTMLSpanElement>) {
  return (
    <span className={cx('pa-chip', className)} {...rest}>
      {children}
    </span>
  );
}

export function Kbd({ children }: { children: ReactNode }) {
  return <kbd className="pa-kbd">{children}</kbd>;
}

// ---------- 小部件 ----------

export interface AvatarProps {
  /** 显示名的首字作为头像文字 */
  name: string;
  size?: 'md' | 'lg';
  className?: string;
}

export function Avatar({ name, size = 'md', className }: AvatarProps) {
  const ch = Array.from(name.trim())[0]?.toUpperCase() ?? '?';
  return (
    <span className={cx('pa-avatar', size === 'lg' && 'pa-avatar--lg', className)} aria-hidden="true">
      {ch}
    </span>
  );
}

export interface PayMethodProps {
  /** 支付方式调用值：alipay / wxpay / qqpay / bank … */
  name: string | null | undefined;
  /** 后端返回的展示名（优先于内置名称） */
  showName?: string | null;
  /** 只显示图标，不显示文字 */
  markOnly?: boolean;
  size?: 'md' | 'lg';
}

/** 支付方式：品牌图标 + 名称（.pa-method）；没有内置图标的用色块首字。 */
export function PayMethod({ name, showName, markOnly, size = 'md' }: PayMethodProps) {
  const meta = payTypeMeta(name, showName);
  const icon = payIcon(name);
  const mark = icon ? (
    <img src={icon} className={cx('pa-method-icon', size === 'lg' && 'pa-method-icon--lg')} alt={markOnly ? meta.label : ''} title={markOnly ? meta.label : undefined} />
  ) : (
    <span className={cx('pa-method-mark', 'pa-method-mark--other', size === 'lg' && 'pa-method-mark--lg')} aria-hidden={markOnly ? undefined : true} title={markOnly ? meta.label : undefined}>
      {meta.mark}
    </span>
  );
  if (markOnly) return mark;
  return (
    <span className="pa-method">
      {mark}
      {meta.label}
    </span>
  );
}

/** 表格单元格内上下两行（第二行自动弱化）。 */
export function TwoLine({ top, bottom }: { top: ReactNode; bottom: ReactNode }) {
  return (
    <div className="pa-two">
      <span>{top}</span>
      <span>{bottom}</span>
    </div>
  );
}

export interface MoneyProps {
  value: string | number | null | undefined;
  /** 强调色（订单金额） */
  accent?: boolean;
  /** 正数显示 + 号 */
  sign?: boolean;
  /** 普通字重 */
  plain?: boolean;
  className?: string;
}

/** 金额文本：千分位、等宽数字、加粗。 */
export function Money({ value, accent, sign, plain, className }: MoneyProps) {
  return <span className={cx(plain ? 'pa-num' : 'pa-money', accent && 'pa-money--accent', className)}>{formatMoney(value, { sign })}</span>;
}

export interface TextLinkProps extends Omit<LinkProps, 'className'> {
  /** 等宽（订单号、商户号） */
  mono?: boolean;
  className?: string;
}

/** 表格/详情里的站内链接（.pa-link）。 */
export function TextLink({ mono, className, ...rest }: TextLinkProps) {
  return <Link className={cx('pa-link', mono && 'pa-mono', className)} {...rest} />;
}

export interface AlertProps {
  tone?: 'info' | 'success' | 'warning' | 'danger';
  title?: ReactNode;
  children?: ReactNode;
  /** 右侧操作（按钮） */
  action?: ReactNode;
  /** 提供后显示关闭按钮 */
  onClose?: () => void;
  className?: string;
}

const ALERT_ICON: Record<NonNullable<AlertProps['tone']>, IconName> = { info: 'info', success: 'check-circle', warning: 'warning', danger: 'x-circle' };

/** 页内提示条（.pa-alert）。danger / warning 会被读屏立即朗读。 */
export function Alert({ tone = 'info', title, children, action, onClose, className }: AlertProps) {
  return (
    <div className={cx('pa-alert', `pa-alert--${tone}`, className)} role={tone === 'danger' || tone === 'warning' ? 'alert' : 'status'}>
      <Icon name={ALERT_ICON[tone]} />
      <div className="pa-alert-body">
        {title != null && <p className="pa-alert-title">{title}</p>}
        {children != null && (typeof children === 'string' ? <p>{children}</p> : children)}
      </div>
      {action}
      {onClose && <IconButton icon="close" label={M.common.close} variant="ghost" size="sm" onClick={onClose} />}
    </div>
  );
}

export interface PageHeaderProps {
  title: ReactNode;
  sub?: ReactNode;
  /** 标题右侧紧跟的内容（分段选择、日期范围） */
  children?: ReactNode;
  /** 最右侧的操作按钮 */
  actions?: ReactNode;
}

/** 页面标题行（h1 18px）。列表页通常不需要，统计/设置类页面使用。 */
export function PageHeader({ title, sub, children, actions }: PageHeaderProps) {
  return (
    <div className="gp-page-head">
      <div>
        <h1 className="gp-page-title">{title}</h1>
        {sub != null && <p className="gp-page-sub">{sub}</p>}
      </div>
      {children}
      {actions != null && <div className="gp-page-actions">{actions}</div>}
    </div>
  );
}

export interface ProgressBarProps {
  /** 0–1 */
  value: number;
  /** 条的颜色令牌名，默认 chart-1 */
  color?: string;
  size?: 'sm' | 'md' | 'lg';
  /** 无障碍名称 */
  label: string;
  opacity?: number;
}

/** 进度/占比条（通道限额、漏斗、排行）。 */
export function ProgressBar({ value, color = 'chart-1', size = 'sm', label, opacity }: ProgressBarProps) {
  const pct = Math.max(0, Math.min(1, Number.isFinite(value) ? value : 0)) * 100;
  return (
    <div className={cx('gp-progress', size !== 'sm' && `gp-progress--${size}`)} role="progressbar" aria-label={label} aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.round(pct)}>
      <i style={{ width: `${pct}%`, background: `var(--${color})`, opacity }} />
    </div>
  );
}

// ---------- 空 / 加载 ----------

export interface EmptyProps {
  /** 说明文字，默认「暂无数据」 */
  children?: ReactNode;
  /** 说明下方的操作（如「新增」按钮） */
  action?: ReactNode;
  className?: string;
}

/** 空状态（.pa-empty，带插画）。 */
export function Empty({ children, action, className }: EmptyProps) {
  return (
    <div className={cx('pa-empty', className)}>
      <svg viewBox="0 0 96 72" aria-hidden="true">
        <path className="pa-e-side" d="M12 28l36-14 36 14v26L48 68 12 54z" />
        <path className="pa-e-front" d="M12 28l36 14v26L12 54z" />
        <path className="pa-e-front" d="M84 28L48 42v26l36-14z" />
        <path className="pa-e-top" d="M48 14l36 14-36 14-36-14z" opacity=".45" />
        <path className="pa-e-front" d="M12 28L4 38l36 14 8-10zM84 28l8 10-36 14-8-10z" />
      </svg>
      <span>{children ?? M.common.empty}</span>
      {action}
    </div>
  );
}

export interface SpinnerProps {
  size?: 'md' | 'lg';
  /** 无障碍名称，默认「加载中…」 */
  label?: string;
  className?: string;
}

/** 转圈指示器。 */
export function Spinner({ size = 'md', label, className }: SpinnerProps) {
  return <span className={cx('gp-spinner', size === 'lg' && 'gp-spinner--lg', className)} role="status" aria-label={label ?? M.common.loading} />;
}

/** 区块级加载占位：转圈 + 文字。`page` 为整页高度。 */
export function Loading({ children, page }: { children?: ReactNode; page?: boolean }) {
  return (
    <div className={cx('gp-loading', page && 'gp-loading--page')} role="status">
      <span className="gp-spinner gp-spinner--lg" aria-hidden="true" />
      <span>{children ?? M.common.loading}</span>
    </div>
  );
}

export interface SkeletonProps {
  width?: number | string;
  height?: number | string;
  circle?: boolean;
  className?: string;
  style?: CSSProperties;
}

/** 骨架占位块。 */
export function Skeleton({ width, height, circle, className, style }: SkeletonProps) {
  return <span className={cx('gp-skeleton', circle && 'gp-skeleton--circle', className)} style={{ width, height, ...style }} aria-hidden="true" />;
}

export interface ErrorStateProps {
  error?: unknown;
  /** 覆盖默认的错误文案 */
  children?: ReactNode;
  onRetry?: () => void;
}

/** 区块级错误状态：图标 + 文案 + 重试。 */
export function ErrorState({ error, children, onRetry }: ErrorStateProps) {
  return (
    <div className="gp-error" role="alert">
      <Icon name="x-circle" />
      <span>{children ?? errorMessage(error, M.common.loadFailed)}</span>
      {onRetry && (
        <Button size="sm" icon="refresh" onClick={onRetry}>
          {M.common.retry}
        </Button>
      )}
    </div>
  );
}

// ---------- 复制 ----------

async function writeClipboard(text: string): Promise<boolean> {
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(text);
      return true;
    }
  } catch {
    /* 落到下面的兼容方案 */
  }
  try {
    const ta = document.createElement('textarea');
    ta.value = text;
    ta.setAttribute('readonly', '');
    ta.style.position = 'fixed';
    ta.style.opacity = '0';
    document.body.appendChild(ta);
    ta.select();
    const ok = document.execCommand('copy');
    ta.remove();
    return ok;
  } catch {
    return false;
  }
}

export interface CopyButtonProps {
  /** 要复制的文本 */
  text: string;
  /** 无障碍名称，如「复制订单号」 */
  label?: string;
  /** 成功提示，默认「已复制」；传 false 不弹 toast */
  successText?: string | false;
  className?: string;
}

/** 复制按钮（小号幽灵图标按钮）；成功后图标短暂变为对勾。 */
export function CopyButton({ text, label, successText, className }: CopyButtonProps) {
  const [done, setDone] = useState(false);
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  useEffect(() => () => clearTimeout(timer.current), []);
  const onClick = async () => {
    const ok = await writeClipboard(text);
    if (!ok) {
      toast.error(M.common.copyFailed);
      return;
    }
    setDone(true);
    clearTimeout(timer.current);
    timer.current = setTimeout(() => setDone(false), 1500);
    if (successText !== false) toast.success(successText ?? M.common.copied);
  };
  return <IconButton icon={done ? 'check' : 'copy'} label={label ?? M.common.copy} variant="ghost" size="sm" className={className} onClick={onClick} />;
}

/** 文本 + 复制按钮：`<Copyable text={order.trade_no} mono />`。 */
export function Copyable({ text, mono, label, children }: { text: string; mono?: boolean; label?: string; children?: ReactNode }) {
  return (
    <span className="gp-copy">
      <span className={mono ? 'pa-mono' : undefined}>{children ?? text}</span>
      <CopyButton text={text} label={label} />
    </span>
  );
}

// ---------- Descriptions ----------

export interface DescriptionItem {
  key?: string;
  label: ReactNode;
  value: ReactNode;
  /** 等宽展示（单号、IP、URL） */
  mono?: boolean;
  /** 两列布局下独占整行（长 URL） */
  wide?: boolean;
  /** 为 true 时不渲染该项（按条件显示） */
  hidden?: boolean;
}

export interface DescriptionsProps {
  items: DescriptionItem[];
  /** 1：标签 + 值；2：一行两组（窄屏自动退回 1 列）。默认 1 */
  columns?: 1 | 2;
  /** 值右对齐（金额明细） */
  alignRight?: boolean;
  className?: string;
}

/** 详情键值布局（dl.pa-dl）。空值请传 `-`（format 系列函数默认如此）。 */
export function Descriptions({ items, columns = 1, alignRight, className }: DescriptionsProps) {
  return (
    <dl className={cx('pa-dl', columns === 2 && 'pa-dl--2', className)} style={alignRight ? { gridTemplateColumns: '1fr auto', fontVariantNumeric: 'tabular-nums' } : undefined}>
      {items
        .filter((it) => !it.hidden)
        .map((it, i) => (
          <DescRow key={it.key ?? i} item={it} alignRight={alignRight} />
        ))}
    </dl>
  );
}

function DescRow({ item, alignRight }: { item: DescriptionItem; alignRight?: boolean }) {
  return (
    <>
      <dt>{item.label}</dt>
      <dd className={cx(item.mono && 'pa-mono', item.wide && 'gp-dd-wide')} style={alignRight ? { textAlign: 'right' } : undefined}>
        {item.value}
      </dd>
    </>
  );
}
