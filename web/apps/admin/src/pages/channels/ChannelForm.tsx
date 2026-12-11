import {
  Alert,
  Button,
  ButtonLink,
  Can,
  Card,
  Checkbox,
  CopyButton,
  Descriptions,
  FormField,
  Input,
  PasswordInput,
  RadioGroup,
  RowActions,
  Select,
  StatusBadge,
  Switch,
  Tag,
  Textarea,
  errorMessage,
  formatTime,
  toast,
  useApi,
  usePageMeta,
  useSession,
  type MenuEntry,
  type SelectOption,
} from '@goepay/ui';
import { useState, type FormEvent, type ReactNode } from 'react';
import { flushSync } from 'react-dom';
import { useNavigate, useParams } from 'react-router';
import { Async, Columns, DetailHead } from '../../components/Layout';
import { P } from '../../lib/perms';
import { useDict, useGet, useInvalidate, useSetData } from '../../lib/query';
import type { ChannelDetail, Dict, Plugin, PluginInput, WxAccount } from '../../lib/types';
import { channelBalance, copyChannel, deleteChannel, toggleChannel, useTestChannel } from './actions';
import './channels.css';

const T = {
  newTitle: '添加通道',
  editTitle: '编辑通道',
  crumbs: ['支付接口', '支付通道'],
  back: '返回通道列表',
  basic: '基本信息',
  basicSub: '插件创建后不能更换；支付方式必须是插件支持的',
  plugin: '通道插件',
  pluginPh: '请选择插件',
  payType: '支付方式',
  name: '通道名称',
  namePh: '如：支付宝当面付 A',
  mode: '资金模式',
  modes: [
    { value: '0', label: '平台代收' },
    { value: '1', label: '商户直清' },
  ],
  modeHelp: '平台代收：资金进平台账户、计入商户余额；商户直清：资金直接进商户自己的账户，按费率扣服务费',
  rate: '商户分成比例',
  rateHelp: '商户实收 = 订单金额 × 分成比例，如 99.40 表示收取 0.6% 手续费',
  cost: '通道成本费率',
  costHelp: '上游收取的费率，用于计算平台利润',
  status: '开启通道',
  statusHelp: '新增的通道默认关闭，测试通过后再开启',
  appTypes: '启用的接口类型',
  appTypesHelp: '只勾选已在上游签约的产品，否则会无法支付',
  params: '接口参数',
  noParams: '该插件没有需要配置的参数',
  secretSet: (mask: string) => `已设置（${mask}），留空表示不修改`,
  secretUnset: '未设置',
  secretPh: '留空表示不修改',
  reenter: (label: string) => `修改了接口地址或验签公钥，请重新填写${label}`,
  reenterNote: (changed: string) => `你修改了「${changed}」。为防止已保存的密钥被发往新的地址、或用新的公钥验签，保存时需要把已设置的密钥类参数重新填写一遍（可以填回原值）。`,
  limits: '限额与时段',
  limitsSub: '留空或 0 表示不限制',
  payMin: '单笔最低金额',
  payMax: '单笔最高金额',
  dayLimit: '单日限额',
  dayMax: '单日最多笔数',
  timeStart: '可用开始时间',
  timeStop: '可用结束时间',
  timeAny: '不限',
  timeHelp: '0 ~ 23 点，需同时填写；结束时间早于开始时间表示跨夜',
  wx: '绑定公众号 / 小程序',
  wxSub: 'JSAPI 支付需要绑定公众号或小程序（在「公众号/小程序」页面添加）',
  wxMp: '公众号',
  wxMini: '小程序',
  wxNone: '不绑定',
  save: '保存',
  create: '创建通道',
  cancel: '返回',
  saved: '已保存',
  created: '通道已创建（默认关闭），测试通过后再开启',
  required: (l: string) => `请填写「${l}」`,
  choose: (l: string) => `请选择${l}`,
  badRate: '请输入 0 ~ 100 之间的百分比，最多两位小数',
  badMoney: '请输入正确的金额（最多两位小数）',
  badInt: '请输入非负整数',
  timePair: '开始与结束时间需同时填写或同时不限',
  minMax: '最低金额不能大于最高金额',
  fixErrors: '请先修正表单中的错误',
  pluginInfo: '插件信息',
  pluginTitle: '插件',
  payTypes: '支持的支付方式',
  transTypes: '支持的代付方式',
  caps: '能力',
  capNames: { query: '查单', refund: '退款', close: '关单', transfer: '代付', complaint: '投诉同步', profit_share: '分账' } as Record<string, string>,
  refs: '引用情况',
  refOrders: '已有订单',
  refTransfers: '已有代付',
  refRules: '商户组规则',
  refRolls: '轮询组',
  inUse: '通道仍被引用，不能删除，可改为关闭',
  notInUse: '未被引用，可以删除',
  yes: '有',
  no: '无',
  pluginMissing: '插件未注册（例如当前环境未开启测试通道），参数无法编辑，通道也不能开启。',
  configError: '参数无法解密，请重新填写全部参数后保存。',
  webhook: 'Webhook 地址',
  webhookHelp: '请把这个地址登记为上游后台的 Webhook 端点（同一上游账户的每条通道各登记自己的地址）。',
  webhookAfterSave: '该通道需要在上游后台登记 Webhook 地址：保存通道后在这里可以看到并复制。',
  test: '测试',
  enable: '开启',
  disable: '关闭',
  copy: '复制',
  balance: '查询上游余额',
  remove: '删除',
  more: '更多操作',
  meta: (plugin: string, id: number, t: string) => `${plugin} · 通道 #${id} · 创建于 ${t}`,
  on: '已开启',
  off: '已关闭',
  noPerm: '你没有编辑通道的权限，以下内容只读',
};

const RATE = /^\d{1,3}(\.\d{1,2})?$/;
const MONEY = /^\d+(\.\d{1,2})?$/;
const HOURS: SelectOption[] = [{ value: '', label: T.timeAny }, ...Array.from({ length: 24 }, (_, h) => ({ value: String(h), label: `${h}:00` }))];

export default function ChannelForm() {
  const { id } = useParams();
  const isNew = id === undefined || id === 'new';
  // 删除后先停用详情查询，避免随后刷新 /channels 前缀时重新请求已删除的通道（404）
  const [gone, setGone] = useState(false);
  const q = useGet<ChannelDetail>(isNew ? null : `/channels/${id}`, undefined, { enabled: !gone });
  usePageMeta({ title: isNew ? T.newTitle : T.editTitle, crumbs: [...T.crumbs, isNew ? T.newTitle : T.editTitle] });
  if (isNew) return <Editor detail={null} />;
  return <Async query={q}>{(d) => <Editor key={`${d.channel.id}-${d.channel.updated_at}`} detail={d} onDeleted={() => flushSync(() => setGone(true))} />}</Async>;
}

interface FormState {
  plugin: string;
  pay_type_id: string;
  name: string;
  mode: string;
  rate_bp: string;
  cost_bp: string;
  status: boolean;
  app_types: string[];
  config: Record<string, string>;
  pay_min: string;
  pay_max: string;
  day_limit: string;
  day_max_orders: string;
  time_start: string;
  time_stop: string;
  wx_mp_id: string;
  wx_mini_id: string;
  /** 分账 / 子通道开关：新增时随表单提交；编辑已有通道时在侧栏单独保存（PUT /channels/{id}/features） */
  profit_sharing: boolean;
  sub_required: boolean;
  sub_self_service: boolean;
}

const str = (v: number | string | null | undefined) => (v === null || v === undefined ? '' : String(v));
const zeroToEmpty = (v: string) => (/^0+(\.0+)?$/.test(v) ? '' : v);

function initialState(d: ChannelDetail | null): FormState {
  if (!d) {
    return { plugin: '', pay_type_id: '', name: '', mode: '0', rate_bp: '100.00', cost_bp: '0.00', status: false, app_types: [], config: {}, pay_min: '', pay_max: '', day_limit: '', day_max_orders: '', time_start: '', time_stop: '', wx_mp_id: '', wx_mini_id: '', profit_sharing: false, sub_required: false, sub_self_service: false };
  }
  const c = d.channel;
  return {
    plugin: c.plugin,
    pay_type_id: String(c.pay_type_id),
    name: c.name,
    mode: String(c.mode),
    rate_bp: c.rate_bp,
    cost_bp: c.cost_bp,
    status: c.status === 1,
    app_types: c.app_types ?? [],
    config: { ...(d.config ?? {}) },
    pay_min: str(c.pay_min),
    pay_max: str(c.pay_max),
    day_limit: zeroToEmpty(c.day_limit),
    day_max_orders: c.day_max_orders ? String(c.day_max_orders) : '',
    time_start: str(c.time_start),
    time_stop: str(c.time_stop),
    wx_mp_id: str(c.wx_mp_id),
    wx_mini_id: str(c.wx_mini_id),
    profit_sharing: c.profit_sharing === true,
    sub_required: c.sub_required === true,
    sub_self_service: c.sub_self_service === true,
  };
}

function pluginDefaults(p: Plugin | undefined): Record<string, string> {
  const out: Record<string, string> = {};
  for (const i of p?.inputs ?? []) out[i.key] = i.default ?? '';
  return out;
}

function visible(input: PluginInput, cfg: Record<string, string>, defs: PluginInput[]): boolean {
  if (!input.show_if) return true;
  const [k, v] = input.show_if.split('=').map((s) => s.trim());
  if (v === undefined) return true;
  const ref = cfg[k] ?? defs.find((d) => d.key === k)?.default ?? '';
  return ref === v;
}

function payTypeChoices(dict: Dict | undefined, plugin: Plugin | undefined, current: string): SelectOption[] {
  const names = plugin?.pay_types ?? [];
  return (dict?.pay_types ?? [])
    .filter((p) => names.includes(p.name) || String(p.id) === current)
    .map((p) => ({ value: String(p.id), label: `${p.show_name}（${p.name}）${p.status ? '' : ' · 已停用'}` }));
}

function Editor({ detail, onDeleted }: { detail: ChannelDetail | null; onDeleted?: () => void }) {
  const api = useApi();
  const navigate = useNavigate();
  const dict = useDict();
  const { can } = useSession();
  const invalidate = useInvalidate();
  const setData = useSetData();
  const test = useTestChannel(api);
  const editable = can(P.channelEdit);
  const plugins = useGet<{ items: Plugin[] }>('/plugins', undefined, { staleTime: 10 * 60_000 });
  const wx = useGet<{ items: WxAccount[] }>('/wx-accounts');
  const [f, setF] = useState<FormState>(() => initialState(detail));
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);
  const [serverError, setServerError] = useState<string | null>(null);

  const isNew = detail === null;
  const plugin: Plugin | undefined = detail?.plugin ?? plugins.data?.items.find((p) => p.name === f.plugin);
  const missing = detail?.channel.plugin_missing === true;
  const inputs = plugin?.inputs ?? [];
  const set = <K extends keyof FormState>(k: K, v: FormState[K]) => setF((s) => ({ ...s, [k]: v }));
  const setCfg = (k: string, v: string) => setF((s) => ({ ...s, config: { ...s.config, [k]: v } }));

  const pickPlugin = (name: string) => {
    const p = plugins.data?.items.find((x) => x.name === name);
    const choices = payTypeChoices(dict, p, '');
    setF((s) => ({ ...s, plugin: name, config: pluginDefaults(p), app_types: [], pay_type_id: choices.some((c) => c.value === s.pay_type_id) ? s.pay_type_id : (choices[0]?.value ?? '') }));
  };

  // 信任类参数（接口地址、验签公钥 / 证书）有改动时，已保存的密钥必须重新填写（后端同样校验）
  const trustChanged = detail?.config_error
    ? []
    : inputs.filter((i) => {
        if (!detail?.trust_inputs?.includes(i.key)) return false;
        const v = (f.config[i.key] ?? '').trim();
        return v !== '' && v !== (detail.config?.[i.key] ?? '').trim();
      });

  const validate = (): Record<string, string> => {
    const e: Record<string, string> = {};
    if (!f.plugin) e.plugin = T.choose(T.plugin);
    if (!f.pay_type_id) e.pay_type_id = T.choose(T.payType);
    if (!f.name.trim()) e.name = T.required(T.name);
    for (const k of ['rate_bp', 'cost_bp'] as const) if (!RATE.test(f[k]) || Number(f[k]) > 100) e[k] = T.badRate;
    for (const k of ['pay_min', 'pay_max', 'day_limit'] as const) if (f[k] && !MONEY.test(f[k])) e[k] = T.badMoney;
    if (!e.pay_min && !e.pay_max && f.pay_min && f.pay_max && Number(f.pay_max) > 0 && Number(f.pay_min) > Number(f.pay_max)) e.pay_min = T.minMax;
    if (f.day_max_orders && !/^\d+$/.test(f.day_max_orders)) e.day_max_orders = T.badInt;
    if ((f.time_start === '') !== (f.time_stop === '')) e.time_start = T.timePair;
    if (!missing) {
      for (const i of inputs) {
        if (!visible(i, f.config, inputs)) continue;
        const v = (f.config[i.key] ?? '').trim();
        if (v) continue;
        const stored = i.secret && detail?.config_set?.[i.key] === true && !detail.config_error;
        if (stored && trustChanged.length > 0) e[`cfg.${i.key}`] = T.reenter(i.label);
        else if (i.required && !stored) e[`cfg.${i.key}`] = T.required(i.label);
      }
    }
    return e;
  };

  const submit = async (ev: FormEvent) => {
    ev.preventDefault();
    if (busy || !editable) return;
    const e = validate();
    setErrors(e);
    setServerError(null);
    if (Object.keys(e).length) {
      toast.error(T.fixErrors);
      return;
    }
    const body: Record<string, unknown> = {
      pay_type_id: Number(f.pay_type_id),
      name: f.name.trim(),
      mode: Number(f.mode),
      rate_bp: f.rate_bp,
      cost_bp: f.cost_bp,
      status: f.status ? 1 : 0,
      app_types: plugin?.app_types?.length ? f.app_types : [],
      pay_min: f.pay_min ? f.pay_min : null,
      pay_max: f.pay_max ? f.pay_max : null,
      day_limit: f.day_limit || '0',
      day_max_orders: f.day_max_orders ? Number(f.day_max_orders) : 0,
      time_start: f.time_start === '' ? null : Number(f.time_start),
      time_stop: f.time_stop === '' ? null : Number(f.time_stop),
      wx_mp_id: f.wx_mp_id ? Number(f.wx_mp_id) : null,
      wx_mini_id: f.wx_mini_id ? Number(f.wx_mini_id) : null,
    };
    if (!missing) {
      const cfg: Record<string, string> = {};
      for (const i of inputs) {
        const v = f.config[i.key] ?? '';
        if (i.secret && v.trim() === '') continue;
        cfg[i.key] = i.type === 'textarea' ? v : v.trim();
      }
      body.config = cfg;
    }
    setBusy(true);
    try {
      if (isNew) {
        body.plugin = f.plugin;
        body.profit_sharing = f.profit_sharing;
        body.sub_required = f.sub_required;
        body.sub_self_service = f.sub_self_service;
        const d = await api.post<ChannelDetail>('/channels', body);
        toast.success(T.created);
        invalidate('/channels', '/dict', '/pay-types');
        navigate(`/channels/${d.channel.id}`, { replace: true });
      } else {
        const d = await api.put<ChannelDetail>(`/channels/${detail.channel.id}`, body);
        toast.success(T.saved);
        invalidate('/channels', '/dict', '/pay-types', '/rolls');
        setData(`/channels/${detail.channel.id}`, d);
      }
    } catch (err) {
      setServerError(errorMessage(err));
      toast.error(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  const reload = () => invalidate('/channels', '/dict', '/rolls');
  const c = detail?.channel;
  const moreMenu: MenuEntry[] = c
    ? [
        ...(editable ? [{ key: 'copy', label: T.copy, icon: 'copy' as const, onSelect: () => void copyChannel(api, c.id, c.name).then((d) => d && (reload(), navigate(`/channels/${d.channel.id}`))) }] : []),
        ...(can(P.transferOperate) && c.capabilities?.transfer ? [{ key: 'balance', label: T.balance, icon: 'wallet' as const, onSelect: () => void channelBalance(api, c.id) }] : []),
        ...(editable
          ? [
              { type: 'separator' as const, key: 'sep' },
              { key: 'delete', label: T.remove, icon: 'trash' as const, danger: true, disabled: detail?.in_use, onSelect: () => void deleteChannel(api, c.id, c.name).then((ok) => ok && (onDeleted?.(), navigate('/channels', { replace: true }), reload())) },
            ]
          : []),
      ]
    : [];

  const head = (
    <DetailHead
      back="/channels"
      backLabel={T.back}
      title={c ? c.name : T.newTitle}
      tags={
        c && (
          <>
            {c.plugin_missing ? <Tag tone="danger">插件缺失</Tag> : <Tag tone={c.status ? 'success' : 'neutral'}>{c.status ? T.on : T.off}</Tag>}
            <StatusBadge kind="channelMode" value={c.mode} plain />
          </>
        )
      }
      sub={c ? T.meta(c.plugin, c.id, formatTime(c.created_at)) : T.basicSub}
      actions={
        c &&
        editable && (
          <>
            {!c.plugin_missing && (
              <Button icon="bolt" onClick={() => void test.run(c.id, c.name)}>
                {T.test}
              </Button>
            )}
            {c.status === 1 ? (
              <Button variant="danger" onClick={() => void toggleChannel(api, c.id, c.name, false).then((ok) => ok && (reload(), invalidate(`/channels/${c.id}`)))}>
                {T.disable}
              </Button>
            ) : (
              !c.plugin_missing && (
                <Button variant="success" onClick={() => void toggleChannel(api, c.id, c.name, true).then((ok) => ok && (reload(), invalidate(`/channels/${c.id}`)))}>
                  {T.enable}
                </Button>
              )
            )}
            {moreMenu.length > 0 && <RowActions items={moreMenu} label={T.more} />}
          </>
        )
      }
    />
  );

  const err = (k: string) => errors[k];
  const pluginOptions: SelectOption[] = (plugins.data?.items ?? []).map((p) => ({ value: p.name, label: `${p.title}（${p.name}）` }));
  const payChoices = payTypeChoices(dict, plugin, f.pay_type_id);
  const wxOptions = (kind: number): SelectOption[] => [{ value: '', label: T.wxNone }, ...(wx.data?.items ?? []).filter((w) => w.kind === kind).map((w) => ({ value: String(w.id), label: `${w.name}（${w.appid}）${w.status ? '' : ' · 已停用'}` }))];

  const main = (
    <>
      {!editable && <Alert tone="info">{T.noPerm}</Alert>}
      <Card title={T.basic} sub={isNew ? T.basicSub : undefined}>
        <div className="ad-form-grid">
          <FormField label={T.plugin} required error={err('plugin')} help={!isNew ? '创建后不能更换' : undefined}>
            <Select value={f.plugin} options={pluginOptions.length ? pluginOptions : c ? [{ value: c.plugin, label: c.plugin_title || c.plugin }] : []} placeholder={T.pluginPh} disabled={!isNew || !editable} onChange={pickPlugin} />
          </FormField>
          <FormField label={T.payType} required error={err('pay_type_id')}>
            <Select value={f.pay_type_id} options={payChoices} disabled={!editable || !f.plugin} onChange={(v) => set('pay_type_id', v)} />
          </FormField>
          <FormField label={T.name} required error={err('name')}>
            <Input value={f.name} maxLength={64} placeholder={T.namePh} disabled={!editable} onValueChange={(v) => set('name', v)} />
          </FormField>
          <FormField label={T.rate} required error={err('rate_bp')} help={T.rateHelp}>
            <Input value={f.rate_bp} suffix="%" inputMode="decimal" disabled={!editable} onValueChange={(v) => set('rate_bp', v.replace(/[^\d.]/g, ''))} />
          </FormField>
          <FormField label={T.cost} required error={err('cost_bp')} help={T.costHelp}>
            <Input value={f.cost_bp} suffix="%" inputMode="decimal" disabled={!editable} onValueChange={(v) => set('cost_bp', v.replace(/[^\d.]/g, ''))} />
          </FormField>
          <FormField label={T.mode} help={T.modeHelp}>
            <RadioGroup aria-label={T.mode} value={f.mode} options={T.modes} disabled={!editable} onChange={(v) => set('mode', v)} />
          </FormField>
          {isNew && (
            <div className="ad-span-all">
              <Switch label={T.status} checked={f.status} disabled={!editable} onCheckedChange={(v) => set('status', v)} />
              <p className="ad-hint" style={{ marginTop: 4 }}>
                {T.statusHelp}
              </p>
            </div>
          )}
          {plugin?.app_types && plugin.app_types.length > 0 && (
            <FormField label={T.appTypes} help={T.appTypesHelp} className="ad-span-all">
              <div className="ch-checks" role="group" aria-label={T.appTypes}>
                {plugin.app_types.map((a) => (
                  <Checkbox
                    key={a.value}
                    label={a.label}
                    disabled={!editable}
                    checked={f.app_types.includes(a.value)}
                    onCheckedChange={(on) => set('app_types', on ? [...f.app_types, a.value] : f.app_types.filter((x) => x !== a.value))}
                  />
                ))}
              </div>
            </FormField>
          )}
        </div>
      </Card>

      <Card title={T.params} sub={plugin?.title}>
        {missing ? (
          <Alert tone="warning">{T.pluginMissing}</Alert>
        ) : !plugin ? (
          <p className="ad-hint">{T.pluginPh}</p>
        ) : (
          <>
            {detail?.config_error && <Alert tone="danger">{detail.config_error || T.configError}</Alert>}
            {plugin.note && <Alert tone="info">{plugin.note}</Alert>}
            {plugin.webhook_by_channel &&
              (detail?.webhook_url ? (
                <Alert tone="info" title={T.webhook}>
                  <span className="gp-copy">
                    <span className="pa-mono ad-break">{detail.webhook_url}</span>
                    <CopyButton text={detail.webhook_url} />
                  </span>
                  <br />
                  {T.webhookHelp}
                </Alert>
              ) : (
                <Alert tone="info">{T.webhookAfterSave}</Alert>
              ))}
            {inputs.length === 0 ? (
              <p className="ad-hint">{T.noParams}</p>
            ) : (
              <div className="ad-form-grid">
                {trustChanged.length > 0 && inputs.some((i) => i.secret && detail?.config_set?.[i.key]) && (
                  <Alert tone="warning" className="ad-span-all">
                    {T.reenterNote(trustChanged.map((i) => i.label).join('、'))}
                  </Alert>
                )}
                {inputs
                  .filter((i) => visible(i, f.config, inputs))
                  .map((i) => (
                    <ConfigField key={i.key} input={i} value={f.config[i.key] ?? ''} error={err(`cfg.${i.key}`)} masked={detail?.config_masked?.[i.key]} isSet={detail?.config_set?.[i.key] === true} disabled={!editable} onChange={(v) => setCfg(i.key, v)} />
                  ))}
              </div>
            )}
          </>
        )}
      </Card>

      <Card title={T.limits} sub={T.limitsSub}>
        <div className="ad-form-grid">
          <FormField label={T.payMin} error={err('pay_min')}>
            <Input value={f.pay_min} prefix="¥" inputMode="decimal" disabled={!editable} onValueChange={(v) => set('pay_min', v.replace(/[^\d.]/g, ''))} />
          </FormField>
          <FormField label={T.payMax} error={err('pay_max')}>
            <Input value={f.pay_max} prefix="¥" inputMode="decimal" disabled={!editable} onValueChange={(v) => set('pay_max', v.replace(/[^\d.]/g, ''))} />
          </FormField>
          <FormField label={T.dayLimit} error={err('day_limit')}>
            <Input value={f.day_limit} prefix="¥" inputMode="decimal" disabled={!editable} onValueChange={(v) => set('day_limit', v.replace(/[^\d.]/g, ''))} />
          </FormField>
          <FormField label={T.dayMax} error={err('day_max_orders')}>
            <Input value={f.day_max_orders} suffix="笔" inputMode="numeric" disabled={!editable} onValueChange={(v) => set('day_max_orders', v.replace(/\D/g, ''))} />
          </FormField>
          <FormField label={T.timeStart} error={err('time_start')} help={T.timeHelp}>
            <Select value={f.time_start} options={HOURS} disabled={!editable} onChange={(v) => set('time_start', v)} />
          </FormField>
          <FormField label={T.timeStop}>
            <Select value={f.time_stop} options={HOURS} disabled={!editable} onChange={(v) => set('time_stop', v)} />
          </FormField>
        </div>
      </Card>

      {isNew && plugin && (
        <Card title={FT.title} sub={FT.sub}>
          <FeatureSwitches plugin={plugin} mode={f.mode} value={f} disabled={!editable} onChange={(k, v) => set(k, v)} />
        </Card>
      )}

      {(plugin?.need_wx_mp || plugin?.need_wx_mini || f.wx_mp_id || f.wx_mini_id) && (
        <Card title={T.wx} sub={T.wxSub}>
          <div className="ad-form-grid">
            {(plugin?.need_wx_mp || f.wx_mp_id) && (
              <FormField label={T.wxMp}>
                <Select value={f.wx_mp_id} options={wxOptions(0)} disabled={!editable} onChange={(v) => set('wx_mp_id', v)} />
              </FormField>
            )}
            {(plugin?.need_wx_mini || f.wx_mini_id) && (
              <FormField label={T.wxMini}>
                <Select value={f.wx_mini_id} options={wxOptions(1)} disabled={!editable} onChange={(v) => set('wx_mini_id', v)} />
              </FormField>
            )}
          </div>
        </Card>
      )}

      {serverError && <Alert tone="danger">{serverError}</Alert>}
      <Can perm={P.channelEdit}>
        <div className="gp-form-actions" style={{ borderTop: 0, paddingTop: 0 }}>
          <Button type="submit" variant="primary" loading={busy}>
            {isNew ? T.create : T.save}
          </Button>
          <ButtonLink to="/channels">{T.cancel}</ButtonLink>
        </div>
      </Can>
    </>
  );

  const side = (
    <>
      {plugin && (
        <Card title={T.pluginInfo}>
          <Descriptions
            items={[
              { label: T.pluginTitle, value: `${plugin.title}（${plugin.name}）` },
              { label: T.payTypes, value: (plugin.pay_types ?? []).join('、') || '-' },
              { label: T.transTypes, value: (plugin.trans_types ?? []).join('、') || '-' },
              {
                label: T.caps,
                value: (
                  <span className="ch-caps">
                    {Object.entries(plugin.capabilities ?? {}).map(([k, v]) => (
                      <Tag key={k} tone={v ? 'success' : 'neutral'} plain={!v}>
                        {T.capNames[k] ?? k}
                      </Tag>
                    ))}
                  </span>
                ),
              },
            ]}
          />
        </Card>
      )}
      {detail && plugin && !missing && <FeaturesCard detail={detail} plugin={plugin} editable={editable} />}
      {detail && (
        <Card title={T.refs}>
          <Descriptions
            items={[
              { label: T.refOrders, value: yesNo(detail.refs?.orders) },
              { label: T.refTransfers, value: yesNo(detail.refs?.transfers) },
              { label: T.refRules, value: String(Number(detail.refs?.rules ?? 0)) },
              { label: T.refRolls, value: String(Number(detail.refs?.rolls ?? 0)) },
            ]}
          />
          <p className="ad-hint">{detail.in_use ? T.inUse : T.notInUse}</p>
        </Card>
      )}
    </>
  );

  return (
    <form onSubmit={submit} noValidate className="gp-stack">
      {head}
      <Columns main={main} side={side} />
      {test.modal}
    </form>
  );
}

function yesNo(v: unknown): string {
  if (typeof v === 'number') return v > 0 ? `${v}` : T.no;
  return v ? T.yes : T.no;
}

function ConfigField({ input: i, value, error, masked, isSet, disabled, onChange }: { input: PluginInput; value: string; error?: string; masked?: string; isSet: boolean; disabled: boolean; onChange: (v: string) => void }) {
  const help: ReactNode = i.secret ? (
    <>
      {isSet ? T.secretSet(masked || '••••') : T.secretUnset}
      {i.note ? ` · ${i.note}` : ''}
    </>
  ) : (
    i.note
  );
  let control: ReactNode;
  if (i.type === 'select') {
    control = <Select value={value} options={(i.options ?? []).map((o) => ({ value: o.value, label: o.label }))} disabled={disabled} onChange={onChange} />;
  } else if (i.type === 'radio') {
    control = <RadioGroup aria-label={i.label} value={value} options={i.options ?? []} disabled={disabled} onChange={onChange} />;
  } else if (i.type === 'textarea') {
    control = <Textarea value={value} rows={4} mono placeholder={i.secret && isSet ? T.secretPh : undefined} disabled={disabled} autoComplete="off" spellCheck={false} onValueChange={onChange} />;
  } else if (i.secret) {
    control = <PasswordInput value={value} placeholder={isSet ? T.secretPh : undefined} autoComplete="new-password" disabled={disabled} onValueChange={onChange} />;
  } else {
    control = <Input value={value} disabled={disabled} autoComplete="off" spellCheck={false} onValueChange={onChange} />;
  }
  return (
    <FormField label={i.label} required={i.required && !(i.secret && isSet)} error={error} help={help} className={i.type === 'textarea' ? 'ad-span-all' : undefined}>
      {control}
    </FormField>
  );
}

// ---------- 分账与子通道开关（文档 22.2） ----------

const FT = {
  title: '分账与子通道',
  sub: '控制该通道的订单是否参与分账、是否使用商户自有的子通道参数',
  ps: '参与分账',
  psHelp: '该通道的订单按「分账接收方」的规则分账；需要插件支持分账',
  psNo: '插件不支持分账',
  req: '必须使用子通道',
  reqHelp: '商户在该通道下没有可用子通道时，自动选路跳过这条通道；指定通道下单会提示先配置子通道',
  self: '允许商户自助添加子通道',
  selfHelp: '只能在商户直清通道上开启；还需系统设置「允许商户自助添加子通道」开启',
  subNo: '插件不支持子通道',
  directOnly: '仅商户直清通道可开启',
  saved: '已保存通道开关',
  manageSubs: '管理子通道',
  receivers: '分账接收方',
};

type FeatureKey = 'profit_sharing' | 'sub_required' | 'sub_self_service';

function featureSupport(plugin: Plugin, mode: string) {
  const ps = plugin.capabilities?.profit_share === true;
  const sub = (plugin.inputs ?? []).some((i) => (i as PluginInput & { sub?: boolean }).sub);
  return { ps, sub, self: sub && mode === '1' };
}

function FeatureSwitches({ plugin, mode, value, disabled, onChange }: { plugin: Plugin; mode: string; value: Record<FeatureKey, boolean>; disabled: boolean; onChange: (k: FeatureKey, v: boolean) => void }) {
  const sup = featureSupport(plugin, mode);
  const row = (k: FeatureKey, label: string, help: string, ok: boolean, why: string) => (
    <div key={k}>
      <Switch label={label} checked={value[k]} disabled={disabled || (!ok && !value[k])} onCheckedChange={(v) => onChange(k, v)} />
      <p className="ad-hint" style={{ marginTop: 4 }}>
        {ok ? help : why}
      </p>
    </div>
  );
  return (
    <div className="ad-form-section" style={{ gap: 12 }}>
      {row('profit_sharing', FT.ps, FT.psHelp, sup.ps, FT.psNo)}
      {row('sub_required', FT.req, FT.reqHelp, sup.sub, FT.subNo)}
      {row('sub_self_service', FT.self, FT.selfHelp, sup.self, sup.sub ? FT.directOnly : FT.subNo)}
    </div>
  );
}

function FeaturesCard({ detail, plugin, editable }: { detail: ChannelDetail; plugin: Plugin; editable: boolean }) {
  const api = useApi();
  const invalidate = useInvalidate();
  const c = detail.channel;
  const [v, setV] = useState<Record<FeatureKey, boolean>>({ profit_sharing: c.profit_sharing === true, sub_required: c.sub_required === true, sub_self_service: c.sub_self_service === true });
  const [busy, setBusy] = useState(false);
  const change = async (k: FeatureKey, on: boolean) => {
    if (busy) return;
    setBusy(true);
    try {
      const r = await api.put<Record<FeatureKey, boolean>>(`/channels/${c.id}/features`, { [k]: on });
      setV({ profit_sharing: r.profit_sharing, sub_required: r.sub_required, sub_self_service: r.sub_self_service });
      toast.success(FT.saved);
      invalidate('/channels', '/profit-share/channels');
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Card
      title={FT.title}
      sub={FT.sub}
      tools={
        <span className="gp-row-actions">
          <ButtonLink size="sm" variant="text" to={`/sub-channels?channel_id=${c.id}`}>
            {FT.manageSubs}
          </ButtonLink>
          <ButtonLink size="sm" variant="text" to={`/profit-sharing/receivers?channel_id=${c.id}`}>
            {FT.receivers}
          </ButtonLink>
        </span>
      }
    >
      <FeatureSwitches plugin={plugin} mode={String(c.mode)} value={v} disabled={!editable || busy} onChange={(k, on) => void change(k, on)} />
    </Card>
  );
}
