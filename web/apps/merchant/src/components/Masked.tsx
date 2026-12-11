import { IconButton } from '@goepay/ui';
import { useState } from 'react';

const T = { show: '显示完整内容', hide: '隐藏' };

export interface MaskedProps {
  /** 完整值 */
  value: string | null | undefined;
  /** 脱敏函数（`maskPhone` / `maskEmail` / `maskAccount` …） */
  mask: (v: string) => string;
  mono?: boolean;
  /** 眼睛按钮的无障碍名称前缀，如「手机号」 */
  label?: string;
}

/** 默认脱敏展示，点「眼睛」切换为完整内容（自己的手机号、邮箱、结算账号）。 */
export function Masked({ value, mask, mono, label }: MaskedProps) {
  const [show, setShow] = useState(false);
  if (!value) return <>-</>;
  return (
    <span className="gp-copy">
      <span className={mono ? 'pa-mono' : undefined}>{show ? value : mask(value)}</span>
      <IconButton icon={show ? 'eye-off' : 'eye'} variant="ghost" size="sm" label={`${show ? T.hide : T.show}${label ? `：${label}` : ''}`} aria-pressed={show} onClick={() => setShow((s) => !s)} />
    </span>
  );
}
