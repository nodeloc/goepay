import {
  Alert,
  Button,
  FormField,
  Input,
  RowActions,
  Select,
  Switch,
  Table,
  TableTools,
  Tag,
  Textarea,
  TwoLine,
  confirm,
  errorMessage,
  formatMoney,
  formatRate,
  formatTime,
  toast,
  useApi,
  usePageMeta,
  type Column,
} from '@goepay/ui';
import { useState } from 'react';
import { SensitiveDialog } from '../../components/SensitiveDialog';
import { cleanAmount, compareAmount, isAmount } from '../../lib/format';
import { useGet, useInvalidate } from '../../lib/query';
import type { PSChannel, PSReceiver, SubChannel } from '../../types';

const T = {
  title: '分账接收方',
  crumbs: ['分账管理', '分账接收方'],
  intro: '在已开启分账的通道下添加接收方后，该通道的新订单支付成功时会按比例分给接收方，这部分金额由你承担。',
  closed: '平台未开放商户自行配置分账接收方；平台配置的分账规则不在此显示。',
  noChannel: '目前没有开启分账的通道，暂时不能添加接收方。',
  add: '添加接收方',
  colChannel: '通道',
  colAccount: '接收方账号',
  colName: '姓名 / 商户全称',
  colRate: '比例',
  colMin: '起分金额',
  colStatus: '状态',
  colUpdated: '更新时间',
  colAct: '操作',
  sub: (id: number) => `子通道 #${id}`,
  platformParams: '平台通道参数',
  caption: '分账接收方',
  empty: '还没有配置分账接收方',
  edit: '编辑',
  del: '删除',
  delTitle: (a: string) => `删除接收方 ${a}？`,
  delContent: '删除后只影响之后的新订单，已生成的分账记录照常处理。',
  deleted: '已删除',
  // 表单
  addTitle: '添加分账接收方',
  editTitle: '修改分账接收方',
  channel: '通道',
  subChannel: '适用订单',
  subHelp: '只对使用所选收款参数的订单生效',
  accountType: '账号类型',
  account: '接收方账号',
  accountRequired: '请输入接收方账号',
  name: '接收方姓名 / 商户全称',
  nameHelp: '微信商户号、支付宝登录账号必填，上游会校验姓名',
  nameRequired: '请填写接收方姓名或商户全称',
  relation: '与你的关系',
  relations: [
    { value: '', label: '不填' },
    { value: 'PARTNER', label: '合作伙伴' },
    { value: 'SERVICE_PROVIDER', label: '服务商' },
    { value: 'STORE', label: '门店' },
    { value: 'STAFF', label: '员工' },
    { value: 'STORE_OWNER', label: '店主' },
    { value: 'HEADQUARTER', label: '总部' },
    { value: 'BRAND', label: '品牌方' },
    { value: 'DISTRIBUTOR', label: '分销商' },
    { value: 'SUPPLIER', label: '供应商' },
    { value: 'USER', label: '用户' },
  ],
  rate: '分账比例',
  rateHelp: (max: string) => `0.01 ~ 100；与平台配置的接收方合计不能超过 ${max}`,
  rateInvalid: '比例为 0.01 ~ 100，最多两位小数',
  rateOver: (max: string) => `不能超过该通道的上限 ${max}`,
  minAmount: '起分金额（元）',
  minHelp: '订单实付不低于该金额才参与分账，0 表示全部',
  minInvalid: '金额格式不正确',
  status: '启用',
  remark: '备注',
  remarkPh: '选填，最多 200 个字',
  fixed: '通道、账号类型、账号、姓名不能修改；要改请删除后重新添加。修改只影响之后的新订单。',
  upstream: '保存前会向上游登记接收方，上游拒绝时不会保存。',
  save: '保存',
  added: '已添加接收方',
  saved: '已保存',
};

/** 分账接收方（15.2）：平台开放（receiver_open）后，在已开启分账的通道下添加 / 修改 / 删除自己承担的接收方。 */
export default function Receivers() {
  usePageMeta({ title: T.title, crumbs: T.crumbs });
  const api = useApi();
  const invalidate = useInvalidate();
  const cfgQ = useGet<{ receiver_open: boolean; channels: PSChannel[] }>('/profit-share/config');
  const listQ = useGet<{ items: PSReceiver[]; receiver_open: boolean }>('/profit-share/receivers');
  const cfg = cfgQ.data;
  const [form, setForm] = useState<PSReceiver | 'new' | null>(null);
  const canAdd = !!cfg?.receiver_open && cfg.channels.length > 0;

  const remove = async (r: PSReceiver) => {
    if (!(await confirm({ title: T.delTitle(r.account_mask), content: T.delContent, confirmText: T.del, tone: 'danger' }))) return;
    try {
      await api.delete(`/profit-share/receivers/${r.id}`);
      toast.success(T.deleted);
      invalidate('/profit-share/receivers');
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const columns: Column<PSReceiver>[] = [
    { key: 'channel', title: T.colChannel, render: (r) => <TwoLine top={r.channel_name} bottom={r.sub_channel_id ? T.sub(r.sub_channel_id) : T.platformParams} /> },
    { key: 'account', title: T.colAccount, render: (r) => <TwoLine top={<span className="pa-mono">{r.account_mask}</span>} bottom={r.account_type_text} /> },
    { key: 'name', title: T.colName, render: (r) => <TwoLine top={r.name_mask || '-'} bottom={T.relations.find((x) => x.value === r.relation)?.label ?? r.relation ?? '-'} /> },
    { key: 'rate', title: T.colRate, subTitle: T.colMin, align: 'right', render: (r) => <TwoLine top={formatRate(r.rate)} bottom={formatMoney(r.min_amount)} /> },
    { key: 'status', title: T.colStatus, render: (r) => <Tag tone={r.status === 1 ? 'success' : 'neutral'}>{r.status_text}</Tag> },
    { key: 'updated_at', title: T.colUpdated, render: (r) => formatTime(r.updated_at) },
    {
      key: 'act',
      title: T.colAct,
      actions: true,
      render: (r) => (
        <RowActions
          label={`${T.colAct} ${r.account_mask}`}
          items={[
            { key: 'edit', label: T.edit, icon: 'edit', disabled: !cfg?.receiver_open, onSelect: () => setForm(r) },
            { key: 'del', label: T.del, icon: 'trash', danger: true, onSelect: () => void remove(r) },
          ]}
        />
      ),
    },
  ];

  return (
    <>
      <p className="mc-hint">{T.intro}</p>
      {cfg && !cfg.receiver_open && <Alert tone="info">{T.closed}</Alert>}
      {cfg?.receiver_open && cfg.channels.length === 0 && <Alert tone="info">{T.noChannel}</Alert>}
      <div className="pa-card">
        <TableTools
          extra={
            canAdd && (
              <Button size="sm" variant="primary" icon="plus" onClick={() => setForm('new')}>
                {T.add}
              </Button>
            )
          }
        >
          <span />
        </TableTools>
        <Table caption={T.caption} columns={columns} rows={listQ.data?.items} rowKey="id" empty={T.empty} loading={listQ.isPending} error={listQ.isError ? listQ.error : null} onRetry={() => void listQ.refetch()} />
      </div>
      {form && cfg && <ReceiverForm channels={cfg.channels} existing={form === 'new' ? null : form} onClose={() => setForm(null)} />}
    </>
  );
}

type Errors = Partial<Record<'account' | 'name' | 'rate' | 'min', string>>;

function ReceiverForm({ channels, existing, onClose }: { channels: PSChannel[]; existing: PSReceiver | null; onClose: () => void }) {
  const api = useApi();
  const invalidate = useInvalidate();
  const [channelId, setChannelId] = useState(existing?.channel_id ?? channels[0]?.id ?? 0);
  const ch = channels.find((c) => c.id === channelId);
  const [subId, setSubId] = useState(existing?.sub_channel_id ?? 0);
  const [accountType, setAccountType] = useState(existing?.account_type ?? ch?.account_types[0]?.value ?? '');
  const [account, setAccount] = useState('');
  const [name, setName] = useState('');
  const [relation, setRelation] = useState(existing?.relation ?? '');
  const [rate, setRate] = useState(existing?.rate ?? '');
  const [minAmount, setMinAmount] = useState(existing?.min_amount ?? '0.00');
  const [enabled, setEnabled] = useState(existing ? existing.status === 1 : true);
  const [remark, setRemark] = useState(existing?.remark ?? '');
  const [errors, setErrors] = useState<Errors>({});
  // 自己在该通道下的子通道（可选：只对用该子通道收款的订单生效）
  const subs = useGet<{ items: SubChannel[] }>('/sub-channels', { channel_id: channelId }, { enabled: !existing && channelId > 0 }).data?.items ?? [];
  const needName = accountType === 'merchant' || accountType === 'alipay_loginname';
  const maxRate = ch?.max_rate ?? '100.00';

  const validate = () => {
    const fe: Errors = {};
    if (!existing) {
      if (!account.trim()) fe.account = T.accountRequired;
      if (needName && !name.trim()) fe.name = T.nameRequired;
    }
    if (!/^\d{1,3}(\.\d{1,2})?$/.test(rate) || compareAmount(rate, '0.01') < 0 || compareAmount(rate, '100') > 0) fe.rate = T.rateInvalid;
    else if (compareAmount(rate, maxRate) > 0) fe.rate = T.rateOver(formatRate(maxRate));
    if (minAmount && !isAmount(minAmount) && minAmount !== '0' && minAmount !== '0.00') fe.min = T.minInvalid;
    setErrors(fe);
    return Object.keys(fe).length === 0;
  };

  const submit = async (password: string) => {
    const common = { relation, rate, min_amount: minAmount || '0', status: enabled ? 1 : 0, remark: remark.trim(), password };
    if (existing) {
      await api.put(`/profit-share/receivers/${existing.id}`, common);
      toast.success(T.saved);
    } else {
      await api.post('/profit-share/receivers', { ...common, channel_id: channelId, sub_channel_id: subId, account_type: accountType, account: account.trim(), name: name.trim() });
      toast.success(T.added);
    }
    invalidate('/profit-share/receivers');
    onClose();
  };

  return (
    <SensitiveDialog open onClose={onClose} title={existing ? T.editTitle : T.addTitle} confirmText={T.save} width={560} validate={validate} onSubmit={submit}>
      {existing ? (
        <Alert tone="info">{T.fixed}</Alert>
      ) : (
        <>
          <FormField label={T.channel} required>
            <Select<number>
              options={channels.map((c) => ({ value: c.id, label: `${c.name}（${c.pay_type_name}）` }))}
              value={channelId}
              onChange={(v) => {
                setChannelId(v);
                setSubId(0);
                setAccountType(channels.find((c) => c.id === v)?.account_types[0]?.value ?? '');
              }}
            />
          </FormField>
          {subs.length > 0 && (
            <FormField label={T.subChannel} help={T.subHelp}>
              <Select<number> options={[{ value: 0, label: T.platformParams }, ...subs.map((s) => ({ value: s.id, label: `${s.name}（#${s.id}）` }))]} value={subId} onChange={setSubId} />
            </FormField>
          )}
          <FormField label={T.accountType} required>
            <Select options={ch?.account_types ?? []} value={accountType} onChange={setAccountType} />
          </FormField>
          <FormField label={T.account} required error={errors.account}>
            <Input name="ps-account" autoComplete="off" spellCheck={false} maxLength={64} value={account} onValueChange={setAccount} data-autofocus />
          </FormField>
          <FormField label={T.name} required={needName} error={errors.name} help={T.nameHelp}>
            <Input name="ps-name" autoComplete="off" maxLength={64} value={name} onValueChange={setName} />
          </FormField>
        </>
      )}
      <FormField label={T.relation}>
        <Select options={T.relations.some((r) => r.value === relation) ? T.relations : [...T.relations, { value: relation, label: relation }]} value={relation} onChange={setRelation} />
      </FormField>
      <div className="mc-grid-2">
        <FormField label={T.rate} required error={errors.rate} help={T.rateHelp(formatRate(maxRate))}>
          <Input name="rate" inputMode="decimal" autoComplete="off" suffix="%" value={rate} onValueChange={(v) => setRate(cleanAmount(v).slice(0, 6))} />
        </FormField>
        <FormField label={T.minAmount} error={errors.min} help={T.minHelp}>
          <Input name="min_amount" inputMode="decimal" autoComplete="off" prefix="¥" value={minAmount} onValueChange={(v) => setMinAmount(cleanAmount(v))} />
        </FormField>
      </div>
      <FormField label={T.remark}>
        <Textarea name="remark" rows={2} maxLength={200} placeholder={T.remarkPh} value={remark} onValueChange={setRemark} />
      </FormField>
      <Switch label={T.status} checked={enabled} onCheckedChange={setEnabled} />
      {!existing && <p className="mc-hint">{T.upstream}</p>}
    </SensitiveDialog>
  );
}
