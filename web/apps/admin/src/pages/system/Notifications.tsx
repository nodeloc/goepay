import {
  Alert,
  Button,
  ButtonLink,
  Card,
  DateRangePicker,
  Descriptions,
  Drawer,
  FilterBar,
  FormField,
  Input,
  Modal,
  Pagination,
  RowActions,
  Select,
  Table,
  TableTools,
  Tag,
  Textarea,
  confirm,
  errorMessage,
  formatTime,
  toast,
  useApi,
  useList,
  useSession,
  type Column,
  type MenuEntry,
} from '@goepay/ui';
import { useState, type FormEvent } from 'react';
import { MerchantLink, RefreshButton } from '../../components/Bits';
import { formDialog, type DialogField, type FormValues } from '../../components/FormDialog';
import { Async } from '../../components/Layout';
import { usePageTab } from '../../components/PageTabs';
import type { NoticeConfig, NoticeDelivery, NoticeEvent, NoticeReceiver, NoticeSubscription, NoticeTemplate } from '../../lib/ext-types';
import { SEND_TONE, digits } from '../../lib/ext';
import { P } from '../../lib/perms';
import { useGet, useInvalidate } from '../../lib/query';

const T = {
  tabs: '消息通知',
  tabPlatform: '平台通知',
  tabTemplates: '消息模板',
  tabDeliveries: '投递记录',
  closed: '消息通知总开关未打开：不会生成新的投递（已排队的投递照常发送）。',
  toSettings: '去设置',
  // 接收地址
  receivers: '平台接收地址',
  receiversSub: '平台事件（大额订单、通道连续失败、待审核事项、新投诉）的接收地址，与商户自己的地址互不相干',
  addReceiver: '添加接收地址',
  editReceiver: '修改接收地址',
  noReceivers: '还没有平台接收地址',
  colName: '名称',
  colKind: '渠道',
  colHint: '地址',
  colStatus: '状态',
  colLast: '最近投递',
  colAct: '操作',
  enabled: '启用',
  disabled: '停用',
  test: '测试发送',
  testOk: '测试消息已发出',
  testFail: (e: string) => `发送失败：${e || '未知原因'}`,
  del: '删除',
  delTitle: (n: string) => `删除接收地址「${n}」？`,
  delContent: '订阅中引用它的地方会一并移除；尚未送达的投递将直接放弃。',
  deleted: '已删除',
  saved: '已保存',
  fKind: '渠道',
  fName: '名称',
  fNameHelp: '便于识别，如「运营群」',
  fEmail: '收件邮箱',
  fRobot: (k: string) => (k === 'wecom' ? '机器人 Webhook 地址或 key' : '机器人 Webhook 地址或 access_token'),
  fSign: '加签密钥',
  fSignHelp: '机器人安全设置选「加签」时填写；修改时留空沿用原值，填 - 清除',
  fToken: 'Bot Token',
  fChat: '会话 ID（chat_id）',
  fChatHelp: '数字 ID 或 @频道名',
  fUrl: 'Webhook 地址',
  fUrlHelp: '请求体为 JSON，带 HMAC-SHA256 签名头；生产环境不能指向内网地址',
  fSecret: '签名密钥',
  fSecretHelp: '用于计算 HMAC 签名头，16～128 个字符',
  fKeep: '留空表示沿用原值',
  fStatus: '启用',
  // 订阅
  subs: '平台订阅',
  subsSub: '每个事件选择发往哪些接收地址；未启用的事件不会生成投递',
  colEvent: '事件',
  colTo: '接收地址',
  colParams: '参数',
  colUpdated: '更新时间',
  edit: '设置',
  subOn: '已启用',
  subOff: '未启用',
  subTitle: (e: string) => `订阅「${e}」`,
  subEnabled: '启用该事件',
  subNoReceiver: '启用时至少选择一个接收地址',
  subNeedReceiver: '请先添加平台接收地址',
  // 模板
  templates: '消息模板',
  templatesSub: '修改后约 10 秒起对新生成的投递生效；已生成的投递（含重发）保持原文',
  colScope: '对象',
  colTitle: '标题',
  colCustom: '来源',
  custom: '已自定义',
  builtin: '内置',
  scopeMerchant: '商户',
  scopePlatform: '平台',
  editTpl: '编辑',
  resetTpl: '恢复内置',
  resetTitle: (e: string) => `恢复「${e}」的内置模板？`,
  resetContent: '自定义的标题与正文将被删除。',
  resetOk: '已恢复内置模板',
  tplTitle: (e: string) => `编辑模板：${e}`,
  tTitle: '标题',
  tContent: '正文',
  tVars: '可用变量',
  tVarsHelp: '点击插入到正文末尾。另有公共变量 site_name、event_title、merchant_id、time。',
  preview: '预览',
  previewTitle: '预览（示例数据）',
  save: '保存',
  cancel: '取消',
  // 投递
  deliveries: '投递记录',
  deliveriesNote: '未选时间时默认最近 30 天。测试发送的记录事件为「测试消息」，不能重发。',
  fMerchant: '商户号',
  fMerchantPh: '0 = 平台级',
  fEvent: '事件',
  fChannel: '渠道',
  fResult: '状态',
  fTime: '创建时间',
  all: '全部',
  dStatus: ['投递中', '已送达', '已放弃'],
  colAttempts: '尝试',
  colError: '错误',
  colObj: '主体',
  platform: '平台',
  resend: '重发',
  resent: '已重新排队',
  detail: '投递详情',
  dTitle: '标题',
  dContent: '正文',
  dNext: '下次尝试',
  dCreated: '创建时间',
  emptyDeliveries: '没有投递记录',
  testEvent: '测试消息',
};

type TabKey = 'platform' | 'templates' | 'deliveries';

export default function Notifications() {
  const [tab, bar] = usePageTab<TabKey>(
    [
      { key: 'platform', label: T.tabPlatform },
      { key: 'templates', label: T.tabTemplates },
      { key: 'deliveries', label: T.tabDeliveries },
    ],
    T.tabs,
  );
  const cfg = useGet<NoticeConfig>('/messaging/notice/config', undefined, { staleTime: 60_000 });
  const { can } = useSession();
  return (
    <>
      {bar}
      <Async query={cfg}>
        {(c) => (
          <>
            {!c.open && (
              <Alert
                tone="warning"
                action={
                  can(P.systemConfig) ? (
                    <ButtonLink size="sm" to={`/settings?tab=${encodeURIComponent('消息通知')}`}>
                      {T.toSettings}
                    </ButtonLink>
                  ) : undefined
                }
              >
                {T.closed}
              </Alert>
            )}
            {tab === 'platform' && <Platform cfg={c} />}
            {tab === 'templates' && <Templates />}
            {tab === 'deliveries' && <Deliveries cfg={c} />}
          </>
        )}
      </Async>
    </>
  );
}

const kindTitle = (cfg: NoticeConfig, k: string) => cfg.kinds.find((x) => x.kind === k)?.title ?? k;
const eventTitle = (d: NoticeDelivery) => d.event_title || (d.event === 'test' ? T.testEvent : d.event);

// ---------------------------------------------------------------- 平台接收地址与订阅

function receiverFields(cfg: NoticeConfig, r?: NoticeReceiver): DialogField[] {
  const kindOf = (v: FormValues) => (r ? r.kind : String(v.kind));
  const is = (...ks: string[]) => (v: FormValues) => ks.includes(kindOf(v));
  const keep = r ? T.fKeep : undefined;
  const fields: DialogField[] = [];
  if (!r) {
    fields.push({ name: 'kind', label: T.fKind, type: 'select', value: cfg.kinds[0]?.kind ?? 'email', options: cfg.kinds.map((k) => ({ value: k.kind, label: k.title })), help: undefined });
  }
  fields.push(
    { name: 'name', label: T.fName, required: true, maxLength: 50, value: r?.name ?? '', help: T.fNameHelp },
    { name: 'email', label: T.fEmail, required: !r, maxLength: 128, autoComplete: 'off', placeholder: r?.kind === 'email' ? r.hint : 'ops@example.com', help: keep, visible: is('email') },
    { name: 'key', label: T.fRobot(r?.kind ?? 'wecom'), required: !r, maxLength: 300, autoComplete: 'off', placeholder: r ? r.hint : undefined, help: keep, visible: is('wecom', 'dingtalk') },
    { name: 'secret', label: T.fSign, type: 'password', maxLength: 128, autoComplete: 'new-password', help: T.fSignHelp, visible: is('dingtalk') },
    { name: 'token', label: T.fToken, type: 'password', required: !r, maxLength: 128, autoComplete: 'new-password', help: keep, visible: is('telegram') },
    { name: 'chat_id', label: T.fChat, required: true, maxLength: 64, value: r?.chat_id ?? '', help: T.fChatHelp, visible: is('telegram') },
    { name: 'url', label: T.fUrl, required: !r, maxLength: 500, autoComplete: 'off', placeholder: r?.kind === 'webhook' ? r.hint : 'https://hooks.example.com/goepay', help: r ? `${T.fUrlHelp}；${T.fKeep}` : T.fUrlHelp, visible: is('webhook') },
    { name: 'secret', label: T.fSecret, type: 'password', maxLength: 128, autoComplete: 'new-password', help: r ? `${T.fSecretHelp}；${T.fKeep}` : T.fSecretHelp, visible: is('webhook'), validate: (x, v) => (kindOf(v) === 'webhook' && typeof x === 'string' && x.trim() !== '' && x.trim().length < 16 ? T.fSecretHelp : undefined) },
    { name: 'status', label: T.fStatus, type: 'switch', value: r ? r.status === 1 : true },
  );
  return fields;
}

function receiverBody(v: FormValues, kind: string) {
  const s = (k: string) => (typeof v[k] === 'string' ? (v[k] as string).trim() : '');
  const b: Record<string, unknown> = { name: s('name'), status: v.status ? 1 : 0 };
  if (kind === 'email') b.email = s('email');
  if (kind === 'wecom' || kind === 'dingtalk') b.key = s('key');
  if (kind === 'dingtalk' || kind === 'webhook') b.secret = s('secret');
  if (kind === 'telegram') Object.assign(b, { token: s('token'), chat_id: s('chat_id') });
  if (kind === 'webhook') b.url = s('url');
  return b;
}

function Platform({ cfg }: { cfg: NoticeConfig }) {
  const api = useApi();
  const invalidate = useInvalidate();
  const { can } = useSession();
  const editable = can(P.messagingEdit);
  const rq = useGet<{ items: NoticeReceiver[] }>('/messaging/notice/receivers');
  const sq = useGet<{ items: NoticeSubscription[] }>('/messaging/notice/subscriptions');
  const receivers = rq.data?.items ?? [];
  const refresh = () => invalidate('/messaging/notice/receivers', '/messaging/notice/subscriptions');

  const add = async () => {
    const r = await formDialog({
      title: T.addReceiver,
      fields: receiverFields(cfg),
      submitText: T.save,
      onSubmit: (v) => api.post<NoticeReceiver>('/messaging/notice/receivers', { kind: v.kind, ...receiverBody(v, String(v.kind)) }),
    });
    if (r) {
      toast.success(T.saved);
      refresh();
    }
  };
  const edit = async (row: NoticeReceiver) => {
    const r = await formDialog({
      title: T.editReceiver,
      description: `${kindTitle(cfg, row.kind)} · ${row.hint}`,
      fields: receiverFields(cfg, row),
      submitText: T.save,
      onSubmit: (v) => api.put<NoticeReceiver>(`/messaging/notice/receivers/${row.id}`, receiverBody(v, row.kind)),
    });
    if (r) {
      toast.success(T.saved);
      refresh();
    }
  };
  const test = async (row: NoticeReceiver) => {
    try {
      const r = await api.post<{ ok: boolean; error: string }>(`/messaging/notice/receivers/${row.id}/test`);
      if (r.ok) toast.success(T.testOk);
      else toast.error(T.testFail(r.error));
      invalidate('/messaging/notice/receivers', '/messaging/notice/deliveries');
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };
  const del = async (row: NoticeReceiver) => {
    if (!(await confirm({ title: T.delTitle(row.name), content: T.delContent, tone: 'danger', confirmText: T.del }))) return;
    try {
      await api.delete(`/messaging/notice/receivers/${row.id}`);
      toast.success(T.deleted);
      refresh();
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };
  const toggle = async (row: NoticeReceiver) => {
    try {
      await api.put(`/messaging/notice/receivers/${row.id}`, { name: row.name, status: row.status === 1 ? 0 : 1, chat_id: row.chat_id });
      toast.success(T.saved);
      refresh();
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const rcols: Column<NoticeReceiver>[] = [
    { key: 'n', title: T.colName, render: (r) => r.name },
    { key: 'k', title: T.colKind, render: (r) => kindTitle(cfg, r.kind) },
    { key: 'h', title: T.colHint, mono: true, render: (r) => <span className="ad-ellipsis" title={r.hint}>{r.hint}</span> },
    { key: 's', title: T.colStatus, render: (r) => <Tag tone={r.status === 1 ? 'success' : 'neutral'}>{r.status === 1 ? T.enabled : T.disabled}</Tag> },
    {
      key: 'l',
      title: T.colLast,
      wrap: true,
      render: (r) =>
        r.last_at ? (
          <span>
            <span className="pa-num">{formatTime(r.last_at)}</span>
            {r.last_error && <span className="ad-hint" style={{ display: 'block', color: 'var(--pa-danger)' }}>{r.last_error}</span>}
          </span>
        ) : (
          '-'
        ),
    },
  ];
  if (editable) {
    rcols.push({
      key: 'a',
      title: T.colAct,
      align: 'right',
      render: (r) => {
        const items: MenuEntry[] = [
          { key: 'toggle', label: r.status === 1 ? T.disabled : T.enabled, onSelect: () => void toggle(r) },
          { key: 'del', label: T.del, danger: true, onSelect: () => void del(r) },
        ];
        return (
          <span className="gp-row-actions">
            <button type="button" className="pa-link ad-link-btn" onClick={() => void test(r)}>
              {T.test}
            </button>
            <button type="button" className="pa-link ad-link-btn" onClick={() => void edit(r)}>
              {T.edit}
            </button>
            <RowActions items={items} label={T.colAct} />
          </span>
        );
      },
    });
  }

  const editSub = async (s: NoticeSubscription) => {
    if (receivers.length === 0) {
      toast.error(T.subNeedReceiver);
      return;
    }
    const fields: DialogField[] = [
      {
        name: 'enabled',
        label: T.subEnabled,
        type: 'switch',
        value: s.enabled,
        validate: (v, all) => (v && !receivers.some((r) => all[`r${r.id}`]) ? T.subNoReceiver : undefined),
      },
      ...receivers.map<DialogField>((r) => ({
        name: `r${r.id}`,
        label: `${r.name}（${kindTitle(cfg, r.kind)}${r.status === 1 ? '' : ' · 已停用'}）`,
        type: 'checkbox',
        value: s.receiver_ids.includes(r.id),
      })),
      ...s.param_defs.map<DialogField>((d) => ({
        name: `p_${d.key}`,
        label: d.title,
        type: d.type === 'amount' ? 'money' : d.type === 'bool' ? 'switch' : d.type === 'int' ? 'number' : 'text',
        required: d.required && d.type !== 'bool',
        value: d.type === 'bool' ? (s.params[d.key] ?? d.default) === 'true' : (s.params[d.key] ?? d.default ?? ''),
        help: d.note,
      })),
    ];
    const r = await formDialog({
      title: T.subTitle(s.title),
      description: s.note,
      fields,
      submitText: T.save,
      onSubmit: (v) => {
        const params: Record<string, string> = {};
        for (const d of s.param_defs) {
          const x = v[`p_${d.key}`];
          params[d.key] = typeof x === 'boolean' ? String(x) : String(x ?? '').trim();
        }
        return api.put<NoticeSubscription>(`/messaging/notice/subscriptions/${encodeURIComponent(s.event)}`, {
          enabled: !!v.enabled,
          receiver_ids: receivers.filter((r) => v[`r${r.id}`]).map((r) => r.id),
          params,
        });
      },
    });
    if (r) {
      toast.success(T.saved);
      invalidate('/messaging/notice/subscriptions');
    }
  };

  const name = (id: number) => receivers.find((r) => r.id === id)?.name ?? `#${id}`;
  const scols: Column<NoticeSubscription>[] = [
    { key: 'e', title: T.colEvent, wrap: true, render: (s) => <span title={s.note}>{s.title}</span> },
    { key: 's', title: T.colStatus, render: (s) => <Tag tone={s.enabled ? 'success' : 'neutral'}>{s.enabled ? T.subOn : T.subOff}</Tag> },
    { key: 't', title: T.colTo, wrap: true, render: (s) => (s.receiver_ids.length ? s.receiver_ids.map(name).join('、') : '-') },
    {
      key: 'p',
      title: T.colParams,
      wrap: true,
      render: (s) =>
        s.param_defs.length
          ? s.param_defs.map((d) => `${d.title}：${s.params[d.key] ?? d.default ?? '-'}`).join('；')
          : '-',
    },
    { key: 'u', title: T.colUpdated, render: (s) => (s.updated_at ? <span className="pa-num">{formatTime(s.updated_at)}</span> : '-') },
  ];
  if (editable) {
    scols.push({
      key: 'a',
      title: T.colAct,
      align: 'right',
      render: (s) => (
        <button type="button" className="pa-link ad-link-btn" onClick={() => void editSub(s)}>
          {T.edit}
        </button>
      ),
    });
  }

  return (
    <>
      <Card
        title={T.receivers}
        sub={T.receiversSub}
        tools={
          <span className="gp-row-actions">
            <RefreshButton onClick={() => void rq.refetch()} busy={rq.isFetching} />
            {editable && (
              <Button size="sm" variant="primary" icon="plus" onClick={() => void add()}>
                {T.addReceiver}
              </Button>
            )}
          </span>
        }
      >
        <Table columns={rcols} rows={receivers} rowKey="id" loading={rq.isLoading} empty={T.noReceivers} caption={T.receivers} />
      </Card>
      <Card title={T.subs} sub={T.subsSub}>
        <Table columns={scols} rows={sq.data?.items ?? []} rowKey="event" loading={sq.isLoading} caption={T.subs} />
      </Card>
    </>
  );
}

// ---------------------------------------------------------------- 消息模板

function Templates() {
  const api = useApi();
  const invalidate = useInvalidate();
  const { can } = useSession();
  const editable = can(P.messagingEdit);
  const q = useGet<{ items: NoticeTemplate[] }>('/messaging/notice/templates');
  const [editing, setEditing] = useState<NoticeTemplate | null>(null);

  const reset = async (t: NoticeTemplate) => {
    if (!(await confirm({ title: T.resetTitle(t.event_title), content: T.resetContent, tone: 'danger', confirmText: T.resetTpl }))) return;
    try {
      await api.delete(`/messaging/notice/templates/${encodeURIComponent(t.event)}`);
      toast.success(T.resetOk);
      invalidate('/messaging/notice/templates');
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const cols: Column<NoticeTemplate>[] = [
    { key: 'e', title: T.colEvent, render: (t) => t.event_title },
    { key: 's', title: T.colScope, render: (t) => <Tag plain tone={t.scope === 'platform' ? 'info' : 'neutral'}>{t.scope === 'platform' ? T.scopePlatform : T.scopeMerchant}</Tag> },
    { key: 't', title: T.colTitle, wrap: true, render: (t) => t.title },
    { key: 'c', title: T.colCustom, render: (t) => (t.custom ? <Tag tone="warning">{T.custom}</Tag> : <Tag tone="neutral">{T.builtin}</Tag>) },
    { key: 'u', title: T.colUpdated, render: (t) => (t.updated_at ? <span className="pa-num">{formatTime(t.updated_at)}</span> : '-') },
  ];
  if (editable) {
    cols.push({
      key: 'a',
      title: T.colAct,
      align: 'right',
      render: (t) => (
        <span className="gp-row-actions">
          <button type="button" className="pa-link ad-link-btn" onClick={() => setEditing(t)}>
            {T.editTpl}
          </button>
          {t.custom && (
            <button type="button" className="pa-link ad-link-btn" onClick={() => void reset(t)}>
              {T.resetTpl}
            </button>
          )}
        </span>
      ),
    });
  }
  return (
    <Card title={T.templates} sub={T.templatesSub} tools={<RefreshButton onClick={() => void q.refetch()} busy={q.isFetching} />}>
      <Table columns={cols} rows={q.data?.items ?? []} rowKey="event" loading={q.isLoading} caption={T.templates} />
      {editing && (
        <TemplateEditor
          tpl={editing}
          onClose={() => setEditing(null)}
          onSaved={() => {
            setEditing(null);
            toast.success(T.saved);
            invalidate('/messaging/notice/templates');
          }}
        />
      )}
    </Card>
  );
}

function TemplateEditor({ tpl, onClose, onSaved }: { tpl: NoticeTemplate; onClose: () => void; onSaved: () => void }) {
  const api = useApi();
  const [title, setTitle] = useState(tpl.title);
  const [content, setContent] = useState(tpl.content);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [preview, setPreview] = useState<{ title: string; content: string } | null>(null);
  const [previewing, setPreviewing] = useState(false);

  const doPreview = async () => {
    setPreviewing(true);
    setError(null);
    try {
      setPreview(await api.post<{ title: string; content: string }>(`/messaging/notice/templates/${encodeURIComponent(tpl.event)}/preview`, { title, content }));
    } catch (err) {
      setError(errorMessage(err));
      setPreview(null);
    } finally {
      setPreviewing(false);
    }
  };
  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (busy) return;
    setBusy(true);
    setError(null);
    try {
      await api.put(`/messaging/notice/templates/${encodeURIComponent(tpl.event)}`, { title: title.trim(), content });
      onSaved();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };
  const insert = (name: string) => setContent((c) => `${c}{${name}}`);

  return (
    <Modal
      open
      title={T.tplTitle(tpl.event_title)}
      width={680}
      busy={busy}
      closeOnScrim={false}
      onClose={onClose}
      footer={
        <>
          <Button onClick={() => void doPreview()} loading={previewing} disabled={busy}>
            {T.preview}
          </Button>
          <span style={{ flex: 1 }} />
          <Button onClick={onClose} disabled={busy}>
            {T.cancel}
          </Button>
          <Button type="submit" form="notice-tpl-form" variant="primary" loading={busy}>
            {T.save}
          </Button>
        </>
      }
    >
      <form id="notice-tpl-form" className="ad-form" onSubmit={submit} noValidate>
        <FormField label={T.tTitle} required>
          <Input value={title} maxLength={100} onValueChange={setTitle} />
        </FormField>
        <FormField label={T.tContent} required>
          <Textarea value={content} rows={8} maxLength={2000} onChange={(e) => setContent(e.target.value)} />
        </FormField>
        <FormField label={T.tVars} help={T.tVarsHelp}>
          <div className="ad-chips">
            {tpl.vars.map((v) => (
              <button key={v.name} type="button" className="pa-tag pa-tag--plain ad-link-btn" title={v.title} onClick={() => insert(v.name)}>
                {`{${v.name}}`} {v.title}
              </button>
            ))}
          </div>
        </FormField>
        {preview && (
          <div>
            <div className="ad-hint" style={{ marginBottom: 4 }}>
              {T.previewTitle}
            </div>
            <div className="ad-pre">
              <b>{preview.title}</b>
              {'\n\n'}
              {preview.content}
            </div>
          </div>
        )}
        {error && <Alert tone="danger">{error}</Alert>}
      </form>
    </Modal>
  );
}

// ---------------------------------------------------------------- 投递记录

const DFILTERS = { merchant_id: '', event: '', kind: '', status: '', created_from: '', created_to: '' };

function Deliveries({ cfg }: { cfg: NoticeConfig }) {
  const api = useApi();
  const { can } = useSession();
  const list = useList<NoticeDelivery, typeof DFILTERS>('/messaging/notice/deliveries', { filters: DFILTERS });
  const d = list.draft;
  const [open, setOpen] = useState<NoticeDelivery | null>(null);
  const events: NoticeEvent[] = cfg.events;

  const resend = async (r: NoticeDelivery) => {
    try {
      await api.post(`/messaging/notice/deliveries/${r.id}/resend`);
      toast.success(T.resent);
      void list.refetch();
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const columns: Column<NoticeDelivery>[] = [
    { key: 't', title: T.dCreated, render: (r) => <span className="pa-num">{formatTime(r.created_at)}</span> },
    {
      key: 'e',
      title: T.colEvent,
      render: (r) => (
        <button type="button" className="pa-link ad-link-btn" onClick={() => setOpen(r)}>
          {eventTitle(r)}
        </button>
      ),
    },
    { key: 'm', title: T.colObj, render: (r) => (r.merchant_id ? <MerchantLink id={r.merchant_id} /> : T.platform) },
    { key: 'k', title: T.colKind, render: (r) => kindTitle(cfg, r.kind) },
    { key: 's', title: T.colStatus, render: (r) => <Tag tone={SEND_TONE[r.status] ?? 'neutral'}>{T.dStatus[r.status] ?? r.status}</Tag> },
    { key: 'n', title: T.colAttempts, align: 'right', render: (r) => <span className="pa-num">{`${r.attempts}/${cfg.max_attempts}`}</span> },
    { key: 'l', title: T.colLast, render: (r) => (r.last_at ? <span className="pa-num">{formatTime(r.last_at)}</span> : '-') },
    { key: 'x', title: T.colError, wrap: true, render: (r) => r.last_error || '-' },
  ];
  if (can(P.messagingEdit)) {
    columns.push({
      key: 'a',
      title: T.colAct,
      align: 'right',
      render: (r) =>
        r.status !== 0 && r.event_id !== 0 ? (
          <button type="button" className="pa-link ad-link-btn" onClick={() => void resend(r)}>
            {T.resend}
          </button>
        ) : null,
    });
  }

  return (
    <>
      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching && !list.loading}>
        <FormField layout="inline" label={T.fMerchant}>
          <Input value={d.merchant_id} inputMode="numeric" placeholder={T.fMerchantPh} onValueChange={(v) => list.setDraft('merchant_id', digits(v))} />
        </FormField>
        <FormField layout="inline" label={T.fEvent}>
          <Select value={d.event} options={[{ value: '', label: T.all }, ...events.map((e) => ({ value: e.key, label: e.title })), { value: 'test', label: T.testEvent }]} onChange={(v) => list.setDraft('event', v)} />
        </FormField>
        <FormField layout="inline" label={T.fChannel}>
          <Select value={d.kind} options={[{ value: '', label: T.all }, ...cfg.kinds.map((k) => ({ value: k.kind, label: k.title }))]} onChange={(v) => list.setDraft('kind', v)} />
        </FormField>
        <FormField layout="inline" label={T.fResult}>
          <Select value={d.status} options={[{ value: '', label: T.all }, ...T.dStatus.map((l, i) => ({ value: String(i), label: l }))]} onChange={(v) => list.setDraft('status', v)} />
        </FormField>
        <FormField layout="inline" label={T.fTime}>
          <DateRangePicker
            value={{ from: d.created_from, to: d.created_to }}
            onChange={(r) => {
              list.setDraft('created_from', r.from);
              list.setDraft('created_to', r.to);
            }}
          />
        </FormField>
      </FilterBar>
      <Card title={T.deliveries}>
        <TableTools extra={<RefreshButton onClick={list.refetch} busy={list.fetching} />}>
          <span className="ad-tools-note" style={{ marginLeft: 0 }}>
            {T.deliveriesNote}
          </span>
        </TableTools>
        <Table columns={columns} rowKey="id" empty={T.emptyDeliveries} caption={T.deliveries} {...list.tableProps} />
        <Pagination {...list.pagerProps} />
      </Card>
      <Drawer open={!!open} onClose={() => setOpen(null)} title={T.detail} width={560}>
        {open && (
          <div className="ad-form">
            <Descriptions
              columns={1}
              items={[
                { label: T.colEvent, value: eventTitle(open) },
                { label: T.colObj, value: open.merchant_id ? <MerchantLink id={open.merchant_id} /> : T.platform },
                { label: T.colKind, value: `${kindTitle(cfg, open.kind)}（#${open.receiver_id}）` },
                { label: T.colStatus, value: <Tag tone={SEND_TONE[open.status] ?? 'neutral'}>{T.dStatus[open.status] ?? open.status}</Tag> },
                { label: T.colAttempts, value: `${open.attempts}/${cfg.max_attempts}` },
                { label: T.dNext, value: open.status === 0 && open.next_at ? formatTime(open.next_at) : '-' },
                { label: T.colLast, value: open.last_at ? formatTime(open.last_at) : '-' },
                { label: T.colError, value: open.last_error || '-' },
                { label: T.dCreated, value: formatTime(open.created_at) },
              ]}
            />
            <div>
              <div className="ad-hint" style={{ marginBottom: 4 }}>
                {T.dTitle}
              </div>
              <div className="ad-pre">{open.title}</div>
            </div>
            <div>
              <div className="ad-hint" style={{ marginBottom: 4 }}>
                {T.dContent}
              </div>
              <div className="ad-pre">{open.content}</div>
            </div>
            {open.payload != null && typeof open.payload === 'object' && Object.keys(open.payload).length > 0 && (
              <div>
                <div className="ad-hint" style={{ marginBottom: 4 }}>
                  payload
                </div>
                <div className="ad-pre pa-mono">{JSON.stringify(open.payload, null, 2)}</div>
              </div>
            )}
          </div>
        )}
      </Drawer>
    </>
  );
}
