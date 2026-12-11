import { Alert, Button, FormField, Modal, PasswordInput, TextLink, errorMessage, useSession, type ButtonVariant } from '@goepay/ui';
import { useId, useState, type FormEvent, type ReactNode } from 'react';
import { CODE, isCode } from '../lib/format';
import type { MerchantSession } from '../session';

const T = {
  password: '登录密码',
  passwordHelp: '为保护账户安全，此操作需要验证当前登录密码',
  passwordRequired: '请输入登录密码',
  confirm: '确认',
  cancel: '取消',
  noPasswordTitle: '尚未设置登录密码',
  noPassword: '该账号还没有登录密码，无法进行敏感操作。请先到「安全设置」设置登录密码。',
  goSet: '去设置',
};

export interface SensitiveDialogProps {
  open: boolean;
  onClose: () => void;
  title: ReactNode;
  /** 密码框上方的内容：说明文字或其它表单项 */
  children?: ReactNode;
  confirmText?: string;
  tone?: Extract<ButtonVariant, 'primary' | 'danger'>;
  width?: number;
  /** 提交前校验其它表单项；返回 false 中止 */
  validate?: () => boolean;
  /** 执行操作；抛出的 ApiError 会被展示（密码错误显示在密码框下） */
  onSubmit: (password: string) => Promise<void>;
  /** 本次操作不要求密码（同一个弹窗里的操作有时不需要，如只改 QQ） */
  noPassword?: boolean;
}

/**
 * 需要二次验证登录密码的操作弹窗（接口约定 1.5）。
 * - 422/1101 密码错误：提示在密码框下，不关闭弹窗；
 * - 422/1102 账号没有登录密码：引导去「安全设置」；
 * - 429/1003 被锁定等其它错误：显示在弹窗底部。
 * 密码只保存在组件状态里，弹窗关闭即随组件卸载而清空。
 */
export function SensitiveDialog(props: SensitiveDialogProps) {
  return props.open ? <Body {...props} /> : null;
}

function Body({ onClose, title, children, confirmText = T.confirm, tone = 'primary', width, validate, onSubmit, noPassword }: SensitiveDialogProps) {
  const { session } = useSession<MerchantSession>();
  const formId = useId();
  const [password, setPassword] = useState('');
  const [pwError, setPwError] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [needSet, setNeedSet] = useState(false);

  const missing = !noPassword && (needSet || session?.merchant.has_password === false);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (busy || missing) return;
    setError(null);
    setPwError(null);
    const ok = validate ? validate() : true;
    if (!noPassword && !password) setPwError(T.passwordRequired);
    if (!ok || (!noPassword && !password)) return;
    setBusy(true);
    try {
      await onSubmit(password);
    } catch (err) {
      if (isCode(err, CODE.badPassword)) setPwError(errorMessage(err));
      else if (isCode(err, CODE.noPassword)) setNeedSet(true);
      else setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Modal
      open
      onClose={onClose}
      title={title}
      busy={busy}
      width={width}
      closeOnScrim={false}
      footer={
        <>
          <Button onClick={onClose} disabled={busy}>
            {T.cancel}
          </Button>
          <Button type="submit" form={formId} variant={tone} loading={busy} disabled={missing}>
            {confirmText}
          </Button>
        </>
      }
    >
      <form id={formId} className="mc-form" onSubmit={submit} noValidate>
        {children}
        {missing ? (
          <Alert tone="warning" title={T.noPasswordTitle} action={<TextLink to="/account/security">{T.goSet}</TextLink>}>
            {T.noPassword}
          </Alert>
        ) : (
          !noPassword && (
            <FormField label={T.password} required error={pwError} help={T.passwordHelp}>
              <PasswordInput name="current-password" autoComplete="current-password" value={password} onValueChange={setPassword} data-autofocus={children ? undefined : true} />
            </FormField>
          )
        )}
        {error && <Alert tone="danger">{error}</Alert>}
      </form>
    </Modal>
  );
}
