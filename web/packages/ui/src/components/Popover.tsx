import { useLayoutEffect, useRef, type CSSProperties, type ReactNode, type RefObject } from 'react';
import { createPortal } from 'react-dom';
import { useLayer, useOutsidePress } from '../hooks/overlay';
import { cx } from '../cx';

export interface PopoverProps {
  open: boolean;
  onClose: () => void;
  /** 锚点元素（通常是触发按钮） */
  anchorRef: RefObject<HTMLElement | null>;
  /** 相对锚点的水平对齐 */
  align?: 'start' | 'end';
  /** 与锚点同宽（Select 用） */
  matchWidth?: boolean;
  /** 打开时是否把焦点移入弹层；菜单/列表自行管理焦点时传 false */
  autoFocus?: boolean;
  className?: string;
  style?: CSSProperties;
  children: ReactNode;
}

const GAP = 4;
const EDGE = 8;

/**
 * 锚定浮层：渲染到 body（不会被表格/弹窗的 overflow 裁剪），fixed 定位，
 * 下方放不下时翻到上方；Esc、点击外部关闭；滚动与缩放时跟随锚点。
 */
export function Popover({ open, onClose, anchorRef, align = 'start', matchWidth, autoFocus = true, className, style, children }: PopoverProps) {
  const ref = useRef<HTMLDivElement>(null);
  useLayer(ref, { active: open, onClose, autoFocus, restoreFocus: true });
  useOutsidePress([ref, anchorRef], open, onClose);

  useLayoutEffect(() => {
    if (!open) return;
    const place = () => {
      const el = ref.current;
      const anchor = anchorRef.current;
      if (!el || !anchor) return;
      const a = anchor.getBoundingClientRect();
      if (matchWidth) el.style.width = `${a.width}px`;
      const w = el.offsetWidth;
      const h = el.offsetHeight;
      const vw = document.documentElement.clientWidth;
      const vh = window.innerHeight;
      let left = align === 'end' ? a.right - w : a.left;
      left = Math.max(EDGE, Math.min(left, vw - w - EDGE));
      let top = a.bottom + GAP;
      if (top + h > vh - EDGE && a.top - GAP - h >= EDGE) top = a.top - GAP - h;
      el.style.transform = `translate(${Math.round(left)}px, ${Math.round(Math.max(EDGE, top))}px)`;
      el.style.visibility = 'visible';
    };
    place();
    window.addEventListener('resize', place);
    window.addEventListener('scroll', place, true);
    return () => {
      window.removeEventListener('resize', place);
      window.removeEventListener('scroll', place, true);
    };
  }, [open, align, matchWidth, anchorRef, children]);

  if (!open) return null;
  return createPortal(
    <div ref={ref} className={cx('gp-popover', className)} style={{ visibility: 'hidden', ...style }} tabIndex={-1}>
      {children}
    </div>,
    document.body,
  );
}
