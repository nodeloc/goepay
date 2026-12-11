import { useId, type CSSProperties } from 'react';
import { cx } from '../cx';
import { WORDMARK_EPAY, WORDMARK_GO, WORDMARK_WIDTH } from './wordmark';

/** 品牌色（design/logo/VIColor）：GoePay Blue、Go Green（仅用于速度线）、Night。 */
export const BRAND = { blue: '#3A63FF', green: '#4BE3A6', night: '#0A0F1F', cloud: '#F5F7FC', onNight: '#F4F6FB' } as const;

const S_PATH = 'M135 43 C131 33 101 31 100 46 C99 59 133 57 132 73 C131 88 99 89 95 77';
const LINES: [number, number, number][] = [
  [70, 88, 44],
  [64, 90, 60],
  [70, 84, 76],
];

export interface LogoMarkProps {
  /** 像素尺寸，默认 24 */
  size?: number;
  /** color：蓝币 + 绿色速度线；mono：单色（Night 底白线）；reversed：反白（蓝底上使用） */
  variant?: 'color' | 'mono' | 'reversed';
  /** 提供后带无障碍名称；否则视为装饰 */
  title?: string;
  className?: string;
}

/** Logo 图形标（硬币 + 美元符号 + 三条速度线）。 */
export function LogoMark({ size = 24, variant = 'color', title, className }: LogoMarkProps) {
  const coin = variant === 'color' ? BRAND.blue : variant === 'mono' ? BRAND.night : '#FFFFFF';
  const lines = variant === 'color' ? BRAND.green : variant === 'mono' ? '#FFFFFF' : BRAND.blue;
  const glyph = variant === 'reversed' ? BRAND.blue : '#FFFFFF';
  return (
    <svg className={className} width={size} height={size} viewBox="54 4 112 112" role={title ? 'img' : undefined} aria-label={title} aria-hidden={title ? undefined : true} focusable="false" style={{ flex: 'none', display: 'block' }}>
      <circle cx="110" cy="60" r="54" fill={coin} />
      <g stroke={lines} strokeWidth="5" strokeLinecap="round">
        {LINES.map(([x1, x2, y]) => (
          <line key={y} x1={x1} y1={y} x2={x2} y2={y} />
        ))}
      </g>
      <g fill="none" stroke={glyph} strokeWidth="10" strokeLinecap="round" strokeLinejoin="round">
        <path d={S_PATH} />
        <path d="M116 25 V95" />
      </g>
    </svg>
  );
}

export interface WordmarkProps {
  /** 等效字号（px）：字标高度约为 1.12 × size，宽度约 3.64 × size */
  size?: number;
  /** 颜色，默认 currentColor */
  color?: string;
  title?: string;
  className?: string;
  style?: CSSProperties;
}

/** 字标 "goepay"：go 粗体 + epay 常规体（Sora 轮廓）。 */
export function Wordmark({ size = 15, color = 'currentColor', title, className, style }: WordmarkProps) {
  return (
    <svg
      className={className}
      viewBox={`0 -780 ${WORDMARK_WIDTH} 1120`}
      width={(size * WORDMARK_WIDTH) / 1000}
      height={size * 1.12}
      fill={color}
      role={title ? 'img' : undefined}
      aria-label={title}
      aria-hidden={title ? undefined : true}
      focusable="false"
      style={{ display: 'block', flex: 'none', ...style }}
    >
      <path d={WORDMARK_GO} />
      <path d={WORDMARK_EPAY} />
    </svg>
  );
}

export interface LogoFullProps {
  /** dark：用在深色底（字标 #F4F6FB）；light：用在浅色底（字标 Night）；auto：跟随当前文字色 */
  theme?: 'dark' | 'light' | 'auto';
  /** 图形标尺寸（px），字标按 VI 比例（0.65）自动缩放。默认 40 */
  size?: number;
  className?: string;
}

function wordColor(theme: LogoFullProps['theme']): string {
  return theme === 'dark' ? BRAND.onNight : theme === 'light' ? BRAND.night : 'currentColor';
}

/** 完整 Logo（静态）：图形标 + 字标。 */
export function LogoFull({ theme = 'auto', size = 40, className }: LogoFullProps) {
  return (
    <span className={cx('gp-logo', className)} role="img" aria-label="GoePay" style={{ gap: Math.round(size * 0.3) }}>
      <LogoMark size={size} />
      <Wordmark size={size * 0.65} color={wordColor(theme)} />
    </span>
  );
}

export interface LogoAnimatedProps extends LogoFullProps {
  /** 循环播放；默认只在出现时播放一次 */
  loop?: boolean;
  /** 一轮动画时长（秒），默认 3.6 */
  seconds?: number;
}

/**
 * 带入场动效的完整 Logo（参照 design/logo/Main.dc.html：硬币弹入 → 描出 S → 竖线落下 → 速度线滑入 → 硬币翻转）。
 * 用户开启「减少动态效果」时保持静态。
 */
export function LogoAnimated({ theme = 'dark', size = 40, loop = false, seconds = 3.6, className }: LogoAnimatedProps) {
  const clip = `gpc${useId().replace(/[^a-zA-Z0-9]/g, '')}`;
  const vars = { gap: Math.round(size * 0.3), '--gp-dur': `${seconds}s`, '--gp-iter': loop ? 'infinite' : '1' } as CSSProperties;
  return (
    <span className={cx('gp-logo gp-anim', className)} role="img" aria-label="GoePay" style={vars}>
      <svg width={size} height={size} viewBox="54 4 112 112" aria-hidden="true" focusable="false" style={{ overflow: 'visible' }}>
        <defs>
          <clipPath id={clip}>
            <circle cx="110" cy="60" r="50" />
          </clipPath>
        </defs>
        <g className="gp-coin">
          <circle cx="110" cy="60" r="54" fill={BRAND.blue} />
          <g clipPath={`url(#${clip})`} stroke={BRAND.green} strokeWidth="5" strokeLinecap="round">
            {LINES.map(([x1, x2, y], i) => (
              <line key={y} className={cx('gp-line', i === 1 && 'gp-l2', i === 2 && 'gp-l3')} x1={x1} y1={y} x2={x2} y2={y} />
            ))}
          </g>
          <path className="gp-s" d={S_PATH} fill="none" stroke="#FFFFFF" strokeWidth="10" strokeLinecap="round" strokeLinejoin="round" />
          <path className="gp-bar" d="M116 25 V95" stroke="#FFFFFF" strokeWidth="10" strokeLinecap="round" />
        </g>
      </svg>
      <span className="gp-word">
        <Wordmark size={size * 0.65} color={wordColor(theme)} />
      </span>
    </span>
  );
}
