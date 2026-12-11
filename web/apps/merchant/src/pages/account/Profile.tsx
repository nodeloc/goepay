import { Alert, Button, Card, Descriptions, FormField, Input, Select, StatusBadge, Tag, TextLink, formatMoney, formatTime, maskAccount, maskEmail, maskName, maskPhone, statusLabel, toast, useApi, useSession } from '@goepay/ui';
import { useQueryClient } from '@tanstack/react-query';
import { useState } from 'react';
import { Async } from '../../components/Async';
import { Masked } from '../../components/Masked';
import { SensitiveDialog } from '../../components/SensitiveDialog';
import { useGet, useInvalidate } from '../../lib/query';
import type { Profile as ProfileData, SettleConfig } from '../../types';

const T = {
  account: '账户信息',
  pid: '商户 ID',
  group: '用户组',
  status: '账户状态',
  payStatus: '收款',
  settleStatus: '结算',
  balance: '账户余额',
  created: '注册时间',
  lastLogin: '上次登录',
  contact: '联系资料',
  edit: '修改',
  email: '邮箱',
  emailChange: '更换邮箱',
  emailUnset: '未绑定',
  phone: '手机号',
  qq: 'QQ',
  site: '网站地址',
  unset: '未填写',
  settle: '结算账户',
  settleSub: '结算款项会打到这个账户，请确保账号与姓名真实一致',
  settleType: '收款方式',
  settleAccount: '收款账号',
  settleName: '收款人姓名',
  settleEmpty: '还没有填写结算账户，填写后才能结算。',
  settleOff: '平台已关闭该账号的结算功能，如有疑问请联系平台。',
  fill: '填写',
  perms: '功能与限额',
  refund: '退款功能',
  transfer: '代付功能',
  enabled: '已开通',
  disabled: '未开通',
  feeMode: '手续费承担方',
  payLimit: '单笔限额',
  followSystem: '跟随系统设置',
  limitRange: (a: string, b: string) => `${a} – ${b}`,
  keyType: '签名方式',
  totp: '二次验证',
  totpOn: '已开启',
  totpOff: '未开启',
  security: '安全设置',
  // 编辑联系资料
  editTitle: '修改联系资料',
  phoneViaSms: '手机号需要在「安全设置」里通过短信验证码绑定或更换，验证后可用于短信登录与找回密码。',
  phoneGo: '去安全设置',
  qqHelp: '5–12 位数字，留空表示清除',
  qqInvalid: 'QQ 号应为 5–12 位数字',
  siteHelp: '以 http:// 或 https:// 开头的完整地址，留空表示清除',
  siteInvalid: '请输入以 http:// 或 https:// 开头的完整地址',
  noChange: '没有修改任何内容',
  saved: '资料已保存',
  save: '保存',
  // 结算账户
  settleTitle: '修改结算账户',
  accountHelp: { 1: '支付宝账号：手机号或邮箱', 2: '微信号或 OpenID（5–64 位字母、数字、_-）', 3: 'QQ 号（5–12 位数字）', 4: '银行卡号（8–30 位数字）' } as Record<number, string>,
  typeRequired: '请选择收款方式',
  accountRequired: '请输入收款账号',
  accountInvalid: '收款账号格式不正确',
  nameRequired: '请输入收款人姓名',
  settleSaved: '结算账户已保存',
};

const ACCOUNT_RE: Record<number, RegExp> = {
  1: /^(\+?\d{6,15}|[^\s@]+@[^\s@]+\.[^\s@]+)$/,
  2: /^[A-Za-z0-9_-]{5,64}$/,
  3: /^\d{5,12}$/,
  4: /^\d{8,30}$/,
};

/** 资料与结算账户（GET/PUT /account/profile、PUT /settle/account）。 */
export default function Profile() {
  const q = useGet<ProfileData>('/account/profile');
  return <Async query={q}>{(p) => <View profile={p} />}</Async>;
}

function View({ profile: p }: { profile: ProfileData }) {
  const [dialog, setDialog] = useState<null | 'contact' | 'settle'>(null);
  const settleFilled = Boolean(p.settle_account);
  return (
    <>
      {p.status === 2 && <Alert tone="warning">{statusLabel('merchant', 2)}</Alert>}
      <div className="mc-grid-2">
        <Card title={T.account}>
          <Descriptions
            items={[
              { label: T.pid, value: p.id, mono: true },
              { label: T.group, value: p.group_name || '-' },
              {
                label: T.status,
                value: (
                  <span className="gp-copy">
                    <StatusBadge kind="merchant" value={p.status} />
                    <Tag tone={p.pay_status === 1 ? 'success' : 'danger'} plain>
                      {T.payStatus} · {statusLabel('merchantPay', p.pay_status)}
                    </Tag>
                    <Tag tone={p.settle_status === 1 ? 'success' : 'danger'} plain>
                      {T.settleStatus} · {statusLabel('merchantSettle', p.settle_status)}
                    </Tag>
                  </span>
                ),
              },
              { label: T.balance, value: formatMoney(p.balance) },
              { label: T.created, value: formatTime(p.created_at) },
              { label: T.lastLogin, value: formatTime(p.last_login_at) },
            ]}
          />
        </Card>

        <Card
          title={T.contact}
          tools={
            <Button size="sm" icon="edit" onClick={() => setDialog('contact')}>
              {T.edit}
            </Button>
          }
        >
          <Descriptions
            items={[
              {
                label: T.email,
                value: (
                  <span className="gp-copy">
                    {p.email ? <Masked value={p.email} mask={maskEmail} label={T.email} /> : <span className="pa-muted">{T.emailUnset}</span>}
                    <TextLink to="/account/security">{T.emailChange}</TextLink>
                  </span>
                ),
              },
              { label: T.phone, value: p.phone ? <Masked value={p.phone} mask={maskPhone} label={T.phone} mono /> : <span className="pa-muted">{T.unset}</span> },
              { label: T.qq, value: p.qq || <span className="pa-muted">{T.unset}</span>, mono: Boolean(p.qq) },
              { label: T.site, value: p.site_url || <span className="pa-muted">{T.unset}</span> },
            ]}
          />
        </Card>

        <Card
          title={T.settle}
          sub={T.settleSub}
          tools={
            <Button size="sm" icon="edit" onClick={() => setDialog('settle')}>
              {settleFilled ? T.edit : T.fill}
            </Button>
          }
        >
          {p.settle_status === 0 && <Alert tone="warning">{T.settleOff}</Alert>}
          {settleFilled ? (
            <Descriptions
              items={[
                { label: T.settleType, value: statusLabel('settleType', p.settle_type) },
                { label: T.settleAccount, value: <Masked value={p.settle_account} mask={maskAccount} label={T.settleAccount} mono /> },
                { label: T.settleName, value: <Masked value={p.settle_name} mask={maskName} label={T.settleName} /> },
              ]}
            />
          ) : (
            <p className="mc-hint">{T.settleEmpty}</p>
          )}
        </Card>

        <Card title={T.perms}>
          <Descriptions
            items={[
              { label: T.refund, value: <Tag tone={p.refund_enabled ? 'success' : 'neutral'}>{p.refund_enabled ? T.enabled : T.disabled}</Tag> },
              { label: T.transfer, value: <Tag tone={p.transfer_enabled ? 'success' : 'neutral'}>{p.transfer_enabled ? T.enabled : T.disabled}</Tag> },
              { label: T.feeMode, value: statusLabel('feeMode', p.fee_mode) },
              { label: T.payLimit, value: p.pay_min == null && p.pay_max == null ? T.followSystem : T.limitRange(p.pay_min == null ? '-' : formatMoney(p.pay_min), p.pay_max == null ? '-' : formatMoney(p.pay_max)) },
              { label: T.keyType, value: statusLabel('keyType', p.key_type) },
              {
                label: T.totp,
                value: (
                  <span className="gp-copy">
                    <Tag tone={p.totp_enabled ? 'success' : 'warning'}>{p.totp_enabled ? T.totpOn : T.totpOff}</Tag>
                    <TextLink to="/account/security">{T.security}</TextLink>
                  </span>
                ),
              },
            ]}
          />
        </Card>
      </div>

      <ContactDialog open={dialog === 'contact'} onClose={() => setDialog(null)} profile={p} />
      <SettleDialog open={dialog === 'settle'} onClose={() => setDialog(null)} profile={p} />
    </>
  );
}

interface DialogProps {
  open: boolean;
  onClose: () => void;
  profile: ProfileData;
}

function ContactDialog(props: DialogProps) {
  return props.open ? <ContactBody {...props} /> : null;
}

function ContactBody({ onClose, profile: p }: DialogProps) {
  const api = useApi();
  const qc = useQueryClient();
  const { refresh } = useSession();
  const [qq, setQq] = useState(p.qq);
  const [site, setSite] = useState(p.site_url);
  const [errors, setErrors] = useState<Partial<Record<'qq' | 'site' | 'form', string>>>({});
  // 手机号只读：绑定 / 更换只能在「安全设置」里经短信验证完成（资料接口不再接受新号码）
  const qqChanged = qq.trim() !== p.qq;
  const siteChanged = site.trim() !== p.site_url;

  const validate = () => {
    const fe: typeof errors = {};
    if (qqChanged && qq.trim() && !/^\d{5,12}$/.test(qq.trim())) fe.qq = T.qqInvalid;
    if (siteChanged && site.trim() && !/^https?:\/\/\S+$/i.test(site.trim())) fe.site = T.siteInvalid;
    if (!qqChanged && !siteChanged) fe.form = T.noChange;
    setErrors(fe);
    return Object.keys(fe).length === 0;
  };

  const submit = async () => {
    // 只提交改动过的字段
    const body: Record<string, string> = {};
    if (qqChanged) body.qq = qq.trim();
    if (siteChanged) body.site_url = site.trim();
    const next = await api.put<ProfileData>('/account/profile', body);
    qc.setQueryData([api.base, '/account/profile', null], next);
    void refresh();
    toast.success(T.saved);
    onClose();
  };

  return (
    <SensitiveDialog open onClose={onClose} title={T.editTitle} confirmText={T.save} validate={validate} onSubmit={submit} noPassword>
      <FormField label={T.phone} help={T.phoneViaSms}>
        <div className="gp-inline" style={{ alignItems: 'center' }}>
          <span className="pa-mono">{p.phone ? maskPhone(p.phone) : T.unset}</span>
          <TextLink to="/account/security">{T.phoneGo}</TextLink>
        </div>
      </FormField>
      <FormField label={T.qq} error={errors.qq} help={T.qqHelp}>
        <Input name="qq" inputMode="numeric" autoComplete="off" value={qq} onValueChange={(v) => setQq(v.replace(/\D/g, ''))} />
      </FormField>
      <FormField label={T.site} error={errors.site} help={T.siteHelp}>
        <Input name="site_url" type="url" inputMode="url" autoComplete="url" spellCheck={false} placeholder="https://" value={site} onValueChange={setSite} />
      </FormField>
      {errors.form && <Alert tone="info">{errors.form}</Alert>}
    </SensitiveDialog>
  );
}

function SettleDialog(props: DialogProps) {
  return props.open ? <SettleBody {...props} /> : null;
}

function SettleBody({ onClose, profile: p }: DialogProps) {
  const api = useApi();
  const qc = useQueryClient();
  const invalidate = useInvalidate();
  const cfg = useGet<SettleConfig>('/settle/config');
  const types = cfg.data?.account_types ?? (p.settle_type ? [p.settle_type] : []);
  const [type, setType] = useState<number>(p.settle_type || 0);
  const [account, setAccount] = useState(p.settle_account);
  const [name, setName] = useState(p.settle_name);
  const [errors, setErrors] = useState<Partial<Record<'type' | 'account' | 'name', string>>>({});
  const current = types.includes(type) ? type : 0;

  const validate = () => {
    const fe: typeof errors = {};
    if (!current) fe.type = T.typeRequired;
    if (!account.trim()) fe.account = T.accountRequired;
    else if (current && !ACCOUNT_RE[current]?.test(account.trim())) fe.account = T.accountInvalid;
    if (!name.trim()) fe.name = T.nameRequired;
    setErrors(fe);
    return Object.keys(fe).length === 0;
  };

  const submit = async (password: string) => {
    const res = await api.put<{ settle_type: number; settle_account: string; settle_name: string }>('/settle/account', { settle_type: current, settle_account: account.trim(), settle_name: name.trim(), password });
    qc.setQueryData<ProfileData>([api.base, '/account/profile', null], (cur) => (cur ? { ...cur, ...res } : cur));
    invalidate('/settle', '/overview');
    toast.success(T.settleSaved);
    onClose();
  };

  return (
    <SensitiveDialog open onClose={onClose} title={T.settleTitle} confirmText={T.save} validate={validate} onSubmit={submit}>
      <FormField label={T.settleType} required error={errors.type}>
        <Select<number> options={types.map((t) => ({ value: t, label: statusLabel('settleType', t) }))} value={current || null} onChange={setType} disabled={cfg.isPending} />
      </FormField>
      <FormField label={T.settleAccount} required error={errors.account} help={current ? T.accountHelp[current] : undefined}>
        <Input name="settle_account" autoComplete="off" spellCheck={false} value={account} onValueChange={setAccount} />
      </FormField>
      <FormField label={T.settleName} required error={errors.name}>
        <Input name="settle_name" autoComplete="off" maxLength={32} value={name} onValueChange={setName} />
      </FormField>
    </SensitiveDialog>
  );
}
