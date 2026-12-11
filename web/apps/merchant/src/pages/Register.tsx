import { Alert, AuthHead, AuthLayout, Button, ButtonLink, FormField, Icon, Input, PasswordInput, Segmented, TextLink, errorMessage, useApi, useSession } from '@goepay/ui';
import { useState, type FormEvent } from 'react';
import { Navigate, useSearchParams } from 'react-router';
import { SMS_TEXT, SmsCodeFields } from '../components/SmsCodeFields';
import { CODE, isCode, isMobile } from '../lib/format';
import { BRAND_TEXT, EMAIL_TEXT, EmailCodeFields, PASSWORD_MIN, brandFooter, isEmail, useAuthConfig } from './auth/shared';

const T = {
  title: '注册商户',
  sub: '用邮箱注册 GoePay 商户账号',
  subPhone: '用手机号注册 GoePay 商户账号',
  subBoth: '用邮箱或手机号注册 GoePay 商户账号',
  modeLabel: '注册方式',
  modeEmail: '邮箱注册',
  modePhone: '手机号注册',
  smsCodeRequired: '请输入 6 位短信验证码',
  smsOff: '短信服务暂不可用，暂时无法用手机号注册。',
  refNote: '你正在通过邀请链接注册。',
  password: '登录密码',
  passwordHelp: `${PASSWORD_MIN}–128 个字符，建议同时包含字母和数字`,
  confirm: '确认密码',
  invite: '邀请码',
  inviteRequired: '请输入邀请码',
  codeRequired: '请输入邮箱验证码',
  passwordShort: `密码至少 ${PASSWORD_MIN} 位`,
  confirmMismatch: '两次输入的密码不一致',
  submit: '注册',
  hasAccount: '已有账号？',
  login: '去登录',
  closedTitle: '暂未开放注册',
  closedSub: '平台当前没有开放商户注册，如需开户请联系平台。',
  reviewNote: '注册后需要平台审核，审核通过后才能发起收款。',
  doneTitle: '注册成功',
  doneSub: (id: number | null, by: string) => (id == null ? `现在可以用${by}和密码登录商户中心。` : `你的商户 ID 是 ${id}，现在可以用${by}和密码登录商户中心。`),
  byEmail: '邮箱',
  byPhone: '手机号',
  doneReview: '账号需要平台审核，审核通过后才能发起收款；在此之前可以先登录完善资料。',
};

type Errors = Partial<Record<'email' | 'code' | 'phone' | 'password' | 'confirm' | 'invite', string>>;
type Mode = 'email' | 'phone';

/**
 * 商户注册：`POST /auth/register`，body `{ email, email_code?, password, invite_code?, ref? }`
 * 或手机号注册 `{ phone, sms_code, password, invite_code?, ref? }`（14.4）。
 * 注册方式（reg_mode）、是否需要邮箱验证码 / 邀请码由 `GET /auth/config` 决定；
 * 地址栏的 `?ref=`（邀请链接里的推广码，13.4）原样带上；注册后不会自动登录。
 */
export default function Register() {
  const api = useApi();
  const { status } = useSession();
  const config = useAuthConfig();
  const [sp] = useSearchParams();
  const [email, setEmail] = useState('');
  const [code, setCode] = useState('');
  const [password, setPassword] = useState('');
  const [confirm, setConfirm] = useState('');
  const [invite, setInvite] = useState(() => sp.get('invite') ?? '');
  const [phone, setPhone] = useState('');
  const [smsCode, setSmsCode] = useState('');
  const [modeState, setMode] = useState<Mode>('email');
  const ref = (sp.get('ref') ?? '').trim().slice(0, 64);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [errors, setErrors] = useState<Errors>({});
  const [done, setDone] = useState<{ id: number | null; review: boolean; by: Mode } | null>(null);

  if (status === 'authenticated') return <Navigate to="/" replace />;

  const regMode = config?.reg_mode ?? 'email';
  const smsReady = config?.sms_ready ?? false;
  const mode: Mode = regMode === 'both' ? modeState : regMode;
  const needCode = config?.reg_email_verify ?? false;
  const needInvite = config?.reg_invite_required ?? false;
  // 不强制邀请码时，只有链接里带了邀请码才显示这一项
  const showInvite = needInvite || Boolean(sp.get('invite'));

  const onSubmit = async (e: FormEvent) => {
    e.preventDefault();
    if (busy || !config) return;
    const fe: Errors = {};
    if (mode === 'email') {
      if (!isEmail(email)) fe.email = EMAIL_TEXT.emailInvalid;
      if (needCode && !code) fe.code = T.codeRequired;
    } else {
      if (!isMobile(phone)) fe.phone = SMS_TEXT.phoneInvalid;
      if (smsCode.length !== 6) fe.code = T.smsCodeRequired;
    }
    if (password.length < PASSWORD_MIN) fe.password = T.passwordShort;
    if (confirm !== password) fe.confirm = T.confirmMismatch;
    if (needInvite && !invite.trim()) fe.invite = T.inviteRequired;
    setErrors(fe);
    setError(null);
    if (Object.keys(fe).length > 0) return;
    setBusy(true);
    try {
      const cred = mode === 'email' ? { email: email.trim(), email_code: needCode ? code : undefined } : { phone: phone.trim(), sms_code: smsCode };
      const res = await api.post<{ id?: number; status?: number } | null>(
        '/auth/register',
        { ...cred, password, invite_code: (showInvite && invite.trim()) || undefined, ref: ref || undefined },
        { skipAuthRedirect: true },
      );
      setDone({ id: res?.id ?? null, review: res?.status === 2, by: mode });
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
          <AuthHead title={T.doneTitle} sub={T.doneSub(done.id, done.by === 'phone' ? T.byPhone : T.byEmail)} />
          {done.review && <Alert tone="warning">{T.doneReview}</Alert>}
          <ButtonLink to="/login" variant="primary" size="lg" block>
            {T.login}
          </ButtonLink>
        </div>
      ) : config && !config.reg_open ? (
        <div className="gp-auth-form">
          <AuthHead title={T.closedTitle} sub={T.closedSub} />
          <ButtonLink to="/login" variant="primary" size="lg" block>
            {T.login}
          </ButtonLink>
        </div>
      ) : (
        <form className="gp-auth-form" onSubmit={onSubmit} noValidate>
          <AuthHead title={T.title} sub={regMode === 'both' ? T.subBoth : regMode === 'phone' ? T.subPhone : T.sub} />
          {ref && <Alert tone="info">{T.refNote}</Alert>}
          {regMode === 'both' && (
            <Segmented<Mode>
              className="gp-segmented-block"
              aria-label={T.modeLabel}
              value={mode}
              onChange={(m) => {
                setMode(m);
                setErrors({});
                setError(null);
              }}
              options={[
                { value: 'email', label: T.modeEmail },
                { value: 'phone', label: T.modePhone },
              ]}
            />
          )}
          {mode === 'email' ? (
            <EmailCodeFields
              scene="register"
              withCode={needCode}
              email={email}
              onEmailChange={setEmail}
              code={code}
              onCodeChange={setCode}
              errors={errors}
              onEmailInvalid={(msg) => setErrors((prev) => ({ ...prev, email: msg }))}
            />
          ) : (
            <>
              {!smsReady && <Alert tone="warning">{T.smsOff}</Alert>}
              <SmsCodeFields
                scene="register"
                size="lg"
                autoFocus
                disabled={!smsReady}
                phone={phone}
                onPhoneChange={setPhone}
                code={smsCode}
                onCodeChange={setSmsCode}
                errors={errors}
                onPhoneInvalid={(msg) => setErrors((prev) => ({ ...prev, phone: msg }))}
              />
            </>
          )}
          <FormField label={T.password} error={errors.password} help={T.passwordHelp}>
            <PasswordInput size="lg" icon="lock" name="password" autoComplete="new-password" maxLength={128} value={password} onValueChange={setPassword} />
          </FormField>
          <FormField label={T.confirm} error={errors.confirm}>
            <PasswordInput size="lg" icon="lock" name="password_confirm" autoComplete="new-password" maxLength={128} value={confirm} onValueChange={setConfirm} />
          </FormField>
          {showInvite && (
            <FormField label={T.invite} required={needInvite} error={errors.invite}>
              <Input size="lg" icon="key" name="invite_code" autoComplete="off" autoCapitalize="none" spellCheck={false} value={invite} onValueChange={setInvite} />
            </FormField>
          )}
          {config?.reg_need_review && <p className="gp-auth-note">{T.reviewNote}</p>}
          {error && <Alert tone="danger">{error}</Alert>}
          <Button type="submit" variant="primary" size="lg" block loading={busy} disabled={!config || (mode === 'phone' && !smsReady)}>
            {T.submit}
          </Button>
          <p className="gp-auth-note">
            {T.hasAccount}
            <TextLink to="/login">{T.login}</TextLink>
          </p>
        </form>
      )}
    </AuthLayout>
  );
}
