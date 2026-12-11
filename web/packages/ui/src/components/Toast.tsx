import { useSyncExternalStore, type ReactNode } from 'react';
import { createPortal } from 'react-dom';
import { Icon, type IconName } from '../icons/Icon';
import { ConfirmHost } from './Modal';
import { M } from '../locale';

export type ToastTone = 'success' | 'info' | 'warning' | 'danger';

interface ToastItem {
  id: number;
  tone: ToastTone;
  message: ReactNode;
}

let items: ToastItem[] = [];
let seq = 0;
const subs = new Set<() => void>();
const emit = () => subs.forEach((s) => s());

function push(message: ReactNode, tone: ToastTone, duration?: number): number {
  const id = ++seq;
  items = [...items.slice(-4), { id, tone, message }];
  emit();
  const ms = duration ?? (tone === 'danger' ? 5000 : 3000);
  if (ms > 0) setTimeout(() => dismiss(id), ms);
  return id;
}

function dismiss(id: number): void {
  if (!items.some((t) => t.id === id)) return;
  items = items.filter((t) => t.id !== id);
  emit();
}

/**
 * 轻提示。`toast.success('已保存')`、`toast.error('操作失败')`、`toast.info()`、`toast.warning()`。
 * 第二个参数为停留毫秒数（0 = 不自动关闭）。需要应用根部挂载 `<OverlayHost />`。
 */
export const toast = {
  success: (message: ReactNode, duration?: number) => push(message, 'success', duration),
  error: (message: ReactNode, duration?: number) => push(message, 'danger', duration),
  info: (message: ReactNode, duration?: number) => push(message, 'info', duration),
  warning: (message: ReactNode, duration?: number) => push(message, 'warning', duration),
  dismiss,
};

const ICON: Record<ToastTone, IconName> = { success: 'check-circle', info: 'info', warning: 'warning', danger: 'x-circle' };

const subscribe = (cb: () => void) => {
  subs.add(cb);
  return () => subs.delete(cb);
};

/** 内部：toast 容器。 */
export function Toaster() {
  const list = useSyncExternalStore(subscribe, () => items, () => items);
  return createPortal(
    <div className="gp-toaster">
      <div className="pa-toasts" role="region" aria-label={M.common.notice}>
        {list.map((t) => (
          <div key={t.id} className={`pa-toast pa-toast--${t.tone}`} role={t.tone === 'danger' ? 'alert' : 'status'}>
            <Icon name={ICON[t.tone]} />
            <span>{t.message}</span>
            <button type="button" className="gp-toast-close" aria-label={M.common.closeNotice} onClick={() => dismiss(t.id)}>
              <Icon name="close" size={10} />
            </button>
          </div>
        ))}
      </div>
    </div>,
    document.body,
  );
}

/** 全局弹层宿主：toast + 命令式 confirm。每个应用根部挂一次。 */
export function OverlayHost() {
  return (
    <>
      <Toaster />
      <ConfirmHost />
    </>
  );
}
