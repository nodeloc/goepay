import {
  Button,
  Can,
  Card,
  DateRangePicker,
  FilterBar,
  FormField,
  Input,
  Money,
  Pagination,
  Select,
  StatusBadge,
  Table,
  TableTools,
  TextLink,
  TwoLine,
  confirm,
  formatMoney,
  formatTime,
  maskAccount,
  maskName,
  statusOptions,
  toast,
  useApi,
  useList,
  useSession,
  type Column,
} from '@goepay/ui';
import { useNavigate } from 'react-router';
import { MerchantLink, RefreshButton } from '../../components/Bits';
import { formDialog } from '../../components/FormDialog';
import { enumLabel, enumOptions } from '../../lib/options';
import { P } from '../../lib/perms';
import { useDict, useInvalidate } from '../../lib/query';
import type { PagedExtra, Transfer, TransferDetail } from '../../lib/types';
import { CountSegmented, transferChannelOptions, useTransferChannels, type TransferChannel } from '../settlements/shared';

const T = {
  caption: '代付记录',
  merchant: '商户号',
  merchantPh: '0 表示平台出资',
  bizNo: '代付单号',
  outBizNo: '商户单号',
  channel: '代付通道',
  payType: '代付方式',
  account: '收款账号',
  status: '状态',
  source: '来源',
  time: '创建时间',
  segLabel: '状态',
  all: '全部',
  create: '发起代付',
  balance: '查询通道余额',
  colNo: '代付单号',
  colNoSub: '商户单号',
  colMerchant: '出资方',
  colPayee: '收款方',
  colAmount: '代付金额',
  colAmountSub: '扣款总额',
  colChannel: '通道',
  colSource: '来源',
  colStatus: '状态',
  colTime: '创建时间',
  colTimeSub: '完成时间',
  colAct: '操作',
  view: '查看',
  empty: '没有符合条件的代付记录',
  defaultRange: '未指定代付单号或商户号时默认查询最近 30 天',
  newTitle: '发起代付',
  newDesc: '指定商户时从该商户余额扣除「金额 + 手续费」，并遵守与商户自助代付相同的规则；不填商户号为平台出资，不扣任何商户余额。',
  fPayType: '代付方式',
  fAccount: '收款账号',
  fName: '收款人姓名',
  fAmount: '代付金额',
  fChannel: '代付通道',
  fChannelAuto: '按系统设置自动选择',
  fChannelBad: '该通道不支持所选代付方式',
  fMerchant: '出资商户号',
  fMerchantHelp: '留空或 0 为平台出资',
  fRemark: '备注',
  fOut: '幂等单号',
  fOutHelp: '选填；同一商户重复提交同号只会生成一笔',
  confirmTitle: '确认发起代付？',
  confirmContent: (v: { amount: string; account: string; name: string; type: string; merchant: string }) =>
    `将向「${v.name}」的${v.type}账号 ${v.account} 付款 ${formatMoney(v.amount)}，出资方：${v.merchant}。资金出账后无法撤回，请核对收款信息。`,
  confirmOk: '确认付款',
  cancelled: '已取消，代付未提交',
  created: (t: Transfer) => (t.status === 1 ? '代付成功' : t.status === 0 ? '代付已受理，等待上游结果' : `代付失败：${t.result || '上游拒绝'}（扣款已退回）`),
  platform: '平台',
  settlePay: '结算打款',
  balTitle: '查询通道余额',
  balChannel: '通道',
  balOk: (c: string, b: string) => `${c} 上游账户余额：${formatMoney(b)}`,
};

type ListData = PagedExtra<Transfer, { status_counts?: number[] }>;

const SEGMENTS = [
  { value: '', label: T.all },
  { value: '0', label: '处理中', index: 0 },
  { value: '1', label: '成功', index: 1 },
  { value: '2', label: '失败', index: 2 },
];

export default function Transfers() {
  const api = useApi();
  const dict = useDict();
  const navigate = useNavigate();
  const invalidate = useInvalidate();
  const { can } = useSession();
  const channels = useTransferChannels();
  const list = useList<Transfer>('/transfers', {
    filters: { merchant_id: '', biz_no: '', out_biz_no: '', channel_id: '', pay_type: '', account: '', status: '', source: '', from: '', to: '' },
  });
  const data = list.query.data as ListData | undefined;
  const { draft, setDraft, filters } = list;
  const typeName = (t: string) => enumLabel(dict, 'transfer_type', t);

  const create = async () => {
    const r = await formDialog({
      title: T.newTitle,
      description: T.newDesc,
      submitText: T.create,
      width: 520,
      fields: [
        { name: 'pay_type', label: T.fPayType, type: 'radio', required: true, value: 'alipay', options: enumOptions(dict, 'transfer_type', false) },
        { name: 'account', label: T.fAccount, required: true, maxLength: 128 },
        { name: 'name', label: T.fName, required: true, maxLength: 64 },
        { name: 'amount', label: T.fAmount, type: 'money', required: true, validate: (v) => (Number(v) > 0 ? undefined : '金额须大于 0') },
        {
          name: 'channel_id',
          label: T.fChannel,
          type: 'select',
          value: '',
          options: transferChannelOptions(channels, null, T.fChannelAuto),
          validate: (v, all) => {
            const ch = channels.find((c) => String(c.id) === v);
            return ch && !(ch.trans_types ?? []).includes(String(all.pay_type)) ? T.fChannelBad : undefined;
          },
        },
        { name: 'merchant_id', label: T.fMerchant, type: 'number', help: T.fMerchantHelp },
        { name: 'remark', label: T.fRemark, maxLength: 200 },
        { name: 'out_biz_no', label: T.fOut, maxLength: 64, help: T.fOutHelp },
      ],
      onSubmit: async (v) => {
        const merchant = Number(v.merchant_id || 0);
        const ok = await confirm({
          title: T.confirmTitle,
          tone: 'danger',
          confirmText: T.confirmOk,
          content: T.confirmContent({ amount: String(v.amount), account: String(v.account), name: String(v.name), type: typeName(String(v.pay_type)), merchant: merchant ? `商户 ${merchant}` : T.platform }),
        });
        if (!ok) throw new Error(T.cancelled);
        return api.post<TransferDetail>('/transfers', {
          pay_type: v.pay_type,
          account: v.account,
          name: v.name,
          amount: v.amount,
          ...(v.channel_id ? { channel_id: Number(v.channel_id) } : {}),
          ...(merchant ? { merchant_id: merchant } : {}),
          ...(v.remark ? { remark: v.remark } : {}),
          ...(v.out_biz_no ? { out_biz_no: v.out_biz_no } : {}),
        });
      },
    });
    if (r) {
      (r.transfer.status === 2 ? toast.error : toast.success)(T.created(r.transfer));
      invalidate('/transfers', '/badges', '/dashboard', '/merchants');
      navigate(`/transfers/${r.transfer.biz_no}`);
    }
  };

  const queryBalance = async () => {
    const usable = channels.filter((c: TransferChannel) => c.status === 1);
    const r = await formDialog({
      title: T.balTitle,
      submitText: T.balTitle,
      fields: [{ name: 'channel_id', label: T.balChannel, type: 'select', required: true, value: usable[0] ? String(usable[0].id) : '', options: transferChannelOptions(channels, null) }],
      onSubmit: (v) => api.get<{ channel_id: number; balance: string }>(`/channels/${v.channel_id}/balance`),
    });
    if (r) {
      const ch = channels.find((c) => c.id === r.channel_id);
      toast.info(T.balOk(ch ? `#${ch.id} ${ch.name}` : `#${r.channel_id}`, r.balance), 8000);
    }
  };

  const columns: Column<Transfer>[] = [
    {
      key: 'biz_no',
      title: T.colNo,
      subTitle: T.colNoSub,
      render: (r) => <TwoLine top={<TextLink to={`/transfers/${r.biz_no}`} mono>{r.biz_no}</TextLink>} bottom={<span className="pa-mono">{r.out_biz_no || '-'}</span>} />,
    },
    { key: 'merchant', title: T.colMerchant, render: (r) => (r.source === 3 && !r.merchant_id ? T.settlePay : <MerchantLink id={r.merchant_id} name={r.merchant_name} />) },
    { key: 'payee', title: T.colPayee, render: (r) => <TwoLine top={`${typeName(r.pay_type)} ${maskAccount(r.account)}`} bottom={maskName(r.name)} /> },
    { key: 'amount', title: T.colAmount, subTitle: T.colAmountSub, align: 'right', render: (r) => <TwoLine top={<Money value={r.amount} />} bottom={r.merchant_id ? formatMoney(r.cost_amount) : '-'} /> },
    { key: 'channel', title: T.colChannel, render: (r) => (r.channel_id ? `#${r.channel_id} ${r.channel_name ?? ''}` : '-') },
    { key: 'source', title: T.colSource, render: (r) => <StatusBadge kind="transferSource" value={r.source} plain /> },
    {
      key: 'status',
      title: T.colStatus,
      render: (r) =>
        r.status === 2 && r.result ? (
          <TwoLine top={<StatusBadge kind="transfer" value={r.status} />} bottom={<span className="ad-danger-text" title={r.result}>{r.result.length > 14 ? `${r.result.slice(0, 14)}…` : r.result}</span>} />
        ) : (
          <StatusBadge kind="transfer" value={r.status} />
        ),
    },
    { key: 'created_at', title: T.colTime, subTitle: T.colTimeSub, render: (r) => <TwoLine top={formatTime(r.created_at)} bottom={formatTime(r.paid_at)} /> },
    { key: 'act', title: T.colAct, render: (r) => <TextLink to={`/transfers/${r.biz_no}`}>{T.view}</TextLink> },
  ];

  return (
    <>
      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching} actionsFullRow>
        <FormField layout="inline" label={T.merchant}>
          <Input value={draft.merchant_id} inputMode="numeric" placeholder={T.merchantPh} onValueChange={(v) => setDraft('merchant_id', v.replace(/\D/g, ''))} />
        </FormField>
        <FormField layout="inline" label={T.bizNo}>
          <Input value={draft.biz_no} className="pa-mono" onValueChange={(v) => setDraft('biz_no', v.trim())} />
        </FormField>
        <FormField layout="inline" label={T.outBizNo}>
          <Input value={draft.out_biz_no} className="pa-mono" onValueChange={(v) => setDraft('out_biz_no', v.trim())} />
        </FormField>
        <FormField layout="inline" label={T.payType}>
          <Select value={draft.pay_type} options={enumOptions(dict, 'transfer_type')} onChange={(v) => setDraft('pay_type', v)} />
        </FormField>
        <FormField layout="inline" label={T.channel}>
          <Select value={draft.channel_id} options={[{ value: '', label: T.all }, ...transferChannelOptions(channels, null).map((o) => ({ ...o, disabled: false }))]} onChange={(v) => setDraft('channel_id', v)} />
        </FormField>
        <FormField layout="inline" label={T.account}>
          <Input value={draft.account} onValueChange={(v) => setDraft('account', v)} />
        </FormField>
        <FormField layout="inline" label={T.status}>
          <Select value={draft.status} options={statusOptions('transfer')} onChange={(v) => setDraft('status', v)} />
        </FormField>
        <FormField layout="inline" label={T.source}>
          <Select value={draft.source} options={statusOptions('transferSource')} onChange={(v) => setDraft('source', v)} />
        </FormField>
        <FormField layout="inline" label={T.time}>
          <DateRangePicker
            style={{ flex: 1 }}
            value={{ from: draft.from, to: draft.to }}
            onChange={(r) => {
              setDraft('from', r.from);
              setDraft('to', r.to);
            }}
          />
        </FormField>
      </FilterBar>
      <Card>
        <TableTools
          extra={
            <>
              <CountSegmented label={T.segLabel} items={SEGMENTS} value={filters.status} counts={data?.status_counts} onChange={(v) => list.setFilters({ status: v })} />
              <RefreshButton onClick={list.refetch} busy={list.fetching} />
            </>
          }
        >
          <Can perm={P.transferOperate}>
            <Button size="sm" variant="primary" icon="send" onClick={() => void create()}>
              {T.create}
            </Button>
            <Button size="sm" icon="wallet" onClick={() => void queryBalance()} disabled={!can(P.transferOperate)}>
              {T.balance}
            </Button>
          </Can>
          {!filters.biz_no && !filters.merchant_id && !filters.from && !filters.to && <span className="ad-tools-note">{T.defaultRange}</span>}
        </TableTools>
        <Table columns={columns} rowKey="biz_no" {...list.tableProps} empty={T.empty} caption={T.caption} />
        <Pagination {...list.pagerProps} />
      </Card>
    </>
  );
}
