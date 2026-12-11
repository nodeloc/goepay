import { Alert, AuthHead, AuthLayout, Button, FormField, Input, PasswordInput, errorMessage, isTotpRequired, useSession } from '@goepay/ui';
import { useRef, useState, type FormEvent } from 'react';
import { Navigate, useSearchParams } from 'react-router';

/** 文案（对应 design/admin/Login.dc.html）。 */
const T = {
  headline: ['一个后台，', '管好收款、结算与商户'],
  description: '支付宝、微信支付等通道统一接入。订单实时到账，结算自动对账，通道异常第一时间提醒。',
  features: ['多通道轮询，单通道故障自动切换', '按商户与商户组单独配置费率', '登录与关键操作全程留痕'],
  title: '登录管理后台',
  sub: '使用管理员账号登录 GoePay 支付管理中心',
  username: '账号',
  password: '密码',
  totp: '动态验证码',
  totpPlaceholder: '未开启二次验证可留空',
  totpRequired: '该账号已开启二次验证，请输入 6 位动态验证码',
  usernameRequired: '请输入账号',
  passwordRequired: '请输入密码',
  submit: '登录',
  note: '连续多次输错密码，账号将被临时锁定',
};

/** 只接受站内相对路径，避免开放重定向。 */
function safeRedirect(v: string | null): string {
  return v && v.startsWith('/') && !v.startsWith('//') && !v.startsWith('/login') ? v : '/';
}

export default function Login() {
  const { status, login } = useSession();
  const [sp] = useSearchParams();
  const [username, setUsername] = useState('');
  const [password, setPassword] = useState('');
  const [totp, setTotp] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [fieldError, setFieldError] = useState<{ username?: string; password?: string; totp?: string }>({});
  const totpRef = useRef<HTMLInputElement>(null);

  if (status === 'authenticated') return <Navigate to={safeRedirect(sp.get('redirect'))} replace />;

  const onSubmit = async (e: FormEvent) => {
    e.preventDefault();
    if (busy) return;
    const fe: typeof fieldError = {};
    if (!username.trim()) fe.username = T.usernameRequired;
    if (!password) fe.password = T.passwordRequired;
    setFieldError(fe);
    setError(null);
    if (fe.username || fe.password) return;
    setBusy(true);
    try {
      await login({ username: username.trim(), password, totp_code: totp.trim() || undefined });
    } catch (err) {
      if (isTotpRequired(err) && !totp.trim()) {
        setFieldError({ totp: T.totpRequired });
        totpRef.current?.focus();
      } else {
        setError(errorMessage(err));
      }
    } finally {
      setBusy(false);
    }
  };

  return (
    <AuthLayout headline={T.headline} description={T.description} features={T.features} footer={`© ${new Date().getFullYear()} GoePay`}>
      <form className="gp-auth-form" onSubmit={onSubmit} noValidate>
        <AuthHead title={T.title} sub={T.sub} />
        <FormField label={T.username} error={fieldError.username}>
          <Input size="lg" icon="user" name="username" autoComplete="username" autoCapitalize="none" spellCheck={false} autoFocus value={username} onValueChange={setUsername} />
        </FormField>
        <FormField label={T.password} error={fieldError.password}>
          <PasswordInput size="lg" icon="lock" name="password" autoComplete="current-password" value={password} onValueChange={setPassword} />
        </FormField>
        <FormField label={T.totp} error={fieldError.totp}>
          <Input
            ref={totpRef}
            size="lg"
            icon="shield"
            name="totp_code"
            inputMode="numeric"
            autoComplete="one-time-code"
            maxLength={6}
            placeholder={T.totpPlaceholder}
            value={totp}
            onValueChange={(v) => setTotp(v.replace(/\D/g, ''))}
          />
        </FormField>
        {error && <Alert tone="danger">{error}</Alert>}
        <Button type="submit" variant="primary" size="lg" block loading={busy}>
          {T.submit}
        </Button>
        <p className="gp-auth-note">{T.note}</p>
      </form>
    </AuthLayout>
  );
}
