import { CopyButton, IconLink } from '@goepay/ui';
import type { ReactNode } from 'react';

export interface DetailHeadProps {
  /** 返回列表的地址与无障碍名称 */
  backTo: string;
  backLabel: string;
  /** 主标题（单号等） */
  title: string;
  /** 标题是否可复制，传复制按钮的名称 */
  copyLabel?: string;
  mono?: boolean;
  /** 标题后的状态标签 */
  tags?: ReactNode;
  /** 标题下的一行说明 */
  sub?: ReactNode;
  /** 右侧操作按钮 */
  actions?: ReactNode;
}

/** 详情页页头：返回 + 单号（可复制）+ 状态 + 操作（同后台设计稿的订单详情页头）。 */
export function DetailHead({ backTo, backLabel, title, copyLabel, mono, tags, sub, actions }: DetailHeadProps) {
  return (
    <div className="pa-card mc-detail-head">
      <IconLink to={backTo} icon="chevron-left" label={backLabel} />
      <div className="mc-detail-head-main">
        <div className="mc-detail-head-title">
          <h1 className={mono ? 'pa-mono' : undefined}>{title}</h1>
          {copyLabel && <CopyButton text={title} label={copyLabel} />}
          {tags}
        </div>
        {sub != null && <span className="mc-detail-head-sub">{sub}</span>}
      </div>
      {actions != null && <div className="mc-detail-head-actions">{actions}</div>}
    </div>
  );
}
