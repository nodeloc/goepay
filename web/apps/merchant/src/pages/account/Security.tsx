import {
  Alert,
  Button,
  Card,
  Copyable,
  FormField,
  Input,
  Modal,
  Pagination,
  PasswordInput,
  PayMethod,
  Segmented,
  Table,
  Tag,
  confirm,
  errorMessage,
  formatRelative,
  formatTime,
  maskEmail,
  maskPhone,
  toast,
  useApi,
  useList,
  useSession,
  type Column,
} from '@goepay/ui';
import { useEffect, useId, useState, type FormEvent } from 'react';
import { Masked } from '../../components/Masked';
import { SensitiveDialog } from '../../components/SensitiveDialog';
import { SMS_TEXT, SmsCodeFields } from '../../components/SmsCodeFields';
import { CODE, describeUA, isCode, isMobile } from '../../lib/format';
import { OAuthQrDialog, PROVIDER_MARK, PROVIDER_NAME, startBind } from '../../lib/oauth';
import { useGet, useInvalidate } from '../../lib/query';
import type { MerchantSession } from '../../session';
import type { LoginLog, OAuthBinding, OAuthFinish, OAuthProvider, OAuthStart, PhoneInfo, SessionItem, TotpSetup } from '../../types';
import { EMAIL_CODE_MAX, PASSWORD_MIN, isEmail, validEmailCode } from '../auth/shared';

const T = {
  login: '登录与验证',
  password: '登录密码',
  passwordSet: '已设置。建议定期更换，并且不要与其它网站使用相同的密码',
  passwordUnset: '尚未设置登录密码。设置后才能进行退款、查看密钥等敏感操作',
  change: '修改',
  set: '设置',
  email: '登录邮箱',
  emailDesc: '用于登录、找回密码与接收通知',
  emailUnset: '未绑定',
  emailChange: '更换',
  emailBind: '绑定',
  emailUnverified: '未验证',
  emailUnverifiedDesc: '邮箱尚未验证归属：验证之前不能绑定手机号或第三方账号，也不能开启密钥登录',
  emailVerify: '验证邮箱',
  emailVerifyTitle: '验证登录邮箱',
  emailVerified: '登录邮箱已验证',
  currentEmail: '登录邮箱',
  phone: '手机号',
  phoneVerified: '已验证',
  phoneUnverified: '未验证',
  phoneDescOn: '可用于短信验证码登录与找回密码',
  phoneDescOff: '验证后可用于短信验证码登录与找回密码',
  phoneDescNoSms: '平台暂未开通短信服务，手机号只作为联系方式',
  phoneBind: '绑定',
  phoneChange: '更换',
  phoneVerify: '验证',
  phoneTitle: '绑定手机号',
  phoneChangeTitle: '更换手机号',
  phoneVerifyTitle: '验证手机号',
  newPhone: '手机号',
  phoneSame: '该号码已是当前账号的已验证手机号',
  smsCodeRequired: '请输入 6 位短信验证码',
  phoneSaved: '手机号已验证，其它设备上的登录已下线',
  // 第三方账号
  oauth: '第三方账号',
  oauthSub: '绑定后可以用微信 / 支付宝快捷登录商户中心',
  oauthBound: '已绑定',
  oauthUnbound: '未绑定',
  oauthBoundAt: (t: string) => `绑定于 ${t}`,
  oauthClosed: '平台暂未开放',
  oauthBind: '绑定',
  oauthUnbind: '解绑',
  oauthBindTitle: (p: string) => `绑定${p}`,
  oauthBindIntro: (p: string, qr: boolean) => (qr ? `验证登录密码后用${p}扫码授权（在${p}内打开本页时直接跳转授权），授权完成即绑定。` : `验证登录密码后将跳转到${p}授权页，授权完成即绑定。`),
  oauthUnbindTitle: (p: string) => `解绑${p}`,
  oauthUnbindWarn: (p: string) => `解绑后将不能再用这个${p}登录商户中心。`,
  oauthUnbound2: (p: string) => `已解绑${p}`,
  oauthBoundOk: (p: string) => `已绑定${p}`,
  oauthCanceled: '授权未完成',
  totp: '二次验证',
  totpOn: '已开启',
  totpOff: '未开启',
  totpDescOn: '登录时除密码外还需要输入身份验证器 App 上的 6 位动态验证码',
  totpDescOff: '开启后，即使密码泄露，他人也无法登录你的账户。推荐开启',
  enable: '开启',
  disable: '关闭',
  // 修改密码
  pwTitle: '修改登录密码',
  pwSetTitle: '设置登录密码',
  oldPassword: '当前密码',
  oldRequired: '请输入当前密码',
  pwCodeEmail: '邮箱验证码',
  pwCodeSms: '短信验证码',
  pwCodeHelp: (to: string) => `账号还没有登录密码：验证码将发送到 ${to}，验证通过后即可设置`,
  pwCodeRequired: '请输入 6 位验证码',
  pwCodeSent: (to: string) => `验证码已发送到 ${to}`,
  pwNoOwner: '账号没有绑定邮箱或已验证的手机号，无法自助设置登录密码，请联系平台重置登录密码。',
  newPassword: '新密码',
  newHelp: `${PASSWORD_MIN}–128 个字符，建议同时包含字母和数字`,
  newShort: `密码至少 ${PASSWORD_MIN} 位`,
  newSame: '新密码不能与当前密码相同',
  confirm: '确认新密码',
  confirmMismatch: '两次输入的密码不一致',
  pwSaved: '登录密码已更新，其它设备上的登录已下线',
  save: '保存',
  cancel: '取消',
  // 更换邮箱
  emailTitle: '更换登录邮箱',
  newEmail: '新邮箱',
  emailInvalid: '请输入正确的邮箱地址',
  emailSame: '新邮箱不能与当前邮箱相同',
  code: '邮箱验证码',
  codePlaceholder: '收到的验证码',
  codeRequired: '请输入邮箱验证码',
  send: '获取验证码',
  resend: (s: number) => `${s} 秒后重发`,
  sent: '验证码已发送到新邮箱',
  emailSaved: '登录邮箱已更换，其它设备上的登录已下线',
  // TOTP
  totpSetupTitle: '开启二次验证',
  totpSetupIntro: '开始前请在手机上安装任意一款身份验证器 App（支持 TOTP 标准即可）。',
  next: '下一步',
  totpStep1: '用身份验证器 App 扫描二维码；无法扫码时可手动输入下面的密钥。',
  totpStep2: '输入 App 上显示的 6 位动态验证码，完成绑定。',
  totpQr: '二次验证绑定二维码',
  secret: '密钥',
  totpCode: '动态验证码',
  totpCodeRequired: '请输入 6 位动态验证码',
  totpExpire: (m: number) => `请在 ${m} 分钟内完成绑定，超时需要重新开始。`,
  totpEnable: '完成绑定',
  totpEnabled: '二次验证已开启，其它设备上的登录已下线',
  totpDisableTitle: '关闭二次验证',
  totpDisableWarn: '关闭后登录只需要密码，账户安全性会降低。',
  totpDisabled: '二次验证已关闭',
  // 会话
  sessions: '登录会话',
  sessionsSub: '当前账号已登录的设备。发现不认识的设备请立即下线并修改密码',
  revokeOthers: '下线其它全部会话',
  revokeOthersTitle: '下线其它全部会话？',
  revokeOthersContent: '除当前设备外，其它设备都需要重新登录。',
  revoked: (n: number) => `已下线 ${n} 个会话`,
  colDevice: '设备',
  colIp: 'IP',
  colLoginAt: '登录时间',
  colExpire: '过期时间',
  colAct: '操作',
  current: '当前会话',
  revoke: '下线',
  revokeTitle: '下线这个会话？',
  revokeOne: '会话已下线',
  sessionsCaption: '登录会话列表',
  // 日志
  logs: '登录日志',
  logFilter: '日志类型',
  logAll: '全部',
  logOk: '登录成功',
  logFail: '登录失败',
  colTime: '时间',
  colResult: '结果',
  colMethod: '方式 / 原因',
  methods: { password: '密码登录', key: '密钥登录', sms: '短信登录', wechat: '微信登录', alipay: '支付宝登录' } as Record<string, string>,
  reasons: { bad_password: '密码错误', bad_totp: '动态验证码错误', bad_key: '密钥错误', bad_sms_code: '短信验证码错误', banned: '账号已停用', key_login_disabled: '未开启密钥登录' } as Record<string, string>,
  logsCaption: '登录日志',
  logsEmpty: '暂无登录记录',
};

type Dialog = null | 'password' | 'email' | 'email-verify' | 'phone' | 'totp-setup' | 'totp-disable';

/** 安全设置：登录密码、登录邮箱、手机号、二次验证、第三方账号、会话管理、登录日志。 */
export default function Security() {
  const { session } = useSession<MerchantSession>();
  const m = session?.merchant;
  const [dialog, setDialog] = useState<Dialog>(null);
  const phoneQ = useGet<PhoneInfo>('/account/phone');
  const phone = phoneQ.data;
  const close = () => setDialog(null);
  if (!m) return null;

  return (
    <>
      {!m.has_password && <Alert tone="warning">{T.passwordUnset}</Alert>}
      <Card title={T.login}>
        <div className="mc-kv">
          <div className="mc-kv-row">
            <div className="mc-kv-text">
              <span className="mc-kv-title">{T.password}</span>
              <span className="mc-kv-desc">{m.has_password ? T.passwordSet : T.passwordUnset}</span>
            </div>
            <div className="mc-kv-actions">
              <Button size="sm" icon="lock" onClick={() => setDialog('password')}>
                {m.has_password ? T.change : T.set}
              </Button>
            </div>
          </div>
          <div className="mc-kv-row">
            <div className="mc-kv-text">
              <span className="mc-kv-title">
                {T.email}
                {m.email ? <Masked value={m.email} mask={maskEmail} label={T.email} /> : <Tag tone="neutral">{T.emailUnset}</Tag>}
                {m.email && m.email_unverified && <Tag tone="warning">{T.emailUnverified}</Tag>}
              </span>
              <span className="mc-kv-desc">{m.email && m.email_unverified ? T.emailUnverifiedDesc : T.emailDesc}</span>
            </div>
            <div className="mc-kv-actions">
              {m.email && m.email_unverified && (
                <Button size="sm" variant="primary" icon="shield" onClick={() => setDialog('email-verify')}>
                  {T.emailVerify}
                </Button>
              )}
              <Button size="sm" icon="mail" onClick={() => setDialog('email')}>
                {m.email ? T.emailChange : T.emailBind}
              </Button>
            </div>
          </div>
          <div className="mc-kv-row">
            <div className="mc-kv-text">
              <span className="mc-kv-title">
                {T.phone}
                {phone?.phone ? (
                  <>
                    <Masked value={phone.phone} mask={maskPhone} label={T.phone} mono />
                    <Tag tone={phone.phone_verified ? 'success' : 'warning'}>{phone.phone_verified ? T.phoneVerified : T.phoneUnverified}</Tag>
                  </>
                ) : (
                  <Tag tone="neutral">{T.emailUnset}</Tag>
                )}
              </span>
              <span className="mc-kv-desc">{!phone ? '\u00a0' : !phone.sms_ready ? T.phoneDescNoSms : phone.phone_verified ? T.phoneDescOn : T.phoneDescOff}</span>
            </div>
            {phone?.sms_ready && (
              <div className="mc-kv-actions">
                {phone.phone && !phone.phone_verified && (
                  <Button size="sm" variant="primary" icon="shield" onClick={() => setDialog('phone')}>
                    {T.phoneVerify}
                  </Button>
                )}
                <Button size="sm" icon="user" onClick={() => setDialog('phone')}>
                  {phone.phone ? T.phoneChange : T.phoneBind}
                </Button>
              </div>
            )}
          </div>
          <div className="mc-kv-row">
            <div className="mc-kv-text">
              <span className="mc-kv-title">
                {T.totp}
                <Tag tone={m.totp_enabled ? 'success' : 'warning'}>{m.totp_enabled ? T.totpOn : T.totpOff}</Tag>
              </span>
              <span className="mc-kv-desc">{m.totp_enabled ? T.totpDescOn : T.totpDescOff}</span>
            </div>
            <div className="mc-kv-actions">
              {m.totp_enabled ? (
                <Button size="sm" variant="danger" icon="shield" onClick={() => setDialog('totp-disable')}>
                  {T.disable}
                </Button>
              ) : (
                <Button size="sm" variant="primary" icon="shield" onClick={() => setDialog('totp-setup')}>
                  {T.enable}
                </Button>
              )}
            </div>
          </div>
        </div>
      </Card>

      <OAuthBindings />
      <Sessions />
      <LoginLogs />

      {dialog === 'password' && <PasswordDialog hasPassword={m.has_password} email={m.email} verifiedPhone={phone?.phone_verified ? phone.phone : null} onClose={close} />}
      {dialog === 'email' && <EmailDialog current={m.email} unverified={m.email_unverified} onClose={close} />}
      {dialog === 'email-verify' && <EmailDialog current={m.email} unverified verify onClose={close} />}
      {dialog === 'phone' && phone && <PhoneDialog info={phone} onClose={close} />}
      {dialog === 'totp-setup' && <TotpSetupDialog onClose={close} />}
      {dialog === 'totp-disable' && <TotpDisableDialog onClose={close} />}
    </>
  );
}

// ---------- 修改 / 设置密码 ----------

function PasswordDialog({ hasPassword, email, verifiedPhone, onClose }: { hasPassword: boolean; email: string | null; verifiedPhone: string | null; onClose: () => void }) {
  const api = useApi();
  const invalidate = useInvalidate();
  const { refresh } = useSession();
  const formId = useId();
  const [oldPw, setOldPw] = useState('');
  const [code, setCode] = useState('');
  const [newPw, setNewPw] = useState('');
  const [confirmPw, setConfirmPw] = useState('');
  const [errors, setErrors] = useState<Partial<Record<'old' | 'code' | 'new' | 'confirm' | 'form', string>>>({});
  const [busy, setBusy] = useState(false);
  const [left, setLeft] = useState(0);
  const [sending, setSending] = useState(false);
  // 首次设置：凭发往账号绑定邮箱（没有邮箱时为已验证手机号）的验证码证明身份，商户密钥不能作为凭据
  const via: 'email' | 'sms' | null = hasPassword ? null : email ? 'email' : verifiedPhone ? 'sms' : null;
  const target = via === 'email' ? maskEmail(email ?? '') : via === 'sms' ? maskPhone(verifiedPhone ?? '') : '';
  const blocked = !hasPassword && via === null;

  useEffect(() => {
    if (left <= 0) return;
    const t = window.setTimeout(() => setLeft((n) => n - 1), 1000);
    return () => window.clearTimeout(t);
  }, [left]);

  const send = async () => {
    if (via === null) return;
    setSending(true);
    try {
      await api.post('/auth/send-code', via === 'email' ? { email, scene: 'reset' } : { phone: verifiedPhone, scene: 'reset' });
      toast.success(T.pwCodeSent(target));
      setLeft(60);
    } catch (e) {
      toast.error(errorMessage(e));
    } finally {
      setSending(false);
    }
  };

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (busy || blocked) return;
    const fe: typeof errors = {};
    if (hasPassword && !oldPw) fe.old = T.oldRequired;
    if (!hasPassword && (via === 'email' ? !validEmailCode('reset', code) : code.length !== 6)) fe.code = T.pwCodeRequired;
    if (newPw.length < PASSWORD_MIN) fe.new = T.newShort;
    else if (hasPassword && newPw === oldPw) fe.new = T.newSame;
    if (confirmPw !== newPw) fe.confirm = T.confirmMismatch;
    setErrors(fe);
    if (Object.keys(fe).length > 0) return;
    setBusy(true);
    try {
      const body = hasPassword ? { old_password: oldPw, new_password: newPw } : via === 'email' ? { new_password: newPw, email_code: code } : { new_password: newPw, sms_code: code };
      await api.post('/account/password', body);
      toast.success(T.pwSaved);
      await refresh();
      invalidate('/account');
      onClose();
    } catch (err) {
      if (hasPassword && isCode(err, CODE.badPassword)) setErrors({ old: errorMessage(err) });
      else if (!hasPassword && isCode(err, CODE.badEmailCode)) setErrors({ code: errorMessage(err) });
      else setErrors({ form: errorMessage(err) });
    } finally {
      setBusy(false);
    }
  };

  return (
    <Modal
      open
      onClose={onClose}
      title={hasPassword ? T.pwTitle : T.pwSetTitle}
      busy={busy}
      closeOnScrim={false}
      footer={
        <>
          <Button onClick={onClose} disabled={busy}>
            {T.cancel}
          </Button>
          <Button type="submit" form={formId} variant="primary" loading={busy} disabled={blocked}>
            {T.save}
          </Button>
        </>
      }
    >
      <form id={formId} className="mc-form" onSubmit={submit} noValidate>
        {blocked && <Alert tone="warning">{T.pwNoOwner}</Alert>}
        {hasPassword ? (
          <FormField label={T.oldPassword} required error={errors.old}>
            <PasswordInput name="current-password" autoComplete="current-password" value={oldPw} onValueChange={setOldPw} data-autofocus />
          </FormField>
        ) : (
          !blocked && (
            <FormField label={via === 'email' ? T.pwCodeEmail : T.pwCodeSms} required error={errors.code} help={T.pwCodeHelp(target)}>
              <div className="gp-inline">
                <Input name="owner_code" icon="shield" inputMode="numeric" autoComplete="one-time-code" maxLength={via === 'email' ? EMAIL_CODE_MAX : 6} placeholder={T.codePlaceholder} value={code} onValueChange={(v) => setCode(v.replace(/\D/g, ''))} wrapStyle={{ flex: 1, minWidth: 0 }} data-autofocus />
                <Button loading={sending} disabled={left > 0} onClick={() => void send()} style={{ minWidth: 104 }}>
                  {left > 0 ? T.resend(left) : T.send}
                </Button>
              </div>
            </FormField>
          )
        )}
        <FormField label={T.newPassword} required error={errors.new} help={T.newHelp}>
          <PasswordInput name="new-password" autoComplete="new-password" maxLength={128} value={newPw} onValueChange={setNewPw} disabled={blocked} />
        </FormField>
        <FormField label={T.confirm} required error={errors.confirm}>
          <PasswordInput name="new-password-confirm" autoComplete="new-password" maxLength={128} value={confirmPw} onValueChange={setConfirmPw} disabled={blocked} />
        </FormField>
        {errors.form && <Alert tone="danger">{errors.form}</Alert>}
      </form>
    </Modal>
  );
}

// ---------- 更换邮箱 ----------

/**
 * 更换登录邮箱；`verify` 时是给当前邮箱补做归属验证（邮箱固定为当前邮箱，流程相同：密码 + 发往该邮箱的验证码）。
 * 当前邮箱未验证（`unverified`）时，「更换」里填当前邮箱也可以，效果同样是补做验证。
 */
function EmailDialog({ current, unverified, verify, onClose }: { current: string | null; unverified?: boolean; verify?: boolean; onClose: () => void }) {
  const api = useApi();
  const invalidate = useInvalidate();
  const { refresh } = useSession();
  const [email, setEmail] = useState(verify ? (current ?? '') : '');
  const [code, setCode] = useState('');
  const [errors, setErrors] = useState<Partial<Record<'email' | 'code', string>>>({});
  const [left, setLeft] = useState(0);
  const [sending, setSending] = useState(false);

  useEffect(() => {
    if (left <= 0) return;
    const t = window.setTimeout(() => setLeft((n) => n - 1), 1000);
    return () => window.clearTimeout(t);
  }, [left]);

  const emailError = (): string | null => {
    if (!isEmail(email)) return T.emailInvalid;
    if (!unverified && current && email.trim().toLowerCase() === current.toLowerCase()) return T.emailSame;
    return null;
  };

  const send = async () => {
    const err = emailError();
    if (err) return setErrors((p) => ({ ...p, email: err }));
    setErrors((p) => ({ ...p, email: undefined }));
    setSending(true);
    try {
      await api.post('/auth/send-code', { email: email.trim(), scene: 'bind' });
      toast.success(T.sent);
      setLeft(60);
    } catch (e) {
      toast.error(errorMessage(e));
    } finally {
      setSending(false);
    }
  };

  const validate = () => {
    const fe: typeof errors = {};
    const err = emailError();
    if (err) fe.email = err;
    if (!validEmailCode('bind', code)) fe.code = T.codeRequired;
    setErrors(fe);
    return Object.keys(fe).length === 0;
  };

  const submit = async (password: string) => {
    try {
      await api.post('/account/email', { email: email.trim(), email_code: code, password });
    } catch (e) {
      if (isCode(e, CODE.badEmailCode)) {
        setErrors({ code: errorMessage(e) });
        return;
      }
      throw e;
    }
    toast.success(verify ? T.emailVerified : T.emailSaved);
    await refresh();
    invalidate('/account', '/overview');
    onClose();
  };

  return (
    <SensitiveDialog open onClose={onClose} title={verify ? T.emailVerifyTitle : T.emailTitle} confirmText={T.save} validate={validate} onSubmit={submit}>
      <FormField label={verify ? T.currentEmail : T.newEmail} required error={errors.email}>
        <Input name="email" type="email" icon="mail" autoComplete="email" autoCapitalize="none" spellCheck={false} disabled={verify} value={email} onValueChange={setEmail} data-autofocus={verify ? undefined : true} />
      </FormField>
      <FormField label={T.code} required error={errors.code}>
        <div className="gp-inline">
          <Input name="email_code" icon="shield" inputMode="numeric" autoComplete="one-time-code" maxLength={EMAIL_CODE_MAX} placeholder={T.codePlaceholder} value={code} onValueChange={(v) => setCode(v.replace(/\D/g, ''))} wrapStyle={{ flex: 1, minWidth: 0 }} />
          <Button loading={sending} disabled={left > 0} onClick={() => void send()} style={{ minWidth: 104 }}>
            {left > 0 ? T.resend(left) : T.send}
          </Button>
        </div>
      </FormField>
    </SensitiveDialog>
  );
}

// ---------- 手机号（14.5） ----------

function PhoneDialog({ info, onClose }: { info: PhoneInfo; onClose: () => void }) {
  const api = useApi();
  const invalidate = useInvalidate();
  const { refresh } = useSession();
  // 未验证的号码默认填入，便于直接「验证」
  const [phone, setPhone] = useState(info.phone && !info.phone_verified ? info.phone : '');
  const [code, setCode] = useState('');
  const [errors, setErrors] = useState<Partial<Record<'phone' | 'code', string>>>({});
  const same = (v: string) => (info.phone_verified && info.phone === v ? T.phoneSame : null);

  const validate = () => {
    const fe: typeof errors = {};
    if (!isMobile(phone)) fe.phone = SMS_TEXT.phoneInvalid;
    else if (same(phone.trim())) fe.phone = T.phoneSame;
    if (code.length !== 6) fe.code = T.smsCodeRequired;
    setErrors(fe);
    return Object.keys(fe).length === 0;
  };

  const submit = async (password: string) => {
    try {
      await api.post('/account/phone', { phone: phone.trim(), sms_code: code, password });
    } catch (e) {
      if (isCode(e, CODE.badEmailCode)) {
        setErrors({ code: errorMessage(e) });
        return;
      }
      throw e;
    }
    toast.success(T.phoneSaved);
    await refresh();
    invalidate('/account', '/overview');
    onClose();
  };

  const title = !info.phone ? T.phoneTitle : info.phone_verified ? T.phoneChangeTitle : T.phoneVerifyTitle;
  return (
    <SensitiveDialog open onClose={onClose} title={title} confirmText={T.save} validate={validate} onSubmit={submit}>
      <SmsCodeFields
        scene="bind"
        autoFocus
        phoneLabel={T.newPhone}
        phone={phone}
        onPhoneChange={setPhone}
        code={code}
        onCodeChange={setCode}
        errors={errors}
        checkPhone={same}
        onPhoneInvalid={(msg) => setErrors((p) => ({ ...p, phone: msg }))}
      />
    </SensitiveDialog>
  );
}

// ---------- 第三方账号（14.6） ----------

function OAuthBindings() {
  const api = useApi();
  const invalidate = useInvalidate();
  const q = useGet<{ items: OAuthBinding[] }>('/account/oauth');
  const items = q.data?.items ?? [];
  const [bind, setBind] = useState<OAuthProvider | null>(null);
  const [unbind, setUnbind] = useState<OAuthProvider | null>(null);
  const [qr, setQr] = useState<{ provider: OAuthProvider; start: OAuthStart } | null>(null);

  // 平台都没开放、也没有绑定过时不显示这一块
  if (!items.some((b) => b.enabled || b.bound)) return null;

  const onResult = (res: OAuthFinish) => {
    setQr(null);
    if (res.status === 'bound') {
      toast.success(T.oauthBoundOk(PROVIDER_NAME[res.provider]));
      invalidate('/account/oauth');
    } else toast.error(res.message || T.oauthCanceled);
  };

  return (
    <Card title={T.oauth} sub={T.oauthSub}>
      <div className="mc-kv">
        {items.map((b) => (
          <div className="mc-kv-row" key={b.provider}>
            <PayMethod name={PROVIDER_MARK[b.provider]} showName={PROVIDER_NAME[b.provider]} markOnly size="lg" />
            <div className="mc-kv-text">
              <span className="mc-kv-title">
                {b.title}
                <Tag tone={b.bound ? 'success' : 'neutral'}>{b.bound ? T.oauthBound : T.oauthUnbound}</Tag>
                {b.bound && b.nickname && <span className="mc-kv-desc">{b.nickname}</span>}
              </span>
              <span className="mc-kv-desc">{b.bound ? T.oauthBoundAt(formatTime(b.bound_at)) : b.enabled ? T.oauthSub : T.oauthClosed}</span>
            </div>
            <div className="mc-kv-actions">
              {b.bound ? (
                <Button size="sm" variant="danger" onClick={() => setUnbind(b.provider)}>
                  {T.oauthUnbind}
                </Button>
              ) : (
                b.enabled && (
                  <Button size="sm" variant="primary" icon="link" onClick={() => setBind(b.provider)}>
                    {T.oauthBind}
                  </Button>
                )
              )}
            </div>
          </div>
        ))}
      </div>
      {bind && (
        <SensitiveDialog
          open
          onClose={() => setBind(null)}
          title={T.oauthBindTitle(PROVIDER_NAME[bind])}
          confirmText={T.next}
          onSubmit={async (password) => {
            const start = await startBind(api, bind, password);
            if (start.qrcode) {
              setQr({ provider: bind, start });
              setBind(null);
            } else window.location.assign(start.authorize_url);
          }}
        >
          <p>{T.oauthBindIntro(PROVIDER_NAME[bind], bind === 'wechat')}</p>
        </SensitiveDialog>
      )}
      {unbind && (
        <SensitiveDialog
          open
          onClose={() => setUnbind(null)}
          title={T.oauthUnbindTitle(PROVIDER_NAME[unbind])}
          confirmText={T.oauthUnbind}
          tone="danger"
          onSubmit={async (password) => {
            await api.delete(`/account/oauth/${unbind}`, { body: { password } });
            toast.success(T.oauthUnbound2(PROVIDER_NAME[unbind]));
            invalidate('/account/oauth');
            setUnbind(null);
          }}
        >
          <Alert tone="warning">{T.oauthUnbindWarn(PROVIDER_NAME[unbind])}</Alert>
        </SensitiveDialog>
      )}
      {qr && (
        <OAuthQrDialog
          provider={qr.provider}
          start={qr.start}
          purpose="bind"
          onResult={onResult}
          onError={() => undefined}
          onRestart={async () => {
            // 绑定需要重新验证登录密码：回到密码弹窗（密码不在内存里保留）
            setBind(qr.provider);
            setQr(null);
            return null;
          }}
          onClose={() => setQr(null)}
        />
      )}
    </Card>
  );
}

// ---------- TOTP ----------

function TotpSetupDialog({ onClose }: { onClose: () => void }) {
  const api = useApi();
  const invalidate = useInvalidate();
  const { refresh } = useSession();
  const formId = useId();
  const [setup, setSetup] = useState<TotpSetup | null>(null);
  const [code, setCode] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [formError, setFormError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  // 第 1 步：验证登录密码，取得密钥与二维码
  if (!setup) {
    return (
      <SensitiveDialog
        open
        onClose={onClose}
        title={T.totpSetupTitle}
        confirmText={T.next}
        onSubmit={async (password) => {
          setSetup(await api.post<TotpSetup>('/account/totp/setup', { password }));
        }}
      >
        <p>{T.totpSetupIntro}</p>
      </SensitiveDialog>
    );
  }

  // 第 2 步：扫码并输入动态码确认
  const enable = async (e: FormEvent) => {
    e.preventDefault();
    if (busy) return;
    setFormError(null);
    if (code.length !== 6) return setError(T.totpCodeRequired);
    setError(null);
    setBusy(true);
    try {
      await api.post('/account/totp/enable', { code });
      toast.success(T.totpEnabled);
      await refresh();
      invalidate('/account', '/overview');
      onClose();
    } catch (err) {
      setFormError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Modal
      open
      onClose={onClose}
      title={T.totpSetupTitle}
      busy={busy}
      closeOnScrim={false}
      footer={
        <>
          <Button onClick={onClose} disabled={busy}>
            {T.cancel}
          </Button>
          <Button type="submit" form={formId} variant="primary" loading={busy}>
            {T.totpEnable}
          </Button>
        </>
      }
    >
      <form id={formId} className="mc-form" onSubmit={enable} noValidate>
        <ol className="mc-ol">
          <li>{T.totpStep1}</li>
          <li>{T.totpStep2}</li>
        </ol>
        <div className="mc-qr mc-qr--sm">
          <img src={setup.qrcode} alt={T.totpQr} width={180} height={180} />
          <span className="mc-kv-desc">
            {T.secret}：<Copyable text={setup.secret} mono />
          </span>
        </div>
        <FormField label={T.totpCode} required error={error} help={T.totpExpire(Math.round(setup.expires_in / 60))}>
          <Input name="totp_code" icon="shield" inputMode="numeric" autoComplete="one-time-code" maxLength={6} value={code} onValueChange={(v) => setCode(v.replace(/\D/g, ''))} data-autofocus />
        </FormField>
        {formError && <Alert tone="danger">{formError}</Alert>}
      </form>
    </Modal>
  );
}

function TotpDisableDialog({ onClose }: { onClose: () => void }) {
  const api = useApi();
  const invalidate = useInvalidate();
  const { refresh } = useSession();
  const [code, setCode] = useState('');
  const [error, setError] = useState<string | null>(null);
  return (
    <SensitiveDialog
      open
      onClose={onClose}
      title={T.totpDisableTitle}
      confirmText={T.disable}
      tone="danger"
      validate={() => {
        const ok = code.length === 6;
        setError(ok ? null : T.totpCodeRequired);
        return ok;
      }}
      onSubmit={async (password) => {
        await api.post('/account/totp/disable', { password, code });
        toast.success(T.totpDisabled);
        await refresh();
        invalidate('/account', '/overview');
        onClose();
      }}
    >
      <Alert tone="warning">{T.totpDisableWarn}</Alert>
      <FormField label={T.totpCode} required error={error}>
        <Input name="totp_code" icon="shield" inputMode="numeric" autoComplete="one-time-code" maxLength={6} value={code} onValueChange={(v) => setCode(v.replace(/\D/g, ''))} data-autofocus />
      </FormField>
    </SensitiveDialog>
  );
}

// ---------- 会话 ----------

function Sessions() {
  const api = useApi();
  const invalidate = useInvalidate();
  const q = useGet<{ items: SessionItem[] }>('/account/sessions');
  const items = q.data?.items;
  const others = (items ?? []).filter((s) => !s.current).length;

  const revoke = async (s: SessionItem) => {
    if (!(await confirm({ title: T.revokeTitle, content: `${describeUA(s.ua)} · ${s.ip}`, confirmText: T.revoke, tone: 'danger' }))) return;
    try {
      await api.delete(`/account/sessions/${encodeURIComponent(s.id)}`);
      toast.success(T.revokeOne);
      invalidate('/account/sessions');
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const revokeOthers = async () => {
    if (!(await confirm({ title: T.revokeOthersTitle, content: T.revokeOthersContent, confirmText: T.revokeOthers, tone: 'danger' }))) return;
    try {
      const res = await api.post<{ revoked: number }>('/account/sessions/revoke-others', {});
      toast.success(T.revoked(res.revoked));
      invalidate('/account/sessions');
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const columns: Column<SessionItem>[] = [
    {
      key: 'ua',
      title: T.colDevice,
      render: (s) => (
        <span className="gp-copy" title={s.ua}>
          {describeUA(s.ua)}
          {s.current && <Tag tone="success">{T.current}</Tag>}
        </span>
      ),
    },
    { key: 'ip', title: T.colIp, mono: true },
    { key: 'created_at', title: T.colLoginAt, render: (s) => <span title={formatTime(s.created_at)}>{formatRelative(s.created_at)}</span> },
    { key: 'expires_at', title: T.colExpire, render: (s) => formatTime(s.expires_at) },
    {
      key: 'act',
      title: T.colAct,
      render: (s) =>
        s.current ? (
          '-'
        ) : (
          <Button size="sm" variant="text" onClick={() => void revoke(s)}>
            {T.revoke}
          </Button>
        ),
    },
  ];

  return (
    <Card
      title={T.sessions}
      sub={T.sessionsSub}
      tools={
        <Button size="sm" icon="logout" disabled={others === 0} onClick={() => void revokeOthers()}>
          {T.revokeOthers}
        </Button>
      }
    >
      <Table caption={T.sessionsCaption} columns={columns} rows={items} rowKey="id" loading={q.isPending} error={q.isError ? q.error : null} onRetry={() => void q.refetch()} skeletonRows={2} />
    </Card>
  );
}

// ---------- 登录日志 ----------

const LOG_FILTERS = { action: '' };

function LoginLogs() {
  const list = useList<LoginLog, typeof LOG_FILTERS>('/account/login-logs', { filters: LOG_FILTERS, prefix: 'log_', pageSize: 10 });
  const columns: Column<LoginLog>[] = [
    { key: 'created_at', title: T.colTime, render: (r) => formatTime(r.created_at) },
    { key: 'success', title: T.colResult, render: (r) => <Tag tone={r.success ? 'success' : 'danger'}>{r.success ? T.logOk : T.logFail}</Tag> },
    { key: 'method', title: T.colMethod, render: (r) => (r.success ? (T.methods[r.method] ?? r.method) || '-' : (T.reasons[r.reason] ?? r.reason) || '-') },
    { key: 'ip', title: T.colIp, mono: true },
  ];
  return (
    <Card
      title={T.logs}
      tools={
        <Segmented
          aria-label={T.logFilter}
          value={list.filters.action}
          onChange={(v) => list.setFilters({ action: v })}
          options={[
            { value: '', label: T.logAll },
            { value: 'login', label: T.logOk },
            { value: 'login_fail', label: T.logFail },
          ]}
        />
      }
    >
      <Table caption={T.logsCaption} columns={columns} rowKey="id" empty={T.logsEmpty} skeletonRows={4} {...list.tableProps} />
      <Pagination {...list.pagerProps} pageSizeOptions={[10, 20, 50]} />
    </Card>
  );
}
