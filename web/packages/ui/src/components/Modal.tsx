import { useId, useRef, useState, useSyncExternalStore, type CSSProperties, type ReactNode } from 'react';
import { createPortal } from 'react-dom';
import { cx } from '../cx';
import { useBodyScrollLock, useLayer } from '../hooks/overlay';
import { Button, IconButton, type ButtonVariant } from './Button';
import { M } from '../locale';

export interface ModalProps {
  open: boolean;
  /** Esc、点遮罩、点右上角关闭时调用 */
  onClose: () => void;
  title: ReactNode;
  children?: ReactNode;
  /** 底部按钮区（右对齐）；不传则没有底栏 */
  footer?: ReactNode;
  /** 弹窗宽度，默认 480 */
  width?: number;
  /** 点击遮罩是否关闭，默认 true；表单弹窗建议 false 防误触 */
  closeOnScrim?: boolean;
  /** 提交中等场景禁止关闭 */
  busy?: boolean;
  className?: string;
  bodyStyle?: CSSProperties;
}

/**
 * 模态弹窗（.pa-scrim + .pa-modal）。焦点陷阱、Esc 关闭、关闭后焦点归还、锁定页面滚动。
 * 需要默认聚焦的元素加 `data-autofocus`。
 */
export function Modal({ open, onClose, title, children, footer, width, closeOnScrim = true, busy, className, bodyStyle }: ModalProps) {
  const ref = useRef<HTMLDivElement>(null);
  const titleId = useId();
  const close = busy ? undefined : onClose;
  useLayer(ref, { active: open, onClose: close, trap: true });
  useBodyScrollLock(open);
  if (!open) return null;
  return createPortal(
    <div
      className="pa-scrim gp-overlay"
      onPointerDown={(e) => {
        if (closeOnScrim && e.target === e.currentTarget) close?.();
      }}
    >
      <div
        ref={ref}
        className={cx('pa-modal', className)}
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        tabIndex={-1}
        style={width ? ({ '--gp-modal-w': `${width}px` } as CSSProperties) : undefined}
      >
        <div className="pa-modal-head">
          <h3 id={titleId}>{title}</h3>
          <IconButton icon="close" label={M.common.close} variant="ghost" size="sm" onClick={close} disabled={busy} />
        </div>
        <div className="pa-modal-body" style={bodyStyle}>
          {children}
        </div>
        {footer && <div className="pa-modal-foot">{footer}</div>}
      </div>
    </div>,
    document.body,
  );
}

export interface DrawerProps {
  open: boolean;
  onClose: () => void;
  title: ReactNode;
  children?: ReactNode;
  footer?: ReactNode;
  /** 抽屉宽度，默认 480；窄屏自动占满 */
  width?: number;
  side?: 'right' | 'left';
  closeOnScrim?: boolean;
  busy?: boolean;
  className?: string;
}

/** 侧边抽屉：适合详情预览、较长的编辑表单。交互同 Modal。 */
export function Drawer({ open, onClose, title, children, footer, width, side = 'right', closeOnScrim = true, busy, className }: DrawerProps) {
  const ref = useRef<HTMLDivElement>(null);
  const titleId = useId();
  const close = busy ? undefined : onClose;
  useLayer(ref, { active: open, onClose: close, trap: true });
  useBodyScrollLock(open);
  if (!open) return null;
  return createPortal(
    <div
      className="pa-scrim gp-overlay gp-overlay--drawer"
      onPointerDown={(e) => {
        if (closeOnScrim && e.target === e.currentTarget) close?.();
      }}
    >
      <div
        ref={ref}
        className={cx('gp-drawer', side === 'left' && 'gp-drawer--left', className)}
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        tabIndex={-1}
        style={width ? ({ '--gp-drawer-w': `${width}px` } as CSSProperties) : undefined}
      >
        <div className="pa-modal-head">
          <h3 id={titleId}>{title}</h3>
          <IconButton icon="close" label={M.common.close} variant="ghost" size="sm" onClick={close} disabled={busy} />
        </div>
        <div className="pa-modal-body">{children}</div>
        {footer && <div className="pa-modal-foot">{footer}</div>}
      </div>
    </div>,
    document.body,
  );
}

export interface ConfirmDialogProps {
  open: boolean;
  title: ReactNode;
  /** 说明文字 */
  children?: ReactNode;
  confirmText?: string;
  cancelText?: string;
  /** 确认按钮色调：破坏性操作用 danger */
  tone?: Extract<ButtonVariant, 'primary' | 'danger' | 'success'>;
  /** 返回 Promise 时按钮自动进入 loading，resolve 后由调用方关闭；reject 时保持打开 */
  onConfirm: () => void | Promise<unknown>;
  onCancel: () => void;
}

/** 二次确认弹窗（受控）。命令式用法见 `confirm()`。 */
export function ConfirmDialog({ open, title, children, confirmText = M.common.confirm, cancelText = M.common.cancel, tone = 'primary', onConfirm, onCancel }: ConfirmDialogProps) {
  const [busy, setBusy] = useState(false);
  const run = async () => {
    try {
      setBusy(true);
      await onConfirm();
    } finally {
      setBusy(false);
    }
  };
  return (
    <Modal
      open={open}
      onClose={onCancel}
      title={title}
      busy={busy}
      width={420}
      closeOnScrim={false}
      footer={
        <>
          <Button onClick={onCancel} disabled={busy}>
            {cancelText}
          </Button>
          <Button variant={tone} loading={busy} onClick={run} data-autofocus>
            {confirmText}
          </Button>
        </>
      }
    >
      {children}
    </Modal>
  );
}

// ---- 命令式 confirm()：由 <OverlayHost /> 渲染 ----

export interface ConfirmOptions {
  title: ReactNode;
  content?: ReactNode;
  confirmText?: string;
  cancelText?: string;
  tone?: ConfirmDialogProps['tone'];
}

interface Pending extends ConfirmOptions {
  id: number;
  resolve: (ok: boolean) => void;
}

let pending: Pending[] = [];
let seq = 0;
const subs = new Set<() => void>();
const emit = () => subs.forEach((s) => s());

/**
 * 命令式确认：`if (await confirm({ title: '确认退款？', tone: 'danger' })) { ... }`
 * 需要应用根部挂载 `<OverlayHost />`（基座的 AppProviders 已挂）。
 */
export function confirm(options: ConfirmOptions): Promise<boolean> {
  return new Promise((resolve) => {
    pending = [...pending, { ...options, id: ++seq, resolve }];
    emit();
  });
}

function settle(id: number, ok: boolean) {
  const p = pending.find((x) => x.id === id);
  if (!p) return;
  pending = pending.filter((x) => x.id !== id);
  p.resolve(ok);
  emit();
}

const subscribe = (cb: () => void) => {
  subs.add(cb);
  return () => subs.delete(cb);
};

/** 内部：渲染命令式确认弹窗。 */
export function ConfirmHost() {
  const list = useSyncExternalStore(subscribe, () => pending, () => pending);
  return (
    <>
      {list.map((p) => (
        <ConfirmDialog key={p.id} open title={p.title} confirmText={p.confirmText} cancelText={p.cancelText} tone={p.tone} onConfirm={() => settle(p.id, true)} onCancel={() => settle(p.id, false)}>
          {p.content}
        </ConfirmDialog>
      ))}
    </>
  );
}
