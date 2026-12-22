import {
  Alert,
  ApiError,
  Button,
  Card,
  Copyable,
  Descriptions,
  FormField,
  Input,
  Pagination,
  PasswordInput,
  Table,
  Tag,
  confirm,
  errorMessage,
  formatRelative,
  formatTime,
  toast,
  useApi,
  useList,
  useSession,
  type Column,
} from '@goepay/ui';
import { useState, type FormEvent } from 'react';
import { useNavigate } from 'react-router';
import { formDialog } from '../../components/FormDialog';
import { useAction, useGet, useInvalidate } from '../../lib/query';
import type { AuditLog, SessionItem } from '../../lib/types';
import { roleName, type AdminSession } from '../../session';
import { detailSummary } from '../system/audit';
import '../system/system.css';

const T = {
  account: '账号信息',
  username: '账号',
  role: '角色',
  totp: '二次验证',
  totpOn: '已开启',
  totpOff: '未开启',
  lastLogin: '上次登录',
  expires: '本次会话到期',
  // 改密
  pwdTitle: '修改密码',
  pwdSub: '修改成功后所有设备（含当前）都会退出登录，请用新密码重新登录。',
  oldPwd: '当前密码',
  newPwd: '新密码',
  newPwdHelp: '8 ~ 128 位，建议混合大小写字母、数字与符号',
  confirmPwd: '确认新密码',
  pwdRequired: '请输入当前密码',
  pwdBad: '新密码长度 8 ~ 128 位',
  pwdSame: '新密码不能与当前密码相同',
  pwdMismatch: '两次输入的新密码不一致',
  pwdSubmit: '修改密码',
  pwdDone: '密码已修改，请重新登录',
  // TOTP
  totpTitle: '二次验证（TOTP）',
  totpSubOff: '开启后登录需要输入验证器 App（如 Google Authenticator、Microsoft Authenticator）生成的 6 位动态码。',
  totpSubOn: '登录时需要输入验证器 App 生成的 6 位动态码。',
  enable: '开启二次验证',
  disable: '关闭二次验证',
  setupTitle: '验证登录密码',
  setupDesc: '为了安全，请先输入当前登录密码。',
  password: '登录密码',
  scan: '1. 用验证器 App 扫描二维码，或手动输入密钥',
  secret: '密钥',
  enterCode: '2. 输入 App 显示的 6 位动态码完成绑定',
  code: '动态码',
  codeBad: '请输入 6 位数字动态码',
  expiresIn: (m: number) => `二维码 ${m} 分钟内有效，过期请重新生成。`,
  confirmEnable: '确认开启',
  cancelSetup: '取消',
  enabled: '二次验证已开启，其它设备上的会话已下线',
  disableTitle: '关闭二次验证',
  disableDesc: '关闭后登录只需要密码，账号安全性会降低。',
  disabled: '二次验证已关闭',
  qrAlt: '二次验证绑定二维码',
  // 会话
  sessions: '在线会话',
  sessionsSub: '会话 2 小时无操作自动过期，最长 7 天。不认识的会话请立即下线并修改密码。',
  device: '设备',
  ip: 'IP',
  createdAt: '登录时间',
  expiresAt: '过期时间',
  current: '当前会话',
  revoke: '下线',
  revokeTitle: '下线这个会话？',
  revokeDesc: '该设备需要重新登录。',
  revoked: '会话已下线',
  noSessions: '没有其它在线会话',
  // 日志
  logs: '我的登录日志',
  time: '时间',
  result: '结果',
  note: '说明',
  ok: '登录成功',
  fail: '登录失败',
  out: '退出登录',
  noLogs: '暂无登录记录',
};

const RESULT: Record<string, { label: string; tone: 'success' | 'danger' | 'neutral' }> = {
  login: { label: T.ok, tone: 'success' },
  login_fail: { label: T.fail, tone: 'danger' },
  logout: { label: T.out, tone: 'neutral' },
};

/** 简单解析 UA：浏览器 + 系统，便于辨认设备。 */
function uaText(ua: string): string {
  const browser = /Edg\//.test(ua) ? 'Edge' : /Firefox\//.test(ua) ? 'Firefox' : /Chrome\//.test(ua) ? 'Chrome' : /Safari\//.test(ua) ? 'Safari' : '';
  const os = /Windows/.test(ua) ? 'Windows' : /Android/.test(ua) ? 'Android' : /iPhone|iPad/.test(ua) ? 'iOS' : /Mac OS X/.test(ua) ? 'macOS' : /Linux/.test(ua) ? 'Linux' : '';
  return [browser, os].filter(Boolean).join(' · ') || ua || '-';
}

export default function Profile() {
  const { session } = useSession<AdminSession>();
  const user = session?.user;
  return (
    <>
      <div className="ad-cols">
        <div className="ad-col-half">
          <Card title={T.account} as="section">
            <Descriptions
              items={[
                { label: T.username, value: user?.username ?? '-', mono: true },
                { label: T.role, value: roleName(session) },
                { label: T.totp, value: <Tag tone={user?.totp_enabled ? 'success' : 'neutral'}>{user?.totp_enabled ? T.totpOn : T.totpOff}</Tag> },
                { label: T.lastLogin, value: user?.last_login_at ? `${formatTime(user.last_login_at)}${user.last_login_ip ? ` · ${user.last_login_ip}` : ''}` : '-' },
                { label: T.expires, value: formatTime(session?.expires_at) },
              ]}
            />
          </Card>
          <TotpCard enabled={user?.totp_enabled === true} />
        </div>
        <div className="ad-col-half">
          <PasswordCard totp={user?.totp_enabled === true} />
        </div>
      </div>
      <SessionsCard />
      <LoginLogsCard />
    </>
  );
}

function PasswordCard({ totp }: { totp: boolean }) {
  const api = useApi();
  const { logout } = useSession();
  const navigate = useNavigate();
  const [v, setV] = useState({ old: '', next: '', again: '', code: '' });
  const [errs, setErrs] = useState<{ old?: string; next?: string; again?: string; code?: string }>({});
  // 会话信息可能过时（刚在别处开启二次验证）：以后端的 totp_required 为准
  const [askTotp, setAskTotp] = useState(false);
  const needTotp = totp || askTotp;
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (busy) return;
    const x: typeof errs = {};
    if (!v.old) x.old = T.pwdRequired;
    if (v.next.length < 8 || v.next.length > 128) x.next = T.pwdBad;
    else if (v.next === v.old) x.next = T.pwdSame;
    if (!x.next && v.again !== v.next) x.again = T.pwdMismatch;
    if (needTotp && !/^\d{6}$/.test(v.code)) x.code = T.codeBad;
    setErrs(x);
    if (x.old || x.next || x.again || x.code) return;
    setBusy(true);
    setError(null);
    try {
      await api.post('/profile/password', { old_password: v.old, new_password: v.next, ...(needTotp ? { totp_code: v.code } : {}) });
      toast.success(T.pwdDone);
      // 后端已吊销全部会话：清理本地状态后回到登录页
      await logout().catch(() => undefined);
      navigate('/login', { replace: true });
    } catch (err) {
      if (err instanceof ApiError && err.data && typeof err.data === 'object' && (err.data as { totp_required?: unknown }).totp_required === true) setAskTotp(true);
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Card title={T.pwdTitle} sub={T.pwdSub} as="section">
      <form className="ad-form" onSubmit={submit} noValidate>
        <input type="text" name="username" autoComplete="username" hidden readOnly value="" />
        <FormField label={T.oldPwd} required error={errs.old}>
          <PasswordInput name="old_password" autoComplete="current-password" value={v.old} onValueChange={(s) => setV((o) => ({ ...o, old: s }))} />
        </FormField>
        <FormField label={T.newPwd} required error={errs.next} help={T.newPwdHelp}>
          <PasswordInput name="new_password" autoComplete="new-password" maxLength={128} value={v.next} onValueChange={(s) => setV((o) => ({ ...o, next: s }))} />
        </FormField>
        <FormField label={T.confirmPwd} required error={errs.again}>
          <PasswordInput name="confirm_password" autoComplete="new-password" maxLength={128} value={v.again} onValueChange={(s) => setV((o) => ({ ...o, again: s }))} />
        </FormField>
        {needTotp && (
          <FormField label={T.code} required error={errs.code}>
            <Input name="totp_code" inputMode="numeric" autoComplete="one-time-code" maxLength={6} value={v.code} onValueChange={(s) => setV((o) => ({ ...o, code: s.replace(/\D/g, '') }))} />
          </FormField>
        )}
        {error && <Alert tone="danger">{error}</Alert>}
        <div>
          <Button type="submit" variant="primary" loading={busy}>
            {T.pwdSubmit}
          </Button>
        </div>
      </form>
    </Card>
  );
}

interface Setup {
  secret: string;
  otpauth_url: string;
  qr_data_url: string;
  expires_in: number;
}

function TotpCard({ enabled }: { enabled: boolean }) {
  const api = useApi();
  const { refresh } = useSession();
  const invalidate = useInvalidate();
  const [setup, setSetup] = useState<Setup | null>(null);
  const [code, setCode] = useState('');
  const [codeErr, setCodeErr] = useState<string | undefined>();
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const start = () =>
    void formDialog({
      title: T.setupTitle,
      description: T.setupDesc,
      fields: [{ name: 'password', label: T.password, type: 'password', required: true }],
      onSubmit: (v) => api.post<Setup>('/profile/totp/setup', { password: v.password }),
    }).then((r) => {
      if (r) {
        setSetup(r);
        setCode('');
        setError(null);
      }
    });

  const enable = async (e: FormEvent) => {
    e.preventDefault();
    if (busy) return;
    if (!/^\d{6}$/.test(code)) {
      setCodeErr(T.codeBad);
      return;
    }
    setCodeErr(undefined);
    setBusy(true);
    setError(null);
    try {
      await api.post('/profile/totp/enable', { code });
      toast.success(T.enabled);
      setSetup(null);
      await refresh();
      invalidate('/profile');
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  const disable = () =>
    void formDialog({
      title: T.disableTitle,
      description: T.disableDesc,
      tone: 'danger',
      submitText: T.disable,
      fields: [
        { name: 'password', label: T.password, type: 'password', required: true },
        { name: 'code', label: T.code, required: true, maxLength: 6, autoComplete: 'one-time-code', validate: (v) => (typeof v === 'string' && /^\d{6}$/.test(v.trim()) ? undefined : T.codeBad) },
      ],
      onSubmit: (v) => api.post('/profile/totp/disable', { password: v.password, code: v.code }),
    }).then(async (r) => {
      if (r !== undefined) {
        toast.success(T.disabled);
        await refresh();
      }
    });

  return (
    <Card
      title={T.totpTitle}
      sub={enabled ? T.totpSubOn : T.totpSubOff}
      as="section"
      tools={<Tag tone={enabled ? 'success' : 'neutral'}>{enabled ? T.totpOn : T.totpOff}</Tag>}
    >
      {enabled ? (
        <div>
          <Button variant="danger" icon="shield" onClick={disable}>
            {T.disable}
          </Button>
        </div>
      ) : setup ? (
        <form className="sys-totp" onSubmit={enable} noValidate>
          <img src={setup.qr_data_url} alt={T.qrAlt} width={168} height={168} />
          <div className="sys-totp-body">
            <span className="pa-label">{T.scan}</span>
            <span>
              {T.secret}：<Copyable text={setup.secret} mono />
            </span>
            <p className="ad-hint">{T.expiresIn(Math.max(1, Math.round(setup.expires_in / 60)))}</p>
            <FormField label={T.enterCode} error={codeErr}>
              <Input value={code} inputMode="numeric" autoComplete="one-time-code" maxLength={6} placeholder="123456" onValueChange={(s) => setCode(s.replace(/\D/g, ''))} wrapStyle={{ maxWidth: 200 }} />
            </FormField>
            {error && <Alert tone="danger">{error}</Alert>}
            <div style={{ display: 'flex', gap: 8 }}>
              <Button type="submit" variant="primary" loading={busy}>
                {T.confirmEnable}
              </Button>
              <Button onClick={() => setSetup(null)} disabled={busy}>
                {T.cancelSetup}
              </Button>
            </div>
          </div>
        </form>
      ) : (
        <div>
          <Button variant="primary" icon="shield" onClick={start}>
            {T.enable}
          </Button>
        </div>
      )}
    </Card>
  );
}

function SessionsCard() {
  const api = useApi();
  const invalidate = useInvalidate();
  const q = useGet<{ items: SessionItem[] }>('/profile/sessions');
  const [revoke] = useAction((s: SessionItem) => api.delete(`/profile/sessions/${encodeURIComponent(s.id)}`), { success: T.revoked, onSuccess: () => invalidate('/profile/sessions') });
  const columns: Column<SessionItem>[] = [
    {
      key: 'device',
      title: T.device,
      render: (r) => (
        <span style={{ display: 'inline-flex', alignItems: 'center', gap: 8 }}>
          <span title={r.ua}>{uaText(r.ua)}</span>
          {r.current && (
            <Tag tone="info" plain>
              {T.current}
            </Tag>
          )}
        </span>
      ),
    },
    { key: 'ip', title: T.ip, mono: true, render: (r) => r.ip || '-' },
    { key: 'created', title: T.createdAt, render: (r) => <span className="pa-num">{formatTime(r.created_at)}</span> },
    { key: 'expires', title: T.expiresAt, render: (r) => <span title={formatTime(r.expires_at)}>{formatRelative(r.expires_at)}</span> },
    {
      key: 'act',
      title: '',
      align: 'right',
      render: (r) =>
        r.current ? null : (
          <Button size="sm" variant="text" onClick={() => void confirm({ title: T.revokeTitle, content: T.revokeDesc, tone: 'danger', confirmText: T.revoke }).then((ok) => ok && void revoke(r))}>
            {T.revoke}
          </Button>
        ),
    },
  ];
  return (
    <Card title={T.sessions} sub={T.sessionsSub} as="section">
      <Table columns={columns} rows={q.data?.items} rowKey="id" loading={q.isPending} fetching={q.isFetching} error={q.isError ? q.error : null} onRetry={() => void q.refetch()} empty={T.noSessions} caption={T.sessions} skeletonRows={2} />
    </Card>
  );
}

function LoginLogsCard() {
  const list = useList<AuditLog>('/profile/login-logs', { prefix: 'l_', pageSize: 10 });
  const columns: Column<AuditLog>[] = [
    { key: 'time', title: T.time, render: (r) => <span className="pa-num">{formatTime(r.created_at)}</span> },
    {
      key: 'result',
      title: T.result,
      render: (r) => {
        const m = RESULT[r.action];
        return m ? <Tag tone={m.tone}>{m.label}</Tag> : <span className="pa-mono">{r.action}</span>;
      },
    },
    { key: 'ip', title: T.ip, mono: true, render: (r) => r.ip || '-' },
    { key: 'note', title: T.note, render: (r) => <span className="sys-detail-inline">{detailSummary(r.detail) || '-'}</span> },
  ];
  return (
    <Card title={T.logs} as="section">
      <Table columns={columns} rowKey="id" {...list.tableProps} empty={T.noLogs} caption={T.logs} skeletonRows={3} />
      <Pagination {...list.pagerProps} />
    </Card>
  );
}
