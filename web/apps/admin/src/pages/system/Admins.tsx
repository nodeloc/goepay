import {
  Alert,
  Button,
  Card,
  Checkbox,
  FormField,
  Input,
  Modal,
  PasswordInput,
  RowActions,
  StatusBadge,
  Switch,
  Table,
  TableTools,
  Tag,
  TwoLine,
  confirm,
  errorMessage,
  formatTime,
  toast,
  useApi,
  type Column,
  type MenuEntry,
} from '@goepay/ui';
import { useMemo, useState, type FormEvent } from 'react';
import { formDialog } from '../../components/FormDialog';
import { RefreshButton, showSecret } from '../../components/Bits';
import { useAction, useGet, useInvalidate } from '../../lib/query';
import type { AdminUser, PermItem } from '../../lib/types';
import { useIsSuper } from '../../session';
import './system.css';

const T = {
  title: '管理员',
  sub: '管理员的权限、超管身份、状态或密码变更后，其全部会话会被下线，需要重新登录。',
  superOnly: '只有超级管理员可以管理管理员账号。',
  add: '新增管理员',
  edit: '编辑管理员',
  username: '账号',
  usernameHelp: '3 ~ 32 位字母、数字或 _ . -',
  usernameBad: '账号为 3 ~ 32 位字母、数字或 _ . -',
  password: '登录密码',
  passwordHelp: '8 ~ 128 位',
  passwordBad: '密码长度 8 ~ 128 位',
  isSuper: '超级管理员（拥有全部权限，可管理其他管理员）',
  status: '启用账号',
  perms: '权限',
  permsHelp: '只勾选该管理员工作所需的权限；「管理员与权限」只有超级管理员可用。',
  pickAll: '全选',
  role: '角色',
  superRole: '超级管理员',
  permCount: (n: number) => (n ? `${n} 项权限` : '无权限'),
  totp: '二次验证',
  totpOn: '已开启',
  totpOff: '未开启',
  colStatus: '状态',
  sessions: '在线会话',
  lastLogin: '最后登录',
  created: '创建时间',
  actions: '操作',
  me: '当前账号',
  save: '保存',
  cancel: '取消',
  saved: '管理员已保存',
  savedRevoke: '已保存；权限或状态有变化时，对方需要重新登录',
  resetPwd: '重置密码',
  resetPwdTitle: (u: string) => `重置「${u}」的登录密码`,
  resetPwdDesc: '留空则生成随机密码并只显示一次。重置后对方的全部会话会被下线。',
  newPwd: '新密码',
  newPwdHelp: '留空自动生成；指定时 8 ~ 128 位',
  resetDone: '密码已重置',
  secretTitle: (u: string) => `「${u}」的新密码`,
  kick: '强制下线',
  kickTitle: (u: string) => `让「${u}」的全部会话下线？`,
  kicked: (n: number) => `已下线 ${n} 个会话`,
  resetTotp: '清除二次验证',
  resetTotpTitle: (u: string) => `清除「${u}」的二次验证？`,
  resetTotpDesc: '清除后对方登录不再需要动态码，全部会话会被下线。仅在对方丢失验证器时使用。',
  resetTotpDone: '已清除二次验证',
  disable: '停用',
  enable: '启用',
  disableTitle: (u: string) => `停用「${u}」？`,
  disableDesc: '停用后对方无法登录，现有会话立即下线。',
  disabled: '已停用',
  enabled: '已启用',
  del: '删除',
  delTitle: (u: string) => `删除管理员「${u}」？`,
  delDesc: '删除后不可恢复，对方的全部会话会被下线。操作日志里的历史记录保留。',
  deleted: '管理员已删除',
  selfHint: '自己的密码与二次验证请在「个人设置」里修改',
  empty: '没有管理员',
  count: (n: number) => `共 ${n} 个管理员`,
};

const USERNAME = /^[A-Za-z0-9_.-]{3,32}$/;

export default function Admins() {
  const isSuper = useIsSuper();
  if (!isSuper) {
    return (
      <Card title={T.title}>
        <Alert tone="warning">{T.superOnly}</Alert>
      </Card>
    );
  }
  return <AdminList />;
}

function AdminList() {
  const api = useApi();
  const invalidate = useInvalidate();
  const q = useGet<{ items: AdminUser[] }>('/admins');
  const perms = useGet<{ items: PermItem[] }>('/perms', undefined, { staleTime: 10 * 60_000 }).data?.items;
  const rows = q.data?.items ?? [];
  const [editing, setEditing] = useState<AdminUser | 'new' | null>(null);
  const refresh = () => invalidate('/admins');

  const [kick] = useAction((a: AdminUser) => api.post<{ revoked: number }>(`/admins/${a.id}/kick`), { success: (r) => T.kicked(r.revoked), onSuccess: refresh });
  const [resetTotp] = useAction((a: AdminUser) => api.post(`/admins/${a.id}/reset-totp`), { success: T.resetTotpDone, onSuccess: refresh });
  const [setStatus] = useAction((a: AdminUser, status: number) => api.put<AdminUser>(`/admins/${a.id}`, { status }), { success: (r) => (r.status ? T.enabled : T.disabled), onSuccess: refresh });
  const [remove] = useAction((a: AdminUser) => api.delete(`/admins/${a.id}`), { success: T.deleted, onSuccess: refresh });

  const resetPassword = (a: AdminUser) =>
    void formDialog({
      title: T.resetPwdTitle(a.username),
      description: T.resetPwdDesc,
      tone: 'danger',
      submitText: T.resetPwd,
      fields: [{ name: 'password', label: T.newPwd, type: 'password', autoComplete: 'new-password', help: T.newPwdHelp, validate: (v) => (typeof v === 'string' && v && (v.length < 8 || v.length > 128) ? T.passwordBad : undefined) }],
      onSubmit: (v) => api.post<{ generated: boolean; password?: string }>(`/admins/${a.id}/reset-password`, v.password ? { password: v.password } : undefined),
    }).then((r) => {
      if (!r) return;
      refresh();
      if (r.generated && r.password) void showSecret({ title: T.secretTitle(a.username), items: [{ label: T.newPwd, value: r.password }] });
      else toast.success(T.resetDone);
    });

  const ask = (title: string, content: string, run: () => void, danger = true, confirmText?: string) =>
    void confirm({ title, content, tone: danger ? 'danger' : 'primary', confirmText }).then((ok) => ok && run());

  const actionsFor = (a: AdminUser): MenuEntry[] => {
    const items: MenuEntry[] = [{ key: 'edit', label: T.edit, icon: 'edit', onSelect: () => setEditing(a) }];
    if (a.is_me) return [...items, { type: 'label', label: T.selfHint }];
    items.push(
      { key: 'pwd', label: T.resetPwd, icon: 'key', onSelect: () => resetPassword(a) },
      { key: 'kick', label: T.kick, icon: 'logout', disabled: a.session_count === 0, onSelect: () => ask(T.kickTitle(a.username), '', () => void kick(a), true, T.kick) },
    );
    if (a.totp_enabled) items.push({ key: 'totp', label: T.resetTotp, icon: 'shield', onSelect: () => ask(T.resetTotpTitle(a.username), T.resetTotpDesc, () => void resetTotp(a), true, T.resetTotp) });
    items.push(
      a.status === 1
        ? { key: 'off', label: T.disable, icon: 'lock', onSelect: () => ask(T.disableTitle(a.username), T.disableDesc, () => void setStatus(a, 0), true, T.disable) }
        : { key: 'on', label: T.enable, icon: 'check-circle', onSelect: () => void setStatus(a, 1) },
      { type: 'separator' },
      { key: 'del', label: T.del, icon: 'trash', danger: true, onSelect: () => ask(T.delTitle(a.username), T.delDesc, () => void remove(a), true, T.del) },
    );
    return items;
  };

  const columns: Column<AdminUser>[] = [
    { key: 'id', title: 'ID', width: 56, render: (r) => <span className="pa-num">{r.id}</span> },
    {
      key: 'username',
      title: T.username,
      render: (r) => (
        <span style={{ display: 'inline-flex', gap: 8, alignItems: 'center' }}>
          <span className="pa-mono">{r.username}</span>
          {r.is_me && (
            <Tag tone="info" plain>
              {T.me}
            </Tag>
          )}
        </span>
      ),
    },
    { key: 'role', title: T.role, render: (r) => (r.is_super ? <Tag tone="warning">{T.superRole}</Tag> : <span title={r.permissions.join('\n')}>{T.permCount(r.permissions.length)}</span>) },
    { key: 'totp', title: T.totp, render: (r) => <Tag tone={r.totp_enabled ? 'success' : 'neutral'}>{r.totp_enabled ? T.totpOn : T.totpOff}</Tag> },
    { key: 'status', title: T.colStatus, render: (r) => <StatusBadge kind="admin" value={r.status} /> },
    { key: 'sessions', title: T.sessions, align: 'right', render: (r) => <span className="pa-num">{r.session_count}</span> },
    { key: 'last', title: T.lastLogin, render: (r) => <TwoLine top={<span className="pa-num">{formatTime(r.last_login_at)}</span>} bottom={<span className="pa-mono">{r.last_login_ip ?? '-'}</span>} /> },
    { key: 'created', title: T.created, render: (r) => <span className="pa-num">{formatTime(r.created_at)}</span> },
    { key: 'act', title: T.actions, actions: true, render: (r) => <RowActions items={actionsFor(r)} /> },
  ];

  return (
    <Card title={T.title} sub={T.sub}>
      <TableTools extra={<RefreshButton onClick={() => void q.refetch()} busy={q.isFetching} />}>
        <Button size="sm" variant="primary" icon="plus" onClick={() => setEditing('new')}>
          {T.add}
        </Button>
        <span className="ad-tools-note">{T.count(rows.length)}</span>
      </TableTools>
      <Table columns={columns} rows={rows} rowKey="id" loading={q.isPending} fetching={q.isFetching} error={q.isError ? q.error : null} onRetry={() => void q.refetch()} empty={T.empty} caption={T.title} />
      {editing && (
        <AdminDialog
          admin={editing === 'new' ? null : editing}
          perms={perms ?? []}
          onClose={(saved) => {
            setEditing(null);
            if (saved) refresh();
          }}
        />
      )}
    </Card>
  );
}

function AdminDialog({ admin, perms, onClose }: { admin: AdminUser | null; perms: PermItem[]; onClose: (saved: boolean) => void }) {
  const api = useApi();
  const [username, setUsername] = useState(admin?.username ?? '');
  const [password, setPassword] = useState('');
  const [isSuper, setIsSuper] = useState(admin?.is_super ?? false);
  const [active, setActive] = useState((admin?.status ?? 1) === 1);
  const [picked, setPicked] = useState<string[]>(admin?.permissions ?? []);
  const [errors, setErrors] = useState<{ username?: string; password?: string }>({});
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const groups = useMemo(() => {
    const m = new Map<string, PermItem[]>();
    for (const p of perms) m.set(p.group, [...(m.get(p.group) ?? []), p]);
    return [...m.entries()];
  }, [perms]);

  const toggle = (key: string, on: boolean) => setPicked((s) => (on ? [...new Set([...s, key])] : s.filter((k) => k !== key)));
  const toggleGroup = (items: PermItem[], on: boolean) => setPicked((s) => (on ? [...new Set([...s, ...items.map((p) => p.key)])] : s.filter((k) => !items.some((p) => p.key === k))));

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (busy) return;
    const errs: typeof errors = {};
    if (!USERNAME.test(username.trim())) errs.username = T.usernameBad;
    if (!admin && (password.length < 8 || password.length > 128)) errs.password = T.passwordBad;
    setErrors(errs);
    if (errs.username || errs.password) return;
    setBusy(true);
    setError(null);
    try {
      const permissions = isSuper ? [] : picked.filter((k) => perms.some((p) => p.key === k));
      if (admin) {
        const body: Record<string, unknown> = {};
        if (username.trim() !== admin.username) body.username = username.trim();
        if (isSuper !== admin.is_super) body.is_super = isSuper;
        if ((active ? 1 : 0) !== admin.status) body.status = active ? 1 : 0;
        if (!isSuper && JSON.stringify([...permissions].sort()) !== JSON.stringify([...admin.permissions].sort())) body.permissions = permissions;
        if (Object.keys(body).length === 0) {
          onClose(false);
          return;
        }
        await api.put(`/admins/${admin.id}`, body);
        toast.success(body.is_super !== undefined || body.status !== undefined || body.permissions !== undefined ? T.savedRevoke : T.saved);
      } else {
        await api.post('/admins', { username: username.trim(), password, is_super: isSuper, permissions, status: active ? 1 : 0 });
        toast.success(T.saved);
      }
      onClose(true);
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Modal
      open
      title={admin ? T.edit : T.add}
      width={720}
      busy={busy}
      closeOnScrim={false}
      onClose={() => onClose(false)}
      footer={
        <>
          <Button onClick={() => onClose(false)} disabled={busy}>
            {T.cancel}
          </Button>
          <Button type="submit" form="admin-form" variant="primary" loading={busy}>
            {T.save}
          </Button>
        </>
      }
    >
      <form id="admin-form" className="ad-form" onSubmit={submit} noValidate>
        <div className="ad-form-grid">
          <FormField label={T.username} required error={errors.username} help={T.usernameHelp}>
            <Input value={username} autoComplete="off" maxLength={32} onValueChange={setUsername} data-autofocus />
          </FormField>
          {!admin && (
            <FormField label={T.password} required error={errors.password} help={T.passwordHelp}>
              <PasswordInput value={password} autoComplete="new-password" maxLength={128} onValueChange={setPassword} />
            </FormField>
          )}
        </div>
        <div className="ad-switches">
          <Switch label={T.isSuper} checked={isSuper} disabled={admin?.is_me} onCheckedChange={setIsSuper} />
          <Switch label={T.status} checked={active} disabled={admin?.is_me} onCheckedChange={setActive} />
        </div>
        {!isSuper && (
          <div className="ad-form-section" style={{ gap: 8 }}>
            <span className="pa-label">{T.perms}</span>
            <p className="ad-hint">{T.permsHelp}</p>
            <div className="sys-perm-groups">
              {groups.map(([group, items]) => {
                const n = items.filter((p) => picked.includes(p.key)).length;
                return (
                  <fieldset key={group} className="sys-perm-group" style={{ margin: 0 }}>
                    <legend className="gp-sr-only">{group}</legend>
                    <div className="sys-perm-group-head">
                      <Checkbox label={group} checked={n === items.length} indeterminate={n > 0 && n < items.length} onCheckedChange={(c) => toggleGroup(items, c)} />
                    </div>
                    <div className="sys-perm-items">
                      {items.map((p) => (
                        <Checkbox
                          key={p.key}
                          checked={picked.includes(p.key)}
                          onCheckedChange={(c) => toggle(p.key, c)}
                          label={
                            <span>
                              {p.title}
                              <span className="sys-perm-key">{p.key}</span>
                            </span>
                          }
                        />
                      ))}
                    </div>
                  </fieldset>
                );
              })}
            </div>
          </div>
        )}
        {error && <Alert tone="danger">{error}</Alert>}
      </form>
    </Modal>
  );
}
