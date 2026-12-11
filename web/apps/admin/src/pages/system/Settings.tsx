import {
  Alert,
  Button,
  Card,
  CopyButton,
  Descriptions,
  FormField,
  Icon,
  Input,
  PasswordInput,
  Select,
  Switch,
  Tabs,
  Tag,
  Textarea,
  confirm,
  errorMessage,
  formatTime,
  toast,
  useApi,
  useSession,
} from '@goepay/ui';
import { useMemo, useState, type FormEvent } from 'react';
import { useSearchParams } from 'react-router';
import { Async } from '../../components/Layout';
import { formDialog } from '../../components/FormDialog';
import type { SmsStatus } from '../../lib/ext-types';
import { P } from '../../lib/perms';
import { useGet, useInvalidate, useSetData } from '../../lib/query';
import type { PlatformKey, SettingItem, SettingsData, SystemInfo, WxAccount } from '../../lib/types';
import { useIsSuper, type AdminSession } from '../../session';
import './system.css';

const T = {
  navLabel: '设置分类',
  pick: '设置分类',
  keyTab: '平台密钥',
  save: '保存设置',
  saveN: (n: number) => `保存设置（${n}）`,
  discard: '撤销修改',
  restoreGroup: '恢复默认',
  restoreItem: '恢复默认',
  defaultTag: '默认值',
  dirtyNote: (n: number) => `${n} 项修改尚未保存`,
  nothing: '没有需要保存的修改',
  saved: '设置已保存',
  savedBy: (time: string, who: string) => `已保存，${time} 由 ${who} 修改`,
  restored: '已恢复默认值',
  restoreTitle: (title: string) => `恢复「${title}」的默认值？`,
  restoreDesc: (def: string) => `恢复后使用系统默认值${def ? `（${def}）` : ''}，立即生效。`,
  restoreGroupTitle: (name: string) => `把「${name}」分组恢复为默认值？`,
  restoreGroupDesc: (n: number) => `将清除本组 ${n} 项单独设置（密钥类配置不受影响），立即生效。`,
  restoreGroupNone: '本组没有单独设置过的配置项',
  secretSet: '已设置，留空表示不修改',
  secretUnset: '未设置',
  secretSuperOnly: '仅超级管理员可修改密钥类配置',
  superOnly: '仅超级管理员可修改',
  secretTagSet: '已设置',
  secretTagUnset: '未设置',
  intRange: (min?: number, max?: number) => (min !== undefined && max !== undefined ? `范围 ${min} ~ ${max}` : min !== undefined ? `不小于 ${min}` : max !== undefined ? `不大于 ${max}` : ''),
  badInt: '请输入整数',
  badRange: (min?: number, max?: number) => `取值超出范围（${min ?? '-∞'} ~ ${max ?? '∞'}）`,
  badAmount: '请输入正确的金额（最多两位小数）',
  badBp: '请输入 0 ~ 100 之间的百分比（最多两位小数）',
  fixErrors: '请先修正标红的配置项',
  groupSub: '修改后点击底部「保存设置」生效；未单独设置的项使用系统默认值。',
  // 平台密钥
  keyTitle: '平台 RSA 密钥',
  keySub: '商户用这把公钥验证平台回调与 V2 接口响应的 RSA 签名；私钥不会出现在任何接口里。',
  keyState: '状态',
  keySetYes: '已生成',
  keySetNo: '未生成',
  fingerprint: '公钥指纹',
  pem: '公钥（PEM）',
  base64: '公钥（Base64，一行）',
  copyPem: '复制 PEM 公钥',
  copyB64: '复制 Base64 公钥',
  regenerate: '重新生成密钥对',
  regenSuperOnly: '仅超级管理员可以重新生成平台密钥。',
  regenTitle: '重新生成平台密钥对',
  regenWarn: '重新生成后旧私钥立即作废：所有使用 RSA 验签（V2 接口、RSA 回调）的商户都必须更换为新的平台公钥，否则验签会全部失败。请确认已通知商户再操作。',
  regenPassword: '你的登录密码',
  regenConfirm: '输入 REGENERATE 确认',
  regenConfirmBad: '请输入大写的 REGENERATE',
  regenSubmit: '重新生成',
  regenDone: '已重新生成平台密钥对，请把新公钥发给使用 RSA 的商户',
};

/** 部分分组的说明（后端只给分组名）。 */
const GROUP_SUB: Record<string, string> = {
  站点: '站点信息会显示在收银台、商户中心与邮件中',
  订单与回调: '对所有商户生效：订单有效期、金额限制与商户回调策略',
  结算: '结算方式与手续费；单个商户组可在「商户组」里覆盖',
  代付: '商户代付的开关、费率与各代付方式的默认通道',
  注册与登录: '商户注册、审核与登录方式',
  风控: '违禁词、域名校验与下单 / 接口限速',
  邮件: '发送验证码、通知邮件使用的 SMTP 服务',
  数据清理: '定时任务按保留天数清理历史数据',
  测试支付: '后台「测试支付」与通道测试的收款商户',
  站内转账: '商户之间用余额互转；转账记录见「商户增值 › 站内转账」',
  用户组购买: '商户用余额购买、续费、更换用户组；可购买的组与价格在「商户增值 › 用户组套餐」里设置',
  保证金: '保证金是独立科目，不能结算或代付；单个商户的额度与退还、扣罚在「商户增值 › 保证金」处理',
  邀请返利: '被邀请商户的订单按比例给邀请人返利；明细见「商户增值 › 邀请返利」',
  实名认证: '商户提交实名资料后由后台人工审核（「商户管理 › 实名审核」）；可要求未实名的商户不能收款或结算',
  短信: '短信验证码用于手机号注册、登录与找回密码；发送记录与测试发送见「系统管理 › 短信服务」',
  快捷登录: '商户用微信 / 支付宝扫码登录商户中心；需要先在对应平台配置回调地址',
  消息通知: '商户与平台的事件通知（邮件、企业微信、钉钉、Telegram、Webhook）；平台接收地址与模板见「系统管理 › 消息通知」',
  分账: '订单支付成功后按接收方比例分给第三方；需要在通道上开启分账（「支付接口 › 支付通道」）',
  子通道: '商户自有的通道参数；管理员可在「支付接口 › 子通道」为商户添加',
};

/** 快捷登录的回调地址（填到公众号「网页授权域名」/ 支付宝应用「授权回调地址」）。 */
const OAUTH_CALLBACK = (site: string, provider: 'wechat' | 'alipay') => `${site.endsWith('/') ? site : `${site}/`}merchant/api/auth/oauth/${provider}/callback`;

const KEY_TAB = '__platform_key__';
const MONEY = /^\d+(\.\d{1,2})?$/;

function validate(item: SettingItem, v: string): string | undefined {
  const s = v.trim();
  if (item.secret) return undefined;
  switch (item.type) {
    case 'int': {
      if (!/^-?\d+$/.test(s)) return T.badInt;
      const n = Number(s);
      if ((item.min !== undefined && n < item.min) || (item.max !== undefined && n > item.max)) return T.badRange(item.min, item.max);
      return undefined;
    }
    case 'amount':
      return MONEY.test(s) ? undefined : T.badAmount;
    case 'bp':
      return MONEY.test(s) && Number(s) <= 100 ? undefined : T.badBp;
    default:
      return undefined;
  }
}

export default function Settings() {
  const q = useGet<SettingsData>('/settings');
  return <Async query={q}>{(data) => <SettingsView data={data} />}</Async>;
}

function SettingsView({ data }: { data: SettingsData }) {
  const api = useApi();
  const setData = useSetData();
  const invalidate = useInvalidate();
  const isSuper = useIsSuper();
  const { session } = useSession<AdminSession>();
  const [sp, setSp] = useSearchParams();
  const groups = data.groups;
  const tab = sp.get('tab') ?? groups[0]?.name ?? '';
  const setTab = (t: string) =>
    setSp(
      (prev) => {
        const n = new URLSearchParams(prev);
        n.set('tab', t);
        return n;
      },
      { replace: true },
    );

  // 只记录改动过的键：值与服务器不同才算修改
  const [edits, setEdits] = useState<Record<string, string>>({});
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);
  const [savedAt, setSavedAt] = useState<string | null>(null);

  const items = useMemo(() => new Map(groups.flatMap((g) => g.items.map((it) => [it.key, it] as const))), [groups]);
  const dirtyKeys = Object.keys(edits).filter((k) => {
    const it = items.get(k);
    if (!it) return false;
    return it.secret ? edits[k] !== '' : edits[k] !== it.value;
  });
  const dirtyIn = (name: string) => groups.find((g) => g.name === name)?.items.filter((it) => dirtyKeys.includes(it.key)).length ?? 0;

  const change = (it: SettingItem, v: string) => {
    setEdits((e) => ({ ...e, [it.key]: v }));
    if (errors[it.key]) setErrors((e) => ({ ...e, [it.key]: '' }));
  };

  const save = async (e?: FormEvent) => {
    e?.preventDefault();
    if (busy) return;
    if (dirtyKeys.length === 0) {
      toast.info(T.nothing);
      return;
    }
    const errs: Record<string, string> = {};
    const values: Record<string, string> = {};
    for (const k of dirtyKeys) {
      const it = items.get(k)!;
      const m = validate(it, edits[k]);
      if (m) errs[k] = m;
      values[k] = it.type === 'text' || it.secret ? edits[k] : edits[k].trim();
    }
    setErrors(errs);
    if (Object.keys(errs).length) {
      toast.error(T.fixErrors);
      // 切到第一个有错的分组
      const first = groups.find((g) => g.items.some((it) => errs[it.key]));
      if (first && first.name !== tab) setTab(first.name);
      return;
    }
    setBusy(true);
    try {
      const next = await api.put<SettingsData>('/settings', { values });
      setData('/settings', next);
      setEdits({});
      setSavedAt(new Date().toISOString());
      toast.success(T.saved);
      invalidate('/dict');
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  const restoreItem = async (it: SettingItem) => {
    const ok = await confirm({ title: T.restoreTitle(it.title), content: T.restoreDesc(it.secret ? '' : it.default), confirmText: T.restoreItem });
    if (!ok) return;
    try {
      await api.delete(`/settings/${encodeURIComponent(it.key)}`);
      setEdits((e) => {
        const n = { ...e };
        delete n[it.key];
        return n;
      });
      invalidate('/settings');
      toast.success(T.restored);
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const restoreGroup = async (name: string) => {
    const g = groups.find((x) => x.name === name);
    const list = g?.items.filter((it) => it.is_set && !it.secret && (isSuper || !it.super_only)) ?? [];
    if (list.length === 0) {
      toast.info(T.restoreGroupNone);
      return;
    }
    const ok = await confirm({ title: T.restoreGroupTitle(name), content: T.restoreGroupDesc(list.length), confirmText: T.restoreGroup, tone: 'danger' });
    if (!ok) return;
    setBusy(true);
    try {
      for (const it of list) await api.delete(`/settings/${encodeURIComponent(it.key)}`);
      setEdits((e) => {
        const n = { ...e };
        for (const it of list) delete n[it.key];
        return n;
      });
      toast.success(T.restored);
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      invalidate('/settings');
      setBusy(false);
    }
  };

  const navItems = groups.map((g) => {
    const n = dirtyIn(g.name);
    return { key: g.name, label: g.name, count: n > 0 ? n : undefined };
  });
  const current = groups.find((g) => g.name === tab) ?? groups[0];
  const pickOptions = [...groups.map((g) => ({ value: g.name, label: g.name })), { value: KEY_TAB, label: T.keyTab }];

  return (
    <div className="sys-settings">
      <nav className="pa-card sys-settings-nav" aria-label={T.navLabel}>
        <Tabs variant="vertical" aria-label={T.navLabel} items={navItems} value={tab === KEY_TAB ? '' : (current?.name ?? '')} onChange={setTab} />
        <div className="sys-settings-nav-sep" role="separator" />
        <button type="button" className="pa-nav-item" aria-current={tab === KEY_TAB ? 'page' : undefined} onClick={() => setTab(KEY_TAB)}>
          <Icon name="key" />
          {T.keyTab}
        </button>
      </nav>
      <div className="sys-settings-pick">
        <Select aria-label={T.pick} value={tab === KEY_TAB ? KEY_TAB : (current?.name ?? '')} options={pickOptions} onChange={setTab} />
      </div>

      {tab === KEY_TAB ? (
        <PlatformKeyCard isSuper={isSuper} />
      ) : (
        <form className="pa-card sys-settings-main" onSubmit={save} noValidate>
          {savedAt && (
            <div className="pa-toasts sys-saved">
              <div className="pa-toast pa-toast--success" role="status">
                <Icon name="check-circle" />
                <span>{T.savedBy(formatTime(savedAt).slice(0, 16), session?.user?.username ?? '-')}</span>
              </div>
            </div>
          )}
          {current ? (
            <GroupForm
              name={current.name}
              items={current.items}
              edits={edits}
              errors={errors}
              isSuper={isSuper}
              onChange={change}
              onRestore={(it) => void restoreItem(it)}
            />
          ) : (
            <Alert tone="info">{T.nothing}</Alert>
          )}
          <div className="sys-foot">
            <Button type="submit" variant="primary" loading={busy} disabled={dirtyKeys.length === 0}>
              {dirtyKeys.length ? T.saveN(dirtyKeys.length) : T.save}
            </Button>
            {dirtyKeys.length > 0 && (
              <Button
                onClick={() => {
                  setEdits({});
                  setErrors({});
                }}
                disabled={busy}
              >
                {T.discard}
              </Button>
            )}
            {current && (
              <Button onClick={() => void restoreGroup(current.name)} disabled={busy}>
                {T.restoreGroup}
              </Button>
            )}
            {dirtyKeys.length > 0 && <span className="sys-foot-note">{T.dirtyNote(dirtyKeys.length)}</span>}
          </div>
        </form>
      )}
    </div>
  );
}

interface GroupFormProps {
  name: string;
  items: SettingItem[];
  edits: Record<string, string>;
  errors: Record<string, string>;
  isSuper: boolean;
  onChange: (it: SettingItem, v: string) => void;
  onRestore: (it: SettingItem) => void;
}

/** 个别分组的上下文增强：短信按所选服务商切换各栏叫法；快捷登录的公众号用下拉选择并给出回调地址。 */
function useGroupExtras(name: string) {
  const { can } = useSession();
  const sms = useGet<SmsStatus>('/messaging/sms/status', undefined, { enabled: name === '短信' && can(P.messagingView), staleTime: 60_000 }).data;
  const wx = useGet<{ items: WxAccount[] }>('/wx-accounts', undefined, { enabled: name === '快捷登录' && can(P.channelView), staleTime: 60_000 }).data;
  const info = useGet<SystemInfo>('/system/info', undefined, { enabled: name === '快捷登录', staleTime: 5 * 60_000 }).data;
  return { sms, wx: wx?.items, siteUrl: info?.site_url ?? '' };
}

function GroupForm({ name, items: all, edits, errors, isSuper, onChange, onRestore }: GroupFormProps) {
  const extras = useGroupExtras(name);
  const valueOf = (it: SettingItem) => edits[it.key] ?? (it.secret ? '' : it.value);
  // 短信：按当前所选服务商改写标签与说明（腾讯云才需要应用 ID）
  const provider = extras.sms?.providers.find((p) => p.name === (edits.sms_provider ?? all.find((it) => it.key === 'sms_provider')?.value));
  const items = all
    .filter((it) => !(provider && it.key === 'sms_app_id' && !provider.need_app_id))
    .map((it): SettingItem => {
      if (!provider) return it;
      if (it.key === 'sms_key_id') return { ...it, title: provider.key_id_label };
      if (it.key === 'sms_key_secret') return { ...it, title: provider.secret_label };
      if (it.key === 'sms_region' && provider.region_note) return { ...it, note: provider.region_note };
      if (it.key === 'sms_tpl_code' && provider.template_note) return { ...it, note: provider.template_note };
      return it;
    });
  const fields = items.filter((it) => it.type !== 'bool');
  const bools = items.filter((it) => it.type === 'bool');
  const dirty = (it: SettingItem) => (it.key in edits ? (it.secret ? edits[it.key] !== '' : edits[it.key] !== it.value) : false);
  // 密钥类与高危配置（super_only）只有超级管理员能改：其他人看到的是只读值
  const locked = (it: SettingItem) => !isSuper && (it.secret || it.super_only === true);

  const meta = (it: SettingItem) => (
    <span className="sys-item-meta">
      {locked(it) && !it.secret && <Tag tone="neutral">{T.superOnly}</Tag>}
      {it.note && <span>{it.note}</span>}
      {it.type === 'int' && T.intRange(it.min, it.max) && <span>{T.intRange(it.min, it.max)}</span>}
      {!it.is_set && !it.secret && <span className="sys-default">{T.defaultTag}</span>}
      {it.is_set && !dirty(it) && !locked(it) && (
        <Button variant="text" size="sm" onClick={() => onRestore(it)}>
          {T.restoreItem}
        </Button>
      )}
    </span>
  );

  return (
    <div className="sys-group">
      <div className="sys-group-head">
        <h2 className="pa-card-title">{name}</h2>
        <p className="pa-card-sub">{GROUP_SUB[name] ?? T.groupSub}</p>
      </div>
      {name === '快捷登录' && extras.siteUrl && (
        <Alert tone="info" title="回调地址">
          <span className="sys-item-meta" style={{ flexDirection: 'column', alignItems: 'flex-start', gap: 4 }}>
            {(['wechat', 'alipay'] as const).map((p) => (
              <span key={p} className="gp-copy">
                <span>{p === 'wechat' ? '微信：' : '支付宝：'}</span>
                <span className="pa-mono ad-break">{OAUTH_CALLBACK(extras.siteUrl, p)}</span>
                <CopyButton text={OAUTH_CALLBACK(extras.siteUrl, p)} />
              </span>
            ))}
            <span>微信需在公众号后台把站点域名设为「网页授权域名」；更换公众号或支付宝 APPID 后，商户已有的绑定会失效，需要重新绑定。</span>
          </span>
        </Alert>
      )}
      {fields.length > 0 && (
        <div className="sys-grid">
          {fields.map((it) => (
            <FormField key={it.key} label={it.title} error={errors[it.key] || undefined} help={meta(it)} className={`${it.type === 'text' ? 'sys-wide' : ''} ${dirty(it) ? 'sys-dirty' : ''}`}>
              {it.key === 'oauth_wechat_account_id' && extras.wx ? (
                <Select
                  value={valueOf(it)}
                  options={[
                    { value: '0', label: '未选择' },
                    ...extras.wx.filter((w) => w.kind === 0 || String(w.id) === valueOf(it)).map((w) => ({ value: String(w.id), label: `#${w.id} ${w.name}（${w.appid}）${w.status ? '' : ' · 已停用'}` })),
                  ]}
                  disabled={locked(it)}
                  onChange={(v) => onChange(it, v)}
                />
              ) : (
                <SettingControl item={it} value={valueOf(it)} locked={locked(it)} onChange={(v) => onChange(it, v)} />
              )}
            </FormField>
          ))}
        </div>
      )}
      {bools.length > 0 && (
        <div className="sys-switches">
          {bools.map((it) => (
            <div key={it.key} className={`sys-switch-row ${dirty(it) ? 'sys-dirty' : ''}`}>
              <Switch label={it.title} checked={valueOf(it) === '1'} disabled={locked(it)} onCheckedChange={(c) => onChange(it, c ? '1' : '0')} />
              <span className="pa-help">{meta(it)}</span>
            </div>
          ))}
        </div>
      )}
    </div>
  );
}

function SettingControl({ item: it, value, locked, onChange }: { item: SettingItem; value: string; locked: boolean; onChange: (v: string) => void }) {
  if (it.secret) {
    return (
      <>
        <PasswordInput
          value={value}
          autoComplete="new-password"
          disabled={locked}
          placeholder={locked ? T.secretSuperOnly : it.is_set ? T.secretSet : T.secretUnset}
          onValueChange={onChange}
          wrapStyle={{ flex: 'none' }}
        />
        <span>
          <Tag tone={it.is_set ? 'success' : 'neutral'}>{it.is_set ? T.secretTagSet : T.secretTagUnset}</Tag>
        </span>
      </>
    );
  }
  switch (it.type) {
    case 'text':
      return <Textarea value={value} rows={4} disabled={locked} onValueChange={onChange} />;
    case 'select':
      return <Select value={value} options={it.options ?? []} disabled={locked} onChange={onChange} />;
    case 'int':
      return <Input value={value} inputMode="numeric" disabled={locked} onValueChange={(v) => onChange(v.replace(/[^\d-]/g, ''))} />;
    case 'amount':
      return <Input value={value} prefix="¥" inputMode="decimal" disabled={locked} onValueChange={(v) => onChange(v.replace(/[^\d.]/g, ''))} />;
    case 'bp':
      return <Input value={value} suffix="%" inputMode="decimal" disabled={locked} onValueChange={(v) => onChange(v.replace(/[^\d.]/g, ''))} />;
    default:
      return <Input value={value} disabled={locked} onValueChange={onChange} />;
  }
}

function PlatformKeyCard({ isSuper }: { isSuper: boolean }) {
  const api = useApi();
  const setData = useSetData();
  const q = useGet<PlatformKey>('/platform-key');
  const regenerate = () =>
    void formDialog({
      title: T.regenTitle,
      tone: 'danger',
      submitText: T.regenSubmit,
      width: 520,
      description: <Alert tone="danger">{T.regenWarn}</Alert>,
      fields: [
        { name: 'password', label: T.regenPassword, type: 'password', required: true },
        { name: 'confirm', label: T.regenConfirm, required: true, placeholder: 'REGENERATE', validate: (v) => (v === 'REGENERATE' ? undefined : T.regenConfirmBad) },
      ],
      onSubmit: (v) => api.post<PlatformKey>('/platform-key/regenerate', { password: v.password, confirm: v.confirm }),
    }).then((r) => {
      if (r) {
        setData('/platform-key', r);
        toast.success(T.regenDone);
      }
    });
  return (
    <Card as="section" className="sys-settings-main" title={T.keyTitle} sub={T.keySub}>
      <Async query={q}>
        {(k) => (
          <>
            <Descriptions
              items={[
                { label: T.keyState, value: <Tag tone={k.is_set ? 'success' : 'warning'}>{k.is_set ? T.keySetYes : T.keySetNo}</Tag> },
                {
                  label: T.fingerprint,
                  value: k.fingerprint ? (
                    <span className="gp-copy">
                      <span className="pa-mono">{k.fingerprint}</span>
                      <CopyButton text={k.fingerprint} />
                    </span>
                  ) : (
                    '-'
                  ),
                },
              ]}
            />
            {k.public_key_pem && (
              <div className="ad-form-section" style={{ gap: 8 }}>
                <div className="sys-item-meta">
                  <span className="pa-label">{T.pem}</span>
                  <CopyButton text={k.public_key_pem} label={T.copyPem} />
                  <span className="pa-label" style={{ marginLeft: 16 }}>
                    {T.base64}
                  </span>
                  <CopyButton text={k.public_key} label={T.copyB64} />
                </div>
                <pre className="gp-code sys-pem">{k.public_key_pem}</pre>
              </div>
            )}
            <div className="sys-foot">
              {isSuper ? (
                <Button variant="danger" icon="refresh" onClick={regenerate}>
                  {T.regenerate}
                </Button>
              ) : (
                <span className="ad-hint">{T.regenSuperOnly}</span>
              )}
            </div>
          </>
        )}
      </Async>
    </Card>
  );
}
