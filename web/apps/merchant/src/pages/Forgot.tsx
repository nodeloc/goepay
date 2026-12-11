import { Alert, AuthHead, AuthLayout, Button, ButtonLink, FormField, Icon, PasswordInput, Segmented, TextLink, errorMessage, useApi } from '@goepay/ui';
import { useState, type FormEvent } from 'react';
import { SMS_TEXT, SmsCodeFields } from '../components/SmsCodeFields';
import { CODE, isCode, isMobile } from '../lib/format';
import { BRAND_TEXT, EMAIL_TEXT, EmailCodeFields, PASSWORD_MIN, brandFooter, emailCodeLength, isEmail, useAuthConfig } from './auth/shared';

const T = {
  title: '找回密码',
  sub: '通过注册邮箱收到的验证码重设登录密码',
  subPhone: '通过已验证手机号收到的短信验证码重设登录密码',
  modeLabel: '找回方式',
  modeEmail: '邮箱找回',
  modePhone: '手机号找回',
  smsCodeRequired: '请输入 6 位短信验证码',
  phoneNote: '只支持已验证的手机号（手机号注册或在「安全设置」中绑定过的号码）。',
  password: '新密码',
  passwordHelp: `${PASSWORD_MIN}–128 个字符，建议同时包含字母和数字`,
  mailOff: '平台尚未配置邮件服务，暂时无法通过邮箱找回密码。请联系平台重置登录密码。',
  confirm: '确认新密码',
  codeRequired: `请输入 ${emailCodeLength('reset')} 位邮箱验证码`,
  passwordShort: `密码至少 ${PASSWORD_MIN} 位`,
  confirmMismatch: '两次输入的密码不一致',
  submit: '重设密码',
  remembered: '想起密码了？',
  login: '去登录',
  doneTitle: '密码已重设',
  doneSub: '请使用新密码登录。其它设备上的登录状态已失效。',
  stillTitle: '以下登录方式仍然有效',
  stillBindings: (names: string) => `已绑定的第三方登录：${names}`,
  stillKeyLogin: '「商户 ID + 密钥」登录处于开启状态',
  stillNote: '重设密码不会解除它们。如果不是你本人设置的，请登录后立即到「安全设置」解绑第三方账号，到「API 接入 → 密钥信息」关闭密钥登录并重置密钥。',
  reclaimedTitle: '已为你收回账号',
  reclaimed:
    '这个账号的邮箱此前从未验证过，本次是第一次确认邮箱属于你。为防止他人曾用你的邮箱注册并留下登录方式，系统已解除全部第三方登录绑定与手机号、关闭二次验证与密钥登录，并重置了接口密钥。结算账户、通知接收地址、授权域名没有改动，请登录后逐项核对。',
};

/** `POST /auth/reset-password` 的返回：重设密码后仍然有效的其它登录方式。 */
interface ResetResult {
  bindings?: string[];
  key_login?: boolean;
  reclaimed?: boolean;
}

type Errors = Partial<Record<'email' | 'phone' | 'code' | 'password' | 'confirm', string>>;
type Mode = 'email' | 'phone';

/**
 * 找回密码：`POST /auth/reset-password`，body `{ email, email_code, password }`，
 * 验证码由 `POST /auth/send-code` `{ email, scene: 'reset' }` 发送。
 * 邮件服务不可用（`GET /auth/config` 的 mail_ready 为 false）时表单禁用并给出说明。
 * 短信可用（sms_ready）时另可选「手机号 + 短信验证码」找回（14.4，`scene: 'reset'`）。
 */
export default function Forgot() {
  const api = useApi();
  const config = useAuthConfig();
  const smsReady = config?.sms_ready ?? false;
  // 邮件不可用而短信可用时默认手机号找回
  const [modeState, setMode] = useState<Mode | null>(null);
  const mode: Mode = !smsReady ? 'email' : (modeState ?? (config && !config.mail_ready ? 'phone' : 'email'));
  const mailOff = config ? !config.mail_ready && mode === 'email' : false;
  const [phone, setPhone] = useState('');
  const [email, setEmail] = useState('');
  const [code, setCode] = useState('');
  const [password, setPassword] = useState('');
  const [confirm, setConfirm] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [errors, setErrors] = useState<Errors>({});
  const [done, setDone] = useState<ResetResult | null>(null);

  const onSubmit = async (e: FormEvent) => {
    e.preventDefault();
    if (busy || mailOff) return;
    const fe: Errors = {};
    if (mode === 'email') {
      if (!isEmail(email)) fe.email = EMAIL_TEXT.emailInvalid;
      if (code.length !== emailCodeLength('reset')) fe.code = T.codeRequired;
    } else {
      if (!isMobile(phone)) fe.phone = SMS_TEXT.phoneInvalid;
      if (code.length !== 6) fe.code = T.smsCodeRequired;
    }
    if (password.length < PASSWORD_MIN) fe.password = T.passwordShort;
    if (confirm !== password) fe.confirm = T.confirmMismatch;
    setErrors(fe);
    setError(null);
    if (Object.keys(fe).length > 0) return;
    setBusy(true);
    try {
      const cred = mode === 'email' ? { email: email.trim(), email_code: code } : { phone: phone.trim(), sms_code: code };
      const res = await api.post<ResetResult | null>('/auth/reset-password', { ...cred, password }, { skipAuthRedirect: true });
      setDone(res ?? {});
    } catch (err) {
      if (isCode(err, CODE.badEmailCode)) setErrors({ code: errorMessage(err) });
      else setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <AuthLayout headline={BRAND_TEXT.headline} description={BRAND_TEXT.description} features={BRAND_TEXT.features} footer={brandFooter()}>
      {done ? (
        <div className="gp-auth-form" role="status">
          <Icon name="check-circle" size={40} style={{ color: 'var(--success-text)' }} />
          <AuthHead title={T.doneTitle} sub={T.doneSub} />
          {done.reclaimed && (
            <Alert tone="warning" title={T.reclaimedTitle}>
              {T.reclaimed}
            </Alert>
          )}
          {!done.reclaimed && ((done.bindings?.length ?? 0) > 0 || done.key_login) && (
            <Alert tone="warning" title={T.stillTitle}>
              <ul className="mc-plain-list">
                {(done.bindings?.length ?? 0) > 0 && <li>{T.stillBindings((done.bindings ?? []).join('、'))}</li>}
                {done.key_login && <li>{T.stillKeyLogin}</li>}
              </ul>
              {T.stillNote}
            </Alert>
          )}
          <ButtonLink to="/login" variant="primary" size="lg" block>
            {T.login}
          </ButtonLink>
        </div>
      ) : (
        <form className="gp-auth-form" onSubmit={onSubmit} noValidate>
          <AuthHead title={T.title} sub={mode === 'phone' ? T.subPhone : T.sub} />
          {smsReady && (
            <Segmented<Mode>
              className="gp-segmented-block"
              aria-label={T.modeLabel}
              value={mode}
              onChange={(m) => {
                setMode(m);
                setCode('');
                setErrors({});
                setError(null);
              }}
              options={[
                { value: 'email', label: T.modeEmail },
                { value: 'phone', label: T.modePhone },
              ]}
            />
          )}
          {mailOff && <Alert tone="warning">{T.mailOff}</Alert>}
          {mode === 'email' ? (
            <EmailCodeFields
              disabled={mailOff}
              scene="reset"
              email={email}
              onEmailChange={setEmail}
              code={code}
              onCodeChange={setCode}
              errors={errors}
              onEmailInvalid={(msg) => setErrors((prev) => ({ ...prev, email: msg }))}
            />
          ) : (
            <>
              <SmsCodeFields
                scene="reset"
                size="lg"
                autoFocus
                phone={phone}
                onPhoneChange={setPhone}
                code={code}
                onCodeChange={setCode}
                errors={errors}
                onPhoneInvalid={(msg) => setErrors((prev) => ({ ...prev, phone: msg }))}
              />
              <p className="gp-auth-note">{T.phoneNote}</p>
            </>
          )}
          <FormField label={T.password} error={errors.password} help={T.passwordHelp}>
            <PasswordInput size="lg" icon="lock" name="password" autoComplete="new-password" maxLength={128} disabled={mailOff} value={password} onValueChange={setPassword} />
          </FormField>
          <FormField label={T.confirm} error={errors.confirm}>
            <PasswordInput size="lg" icon="lock" name="password_confirm" autoComplete="new-password" maxLength={128} disabled={mailOff} value={confirm} onValueChange={setConfirm} />
          </FormField>
          {error && <Alert tone="danger">{error}</Alert>}
          <Button type="submit" variant="primary" size="lg" block loading={busy} disabled={mailOff}>
            {T.submit}
          </Button>
          <p className="gp-auth-note">
            {T.remembered}
            <TextLink to="/login">{T.login}</TextLink>
          </p>
        </form>
      )}
    </AuthLayout>
  );
}
