import type { ReactNode, SVGProps } from 'react';
import { cx } from '../cx';

/**
 * 图标集：整理自 design/admin 各页面内联的 <symbol>（24×24、描边 1.8、圆角端点），
 * 设计稿没有的图标按同一规格补画。
 */
interface IconDef {
  body: ReactNode;
  /** 个别图标的描边粗细不同（设计稿里 plus / check / close 为 2） */
  strokeWidth?: number;
  /** 实心图标（more） */
  filled?: boolean;
}

const d = (body: ReactNode, extra?: Omit<IconDef, 'body'>): IconDef => ({ body, ...extra });

const ICONS = {
  // —— 侧边栏 ——
  dashboard: d(<><circle cx="12" cy="12" r="9" /><path d="M12 12l4-3M12 3v2M3 12h2M19 12h2" /></>),
  order: d(<><rect x="5" y="3" width="14" height="18" rx="2" /><path d="M9 8h6M9 12h6M9 16h3" /></>),
  transfer: d(<path d="M21 3L10 14M21 3l-7 18-4-7-7-4z" />),
  settle: d(<><rect x="3" y="5" width="18" height="14" rx="2" /><path d="M3 10h18M7 15h4" /></>),
  merchant: d(<><circle cx="12" cy="8" r="4" /><path d="M4 21c1.5-4 4.5-6 8-6s6.5 2 8 6" /></>),
  api: d(<><rect x="3" y="4" width="18" height="16" rx="2" /><path d="M3 9h18M8 4v5" /></>),
  plugin: d(<path d="M14 3h5v5M10 21H5v-5M19 3l-7 7M5 21l7-7" />),
  complaint: d(<><path d="M4 5h16v11H9l-5 4z" /><path d="M12 8v3M12 13.5v.5" /></>),
  apps: d(<><rect x="4" y="4" width="6" height="6" rx="1.5" /><rect x="14" y="4" width="6" height="6" rx="1.5" /><rect x="4" y="14" width="6" height="6" rx="1.5" /><rect x="14" y="14" width="6" height="6" rx="1.5" /></>),
  settings: d(<><circle cx="12" cy="12" r="3" /><path d="M12 2.5l2 2.6 3.2-.6.9 3.1 3 1.4-1.2 3 1.2 3-3 1.4-.9 3.1-3.2-.6-2 2.6-2-2.6-3.2.6-.9-3.1-3-1.4 1.2-3-1.2-3 3-1.4.9-3.1 3.2.6z" /></>),
  split: d(<><circle cx="6" cy="6" r="2.5" /><circle cx="18" cy="6" r="2.5" /><circle cx="12" cy="18" r="2.5" /><path d="M7.5 8l3.5 7.5M16.5 8L13 15.5" /></>),
  logout: d(<path d="M14 4h5v16h-5M10 8l-4 4 4 4M6 12h10" />),
  login: d(<path d="M10 4H5v16h5M14 8l4 4-4 4M18 12H8" />),
  // —— 箭头 ——
  'chevron-down': d(<path d="M6 9l6 6 6-6" />),
  'chevron-up': d(<path d="M6 15l6-6 6 6" />),
  'chevron-left': d(<path d="M15 6l-6 6 6 6" />),
  'chevron-right': d(<path d="M9 6l6 6-6 6" />),
  sort: d(<path d="M8 4v16M4.5 7.5L8 4l3.5 3.5M16 20V4M12.5 16.5L16 20l3.5-3.5" />),
  'arrow-up': d(<path d="M12 19V5M6 11l6-6 6 6" />),
  'arrow-down': d(<path d="M12 5v14M6 13l6 6 6-6" />),
  external: d(<path d="M14 4h6v6M20 4l-9 9M18 14v5a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1h5" />),
  // —— 顶栏 ——
  menu: d(<path d="M4 6h16M4 12h10M4 18h16" />),
  refresh: d(<><path d="M20 12a8 8 0 1 1-2.3-5.7" /><path d="M20 4v4.5h-4.5" /></>),
  search: d(<><circle cx="11" cy="11" r="6.5" /><path d="M16 16l4.5 4.5" /></>),
  fullscreen: d(<path d="M4 9V4h5M20 9V4h-5M4 15v5h5M20 15v5h-5" />),
  'fullscreen-exit': d(<path d="M9 4v5H4M15 4v5h5M9 20v-5H4M15 20v-5h5" />),
  bell: d(<><path d="M6 16V11a6 6 0 0 1 12 0v5l2 2H4z" /><path d="M10 20.5a2 2 0 0 0 4 0" /></>),
  sun: d(<><circle cx="12" cy="12" r="4" /><path d="M12 2v2M12 20v2M2 12h2M20 12h2M4.9 4.9l1.4 1.4M17.7 17.7l1.4 1.4M4.9 19.1l1.4-1.4M17.7 6.3l1.4-1.4" /></>),
  moon: d(<path d="M20 14.5A8.5 8.5 0 0 1 9.5 4a8.5 8.5 0 1 0 10.5 10.5z" />),
  monitor: d(<><rect x="3" y="4" width="18" height="12" rx="2" /><path d="M8 20h8M12 16v4" /></>),
  close: d(<path d="M6 6l12 12M18 6L6 18" />, { strokeWidth: 2 }),
  // —— 操作 ——
  plus: d(<path d="M12 5v14M5 12h14" />, { strokeWidth: 2 }),
  minus: d(<path d="M5 12h14" />, { strokeWidth: 2 }),
  check: d(<path d="M5 12.5l4.5 4.5L19 7.5" />, { strokeWidth: 2 }),
  edit: d(<path d="M4 20h4L19 9l-4-4L4 16z" />),
  trash: d(<path d="M4 7h16M10 11v6M14 11v6M6 7l1 13h10l1-13M9 7V4h6v3" />),
  copy: d(<><rect x="8" y="8" width="12" height="12" rx="2" /><path d="M16 8V4H4v12h4" /></>),
  export: d(<path d="M12 4v11M7.5 10.5L12 15l4.5-4.5M4 17v3h16v-3" />),
  upload: d(<path d="M12 16V5M7.5 9.5L12 5l4.5 4.5M4 17v3h16v-3" />),
  undo: d(<><path d="M9 14L4 9l5-5" /><path d="M4 9h10.5a5.5 5.5 0 0 1 0 11H11" /></>),
  more: d(<><circle cx="5" cy="12" r="1.6" /><circle cx="12" cy="12" r="1.6" /><circle cx="19" cy="12" r="1.6" /></>, { filled: true }),
  columns: d(<><rect x="4" y="4" width="16" height="16" rx="2" /><path d="M10 4v16M14 4v16" /></>),
  filter: d(<path d="M4 5h16l-6 7.5V19l-4 1.5v-8z" />),
  eye: d(<><path d="M2.5 12S6 5.5 12 5.5 21.5 12 21.5 12 18 18.5 12 18.5 2.5 12 2.5 12z" /><circle cx="12" cy="12" r="3" /></>),
  'eye-off': d(<><path d="M4 4l16 16M9.9 5.8A9.6 9.6 0 0 1 12 5.5c6 0 9.5 6.5 9.5 6.5a17 17 0 0 1-3.1 3.9M14.1 14.2A3 3 0 0 1 9.8 9.9M6.5 7.6A16.5 16.5 0 0 0 2.5 12S6 18.5 12 18.5c1.3 0 2.5-.3 3.6-.8" /></>),
  bolt: d(<path d="M13 3L5 14h6l-1 7 8-11h-6z" />),
  send: d(<path d="M21 3L10 14M21 3l-7 18-4-7-7-4z" />),
  mail: d(<><rect x="3" y="5" width="18" height="14" rx="2" /><path d="M3.5 7.5l8.5 6 8.5-6" /></>),
  link: d(<path d="M10 14a4 4 0 0 0 5.7 0l3-3a4 4 0 0 0-5.7-5.7l-1 1M14 10a4 4 0 0 0-5.7 0l-3 3a4 4 0 0 0 5.7 5.7l1-1" />),
  qrcode: d(<><rect x="4" y="4" width="6" height="6" rx="1" /><rect x="14" y="4" width="6" height="6" rx="1" /><rect x="4" y="14" width="6" height="6" rx="1" /><path d="M14 14h2.5v2.5H14zM20 14v.01M17.5 20H20v-2.5M14 20v.01" /></>),
  // —— 状态 / 提示 ——
  'check-circle': d(<><circle cx="12" cy="12" r="9" /><path d="M8 12.5l3 3 5-6" /></>),
  'x-circle': d(<><circle cx="12" cy="12" r="9" /><path d="M9 9l6 6M15 9l-6 6" /></>),
  info: d(<><circle cx="12" cy="12" r="9" /><path d="M12 11v5.5M12 7.5v.5" /></>),
  help: d(<><circle cx="12" cy="12" r="9" /><path d="M9.5 9.5a2.5 2.5 0 1 1 3.5 2.3c-.6.3-1 .8-1 1.5v.4M12 16.5v.5" /></>),
  warning: d(<><path d="M12 3l9.5 17h-19z" /><path d="M12 10v4.5M12 17v.5" /></>),
  // —— 业务 ——
  user: d(<><circle cx="12" cy="8" r="4" /><path d="M4 21c1.5-4 4.5-6 8-6s6.5 2 8 6" /></>),
  users: d(<><circle cx="9" cy="8" r="3.5" /><path d="M2.5 20c1-3.5 3.5-5.5 6.5-5.5s5.5 2 6.5 5.5M15.5 4.8a3.5 3.5 0 0 1 0 6.4M18 14.8c1.8.8 3 2.6 3.5 5.2" /></>),
  lock: d(<><rect x="5" y="10.5" width="14" height="10" rx="2" /><path d="M8 10.5V7.5a4 4 0 0 1 8 0v3" /></>),
  key: d(<><circle cx="8" cy="15" r="4" /><path d="M11 12l9-9M16 7l3 3M14 9l2 2" /></>),
  shield: d(<><path d="M12 3l8 3v6c0 4.5-3.4 8-8 9-4.6-1-8-4.5-8-9V6z" /><path d="M8.5 12l2.5 2.5 4.5-5" /></>),
  risk: d(<><path d="M12 3l8 3v6c0 4.5-3.4 8-8 9-4.6-1-8-4.5-8-9V6z" /><path d="M12 8v4.5M12 15.5v.5" /></>),
  coin: d(<><circle cx="12" cy="12" r="8.5" /><circle cx="12" cy="12" r="3.5" /></>),
  wallet: d(<><rect x="3" y="6" width="18" height="14" rx="2" /><path d="M3 10h18" /><circle cx="16.5" cy="15" r="1.2" /></>),
  cart: d(<><path d="M3 4h2.5l2 11h11l2-8H6.5" /><circle cx="9" cy="19.5" r="1.3" /><circle cx="17" cy="19.5" r="1.3" /></>),
  calendar: d(<><rect x="3.5" y="5" width="17" height="15.5" rx="2" /><path d="M3.5 10h17M8 3v4M16 3v4" /></>),
  clock: d(<><circle cx="12" cy="12" r="9" /><path d="M12 7v5l3 2" /></>),
  file: d(<><path d="M6 3h8l4 4v14H6z" /><path d="M14 3v4h4" /></>),
  book: d(<path d="M5 4h11a3 3 0 0 1 3 3v13H8a3 3 0 0 1-3-3zM5 17a3 3 0 0 1 3-3h11M9 8h6" />),
  code: d(<path d="M8.5 7L3.5 12l5 5M15.5 7l5 5-5 5" />),
  db: d(<><ellipse cx="12" cy="6" rx="7.5" ry="3" /><path d="M4.5 6v12c0 1.7 3.4 3 7.5 3s7.5-1.3 7.5-3V6M4.5 12c0 1.7 3.4 3 7.5 3s7.5-1.3 7.5-3" /></>),
  server: d(<><rect x="4" y="4" width="16" height="16" rx="2" /><path d="M4 10h16M8 7h.01M8 14h8" /></>),
  chart: d(<path d="M4 20V4M4 20h16M8 16v-5M12 16V8M16 16v-3" />),
  globe: d(<><circle cx="12" cy="12" r="9" /><path d="M3 12h18M12 3c2.5 2.5 3.8 5.5 3.8 9s-1.3 6.5-3.8 9c-2.5-2.5-3.8-5.5-3.8-9S9.5 5.5 12 3z" /></>),
  megaphone: d(<path d="M4 10v4h3l8 4V6l-8 4zM18 9.5a3.5 3.5 0 0 1 0 5M9 14.5V19h3v-3" />),
  tool: d(<path d="M14.5 6a4 4 0 0 0-5.3 5.3L4 16.5 7.5 20l5.2-5.2A4 4 0 0 0 18 9.5l-2.5 2.5-2-2z" />),
} satisfies Record<string, IconDef>;

export type IconName = keyof typeof ICONS;

/** 全部图标名（kitchen 页与类型提示用）。 */
export const ICON_NAMES = Object.keys(ICONS) as IconName[];

export interface IconProps extends Omit<SVGProps<SVGSVGElement>, 'name'> {
  name: IconName;
  /** 像素尺寸；默认 16（.pa-icon）。 */
  size?: number;
  /** 提供后图标带可访问名称；否则视为装饰（aria-hidden）。 */
  title?: string;
}

/** `<Icon name="order" />`：内联 SVG，颜色跟随 currentColor。 */
export function Icon({ name, size, title, className, style, ...rest }: IconProps) {
  const def: IconDef = ICONS[name];
  return (
    <svg
      className={cx('pa-icon', className)}
      viewBox="0 0 24 24"
      strokeWidth={def.strokeWidth ?? 1.8}
      strokeLinecap="round"
      strokeLinejoin="round"
      style={{
        ...(size ? { width: size, height: size } : null),
        ...(def.filled ? { fill: 'currentColor', stroke: 'none' } : null),
        ...style,
      }}
      role={title ? 'img' : undefined}
      aria-label={title}
      aria-hidden={title ? undefined : true}
      focusable="false"
      {...rest}
    >
      {def.body}
    </svg>
  );
}
