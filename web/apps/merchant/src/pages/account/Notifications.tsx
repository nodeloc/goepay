import {
  Alert,
  Button,
  Checkbox,
  Descriptions,
  Drawer,
  FormField,
  IconButton,
  Input,
  Pagination,
  PasswordInput,
  RowActions,
  Select,
  Skeleton,
  Switch,
  Table,
  TableTools,
  Tabs,
  Tag,
  TwoLine,
  errorMessage,
  formatCount,
  formatTime,
  toast,
  useApi,
  useList,
  usePageMeta,
  type Column,
  type Tone,
} from '@goepay/ui';
import { useMemo, useState } from 'react';
import { useSearchParams } from 'react-router';
import { SensitiveDialog } from '../../components/SensitiveDialog';
import { cleanAmount } from '../../lib/format';
import { useGet, useInvalidate } from '../../lib/query';
import type { NoticeConfig, NoticeDelivery, NoticeParamDef, NoticeReceiver, NoticeSubscription } from '../../types';

const T = {
  title: '消息通知',
  crumbs: ['账户设置', '消息通知'],
  closed: '平台已关闭消息通知，暂不发送任何通知。',
  tabs: '通知设置',
  tabSubs: '订阅事件',
  tabReceivers: '接收地址',
  tabDeliveries: '通知记录',
  // 接收地址
  receivers: '接收地址',
  receiversSub: (n: number, max: number) => `把通知发到邮箱、企业微信 / 钉钉群机器人、Telegram 或你自己的 Webhook（${n} / ${max}）`,
  add: '添加接收地址',
  full: '已达到数量上限',
  colName: '名称',
  colKind: '渠道',
  colHint: '地址',
  colStatus: '状态',
  colLast: '最近投递',
  colAct: '操作',
  enabled: '启用',
  disabled: '停用',
  never: '尚未投递',
  lastOk: '成功',
  test: '测试发送',
  testOk: '测试消息已发送',
  testFail: (e: string) => `测试发送失败：${e}`,
  edit: '编辑',
  del: '删除',
  subConfirm: (n: string) => `修改「${n}」的订阅？`,
  subConfirmDesc: '该订阅正在启用中，停用、更换接收地址或调整条件都可能让你收不到提醒，需要验证登录密码。',
  delTitle: (n: string) => `删除接收地址「${n}」？`,
  delContent: '删除后会同时从所有订阅里移除。',
  deleted: '已删除',
  receiversCaption: '接收地址',
  receiversEmpty: '还没有接收地址，先添加一个，再到「订阅事件」里选择要接收的通知',
  // 编辑
  addTitle: '添加接收地址',
  editTitle: '编辑接收地址',
  kind: '渠道',
  name: '名称',
  namePh: '如：财务群',
  nameRequired: '请输入名称（1–32 个字）',
  status: '启用',
  email: '收件邮箱',
  emailInvalid: '请输入正确的邮箱地址',
  wecomUrl: '机器人 Webhook 地址或 key',
  dingUrl: '机器人 Webhook 地址或 access_token',
  dingSecret: '加签密钥（SEC 开头，可空）',
  dingSecretHelp: '安全设置选「加签」时填写；编辑时填 - 表示清除',
  tgToken: 'Bot Token',
  tgChat: '会话 ID（chat_id）',
  tgChatHelp: '数字，群组为负数；或 @频道名',
  hookUrl: '接收地址（http / https）',
  hookSecret: '签名密钥（16–128 个字符）',
  hookHelp: '请求带 X-GoePay-Signature = hex(HMAC-SHA256(密钥, 时间戳 + "." + 请求体))',
  keepHint: (h: string) => `留空表示沿用原值（${h}）`,
  required: '必填',
  secretShort: '签名密钥 16–128 个字符',
  save: '保存',
  cancel: '取消',
  saved: '已保存',
  // 订阅
  subsSub: '为每种事件选择接收地址。事件发生后约 1–2 分钟内送达，失败会自动重试',
  noReceivers: '还没有可用的接收地址。',
  goAdd: '去添加',
  pickReceiver: '至少选择一个接收地址',
  paramRequired: (t: string) => `请填写「${t}」`,
  subSaved: (t: string) => `已保存「${t}」`,
  receiverOff: '（已停用）',
  // 记录
  event: '事件',
  all: '全部',
  dStatus: '状态',
  statuses: [
    { value: '0', label: '投递中' },
    { value: '1', label: '成功' },
    { value: '2', label: '已放弃' },
  ],
  refresh: '刷新',
  count: (n: string) => `共 ${n} 条`,
  rangeHint: '默认查询最近 90 天',
  colTime: '时间',
  colEvent: '事件',
  colTitle: '标题',
  colReceiver: '接收地址',
  colAttempts: '尝试',
  colError: '失败原因',
  attempts: (n: number, max: number) => `${n} / ${max}`,
  nextAt: (t: string) => `下次尝试 ${t}`,
  resend: '重发',
  resent: '已重新排队，约 10 秒内投递',
  view: '查看',
  detail: '通知详情',
  content: '内容',
  close: '关闭',
  deliveriesCaption: '通知记录',
  deliveriesEmpty: '暂无通知记录',
  testEvent: '测试消息',
};

const D_TONE: Record<number, Tone> = { 0: 'info', 1: 'success', 2: 'danger' };
const D_TEXT: Record<number, string> = { 0: '投递中', 1: '成功', 2: '已放弃' };

type Tab = 'subs' | 'receivers' | 'deliveries';

/** 消息通知（14.7）：接收地址（渠道实例）、订阅（事件 × 接收地址）、测试发送、通知记录与重发。 */
export default function Notifications() {
  usePageMeta({ title: T.title, crumbs: T.crumbs });
  const [sp, setSp] = useSearchParams();
  const tab = (['subs', 'receivers', 'deliveries'].includes(sp.get('tab') ?? '') ? sp.get('tab') : 'subs') as Tab;
  const cfgQ = useGet<NoticeConfig>('/notice/config');
  const recQ = useGet<{ items: NoticeReceiver[] }>('/notice/receivers');
  const cfg = cfgQ.data;
  const receivers = recQ.data?.items;
  const setTab = (t: Tab) =>
    setSp(
      (prev) => {
        const n = new URLSearchParams(prev);
        n.set('tab', t);
        return n;
      },
      { replace: true },
    );

  if (cfgQ.isError) return <Alert tone="danger">{errorMessage(cfgQ.error)}</Alert>;

  return (
    <>
      {cfg && !cfg.open && <Alert tone="warning">{T.closed}</Alert>}
      <div className="pa-card">
        <Tabs
          aria-label={T.tabs}
          value={tab}
          onChange={setTab}
          items={[
            { key: 'subs', label: T.tabSubs },
            { key: 'receivers', label: T.tabReceivers, count: receivers?.length },
            { key: 'deliveries', label: T.tabDeliveries },
          ]}
        />
        {!cfg || !receivers ? (
          <Skeleton height={200} />
        ) : tab === 'subs' ? (
          <Subscriptions receivers={receivers} onAdd={() => setTab('receivers')} />
        ) : tab === 'receivers' ? (
          <Receivers cfg={cfg} receivers={receivers} />
        ) : (
          <Deliveries cfg={cfg} receivers={receivers} />
        )}
      </div>
    </>
  );
}

// ---------------------------------------------------------------- 接收地址

function Receivers({ cfg, receivers }: { cfg: NoticeConfig; receivers: NoticeReceiver[] }) {
  const api = useApi();
  const invalidate = useInvalidate();
  const [edit, setEdit] = useState<NoticeReceiver | 'new' | null>(null);
  const [removing, setRemoving] = useState<NoticeReceiver | null>(null);
  const [testing, setTesting] = useState<number | null>(null);
  const kindName = (k: string) => cfg.kinds.find((x) => x.kind === k)?.title ?? k;
  const full = receivers.length >= cfg.receiver_limit;

  const test = async (r: NoticeReceiver) => {
    setTesting(r.id);
    try {
      const res = await api.post<{ ok: boolean; error: string }>(`/notice/receivers/${r.id}/test`, {});
      if (res.ok) toast.success(T.testOk);
      else toast.error(T.testFail(res.error), 8000);
      invalidate('/notice/receivers', '/notice/deliveries');
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setTesting(null);
    }
  };

  const remove = async (r: NoticeReceiver, password: string) => {
    await api.delete(`/notice/receivers/${r.id}`, { body: { password } });
    toast.success(T.deleted);
    setRemoving(null);
    invalidate('/notice/receivers', '/notice/subscriptions');
  };

  const columns: Column<NoticeReceiver>[] = [
    { key: 'name', title: T.colName, subTitle: T.colKind, render: (r) => <TwoLine top={r.name} bottom={kindName(r.kind)} /> },
    { key: 'hint', title: T.colHint, render: (r) => <span className="mc-ellipsis mc-ellipsis--wide pa-mono" title={r.hint}>{r.hint || '-'}</span> },
    { key: 'status', title: T.colStatus, render: (r) => <Tag tone={r.status === 1 ? 'success' : 'neutral'}>{r.status === 1 ? T.enabled : T.disabled}</Tag> },
    {
      key: 'last_at',
      title: T.colLast,
      render: (r) =>
        !r.last_at ? (
          <span className="pa-muted">{T.never}</span>
        ) : (
          <TwoLine top={formatTime(r.last_at)} bottom={r.last_error ? <span className="mc-tone-danger mc-ellipsis" title={r.last_error}>{r.last_error}</span> : T.lastOk} />
        ),
    },
    {
      key: 'act',
      title: T.colAct,
      actions: true,
      render: (r) => (
        <span className="mc-form-actions">
          <Button size="sm" icon="send" loading={testing === r.id} disabled={r.status !== 1} onClick={() => void test(r)}>
            {T.test}
          </Button>
          <RowActions
            label={`${T.colAct} ${r.name}`}
            items={[
              { key: 'edit', label: T.edit, icon: 'edit', onSelect: () => setEdit(r) },
              { key: 'del', label: T.del, icon: 'trash', danger: true, onSelect: () => setRemoving(r) },
            ]}
          />
        </span>
      ),
    },
  ];

  return (
    <>
      <TableTools
        extra={
          <Button size="sm" variant="primary" icon="plus" disabled={full} title={full ? T.full : undefined} onClick={() => setEdit('new')}>
            {T.add}
          </Button>
        }
      >
        <span className="mc-summary">{T.receiversSub(receivers.length, cfg.receiver_limit)}</span>
      </TableTools>
      <Table caption={T.receiversCaption} columns={columns} rows={receivers} rowKey="id" empty={T.receiversEmpty} />
      {removing && (
        <SensitiveDialog open onClose={() => setRemoving(null)} title={T.delTitle(removing.name)} confirmText={T.del} tone="danger" onSubmit={(pw) => remove(removing, pw)}>
          <p className="mc-hint">{T.delContent}</p>
        </SensitiveDialog>
      )}
      {edit && <ReceiverDialog cfg={cfg} receiver={edit === 'new' ? null : edit} onClose={() => setEdit(null)} />}
    </>
  );
}

type RErrors = Partial<Record<'name' | 'email' | 'url' | 'secret' | 'token' | 'chat_id', string>>;

function ReceiverDialog({ cfg, receiver, onClose }: { cfg: NoticeConfig; receiver: NoticeReceiver | null; onClose: () => void }) {
  const api = useApi();
  const invalidate = useInvalidate();
  const editing = receiver != null;
  const [kind, setKind] = useState(receiver?.kind ?? cfg.kinds[0]?.kind ?? 'webhook');
  const [name, setName] = useState(receiver?.name ?? '');
  const [enabled, setEnabled] = useState(receiver ? receiver.status === 1 : true);
  const [email, setEmail] = useState('');
  const [url, setUrl] = useState('');
  const [secret, setSecret] = useState('');
  const [token, setToken] = useState('');
  const [chatId, setChatId] = useState(receiver?.chat_id ?? '');
  const [errors, setErrors] = useState<RErrors>({});
  const keep = editing ? T.keepHint(receiver.hint) : undefined;
  const note = cfg.kinds.find((k) => k.kind === kind)?.note;

  const validate = (): boolean => {
    const fe: RErrors = {};
    const n = name.trim();
    if (!n || [...n].length > 32) fe.name = T.nameRequired;
    // 新增时必填；编辑时留空沿用原值
    if (kind === 'email' && (email.trim() ? !/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(email.trim()) : !editing)) fe.email = T.emailInvalid;
    if ((kind === 'wecom' || kind === 'dingtalk' || kind === 'webhook') && !editing && !url.trim()) fe.url = T.required;
    if (kind === 'webhook' && (secret ? secret.length < 16 || secret.length > 128 : !editing)) fe.secret = T.secretShort;
    if (kind === 'telegram') {
      if (!editing && !token.trim()) fe.token = T.required;
      if (!chatId.trim()) fe.chat_id = T.required;
    }
    setErrors(fe);
    return Object.keys(fe).length === 0;
  };

  // 接收地址决定通知发往哪里，新增 / 修改都要二次验证登录密码（SensitiveDialog 负责密码框与密码错误提示）
  const submit = async (password: string) => {
    const body: Record<string, unknown> = { name: name.trim(), status: enabled ? 1 : 0, password };
    if (!editing) body.kind = kind;
    const put = (k: string, v: string) => {
      if (v.trim()) body[k] = v.trim();
    };
    if (kind === 'email') put('email', email);
    if (kind === 'wecom' || kind === 'dingtalk' || kind === 'webhook') put('url', url);
    if (kind === 'dingtalk' || kind === 'webhook') put('secret', secret);
    if (kind === 'telegram') {
      put('token', token);
      body.chat_id = chatId.trim();
    }
    if (editing) await api.put(`/notice/receivers/${receiver.id}`, body);
    else await api.post('/notice/receivers', body);
    toast.success(T.saved);
    invalidate('/notice/receivers', '/notice/subscriptions');
    onClose();
  };

  return (
    <SensitiveDialog open onClose={onClose} title={editing ? T.editTitle : T.addTitle} width={520} confirmText={T.save} validate={validate} onSubmit={submit}>
      <FormField label={T.kind} required help={note}>
        <Select options={cfg.kinds.map((k) => ({ value: k.kind, label: k.title }))} value={kind} onChange={setKind} disabled={editing} />
      </FormField>
      <FormField label={T.name} required error={errors.name}>
        <Input name="name" autoComplete="off" maxLength={32} placeholder={T.namePh} value={name} onValueChange={setName} data-autofocus />
      </FormField>
      {kind === 'email' && (
        <FormField label={T.email} required={!editing} error={errors.email} help={keep}>
          <Input name="email" type="email" autoComplete="off" spellCheck={false} value={email} onValueChange={setEmail} />
        </FormField>
      )}
      {(kind === 'wecom' || kind === 'dingtalk' || kind === 'webhook') && (
        <FormField label={kind === 'wecom' ? T.wecomUrl : kind === 'dingtalk' ? T.dingUrl : T.hookUrl} required={!editing} error={errors.url} help={keep}>
          <Input name="url" autoComplete="off" spellCheck={false} placeholder="https://" value={url} onValueChange={setUrl} />
        </FormField>
      )}
      {kind === 'dingtalk' && (
        <FormField label={T.dingSecret} error={errors.secret} help={T.dingSecretHelp}>
          <PasswordInput name="secret" autoComplete="off" spellCheck={false} value={secret} onValueChange={setSecret} />
        </FormField>
      )}
      {kind === 'webhook' && (
        <FormField label={T.hookSecret} required={!editing} error={errors.secret} help={editing ? keep : T.hookHelp}>
          <PasswordInput name="secret" autoComplete="off" spellCheck={false} maxLength={128} value={secret} onValueChange={setSecret} />
        </FormField>
      )}
      {kind === 'telegram' && (
        <>
          <FormField label={T.tgToken} required={!editing} error={errors.token} help={keep}>
            <PasswordInput name="token" autoComplete="off" spellCheck={false} value={token} onValueChange={setToken} />
          </FormField>
          <FormField label={T.tgChat} required error={errors.chat_id} help={T.tgChatHelp}>
            <Input name="chat_id" autoComplete="off" spellCheck={false} value={chatId} onValueChange={setChatId} />
          </FormField>
        </>
      )}
      <Switch label={T.status} checked={enabled} onCheckedChange={setEnabled} />
    </SensitiveDialog>
  );
}

// ---------------------------------------------------------------- 订阅

function Subscriptions({ receivers, onAdd }: { receivers: NoticeReceiver[]; onAdd: () => void }) {
  const q = useGet<{ items: NoticeSubscription[] }>('/notice/subscriptions');
  if (q.isError) return <Alert tone="danger">{errorMessage(q.error)}</Alert>;
  if (!q.data) return <Skeleton height={240} />;
  return (
    <div className="mc-form">
      <p className="mc-hint">{T.subsSub}</p>
      {receivers.length === 0 && (
        <Alert
          tone="info"
          action={
            <Button size="sm" variant="primary" onClick={onAdd}>
              {T.goAdd}
            </Button>
          }
        >
          {T.noReceivers}
        </Alert>
      )}
      <div className="mc-kv">
        {q.data.items.map((s) => (
          // 保存后 updated_at 变化，用它作为 key 让行重置为服务端的值
          <SubRow key={`${s.event}-${s.updated_at ?? ''}`} sub={s} receivers={receivers} />
        ))}
      </div>
    </div>
  );
}

function SubRow({ sub, receivers }: { sub: NoticeSubscription; receivers: NoticeReceiver[] }) {
  const api = useApi();
  const invalidate = useInvalidate();
  const [enabled, setEnabled] = useState(sub.enabled);
  const [ids, setIds] = useState<number[]>(sub.receiver_ids);
  const [params, setParams] = useState<Record<string, string>>(sub.params ?? {});
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [asking, setAsking] = useState(false);
  const dirty = enabled !== sub.enabled || JSON.stringify([...ids].sort()) !== JSON.stringify([...sub.receiver_ids].sort()) || JSON.stringify(params) !== JSON.stringify(sub.params ?? {});

  // 开启时若还没选接收地址且只有一个可用地址，直接替用户勾上
  const toggle = (on: boolean) => {
    setEnabled(on);
    const active = receivers.filter((r) => r.status === 1);
    if (on && ids.length === 0 && active.length === 1) setIds([active[0].id]);
  };

  const put = async (password?: string) => {
    await api.put(`/notice/subscriptions/${encodeURIComponent(sub.event)}`, { enabled, receiver_ids: ids, params, ...(password ? { password } : {}) });
    setAsking(false);
    toast.success(T.subSaved(sub.title));
    invalidate('/notice/subscriptions');
  };

  const save = async () => {
    setError(null);
    if (enabled && ids.length === 0) return setError(T.pickReceiver);
    const missing = sub.param_defs.find((p) => p.required && enabled && !(params[p.key] ?? '').trim());
    if (missing) return setError(T.paramRequired(missing.title));
    // 修改已启用的订阅要验证登录密码；新启用的不需要
    if (sub.enabled) return setAsking(true);
    setBusy(true);
    try {
      await put();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="mc-kv-row mc-sub-row">
      <SensitiveDialog open={asking} onClose={() => setAsking(false)} title={T.subConfirm(sub.title)} confirmText={T.save} onSubmit={put}>
        <p className="mc-hint">{T.subConfirmDesc}</p>
      </SensitiveDialog>
      <div className="mc-kv-text">
        <span className="mc-kv-title">
          <Switch label={sub.title} checked={enabled} onCheckedChange={toggle} />
        </span>
        {receivers.length > 0 && (
          <div className="mc-check-list" role="group" aria-label={`${sub.title} ${T.colReceiver}`}>
            {receivers.map((r) => (
              <Checkbox
                key={r.id}
                label={`${r.name}${r.status === 1 ? '' : T.receiverOff}`}
                checked={ids.includes(r.id)}
                disabled={!enabled}
                onCheckedChange={(c) => setIds((prev) => (c ? [...prev, r.id] : prev.filter((x) => x !== r.id)))}
              />
            ))}
          </div>
        )}
        {sub.param_defs.length > 0 && (
          <div className="mc-sub-params">
            {sub.param_defs.map((p) => (
              <ParamField key={p.key} def={p} value={params[p.key] ?? p.default} disabled={!enabled} onChange={(v) => setParams((prev) => ({ ...prev, [p.key]: v }))} />
            ))}
          </div>
        )}
        {error && <span className="mc-tone-danger mc-kv-desc">{error}</span>}
      </div>
      <div className="mc-kv-actions">
        <Button size="sm" variant={dirty ? 'primary' : undefined} disabled={!dirty} loading={busy} onClick={() => void save()}>
          {T.save}
        </Button>
      </div>
    </div>
  );
}

function ParamField({ def, value, disabled, onChange }: { def: NoticeParamDef; value: string; disabled: boolean; onChange: (v: string) => void }) {
  if (def.type === 'bool') return <Checkbox label={def.title} checked={value === '1'} disabled={disabled} onCheckedChange={(c) => onChange(c ? '1' : '0')} title={def.note} />;
  return (
    <FormField layout="inline" label={def.title} required={def.required} help={def.note}>
      <Input
        name={def.key}
        inputMode={def.type === 'int' ? 'numeric' : 'decimal'}
        autoComplete="off"
        prefix={def.type === 'amount' ? '¥' : undefined}
        disabled={disabled}
        value={value}
        onValueChange={(v) => onChange(def.type === 'amount' ? cleanAmount(v) : def.type === 'int' ? v.replace(/\D/g, '') : v)}
        wrapStyle={{ maxWidth: 200 }}
      />
    </FormField>
  );
}

// ---------------------------------------------------------------- 通知记录

const D_FILTERS = { event: '', status: '' };

function Deliveries({ cfg, receivers }: { cfg: NoticeConfig; receivers: NoticeReceiver[] }) {
  const api = useApi();
  const invalidate = useInvalidate();
  const list = useList<NoticeDelivery, typeof D_FILTERS>('/notice/deliveries', { filters: D_FILTERS, prefix: 'd_' });
  const [view, setView] = useState<NoticeDelivery | null>(null);
  const recName = useMemo(() => new Map(receivers.map((r) => [r.id, r.name])), [receivers]);
  const kindName = (k: string) => cfg.kinds.find((x) => x.kind === k)?.title ?? k;
  const eventOptions = [{ value: '', label: `${T.event}：${T.all}` }, ...cfg.events.map((e) => ({ value: e.key, label: e.title })), { value: 'test', label: T.testEvent }];

  const resend = async (d: NoticeDelivery) => {
    try {
      await api.post(`/notice/deliveries/${d.id}/resend`, {});
      toast.success(T.resent);
      invalidate('/notice/deliveries');
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const columns: Column<NoticeDelivery>[] = [
    { key: 'created_at', title: T.colTime, render: (r) => formatTime(r.created_at) },
    { key: 'event', title: T.colEvent, subTitle: T.colTitle, render: (r) => <TwoLine top={r.event === 'test' ? T.testEvent : r.event_title || r.event} bottom={<span className="mc-ellipsis" title={r.title}>{r.title}</span>} /> },
    { key: 'receiver', title: T.colReceiver, render: (r) => <TwoLine top={recName.get(r.receiver_id) ?? `#${r.receiver_id}`} bottom={kindName(r.kind)} /> },
    {
      key: 'status',
      title: T.dStatus,
      subTitle: T.colAttempts,
      render: (r) => <TwoLine top={<Tag tone={D_TONE[r.status] ?? 'neutral'}>{D_TEXT[r.status] ?? r.status}</Tag>} bottom={T.attempts(r.attempts, cfg.max_attempts)} />,
    },
    { key: 'last_error', title: T.colError, render: (r) => (r.last_error ? <span className="mc-ellipsis mc-tone-danger" title={r.last_error}>{r.last_error}</span> : r.status === 0 && r.next_at ? T.nextAt(formatTime(r.next_at)) : '-') },
    {
      key: 'act',
      title: T.colAct,
      actions: true,
      render: (r) => (
        <span className="mc-form-actions">
          <IconButton icon="eye" variant="ghost" size="sm" label={`${T.view} ${r.id}`} onClick={() => setView(r)} />
          {r.status !== 0 && r.event !== 'test' && <IconButton icon="refresh" variant="ghost" size="sm" label={`${T.resend} ${r.id}`} onClick={() => void resend(r)} />}
        </span>
      ),
    },
  ];

  return (
    <>
      <TableTools
        extra={
          <>
            <Select inline aria-label={T.event} options={eventOptions} value={list.filters.event} onChange={(x) => list.setFilters({ event: x })} />
            <Select inline aria-label={T.dStatus} options={[{ value: '', label: `${T.dStatus}：${T.all}` }, ...T.statuses]} value={list.filters.status} onChange={(x) => list.setFilters({ status: x })} />
            <IconButton icon="refresh" size="sm" label={T.refresh} onClick={list.refetch} />
          </>
        }
      >
        <span className="mc-summary" aria-live="polite">
          {!list.loading && !list.error && <span>{T.count(formatCount(list.total))}</span>}
          <span>{T.rangeHint}</span>
        </span>
      </TableTools>
      <Table caption={T.deliveriesCaption} columns={columns} rowKey="id" empty={T.deliveriesEmpty} isRowActive={(r) => r.id === view?.id} {...list.tableProps} />
      <Pagination {...list.pagerProps} />
      <Drawer open={view !== null} onClose={() => setView(null)} title={T.detail} footer={<Button onClick={() => setView(null)}>{T.close}</Button>}>
        {view && (
          <Descriptions
            items={[
              { label: T.colEvent, value: view.event === 'test' ? T.testEvent : view.event_title || view.event },
              { label: T.colReceiver, value: `${recName.get(view.receiver_id) ?? `#${view.receiver_id}`}（${kindName(view.kind)}）` },
              { label: T.dStatus, value: <Tag tone={D_TONE[view.status] ?? 'neutral'}>{D_TEXT[view.status] ?? view.status}</Tag> },
              { label: T.colAttempts, value: T.attempts(view.attempts, cfg.max_attempts) },
              { label: T.colTitle, value: view.title || '-' },
              { label: T.content, value: <pre className="gp-code">{view.content || '-'}</pre>, wide: true },
              { label: T.colError, value: view.last_error || '-' },
              { label: T.colTime, value: formatTime(view.created_at) },
              { label: T.colLast, value: formatTime(view.last_at) },
            ]}
          />
        )}
      </Drawer>
    </>
  );
}
