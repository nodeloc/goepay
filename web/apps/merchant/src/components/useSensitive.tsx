import type { ApplyAuthorize, ApplyConfirm } from '@goepay/ui';
import { useCallback, useState, type ReactNode } from 'react';
import { CODE, isCode } from '../lib/format';
import { SensitiveDialog } from './SensitiveDialog';

interface Pending {
  ask: ApplyConfirm;
  send: (extra: Record<string, unknown>) => Promise<void>;
  resolve: (done: boolean) => void;
  reject: (err: unknown) => void;
}

/** 与密码有关的错误：留在弹窗里提示并允许重输。 */
const passwordError = (err: unknown) => isCode(err, CODE.badPassword) || isCode(err, CODE.noPassword) || isCode(err, CODE.locked);

/**
 * 以 Promise 方式使用 SensitiveDialog：`const [authorize, dialog] = useSensitive()`，把 `dialog` 渲染在页面里。
 * 与密码无关的错误会关闭弹窗并抛给调用方（如进件表单要定位到出错的字段）。
 */
export function useSensitive(): [ApplyAuthorize, ReactNode] {
  const [p, setP] = useState<Pending | null>(null);
  const authorize = useCallback<ApplyAuthorize>((ask, send) => new Promise((resolve, reject) => setP({ ask, send, resolve, reject })), []);
  const dialog = p && (
    <SensitiveDialog
      open
      title={p.ask.title}
      confirmText={p.ask.confirmText}
      tone={p.ask.tone}
      onClose={() => {
        setP(null);
        p.resolve(false);
      }}
      onSubmit={async (password) => {
        try {
          await p.send({ password });
        } catch (err) {
          if (passwordError(err)) throw err;
          setP(null);
          p.reject(err);
          return;
        }
        setP(null);
        p.resolve(true);
      }}
    >
      {p.ask.content ? <p className="mc-hint">{p.ask.content}</p> : undefined}
    </SensitiveDialog>
  );
  return [authorize, dialog];
}
