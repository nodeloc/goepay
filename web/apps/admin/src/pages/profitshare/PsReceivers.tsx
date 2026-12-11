import {
  Alert,
  Button,
  Can,
  Card,
  FilterBar,
  FormField,
  Input,
  Modal,
  Pagination,
  RadioGroup,
  RowActions,
  Select,
  Table,
  TableTools,
  Tag,
  TwoLine,
  Textarea,
  confirm,
  errorMessage,
  formatCount,
  formatMoney,
  formatRate,
  formatTime,
  toast,
  useApi,
  useList,
  useSession,
  type Column,
  type MenuEntry,
} from '@goepay/ui';
import { useState, type FormEvent } from 'react';
import { MerchantLink, RefreshButton, showSecret } from '../../components/Bits';
import { formDialog } from '../../components/FormDialog';
import type { PsChannel, PsReceiver } from '../../lib/ext-types';
import { MONEY_RE, digits, optOptions, usePsDict } from '../../lib/ext';
import { P } from '../../lib/perms';
import { useGet, useInvalidate } from '../../lib/query';

const T = {
  channel: '通道',
  merchant: '适用商户',
  owner: '配置方',
  status: '状态',
  keyword: '关键字',
  keywordPh: '备注 / 关系',
  add: '新增接收方',
  note: '接收方挂在「通道 + 子通道」下：订单支付成功后按比例分给接收方。新增时会先向上游登记，失败则不保存；修改与删除只影响之后的新订单。账号与姓名加密存储，查看完整值会记入操作日志。',
  colAccount: '接收方',
  colChannel: '通道',
  colMerchant: '适用商户',
  colRate: '比例',
  colMin: '起分金额',
  colBearer: '承担方',
  colStatus: '状态',
  colUpdated: '更新时间',
  colAct: '操作',
  all: '全部商户',
  edit: '编辑',
  reveal: '查看完整账号',
  revealTitle: '接收方完整信息',
  revealNote: '完整账号与姓名属于敏感信息，本次查看已记入操作日志。',
  del: '删除',
  delTitle: (a: string) => `删除接收方 ${a}？`,
  delBody: '删除后不再参与之后的新订单；已生成的分账单不受影响。没有未完结的分账、也没有其它接收方使用同一账号时会顺带向上游解除登记。',
  deleted: '已删除',
  saved: '已保存',
  created: '已新增并登记到上游',
  enable: '启用',
  disable: '停用',
  more: '接收方操作',
  empty: '还没有分账接收方',
  // 表单
  fChannel: '通道',
  fChannelHelp: '只列出插件支持分账的通道；通道还需开启「分账」开关订单才会分账',
  fSub: '子通道 ID',
  fSubHelp: '留空或 0 表示使用平台通道自身参数收款的订单；填写时只对用该子通道收款的订单生效',
  fMerchant: '适用商户',
  fMerchantHelp: '留空或 0 表示该通道下全部商户（只能平台承担）',
  fType: '账号类型',
  fAccount: '接收方账号',
  fName: '姓名 / 商户全称',
  fNameReq: '微信商户号、支付宝登录账号必须填写，需与上游实名一致',
  fBearer: '承担方',
  fRelation: '与分账方的关系',
  fRelationHelp: '上游枚举值，如 PARTNER（合作伙伴）、SUPPLIER（供应商）、SERVICE_PROVIDER（服务商）；可空',
  fRate: '分账比例',
  fRateHelp: (max: string) => `0.01 ~ 100；同一笔订单命中的比例合计不能超过 ${max}%`,
  fMin: '起分金额',
  fMinHelp: '订单实付不低于该金额才参与分账，0 表示不限',
  fStatus: '启用',
  fRemark: '备注',
  required: (l: string) => `请填写${l}`,
  badRate: '请输入 0.01 ~ 100 的百分比（最多两位小数）',
  badMoney: '请输入正确的金额（最多两位小数）',
  submit: '登记并保存',
  cancel: '取消',
  bearers: [
    { value: '0', label: '平台承担' },
    { value: '1', label: '商户承担' },
  ],
  statusOpts: [
    { value: '', label: '全部' },
    { value: '1', label: '已启用' },
    { value: '0', label: '已停用' },
  ],
  ownerHelp: '商户自己配置的接收方恒为商户承担，且只在系统设置「允许商户配置分账接收方」开启时生效。',
};

const FILTERS = { channel_id: '', merchant_id: '', owner: '', status: '', keyword: '' };
const RATE_RE = /^\d{1,3}(\.\d{1,2})?$/;

export default function PsReceivers() {
  const api = useApi();
  const dict = usePsDict();
  const invalidate = useInvalidate();
  const { can } = useSession();
  const canManage = can(P.psManage);
  const channels = useGet<{ items: PsChannel[] }>('/profit-share/channels', undefined, { staleTime: 60_000 }).data?.items;
  const list = useList<PsReceiver, typeof FILTERS>('/profit-share/receivers', { filters: FILTERS });
  const [creating, setCreating] = useState(false);
  const d = list.draft;
  const refresh = () => invalidate('/profit-share/receivers');
  const channelOpts = (channels ?? []).map((c) => ({ value: String(c.id), label: `#${c.id} ${c.name}（${c.mode_text}${c.profit_sharing ? '' : ' · 未开启分账'}）` }));

  const edit = async (r: PsReceiver) => {
    const max = channels?.find((c) => c.id === r.channel_id)?.max_rate ?? '100';
    const res = await formDialog<PsReceiver>({
      title: `${T.edit} · ${r.account_mask}`,
      width: 520,
      description: '账号、通道与适用商户创建后不可修改（要改请删除后重建）；关系变化时会重新向上游登记。',
      fields: [
        { name: 'rate_bp', label: T.fRate, suffix: '%', required: true, value: r.rate_bp, help: T.fRateHelp(max), validate: (v) => (typeof v === 'string' && RATE_RE.test(v) && Number(v) > 0 && Number(v) <= 100 ? undefined : T.badRate) },
        { name: 'min_amount', label: T.fMin, type: 'money', value: r.min_amount, help: T.fMinHelp },
        ...(r.merchant_id && r.owner === 0 ? [{ name: 'bearer', label: T.fBearer, type: 'radio' as const, value: String(r.bearer), options: T.bearers }] : []),
        { name: 'relation', label: T.fRelation, value: r.relation, maxLength: 32, help: T.fRelationHelp },
        { name: 'status', label: T.fStatus, type: 'switch', value: r.status === 1 },
        { name: 'remark', label: T.fRemark, type: 'textarea', rows: 2, maxLength: 200, value: r.remark },
      ],
      onSubmit: (v) =>
        api.put<PsReceiver>(`/profit-share/receivers/${r.id}`, {
          rate_bp: v.rate_bp,
          min_amount: v.min_amount || '0',
          ...(v.bearer !== undefined ? { bearer: Number(v.bearer) } : {}),
          relation: v.relation,
          status: v.status ? 1 : 0,
          remark: v.remark,
        }),
    });
    if (res) {
      toast.success(T.saved);
      refresh();
    }
  };
  const toggle = async (r: PsReceiver) => {
    try {
      await api.put(`/profit-share/receivers/${r.id}`, { status: r.status === 1 ? 0 : 1 });
      toast.success(r.status === 1 ? '已停用' : '已启用');
      refresh();
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };
  const reveal = async (r: PsReceiver) => {
    try {
      const x = await api.post<{ account: string; name: string }>(`/profit-share/receivers/${r.id}/reveal`, {});
      void showSecret({ title: T.revealTitle, note: T.revealNote, items: [{ label: T.fAccount, value: x.account }, ...(x.name ? [{ label: T.fName, value: x.name }] : [])] });
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };
  const remove = async (r: PsReceiver) => {
    if (!(await confirm({ title: T.delTitle(r.account_mask), content: T.delBody, tone: 'danger', confirmText: T.del }))) return;
    try {
      await api.delete(`/profit-share/receivers/${r.id}`);
      toast.success(T.deleted);
      refresh();
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const actions = (r: PsReceiver): MenuEntry[] => [
    { key: 'edit', label: T.edit, icon: 'edit', onSelect: () => void edit(r) },
    { key: 'toggle', label: r.status === 1 ? T.disable : T.enable, icon: r.status === 1 ? 'minus' : 'plus', onSelect: () => void toggle(r) },
    { key: 'reveal', label: T.reveal, icon: 'eye', onSelect: () => void reveal(r) },
    { type: 'separator', key: 's' },
    { key: 'del', label: T.del, icon: 'trash', danger: true, onSelect: () => void remove(r) },
  ];

  const columns: Column<PsReceiver>[] = [
    { key: 'acc', title: T.colAccount, render: (r) => <TwoLine top={<span className="pa-mono">{r.account_mask}</span>} bottom={`${r.account_type_text}${r.name_mask ? ` · ${r.name_mask}` : ''}`} /> },
    { key: 'ch', title: T.colChannel, render: (r) => <TwoLine top={r.channel_name || `#${r.channel_id}`} bottom={r.sub_channel_id ? `子通道 #${r.sub_channel_id}` : '平台通道参数'} /> },
    { key: 'm', title: T.colMerchant, render: (r) => (r.merchant_id ? <MerchantLink id={r.merchant_id} name={r.merchant_name} /> : <Tag tone="info" plain>{T.all}</Tag>) },
    { key: 'rate', title: T.colRate, align: 'right', render: (r) => <span className="pa-num">{formatRate(r.rate_bp)}</span> },
    { key: 'min', title: T.colMin, align: 'right', render: (r) => <span className="pa-num">{Number(r.min_amount) ? formatMoney(r.min_amount) : '-'}</span> },
    { key: 'bearer', title: T.colBearer, render: (r) => <TwoLine top={r.bearer_text} bottom={r.owner_text} /> },
    { key: 'st', title: T.colStatus, render: (r) => <Tag tone={r.status === 1 ? 'success' : 'neutral'}>{r.status_text}</Tag> },
    { key: 'u', title: T.colUpdated, render: (r) => <span className="pa-num">{formatTime(r.updated_at)}</span> },
    { key: 'act', title: T.colAct, align: 'right', width: 80, hidden: !canManage, render: (r) => <RowActions items={actions(r)} label={T.more} /> },
  ];

  return (
    <>
      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching && !list.loading}>
        <FormField layout="inline" label={T.channel}>
          <Select value={d.channel_id} options={[{ value: '', label: '全部' }, ...channelOpts]} onChange={(v) => list.setDraft('channel_id', v)} />
        </FormField>
        <FormField layout="inline" label={T.merchant}>
          <Input value={d.merchant_id} inputMode="numeric" placeholder="商户号" onValueChange={(v) => list.setDraft('merchant_id', digits(v))} />
        </FormField>
        <FormField layout="inline" label={T.owner}>
          <Select value={d.owner} options={optOptions(dict?.ps_owner)} onChange={(v) => list.setDraft('owner', v)} />
        </FormField>
        <FormField layout="inline" label={T.status}>
          <Select value={d.status} options={T.statusOpts} onChange={(v) => list.setDraft('status', v)} />
        </FormField>
        <FormField layout="inline" label={T.keyword}>
          <Input value={d.keyword} maxLength={64} placeholder={T.keywordPh} onValueChange={(v) => list.setDraft('keyword', v)} />
        </FormField>
      </FilterBar>
      <Card>
        <TableTools extra={<RefreshButton onClick={list.refetch} busy={list.fetching} />}>
          <Can perm={P.psManage}>
            <Button size="sm" variant="primary" icon="plus" onClick={() => setCreating(true)}>
              {T.add}
            </Button>
          </Can>
          <span className="ad-tools-note">
            共 <b>{formatCount(list.total)}</b> 个接收方
          </span>
        </TableTools>
        <p className="ad-hint">{T.note}</p>
        <Table columns={columns} rowKey="id" empty={T.empty} caption={T.add} {...list.tableProps} />
        <Pagination {...list.pagerProps} />
      </Card>
      {creating && (
        <CreateModal
          channels={channels ?? []}
          onClose={() => setCreating(false)}
          onDone={() => {
            setCreating(false);
            toast.success(T.created);
            refresh();
          }}
        />
      )}
    </>
  );
}

function CreateModal({ channels, onClose, onDone }: { channels: PsChannel[]; onClose: () => void; onDone: () => void }) {
  const api = useApi();
  const [f, setF] = useState({ channel_id: channels.find((c) => c.profit_sharing)?.id.toString() ?? channels[0]?.id.toString() ?? '', sub_channel_id: '', merchant_id: '', account_type: '', account: '', name: '', bearer: '0', relation: 'PARTNER', rate_bp: '', min_amount: '', status: true, remark: '' });
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const ch = channels.find((c) => String(c.id) === f.channel_id);
  const types = ch?.account_types ?? [];
  const type = types.some((t) => t.value === f.account_type) ? f.account_type : (types[0]?.value ?? '');
  const nameRequired = type === 'merchant' || type === 'alipay_loginname';
  const set = (k: keyof typeof f, v: string | boolean) => setF((s) => ({ ...s, [k]: v }));
  const allMerchants = !f.merchant_id || f.merchant_id === '0';

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (busy) return;
    const errs: Record<string, string> = {};
    if (!f.channel_id) errs.channel_id = T.required(T.fChannel);
    if (!type) errs.account_type = T.required(T.fType);
    if (!f.account.trim()) errs.account = T.required(T.fAccount);
    if (nameRequired && !f.name.trim()) errs.name = T.fNameReq;
    if (!RATE_RE.test(f.rate_bp) || Number(f.rate_bp) <= 0 || Number(f.rate_bp) > 100) errs.rate_bp = T.badRate;
    if (f.min_amount && !MONEY_RE.test(f.min_amount)) errs.min_amount = T.badMoney;
    setErrors(errs);
    if (Object.keys(errs).length) return;
    setBusy(true);
    setError(null);
    try {
      await api.post('/profit-share/receivers', {
        channel_id: Number(f.channel_id),
        sub_channel_id: Number(f.sub_channel_id || 0),
        merchant_id: Number(f.merchant_id || 0),
        account_type: type,
        account: f.account.trim(),
        name: f.name.trim(),
        bearer: allMerchants ? 0 : Number(f.bearer),
        relation: f.relation.trim(),
        rate_bp: f.rate_bp,
        min_amount: f.min_amount || '0',
        status: f.status ? 1 : 0,
        remark: f.remark.trim(),
      });
      onDone();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Modal
      open
      title={T.add}
      width={640}
      busy={busy}
      closeOnScrim={false}
      onClose={onClose}
      footer={
        <>
          <Button onClick={onClose} disabled={busy}>
            {T.cancel}
          </Button>
          <Button type="submit" form="ps-receiver-form" variant="primary" loading={busy}>
            {T.submit}
          </Button>
        </>
      }
    >
      <form id="ps-receiver-form" className="ad-form" onSubmit={submit} noValidate>
        {channels.length === 0 && <Alert tone="warning">没有支持分账的通道：需要通道插件支持分账（如微信支付、支付宝）。</Alert>}
        <div className="ad-form-grid">
          <FormField label={T.fChannel} required error={errors.channel_id} help={T.fChannelHelp} className="ad-span-all">
            <Select value={f.channel_id} options={channels.map((c) => ({ value: String(c.id), label: `#${c.id} ${c.name}（${c.mode_text}${c.profit_sharing ? '' : ' · 未开启分账'}）` }))} onChange={(v) => set('channel_id', v)} />
          </FormField>
          <FormField label={T.fMerchant} help={T.fMerchantHelp}>
            <Input value={f.merchant_id} inputMode="numeric" placeholder="0" onValueChange={(v) => set('merchant_id', digits(v))} />
          </FormField>
          <FormField label={T.fSub} help={T.fSubHelp}>
            <Input value={f.sub_channel_id} inputMode="numeric" placeholder="0" onValueChange={(v) => set('sub_channel_id', digits(v))} />
          </FormField>
          <FormField label={T.fType} required error={errors.account_type}>
            <Select value={type} options={types.map((t) => ({ value: t.value, label: t.label }))} onChange={(v) => set('account_type', v)} />
          </FormField>
          <FormField label={T.fAccount} required error={errors.account}>
            <Input value={f.account} maxLength={128} autoComplete="off" spellCheck={false} onValueChange={(v) => set('account', v)} />
          </FormField>
          <FormField label={T.fName} required={nameRequired} error={errors.name} help={nameRequired ? T.fNameReq : '选填'}>
            <Input value={f.name} maxLength={64} autoComplete="off" onValueChange={(v) => set('name', v)} />
          </FormField>
          <FormField label={T.fRelation} help={T.fRelationHelp}>
            <Input value={f.relation} maxLength={32} onValueChange={(v) => set('relation', v.toUpperCase())} />
          </FormField>
          <FormField label={T.fRate} required error={errors.rate_bp} help={T.fRateHelp(ch?.max_rate ?? '100')}>
            <Input value={f.rate_bp} suffix="%" inputMode="decimal" onValueChange={(v) => set('rate_bp', v.replace(/[^\d.]/g, ''))} />
          </FormField>
          <FormField label={T.fMin} error={errors.min_amount} help={T.fMinHelp}>
            <Input value={f.min_amount} prefix="¥" inputMode="decimal" placeholder="0.00" onValueChange={(v) => set('min_amount', v.replace(/[^\d.]/g, ''))} />
          </FormField>
          <FormField label={T.fBearer} help={allMerchants ? '适用于全部商户时只能由平台承担' : '商户承担时，平台代收通道会在订单入账时从商户余额预扣分账金额'}>
            <RadioGroup aria-label={T.fBearer} value={allMerchants ? '0' : f.bearer} options={T.bearers} disabled={allMerchants} onChange={(v) => set('bearer', v)} />
          </FormField>
          <FormField label={T.fRemark} className="ad-span-all">
            <Textarea value={f.remark} rows={2} maxLength={200} onValueChange={(v) => set('remark', v)} />
          </FormField>
        </div>
        {error && <Alert tone="danger">{error}</Alert>}
      </form>
    </Modal>
  );
}
