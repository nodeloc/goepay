import {
  Alert,
  Button,
  ButtonLink,
  Card,
  FormField,
  Input,
  PageHeader,
  PasswordInput,
  RadioGroup,
  Select,
  Switch,
  Textarea,
  errorMessage,
  toast,
  useApi,
  usePageMeta,
  useSession,
} from '@goepay/ui';
import { useState, type FormEvent } from 'react';
import { useNavigate, useParams } from 'react-router';
import { showSecret } from '../../components/Bits';
import { formDialog } from '../../components/FormDialog';
import { Async } from '../../components/Layout';
import { enumOptions, groupOptions } from '../../lib/options';
import { P } from '../../lib/perms';
import { useDict, useGet, useInvalidate } from '../../lib/query';
import type { Merchant, MerchantDetail } from '../../lib/types';
import { adminPasswordField } from './ops';
import './merchants.css';

const T = {
  newTitle: '新增商户',
  editTitle: (id: string) => `编辑商户 ${id}`,
  crumbsNew: ['商户管理', '商户列表', '新增商户'],
  crumbsEdit: ['商户管理', '商户列表', '编辑商户'],
  newSub: '创建后会生成 API 密钥（只显示一次）。邮箱与手机号都是登录账号，至少填一个才能登录商户中心。',
  editSub: '只会提交修改过的字段。登录密码请在商户详情里「重置登录密码」。',
  account: '登录账号',
  email: '邮箱',
  phone: '手机号',
  password: '登录密码',
  passwordHelp: '可留空：留空则商户暂时无法用密码登录',
  profile: '基本资料',
  group: '用户组',
  qq: 'QQ',
  site: '网站地址',
  remark: '备注',
  settle: '结算信息',
  settleType: '结算方式',
  settleAccount: '收款账号',
  settleName: '收款人姓名',
  perm: '状态与权限',
  status: '商户状态',
  payStatus: '收款权限',
  settleStatus: '结算权限',
  refund: '允许 API 退款',
  transfer: '允许代付',
  keyLogin: '允许密钥登录（商户号 + 密钥）',
  feeMode: '手续费承担',
  keyType: '签名方式',
  keyTypeHelp: '「仅 RSA」要求商户已配置 RSA 公钥',
  limit: '单笔限额',
  payMin: '单笔最低（元）',
  payMax: '单笔最高（元）',
  limitHelp: '留空表示沿用系统 / 通道设置；最高填 0 表示不限',
  save: '保存',
  create: '创建商户',
  cancel: '取消',
  saved: '已保存',
  created: '商户已创建',
  nothing: '没有要修改的内容',
  keyTitle: '新商户的 API 密钥',
  apiKey: 'API 密钥（key）',
  badEmail: '邮箱格式不正确',
  badPhone: '手机号格式不正确',
  badMoney: '请输入正确的金额（最多两位小数）',
  badUrl: '网站地址须以 http:// 或 https:// 开头',
  on: '开启',
  off: '关闭',
  securityTitle: '确认身份',
  securityDesc: (fields: string) => `本次修改涉及「${fields}」，属于商户安全设置，需要再次输入你的登录密码。`,
  securitySubmit: '确认并保存',
  noSecurity: '修改登录邮箱 / 手机号、签名方式、代付开关、密钥登录或结算信息需要「商户安全设置」权限，请联系超级管理员',
  securityLocked: '需要「商户安全设置」权限',
  accountHelp: '邮箱与手机号是登录和找回密码的凭据：修改后该商户已登录的会话会全部下线',
};

/** 属于「商户安全设置」的字段：修改时需要 merchant.security 权限并再次输入本人登录密码（与后端 securityFields 一致）。 */
const SECURITY_FIELDS: Record<string, string> = {
  email: '登录邮箱',
  phone: '登录手机号',
  key_type: T.keyType,
  transfer_enabled: T.transfer,
  key_login: '密钥登录',
  settle_type: T.settleType,
  settle_account: T.settleAccount,
  settle_name: T.settleName,
};

interface FormState {
  email: string;
  phone: string;
  password: string;
  group_id: string;
  qq: string;
  site_url: string;
  remark: string;
  settle_type: string;
  settle_account: string;
  settle_name: string;
  status: string;
  pay_status: boolean;
  settle_status: boolean;
  refund_enabled: boolean;
  transfer_enabled: boolean;
  key_login: boolean;
  fee_mode: string;
  key_type: string;
  pay_min: string;
  pay_max: string;
}

const EMPTY: FormState = {
  email: '',
  phone: '',
  password: '',
  group_id: '0',
  qq: '',
  site_url: '',
  remark: '',
  settle_type: '1',
  settle_account: '',
  settle_name: '',
  status: '1',
  pay_status: true,
  settle_status: true,
  refund_enabled: true,
  transfer_enabled: false,
  key_login: false,
  fee_mode: '0',
  key_type: '0',
  pay_min: '',
  pay_max: '',
};

function fromMerchant(m: Merchant): FormState {
  return {
    email: m.email ?? '',
    phone: m.phone ?? '',
    password: '',
    group_id: String(m.group_id),
    qq: m.qq ?? '',
    site_url: m.site_url ?? '',
    remark: m.remark ?? '',
    settle_type: String(m.settle_type),
    settle_account: m.settle_account ?? '',
    settle_name: m.settle_name ?? '',
    status: String(m.status),
    pay_status: m.pay_status === 1,
    settle_status: m.settle_status === 1,
    refund_enabled: m.refund_enabled,
    transfer_enabled: m.transfer_enabled,
    key_login: m.key_login,
    fee_mode: String(m.fee_mode),
    key_type: String(m.key_type),
    pay_min: m.pay_min ?? '',
    pay_max: m.pay_max ?? '',
  };
}

/** 表单值 → 接口字段。 */
function toBody(f: FormState): Record<string, unknown> {
  return {
    email: f.email.trim(),
    phone: f.phone.trim(),
    group_id: Number(f.group_id),
    qq: f.qq.trim(),
    site_url: f.site_url.trim(),
    remark: f.remark.trim(),
    settle_type: Number(f.settle_type),
    settle_account: f.settle_account.trim(),
    settle_name: f.settle_name.trim(),
    status: Number(f.status),
    pay_status: f.pay_status ? 1 : 0,
    settle_status: f.settle_status ? 1 : 0,
    refund_enabled: f.refund_enabled,
    transfer_enabled: f.transfer_enabled,
    key_login: f.key_login,
    fee_mode: Number(f.fee_mode),
    key_type: Number(f.key_type),
    pay_min: f.pay_min.trim() === '' ? null : f.pay_min.trim(),
    pay_max: f.pay_max.trim() === '' ? null : f.pay_max.trim(),
  };
}

const MONEY = /^\d+(\.\d{1,2})?$/;

function validate(f: FormState): Partial<Record<keyof FormState, string>> {
  const e: Partial<Record<keyof FormState, string>> = {};
  if (f.email.trim() && !/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(f.email.trim())) e.email = T.badEmail;
  if (f.phone.trim() && !/^\+?\d{5,20}$/.test(f.phone.trim())) e.phone = T.badPhone;
  if (f.pay_min.trim() && !MONEY.test(f.pay_min.trim())) e.pay_min = T.badMoney;
  if (f.pay_max.trim() && !MONEY.test(f.pay_max.trim())) e.pay_max = T.badMoney;
  if (f.site_url.trim() && !/^https?:\/\//i.test(f.site_url.trim())) e.site_url = T.badUrl;
  return e;
}

export default function MerchantForm() {
  const { id } = useParams();
  usePageMeta(id ? { title: T.editTitle(id), crumbs: T.crumbsEdit } : { title: T.newTitle, crumbs: T.crumbsNew });
  const q = useGet<MerchantDetail>(id ? `/merchants/${id}` : null);
  if (!id) return <Form />;
  return <Async query={q}>{(d) => <Form key={d.merchant.updated_at} merchant={d.merchant} />}</Async>;
}

function Form({ merchant }: { merchant?: Merchant }) {
  const api = useApi();
  const dict = useDict();
  const navigate = useNavigate();
  const invalidate = useInvalidate();
  const editing = Boolean(merchant);
  const { can } = useSession();
  const canSecurity = can(P.merchantSecurity);
  // 没有安全设置权限时：编辑页的登录账号、签名方式、结算信息只读；代付 / 密钥登录开关只读
  const settleLocked = editing && !canSecurity;
  const [initial] = useState<FormState>(() => (merchant ? fromMerchant(merchant) : EMPTY));
  const [f, setF] = useState<FormState>(initial);
  const [errors, setErrors] = useState<Partial<Record<keyof FormState, string>>>({});
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const set = <K extends keyof FormState>(k: K, v: FormState[K]) => setF((s) => ({ ...s, [k]: v }));
  const back = merchant ? `/merchants/${merchant.id}` : '/merchants';

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (busy) return;
    const errs = validate(f);
    setErrors(errs);
    setError(null);
    if (Object.keys(errs).length) return;
    const body = toBody(f);
    // 涉及安全字段时先弹窗输入本人密码，由弹窗提交（密码错误时弹窗保持打开）；取消则什么也不做
    const withSecurity = async <R,>(changed: string[], send: (extra: Record<string, unknown>) => Promise<R>): Promise<R | undefined> => {
      if (changed.length === 0) return send({});
      if (!canSecurity) throw new Error(T.noSecurity);
      return formDialog<R>({
        title: T.securityTitle,
        description: T.securityDesc(changed.map((k) => SECURITY_FIELDS[k]).join('、')),
        tone: 'danger',
        submitText: T.securitySubmit,
        fields: [adminPasswordField],
        onSubmit: (v) => send({ admin_password: v.admin_password }),
      });
    };
    setBusy(true);
    try {
      if (merchant) {
        const before = toBody(initial);
        const diff: Record<string, unknown> = {};
        for (const [k, v] of Object.entries(body)) if (JSON.stringify(v) !== JSON.stringify(before[k])) diff[k] = v;
        if (Object.keys(diff).length === 0) {
          setError(T.nothing);
          return;
        }
        const changed = Object.keys(diff).filter((k) => k in SECURITY_FIELDS);
        const r = await withSecurity(changed, (extra) => api.put<Merchant>(`/merchants/${merchant.id}`, { ...diff, ...extra }));
        if (!r) return;
        toast.success(T.saved);
        invalidate('/merchants', '/dict', '/badges');
        navigate(back);
      } else {
        const create: Record<string, unknown> = {};
        for (const [k, v] of Object.entries(body)) if (v !== '' && v !== null) create[k] = v;
        if (f.password) create.password = f.password;
        // 新建商户时只有打开代付 / 密钥登录才算安全设置（结算信息由管理员代填属于正常业务）
        const changed = (['transfer_enabled', 'key_login'] as const).filter((k) => f[k]);
        const r = await withSecurity(changed, (extra) => api.post<{ merchant: Merchant; api_key: string }>('/merchants', { ...create, ...extra }));
        if (!r) return;
        toast.success(T.created);
        invalidate('/merchants', '/dict', '/badges');
        await showSecret({ title: T.keyTitle, items: [{ label: T.apiKey, value: r.api_key }] });
        navigate(`/merchants/${r.merchant.id}`, { replace: true });
      }
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <>
      <PageHeader title={merchant ? T.editTitle(String(merchant.id)) : T.newTitle} sub={editing ? T.editSub : T.newSub} />
      <Card as="section">
        <form className="ad-form" onSubmit={submit} noValidate>
          <div className="ad-form-section">
            <h4>{T.account}</h4>
            <div className="ad-form-grid">
              <FormField label={T.email} error={errors.email} help={settleLocked ? T.securityLocked : editing ? T.accountHelp : undefined}>
                <Input type="email" value={f.email} disabled={settleLocked} maxLength={128} autoComplete="off" placeholder="name@example.com" onValueChange={(v) => set('email', v)} />
              </FormField>
              <FormField label={T.phone} error={errors.phone} help={settleLocked ? T.securityLocked : undefined}>
                <Input value={f.phone} disabled={settleLocked} inputMode="tel" maxLength={20} autoComplete="off" onValueChange={(v) => set('phone', v)} />
              </FormField>
              {!editing && (
                <FormField label={T.password} help={T.passwordHelp}>
                  <PasswordInput value={f.password} autoComplete="new-password" maxLength={128} onValueChange={(v) => set('password', v)} />
                </FormField>
              )}
            </div>
          </div>

          <div className="ad-form-section">
            <h4>{T.profile}</h4>
            <div className="ad-form-grid">
              <FormField label={T.group}>
                <Select value={f.group_id} options={groupOptions(dict, false)} onChange={(v) => set('group_id', v)} />
              </FormField>
              <FormField label={T.qq}>
                <Input value={f.qq} maxLength={20} inputMode="numeric" onValueChange={(v) => set('qq', v)} />
              </FormField>
              <FormField label={T.site} error={errors.site_url}>
                <Input value={f.site_url} maxLength={255} placeholder="https://shop.example.com" onValueChange={(v) => set('site_url', v)} />
              </FormField>
              <FormField label={T.remark} className="ad-span-all">
                <Textarea value={f.remark} maxLength={500} rows={2} onValueChange={(v) => set('remark', v)} />
              </FormField>
            </div>
          </div>

          <div className="ad-form-section">
            <h4>{T.settle}</h4>
            <div className="ad-form-grid">
              <FormField label={T.settleType}>
                <Select value={f.settle_type} disabled={settleLocked} options={enumOptions(dict, 'settle_type', false)} onChange={(v) => set('settle_type', v)} />
              </FormField>
              <FormField label={T.settleAccount} help={settleLocked ? T.securityLocked : undefined}>
                <Input value={f.settle_account} disabled={settleLocked} maxLength={128} autoComplete="off" onValueChange={(v) => set('settle_account', v)} />
              </FormField>
              <FormField label={T.settleName}>
                <Input value={f.settle_name} disabled={settleLocked} maxLength={64} autoComplete="off" onValueChange={(v) => set('settle_name', v)} />
              </FormField>
            </div>
          </div>

          <div className="ad-form-section">
            <h4>{T.perm}</h4>
            <div className="ad-form-grid">
              <FormField label={T.status}>
                <Select value={f.status} options={enumOptions(dict, 'merchant_status', false)} onChange={(v) => set('status', v)} />
              </FormField>
              <FormField label={T.feeMode}>
                <RadioGroup aria-label={T.feeMode} value={f.fee_mode} options={enumOptions(dict, 'fee_mode', false)} onChange={(v) => set('fee_mode', v)} />
              </FormField>
              <FormField label={T.keyType} help={settleLocked ? T.securityLocked : T.keyTypeHelp}>
                <RadioGroup aria-label={T.keyType} value={f.key_type} disabled={settleLocked} options={enumOptions(dict, 'key_type', false)} onChange={(v) => set('key_type', v)} />
              </FormField>
              <FormField label={T.payMin} error={errors.pay_min} help={T.limitHelp}>
                <Input value={f.pay_min} prefix="¥" inputMode="decimal" onValueChange={(v) => set('pay_min', v.replace(/[^\d.]/g, ''))} />
              </FormField>
              <FormField label={T.payMax} error={errors.pay_max}>
                <Input value={f.pay_max} prefix="¥" inputMode="decimal" onValueChange={(v) => set('pay_max', v.replace(/[^\d.]/g, ''))} />
              </FormField>
            </div>
            <div className="ad-switches">
              <Switch label={T.payStatus} checked={f.pay_status} onCheckedChange={(v) => set('pay_status', v)} />
              <Switch label={T.settleStatus} checked={f.settle_status} onCheckedChange={(v) => set('settle_status', v)} />
              <Switch label={T.refund} checked={f.refund_enabled} onCheckedChange={(v) => set('refund_enabled', v)} />
              <Switch label={T.transfer} checked={f.transfer_enabled} disabled={!canSecurity} onCheckedChange={(v) => set('transfer_enabled', v)} />
              <Switch label={T.keyLogin} checked={f.key_login} disabled={!canSecurity} onCheckedChange={(v) => set('key_login', v)} />
            </div>
          </div>

          {error && <Alert tone="danger">{error}</Alert>}
          <div className="gp-form-actions">
            <Button type="submit" variant="primary" loading={busy}>
              {editing ? T.save : T.create}
            </Button>
            <ButtonLink to={back}>{T.cancel}</ButtonLink>
          </div>
        </form>
      </Card>
    </>
  );
}
