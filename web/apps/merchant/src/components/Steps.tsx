import { Icon, cx } from '@goepay/ui';
import type { ReactNode } from 'react';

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
    <ol className="mc-steps" aria-label={label}>
      {items.map((it, i) => (
        <li key={it.key} className={cx('mc-step', it.state !== 'todo' && `mc-step--${it.state}`)} aria-current={it.state === 'current' ? 'step' : undefined}>
          <div className="mc-step-rail">
            <span className="mc-step-dot" aria-hidden="true">
              {it.state === 'done' ? <Icon name="check" /> : it.state === 'fail' ? <Icon name="close" /> : i + 1}
            </span>
            {i < items.length - 1 && <span className="mc-step-line" />}
          </div>
          <span className="mc-step-name">{it.name}</span>
          {it.meta != null && <span className="mc-step-meta">{it.meta}</span>}
        </li>
      ))}
    </ol>
  );
}
