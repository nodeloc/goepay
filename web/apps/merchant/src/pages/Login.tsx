import { Alert, AuthHead, AuthLayout, Button, FormField, Input, PasswordInput, PayMethod, Segmented, TextLink, errorMessage, isTotpRequired, toast, useApi, useSession, ApiError } from '@goepay/ui';
import { useState, type FormEvent } from 'react';
import { Navigate, useLocation, useSearchParams } from 'react-router';
import { SMS_TEXT, SmsCodeFields } from '../components/SmsCodeFields';
import { CODE, isCode, isMobile } from '../lib/format';
import { OAuthQrDialog, PROVIDER_MARK, PROVIDER_NAME, fromServerNext, startLogin, useApplyLogin } from '../lib/oauth';
import type { OAuthFinish, OAuthProvider, OAuthStart } from '../types';
import { BRAND_TEXT, PASSWORD_MIN, brandFooter, safeRedirect, useAuthConfig } from './auth/shared';

/** 文案。版式沿用 design/admin/Login.dc.html 的设计语言。 */
const T = {
  title: '登录商户中心',
  sub: '使用商户账号登录 GoePay 商户中心',
  modeLabel: '登录方式',
  modePassword: '密码登录',
  modeSms: '短信登录',
  modeKey: '商户ID + 密钥登录',
  modeKeyShort: '密钥登录',
  account: '账号',
  accountPlaceholder: '邮箱或手机号',
  password: '密码',
  pid: '商户 ID',
  pidPlaceholder: '纯数字的商户号',
  key: '商户密钥',
  keyHelp: '即 API 接入页里的商户密钥；需商户已开启密钥登录',
  accountRequired: '请输入邮箱或手机号',
  passwordRequired: '请输入密码',
  pidRequired: '请输入商户 ID',
  pidInvalid: '商户 ID 应为纯数字',
  keyRequired: '请输入商户密钥',
  codeRequired: '请输入 6 位短信验证码',
  smsNote: '短信登录只支持已验证的手机号（手机号注册或在「安全设置」中绑定过的号码）。',
  submit: '登录',
  forgot: '忘记密码？',
  noAccount: '还没有账号？',
  register: '注册商户',
  others: '其它登录方式',
  oauthLogin: (p: string) => `${p}登录`,
  // 二次验证
  totpTitle: '二次验证',
  totpSub: '该账号已开启二次验证，请打开身份验证器 App，输入 6 位动态验证码',
  totp: '动态验证码',
  totpRequired: '请输入 6 位动态验证码',
  totpSubmit: '验证并登录',
  back: '返回上一步',
  // 第三方账号未绑定
  bindBanner: (p: string, nick: string) => `用「账号 + 登录密码」登录成功后将自动绑定${p}${nick ? `（${nick}）` : ''}；其它登录方式不会绑定。`,
  bindCancel: '不绑定',
  bound: (p: string) => `已绑定${p}，下次可以直接用${p}登录`,
  unboundTitle: (p: string) => `该${p}尚未绑定商户账号`,
  unboundSub: (p: string, nick: string) => `${nick ? `${p}账号「${nick}」` : `这个${p}账号`}还没有绑定任何商户。你可以登录已有账号完成绑定。`,
  unboundSubReg: '也可以直接用它注册一个新的商户账号。',
  unboundLogin: '登录已有账号并绑定',
  unboundRegister: '注册新账号',
  unboundExpire: '绑定授权 10 分钟内有效，超时需要重新授权。',
  regTitle: '注册新商户',
  regSub: (p: string) => `用${p}账号直接注册，注册后可在「账户设置」里补充邮箱或手机号。`,
  regPassword: '设置登录密码',
  regPasswordHelp: `${PASSWORD_MIN}–128 个字符，建议同时包含字母和数字`,
  regConfirm: '确认密码',
  regInvite: '邀请码',
  regInviteRequired: '请输入邀请码',
  regShort: `密码至少 ${PASSWORD_MIN} 位`,
  regMismatch: '两次输入的密码不一致',
  regSubmit: '注册并登录',
  canceled: (p: string) => `${p}授权未完成`,
  ticketExpired: '第三方授权已过期，请重新发起',
};

type Mode = 'password' | 'sms' | 'key';
type Step = 'credentials' | 'totp' | 'ticket' | 'unbound' | 'oauth-register';
type Errors = Partial<Record<'account' | 'password' | 'pid' | 'key' | 'phone' | 'code' | 'totp' | 'confirm' | 'invite', string>>;

/** 第三方账号未绑定时拿到的票据（14.6 finish → unbound）。 */
interface BindState {
  ticket: string;
  provider: OAuthProvider;
  nickname: string;
  canRegister: boolean;
}

interface LoginResult {
  merchant: unknown;
  permissions: string[];
  csrf_token: string;
  bound?: OAuthProvider;
  bind_error?: string;
}

/** 回调页（/oauth/callback）带过来的结果：`navigate('/login', { state: { oauth } })`。 */
interface LocationState {
  oauth?: OAuthFinish;
}

export default function Login() {
  const api = useApi();
  const { status } = useSession();
  const applyLogin = useApplyLogin();
  const [sp] = useSearchParams();
  const loc = useLocation();
  const config = useAuthConfig();
  // 系统关闭了密钥登录 / 注册时收起对应入口（开关加载完成前按开放渲染）
  const keyLoginOpen = config?.key_login_open ?? true;
  const smsOpen = config?.sms_login_open ?? false;
  const regOpen = config?.reg_open ?? true;
  const oauthProviders = (['wechat', 'alipay'] as const).filter((p) => (p === 'wechat' ? config?.oauth_wechat : config?.oauth_alipay));

  const initial = (loc.state as LocationState | null)?.oauth;
  const [modeState, setMode] = useState<Mode>('password');
  const mode: Mode = (modeState === 'key' && !keyLoginOpen) || (modeState === 'sms' && !smsOpen) ? 'password' : modeState;
  const [step, setStep] = useState<Step>(() => (initial?.status === 'totp' ? 'ticket' : initial?.status === 'unbound' ? 'unbound' : 'credentials'));
  const [ticket, setTicket] = useState(() => (initial?.status === 'totp' ? (initial.login_ticket ?? '') : ''));
  const [bind, setBind] = useState<BindState | null>(() =>
    initial?.status === 'unbound' && initial.bind_ticket ? { ticket: initial.bind_ticket, provider: initial.provider, nickname: initial.nickname ?? '', canRegister: initial.can_register === true } : null,
  );
  const [account, setAccount] = useState('');
  const [password, setPassword] = useState('');
  const [pid, setPid] = useState('');
  const [key, setKey] = useState('');
  const [phone, setPhone] = useState('');
  const [smsCode, setSmsCode] = useState('');
  const [totp, setTotp] = useState('');
  const [regPassword, setRegPassword] = useState('');
  const [regConfirm, setRegConfirm] = useState('');
  const [regInvite, setRegInvite] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [errors, setErrors] = useState<Errors>({});
  const [dest, setDest] = useState<string | null>(null);
  const [qr, setQr] = useState<{ provider: OAuthProvider; start: OAuthStart } | null>(null);
  const [oauthBusy, setOauthBusy] = useState<OAuthProvider | null>(null);

  if (status === 'authenticated') return <Navigate to={dest ?? safeRedirect(sp.get('redirect'))} replace />;

  const redirect = safeRedirect(sp.get('redirect'));

  /** 登录成功：写入会话；带了 bind_ticket 时提示绑定结果。 */
  const done = (res: LoginResult, to = redirect) => {
    if (res.bound) toast.success(T.bound(PROVIDER_NAME[res.bound]));
    if (res.bind_error) toast.warning(res.bind_error, 8000);
    setDest(to);
    applyLogin(res);
  };

  const credentials = (): Record<string, unknown> => {
    if (mode === 'sms') return { phone: phone.trim(), sms_code: smsCode };
    return mode === 'password' ? { account: account.trim(), password } : { pid: Number(pid.trim()), key: key.trim() };
  };

  const validate = (): Errors => {
    const fe: Errors = {};
    if (step === 'ticket') return fe;
    if (mode === 'password') {
      if (!account.trim()) fe.account = T.accountRequired;
      if (!password) fe.password = T.passwordRequired;
    } else if (mode === 'sms') {
      if (!isMobile(phone)) fe.phone = SMS_TEXT.phoneInvalid;
      if (smsCode.length !== 6) fe.code = T.codeRequired;
    } else {
      if (!pid.trim()) fe.pid = T.pidRequired;
      else if (!/^\d+$/.test(pid.trim())) fe.pid = T.pidInvalid;
      if (!key.trim()) fe.key = T.keyRequired;
    }
    return fe;
  };

  const onSubmit = async (e: FormEvent) => {
    e.preventDefault();
    if (busy) return;
    setError(null);
    const fe = validate();
    if ((step === 'totp' || step === 'ticket') && totp.length !== 6) fe.totp = T.totpRequired;
    setErrors(fe);
    if (Object.keys(fe).length > 0) return;
    setBusy(true);
    try {
      // 票据登录（短信 / 第三方登录遇到二次验证）只提交票据与动态码；密码 / 密钥登录重新提交凭据 + 动态码
      const body: Record<string, unknown> = step === 'ticket' ? { login_ticket: ticket, totp_code: totp } : { ...credentials(), totp_code: step === 'totp' ? totp : undefined };
      if (bind) body.bind_ticket = bind.ticket;
      done(await api.post<LoginResult>('/auth/login', body, { skipAuthRedirect: true }));
    } catch (err) {
      const t = err instanceof ApiError && err.data && typeof err.data === 'object' ? (err.data as { login_ticket?: string }).login_ticket : undefined;
      if (isTotpRequired(err) && step === 'credentials') {
        // 凭据已通过，进入第二步
        setTotp('');
        if (t) {
          setTicket(t);
          setStep('ticket');
        } else setStep('totp');
      } else if (isTotpRequired(err)) {
        if (t) setTicket(t);
        setErrors({ totp: errorMessage(err) });
      } else if (step === 'ticket' && err instanceof ApiError && err.status === 401) {
        // 票据失效：回到第一步
        setStep('credentials');
        setTicket('');
        setTotp('');
        setError(errorMessage(err));
      } else if (isCode(err, CODE.badEmailCode) && mode === 'sms') {
        setErrors({ code: errorMessage(err) });
      } else if (isCode(err, CODE.bindTicket)) {
        setBind(null);
        setError(errorMessage(err));
      } else {
        setError(errorMessage(err));
      }
    } finally {
      setBusy(false);
    }
  };

  const switchMode = (m: Mode) => {
    setMode(m);
    setErrors({});
    setError(null);
  };

  const backToCredentials = () => {
    setStep('credentials');
    setTicket('');
    setTotp('');
    setErrors({});
    setError(null);
  };

  // ---------- 第三方登录 ----------

  /** finish 的结果（扫码弹窗或回调页）。 */
  const onOAuthResult = (res: OAuthFinish) => {
    setQr(null);
    setError(null);
    switch (res.status) {
      case 'login':
        done(res as unknown as LoginResult, fromServerNext(res.next, redirect));
        break;
      case 'totp':
        setTicket(res.login_ticket ?? '');
        setTotp('');
        setErrors({});
        setStep('ticket');
        break;
      case 'unbound':
        setBind({ ticket: res.bind_ticket ?? '', provider: res.provider, nickname: res.nickname ?? '', canRegister: res.can_register === true });
        setStep('unbound');
        break;
      case 'canceled':
        setError(res.message || T.canceled(PROVIDER_NAME[res.provider]));
        break;
      default:
        break;
    }
  };

  const oauth = async (p: OAuthProvider) => {
    if (oauthBusy) return;
    setOauthBusy(p);
    setError(null);
    try {
      const next = redirect === '/' ? undefined : redirect;
      const start = await startLogin(api, p, next);
      if (start.qrcode) {
        setQr({ provider: p, start });
        setOauthBusy(null);
      } else {
        window.location.assign(start.authorize_url);
      }
    } catch (err) {
      setError(errorMessage(err));
      setOauthBusy(null);
    }
  };

  const oauthRegister = async (e: FormEvent) => {
    e.preventDefault();
    if (busy || !bind) return;
    const fe: Errors = {};
    if (regPassword.length < PASSWORD_MIN) fe.password = T.regShort;
    if (regConfirm !== regPassword) fe.confirm = T.regMismatch;
    if (config?.reg_invite_required && !regInvite.trim()) fe.invite = T.regInviteRequired;
    setErrors(fe);
    setError(null);
    if (Object.keys(fe).length > 0) return;
    setBusy(true);
    try {
      done(await api.post<LoginResult>('/auth/oauth/register', { bind_ticket: bind.ticket, password: regPassword, invite_code: regInvite.trim() || undefined }, { skipAuthRedirect: true }));
    } catch (err) {
      if (isCode(err, CODE.bindTicket)) {
        setBind(null);
        setStep('credentials');
        setError(T.ticketExpired);
      } else setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  const modeOptions = [
    { value: 'password' as const, label: T.modePassword },
    ...(smsOpen ? [{ value: 'sms' as const, label: T.modeSms }] : []),
    ...(keyLoginOpen ? [{ value: 'key' as const, label: smsOpen ? T.modeKeyShort : T.modeKey }] : []),
  ];

  const totpField = (
    <FormField label={T.totp} error={errors.totp}>
      <Input key="totp" size="lg" icon="shield" name="totp_code" inputMode="numeric" autoComplete="one-time-code" maxLength={6} autoFocus value={totp} onValueChange={(v) => setTotp(v.replace(/\D/g, ''))} />
    </FormField>
  );

  let body;
  if (step === 'totp' || step === 'ticket') {
    body = (
      <form key="totp" className="gp-auth-form" onSubmit={onSubmit} noValidate>
        <AuthHead title={T.totpTitle} sub={T.totpSub} />
        {totpField}
        {error && <Alert tone="danger">{error}</Alert>}
        <Button type="submit" variant="primary" size="lg" block loading={busy}>
          {T.totpSubmit}
        </Button>
        <Button variant="text" block onClick={backToCredentials}>
          {T.back}
        </Button>
      </form>
    );
  } else if (step === 'unbound' && bind) {
    const name = PROVIDER_NAME[bind.provider];
    body = (
      <div className="gp-auth-form">
        <PayMethod name={PROVIDER_MARK[bind.provider]} showName={name} markOnly size="lg" />
        <AuthHead title={T.unboundTitle(name)} sub={`${T.unboundSub(name, bind.nickname)}${bind.canRegister ? T.unboundSubReg : ''}`} />
        <Button variant="primary" size="lg" block onClick={backToCredentials}>
          {T.unboundLogin}
        </Button>
        {bind.canRegister && (
          <Button
            size="lg"
            block
            onClick={() => {
              setStep('oauth-register');
              setErrors({});
              setError(null);
            }}
          >
            {T.unboundRegister}
          </Button>
        )}
        <p className="gp-auth-note">{T.unboundExpire}</p>
        <Button
          variant="text"
          block
          onClick={() => {
            setBind(null);
            backToCredentials();
          }}
        >
          {T.bindCancel}
        </Button>
      </div>
    );
  } else if (step === 'oauth-register' && bind) {
    body = (
      <form key="oauth-register" className="gp-auth-form" onSubmit={oauthRegister} noValidate>
        <AuthHead title={T.regTitle} sub={T.regSub(PROVIDER_NAME[bind.provider])} />
        <FormField label={T.regPassword} error={errors.password} help={T.regPasswordHelp}>
          <PasswordInput size="lg" icon="lock" name="password" autoComplete="new-password" maxLength={128} autoFocus value={regPassword} onValueChange={setRegPassword} />
        </FormField>
        <FormField label={T.regConfirm} error={errors.confirm}>
          <PasswordInput size="lg" icon="lock" name="password_confirm" autoComplete="new-password" maxLength={128} value={regConfirm} onValueChange={setRegConfirm} />
        </FormField>
        {config?.reg_invite_required && (
          <FormField label={T.regInvite} required error={errors.invite}>
            <Input size="lg" icon="key" name="invite_code" autoComplete="off" autoCapitalize="none" spellCheck={false} value={regInvite} onValueChange={setRegInvite} />
          </FormField>
        )}
        {error && <Alert tone="danger">{error}</Alert>}
        <Button type="submit" variant="primary" size="lg" block loading={busy}>
          {T.regSubmit}
        </Button>
        <Button
          variant="text"
          block
          onClick={() => {
            setStep('unbound');
            setError(null);
          }}
        >
          {T.back}
        </Button>
      </form>
    );
  } else {
    body = (
      <form key="credentials" className="gp-auth-form" onSubmit={onSubmit} noValidate>
        <AuthHead title={T.title} sub={T.sub} />
        {bind && (
          <Alert tone="info" action={<Button size="sm" variant="text" onClick={() => setBind(null)}>{T.bindCancel}</Button>}>
            {T.bindBanner(PROVIDER_NAME[bind.provider], bind.nickname)}
          </Alert>
        )}
        {modeOptions.length > 1 && <Segmented<Mode> className="gp-segmented-block" aria-label={T.modeLabel} value={mode} onChange={switchMode} options={modeOptions} />}
        {mode === 'password' && (
          <>
            <FormField label={T.account} error={errors.account}>
              <Input key="account" size="lg" icon="user" name="account" autoComplete="username" autoCapitalize="none" spellCheck={false} autoFocus placeholder={T.accountPlaceholder} value={account} onValueChange={setAccount} />
            </FormField>
            <FormField label={T.password} error={errors.password}>
              <PasswordInput key="password" size="lg" icon="lock" name="password" autoComplete="current-password" value={password} onValueChange={setPassword} />
            </FormField>
          </>
        )}
        {mode === 'sms' && (
          <>
            <SmsCodeFields
              scene="login"
              size="lg"
              autoFocus
              phone={phone}
              onPhoneChange={setPhone}
              code={smsCode}
              onCodeChange={setSmsCode}
              errors={errors}
              onPhoneInvalid={(msg) => setErrors((prev) => ({ ...prev, phone: msg }))}
            />
            <p className="gp-auth-note">{T.smsNote}</p>
          </>
        )}
        {mode === 'key' && (
          <>
            <FormField label={T.pid} error={errors.pid}>
              <Input key="pid" size="lg" icon="merchant" name="pid" inputMode="numeric" autoComplete="off" placeholder={T.pidPlaceholder} value={pid} onValueChange={(v) => setPid(v.replace(/\D/g, ''))} />
            </FormField>
            <FormField label={T.key} error={errors.key} help={T.keyHelp}>
              <PasswordInput key="key" size="lg" icon="key" name="key" autoComplete="off" spellCheck={false} value={key} onValueChange={setKey} />
            </FormField>
          </>
        )}
        {error && <Alert tone="danger">{error}</Alert>}
        <Button type="submit" variant="primary" size="lg" block loading={busy}>
          {T.submit}
        </Button>
        <div className="gp-auth-row">
          {regOpen ? (
            <span>
              {T.noAccount}
              <TextLink to="/register">{T.register}</TextLink>
            </span>
          ) : (
            <span />
          )}
          <TextLink to="/forgot">{T.forgot}</TextLink>
        </div>
        {oauthProviders.length > 0 && !bind && (
          <div className="mc-auth-others">
            <span className="mc-auth-divider">{T.others}</span>
            <div className="mc-auth-oauth">
              {oauthProviders.map((p) => (
                <Button key={p} loading={oauthBusy === p} disabled={oauthBusy !== null && oauthBusy !== p} onClick={() => void oauth(p)}>
                  <PayMethod name={PROVIDER_MARK[p]} showName={PROVIDER_NAME[p]} markOnly />
                  {T.oauthLogin(PROVIDER_NAME[p])}
                </Button>
              ))}
            </div>
          </div>
        )}
      </form>
    );
  }

  return (
    <AuthLayout headline={BRAND_TEXT.headline} description={BRAND_TEXT.description} features={BRAND_TEXT.features} footer={brandFooter()}>
      {body}
      {qr && (
        <OAuthQrDialog
          provider={qr.provider}
          start={qr.start}
          purpose="login"
          onResult={onOAuthResult}
          onError={() => undefined}
          onRestart={() => startLogin(api, qr.provider, redirect === '/' ? undefined : redirect)}
          onClose={() => setQr(null)}
        />
      )}
    </AuthLayout>
  );
}
