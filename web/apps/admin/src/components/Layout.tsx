import { Card, CopyButton, ErrorState, Icon, IconLink, Loading, cx, formatTime } from '@goepay/ui';
import type { UseQueryResult } from '@tanstack/react-query';
import type { ReactNode } from 'react';

// ---------- 三态 ----------

export interface AsyncProps<T> {
  query: UseQueryResult<T>;
  /** 加载中的占位，默认转圈 */
  loading?: ReactNode;
  children: (data: T) => ReactNode;
}

/** 单个查询的三态：加载中 / 失败（可重试）/ 成功后渲染 children。 */
export function Async<T>({ query, loading, children }: AsyncProps<T>) {
  if (query.data !== undefined) return <>{children(query.data)}</>;
  if (query.isError) return <ErrorState error={query.error} onRetry={() => void query.refetch()} />;
  return <>{loading ?? <Loading page />}</>;
}

// ---------- 详情页头 ----------

export interface DetailHeadProps {
  /** 返回按钮去向 */
  back: string;
  backLabel: string;
  title: ReactNode;
  /** 等宽标题（单号） */
  mono?: boolean;
  /** 提供后标题旁显示复制按钮 */
  copyText?: string;
  copyLabel?: string;
  /** 标题后的状态标签 */
  tags?: ReactNode;
  /** 标题下的说明行 */
  sub?: ReactNode;
  /** 右侧操作按钮 */
  actions?: ReactNode;
}

/** 详情页顶部卡片（design/admin/OrderDetail.dc.html）：返回 + 标题 + 复制 + 状态 + 操作。 */
export function DetailHead({ back, backLabel, title, mono, copyText, copyLabel, tags, sub, actions }: DetailHeadProps) {
  return (
    <div className="pa-card ad-head">
      <IconLink to={back} icon="chevron-left" label={backLabel} />
      <div className="ad-head-main">
        <div className="ad-head-title">
          <h1 className={mono ? 'pa-mono' : undefined}>{title}</h1>
          {copyText && <CopyButton text={copyText} label={copyLabel} />}
          {tags}
        </div>
        {sub != null && <span className="ad-head-sub">{sub}</span>}
      </div>
      {actions != null && <div className="ad-head-actions">{actions}</div>}
    </div>
  );
}

// ---------- 两栏 ----------

/** 主栏 3 : 侧栏 2 的自适应两栏（窄屏自动堆叠）。 */
export function Columns({ main, side }: { main: ReactNode; side: ReactNode }) {
  return (
    <div className="ad-cols">
      <div className="ad-col-main">{main}</div>
      <div className="ad-col-side">{side}</div>
    </div>
  );
}

// ---------- 步骤 ----------

export interface StepItem {
  key: string;
  name: ReactNode;
  meta?: ReactNode;
  /** done 已完成；current 进行中；warn 需要关注；fail 失败；todo 未开始 */
  state: 'done' | 'current' | 'warn' | 'fail' | 'todo';
}

/** 横向进度步骤（订单进度），窄屏自动折行。 */
export function Steps({ items, label }: { items: StepItem[]; label: string }) {
  return (
    <ol className="ad-steps" aria-label={label}>
      {items.map((it, i) => (
        <li key={it.key} className={cx('ad-step', it.state !== 'todo' && `ad-step--${it.state}`)} aria-current={it.state === 'current' ? 'step' : undefined}>
          <div className="ad-step-rail">
            <span className="ad-step-dot" aria-hidden="true">
              {it.state === 'done' ? <Icon name="check" /> : it.state === 'fail' ? <Icon name="close" /> : i + 1}
            </span>
            {i < items.length - 1 && <span className="ad-step-line" />}
          </div>
          <span className="ad-step-name">{it.name}</span>
          {it.meta != null && <span className="ad-step-meta">{it.meta}</span>}
        </li>
      ))}
    </ol>
  );
}

// ---------- 时间线 ----------

export interface TimelineEntry {
  key: string | number;
  title: ReactNode;
  /** RFC3339 时间 */
  at?: string | null;
  tone?: 'info' | 'success' | 'danger' | 'warning' | 'neutral';
  extra?: ReactNode;
}

/** 操作日志 / 时间线（圆点 + 标题 + 时间）。 */
export function Timeline({ items, empty }: { items: TimelineEntry[]; empty?: ReactNode }) {
  if (items.length === 0) return <p className="ad-hint">{empty ?? '暂无记录'}</p>;
  return (
    <ol className="ad-timeline">
      {items.map((it) => (
        <li key={it.key}>
          <span className={cx('ad-timeline-dot', it.tone && it.tone !== 'info' && `ad-timeline-dot--${it.tone}`)} aria-hidden="true" />
          <div className="ad-timeline-body">
            <span>{it.title}</span>
            {it.extra}
            {it.at && <span className="ad-timeline-time">{formatTime(it.at)}</span>}
          </div>
        </li>
      ))}
    </ol>
  );
}

/** 带标题的卡片区块（Card 的简写）。 */
export function Section({ title, sub, tools, children, className }: { title: ReactNode; sub?: ReactNode; tools?: ReactNode; children: ReactNode; className?: string }) {
  return (
    <Card title={title} sub={sub} tools={tools} className={className} as="section">
      {children}
    </Card>
  );
}
