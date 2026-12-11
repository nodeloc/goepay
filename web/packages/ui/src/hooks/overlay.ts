import { useEffect, useLayoutEffect, useRef, type RefObject } from 'react';

const FOCUSABLE =
  'a[href],button:not([disabled]),input:not([disabled]):not([type=hidden]),select:not([disabled]),textarea:not([disabled]),[tabindex]:not([tabindex="-1"])';

/** 容器内可聚焦元素（按 DOM 顺序，忽略不可见的）。 */
export function focusableIn(root: HTMLElement): HTMLElement[] {
  return Array.from(root.querySelectorAll<HTMLElement>(FOCUSABLE)).filter(
    (el) => el.getClientRects().length > 0 && el.getAttribute('aria-hidden') !== 'true',
  );
}

/** 弹层栈：只有最上层弹层响应 Esc / 焦点陷阱。 */
const stack: symbol[] = [];

function useLatest<T>(value: T): RefObject<T> {
  const ref = useRef(value);
  useLayoutEffect(() => {
    ref.current = value;
  });
  return ref;
}

export interface LayerOptions {
  active: boolean;
  /** Esc 或需要关闭时调用 */
  onClose?: () => void;
  /** 是否把 Tab 焦点限制在容器内（Modal / Drawer 为 true，菜单类为 false） */
  trap?: boolean;
  /** 打开时是否自动聚焦容器内首个元素（或 [data-autofocus]） */
  autoFocus?: boolean;
  /** 关闭后是否把焦点还给打开前的元素 */
  restoreFocus?: boolean;
}

/**
 * 弹层的键盘行为：Esc 关闭、焦点陷阱、打开时聚焦、关闭时归还焦点。
 * 传入弹层容器的 ref。
 */
export function useLayer(ref: RefObject<HTMLElement | null>, opts: LayerOptions): void {
  const { active, trap = false, autoFocus = true, restoreFocus = true } = opts;
  const onClose = useLatest(opts.onClose);

  useEffect(() => {
    if (!active) return;
    const id = Symbol('layer');
    stack.push(id);
    const prev = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    const node = ref.current;

    if (autoFocus && node) {
      const target = node.querySelector<HTMLElement>('[data-autofocus]') ?? focusableIn(node)[0] ?? node;
      target.focus({ preventScroll: true });
    }

    const onKey = (e: KeyboardEvent) => {
      if (stack[stack.length - 1] !== id) return;
      if (e.key === 'Escape') {
        if (onClose.current) {
          e.stopPropagation();
          e.preventDefault();
          onClose.current();
        }
        return;
      }
      if (e.key !== 'Tab' || !trap || !node) return;
      const items = focusableIn(node);
      if (items.length === 0) {
        e.preventDefault();
        node.focus();
        return;
      }
      const first = items[0];
      const last = items[items.length - 1];
      const cur = document.activeElement;
      if (!node.contains(cur)) {
        e.preventDefault();
        first.focus();
      } else if (e.shiftKey && cur === first) {
        e.preventDefault();
        last.focus();
      } else if (!e.shiftKey && cur === last) {
        e.preventDefault();
        first.focus();
      }
    };
    document.addEventListener('keydown', onKey, true);
    return () => {
      document.removeEventListener('keydown', onKey, true);
      const i = stack.indexOf(id);
      if (i >= 0) stack.splice(i, 1);
      if (restoreFocus && prev && prev.isConnected) prev.focus({ preventScroll: true });
    };
  }, [active, trap, autoFocus, restoreFocus, ref, onClose]);
}

let locks = 0;
let savedOverflow = '';
let savedPadding = '';

/** 打开模态层时锁定页面滚动（支持嵌套）。 */
export function useBodyScrollLock(active: boolean): void {
  useEffect(() => {
    if (!active) return;
    if (locks === 0) {
      const gap = window.innerWidth - document.documentElement.clientWidth;
      savedOverflow = document.body.style.overflow;
      savedPadding = document.body.style.paddingRight;
      document.body.style.overflow = 'hidden';
      if (gap > 0) document.body.style.paddingRight = `${gap}px`;
    }
    locks++;
    return () => {
      locks--;
      if (locks === 0) {
        document.body.style.overflow = savedOverflow;
        document.body.style.paddingRight = savedPadding;
      }
    };
  }, [active]);
}

/** 点击（按下）在给定元素之外时回调。 */
export function useOutsidePress(
  refs: RefObject<HTMLElement | null>[],
  active: boolean,
  onOutside: () => void,
): void {
  const cb = useLatest(onOutside);
  const list = useLatest(refs);
  useEffect(() => {
    if (!active) return;
    const onDown = (e: PointerEvent) => {
      const t = e.target as Node | null;
      if (!t) return;
      if (list.current.some((r) => r.current?.contains(t))) return;
      cb.current();
    };
    document.addEventListener('pointerdown', onDown, true);
    return () => document.removeEventListener('pointerdown', onDown, true);
  }, [active, cb, list]);
}

export { useLatest };
