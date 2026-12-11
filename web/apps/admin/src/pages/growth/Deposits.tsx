import {
  Button,
  ButtonLink,
  Card,
  Checkbox,
  DateRangePicker,
  FilterBar,
  FormField,
  Input,
  Money,
  Pagination,
  RowActions,
  Select,
  Table,
  TableTools,
  Tag,
  TwoLine,
  formatCount,
  formatMoney,
  formatTime,
  moneyToNumber,
  toast,
  useApi,
  useList,
  useSession,
  type Column,
  type MenuEntry,
} from '@goepay/ui';
import { MerchantLink, OrderLink, RefreshButton } from '../../components/Bits';
import { formDialog } from '../../components/FormDialog';
import { usePageTab } from '../../components/PageTabs';
import type { DepositAccount, DepositRecord, DepositState } from '../../lib/ext-types';
import { digits, optOptions, useGrowthDict } from '../../lib/ext';
import { P } from '../../lib/perms';
import { listExtra, useInvalidate } from '../../lib/query';
import { GT, depositOpDialog, depositRequiredDialog } from './ops';

const T = {
  tabs: '保证金',
  tabAccounts: '保证金账户',
  tabRecords: '保证金流水',
  merchant: '商户号',
  onlyHeld: '只看已缴',
  onlyOwing: '只看未缴足',
  summary: (n: string, b: string, def: string) => (
    <>
      已缴账户 <b>{n}</b> 个，保证金合计 <b>{b}</b>；系统默认应缴 <b>{def}</b>
    </>
  ),
  note: '只列出缴过保证金或单独设置过额度的商户；其它商户按系统默认额度计算，可在商户详情查看。',
  colMerchant: '商户',
  colRequired: '应缴额度',
  colBalance: '已缴',
  colShortfall: '缺口',
  colUpdated: '更新时间',
  colAct: '操作',
  custom: '单独设置',
  dflt: '系统默认',
  enough: '已缴足',
  records: '流水',
  more: '保证金操作',
  setFor: '设置商户额度',
  setForDesc: '为单个商户设置应缴额度（例如要求某个商户缴纳保证金）；设置后该商户会出现在列表里。',
  // 流水
  biz: '类型',
  tradeNo: '单号',
  time: '时间',
  colBiz: '类型',
  colAmount: '变动',
  colAfter: '变动后',
  colNo: '关联单号',
  colRemark: '备注',
  colOperator: '操作人',
  colTime: '时间',
  opSystem: '系统',
  opMerchant: '商户',
  recordsNote: '未填商户号与单号时默认最近 30 天。',
  empty: '没有保证金账户',
  recordsEmpty: '没有保证金流水',
};

export default function Deposits() {
  const [tab, bar, go] = usePageTab(
    [
      { key: 'accounts', label: T.tabAccounts },
      { key: 'records', label: T.tabRecords },
    ],
    T.tabs,
  );
  return (
    <>
      {bar}
      {tab === 'accounts' ? <Accounts onRecords={(mid) => go('records', { merchant_id: String(mid) })} /> : <Records />}
    </>
  );
}

const ACC_FILTERS = { merchant_id: '', only_held: '', only_owing: '' };

function Accounts({ onRecords }: { onRecords: (mid: number) => void }) {
  const api = useApi();
  const invalidate = useInvalidate();
  const { can } = useSession();
  const canOp = can(P.depositOperate);
  const list = useList<DepositAccount, typeof ACC_FILTERS>('/deposits', { filters: ACC_FILTERS });
  const extra = listExtra<{ summary: { accounts: number; balance: string }; default_required: string }>(list);
  const d = list.draft;
  const refresh = () => invalidate('/deposits', '/deposit-records', '/merchants');
  const setFor = async () => {
    const r = await formDialog<DepositState>({
      title: T.setFor,
      description: T.setForDesc,
      fields: [
        { name: 'merchant_id', label: T.merchant, type: 'number', required: true },
        { name: 'required', label: '应缴额度', type: 'money', placeholder: '留空恢复为系统默认' },
      ],
      onSubmit: (v) => api.put<DepositState>(`/deposits/${Number(v.merchant_id)}/required`, { required: v.required === '' ? null : v.required }),
    });
    if (r) {
      toast.success(GT.done.required);
      refresh();
    }
  };

  const actions = (a: DepositAccount): MenuEntry[] => {
    const items: MenuEntry[] = [{ key: 'rec', label: T.records, icon: 'file', onSelect: () => onRecords(a.merchant_id) }];
    if (canOp) {
      const has = moneyToNumber(a.balance) > 0;
      items.push(
        { type: 'separator', key: 's' },
        { key: 'req', label: GT.required, icon: 'edit', onSelect: () => void depositRequiredDialog(api, a.merchant_id, a).then((r) => r && (toast.success(GT.done.required), refresh())) },
        { key: 'refund', label: GT.refund, icon: 'undo', disabled: !has, onSelect: () => void depositOpDialog(api, a.merchant_id, 'refund', a.balance).then((r) => r && (toast.success(GT.done.refund), refresh())) },
        { key: 'offset', label: GT.offset, icon: 'wallet', disabled: !has, onSelect: () => void depositOpDialog(api, a.merchant_id, 'offset', a.balance).then((r) => r && (toast.success(GT.done.offset), refresh())) },
        { key: 'penalty', label: GT.penalty, icon: 'x-circle', danger: true, disabled: !has, onSelect: () => void depositOpDialog(api, a.merchant_id, 'penalty', a.balance).then((r) => r && (toast.success(GT.done.penalty), refresh())) },
      );
    }
    return items;
  };

  const columns: Column<DepositAccount>[] = [
    { key: 'm', title: T.colMerchant, render: (a) => <MerchantLink id={a.merchant_id} name={a.merchant_name} /> },
    { key: 'req', title: T.colRequired, align: 'right', render: (a) => <TwoLine top={formatMoney(a.required)} bottom={a.custom ? T.custom : T.dflt} /> },
    { key: 'bal', title: T.colBalance, align: 'right', render: (a) => <Money value={a.balance} /> },
    { key: 'short', title: T.colShortfall, align: 'right', render: (a) => (moneyToNumber(a.shortfall) > 0 ? <span className="ad-danger-text pa-num">{formatMoney(a.shortfall)}</span> : <Tag tone="success">{T.enough}</Tag>) },
    { key: 'u', title: T.colUpdated, render: (a) => <span className="pa-num">{formatTime(a.updated_at)}</span> },
    { key: 'act', title: T.colAct, align: 'right', width: 80, render: (a) => <RowActions items={actions(a)} label={T.more} /> },
  ];

  return (
    <>
      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching && !list.loading}>
        <FormField layout="inline" label={T.merchant}>
          <Input value={d.merchant_id} inputMode="numeric" placeholder={T.merchant} onValueChange={(v) => list.setDraft('merchant_id', digits(v))} />
        </FormField>
        <div className="ad-switches" style={{ alignItems: 'center' }}>
          <Checkbox label={T.onlyHeld} checked={d.only_held === '1'} onCheckedChange={(c) => list.setDraft('only_held', c ? '1' : '')} />
          <Checkbox label={T.onlyOwing} checked={d.only_owing === '1'} onCheckedChange={(c) => list.setDraft('only_owing', c ? '1' : '')} />
        </div>
      </FilterBar>
      <Card>
        <TableTools extra={<RefreshButton onClick={list.refetch} busy={list.fetching} />}>
          {canOp && (
            <Button size="sm" variant="primary" icon="plus" onClick={() => void setFor()}>
              {T.setFor}
            </Button>
          )}
          {extra.summary && (
            <span className="ad-tools-note">
              {T.summary(formatCount(extra.summary.accounts), formatMoney(extra.summary.balance), formatMoney(extra.default_required))}
            </span>
          )}
        </TableTools>
        <p className="ad-hint">{T.note}</p>
        <Table columns={columns} rowKey="merchant_id" empty={T.empty} caption={T.tabAccounts} {...list.tableProps} />
        <Pagination {...list.pagerProps} />
      </Card>
    </>
  );
}

const REC_FILTERS = { merchant_id: '', biz_type: '', trade_no: '', from: '', to: '' };

function Records() {
  const gd = useGrowthDict();
  const list = useList<DepositRecord, typeof REC_FILTERS>('/deposit-records', { filters: REC_FILTERS });
  const d = list.draft;

  const columns: Column<DepositRecord>[] = [
    { key: 't', title: T.colTime, render: (r) => <span className="pa-num">{formatTime(r.created_at)}</span> },
    { key: 'm', title: T.colMerchant, render: (r) => <MerchantLink id={r.merchant_id} name={r.merchant_name} /> },
    { key: 'b', title: T.colBiz, render: (r) => <Tag tone={r.direction === 1 ? 'success' : r.biz_type === 'penalty' ? 'danger' : 'neutral'} plain>{r.biz_type_text || r.biz_type}</Tag> },
    {
      key: 'a',
      title: T.colAmount,
      align: 'right',
      render: (r) => <span className={r.direction === 1 ? 'ad-success-text pa-num' : 'ad-danger-text pa-num'}>{formatMoney(r.direction === 1 ? r.amount : `-${r.amount}`, { sign: true })}</span>,
    },
    { key: 'after', title: T.colAfter, align: 'right', render: (r) => <span className="pa-num">{formatMoney(r.balance_after)}</span> },
    { key: 'no', title: T.colNo, render: (r) => (r.biz_type === 'order_hold' ? <OrderLink tradeNo={r.trade_no} /> : <span className="pa-mono">{r.trade_no || '-'}</span>) },
    { key: 'remark', title: T.colRemark, wrap: true, render: (r) => r.remark || '-' },
    { key: 'op', title: T.colOperator, render: (r) => (r.operator === 'system' ? T.opSystem : r.operator === 'merchant' ? T.opMerchant : r.operator || '-') },
  ];

  return (
    <>
      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching && !list.loading}>
        <FormField layout="inline" label={T.merchant}>
          <Input value={d.merchant_id} inputMode="numeric" placeholder={T.merchant} onValueChange={(v) => list.setDraft('merchant_id', digits(v))} />
        </FormField>
        <FormField layout="inline" label={T.biz}>
          <Select value={d.biz_type} options={optOptions(gd?.deposit_biz)} onChange={(v) => list.setDraft('biz_type', v)} />
        </FormField>
        <FormField layout="inline" label={T.tradeNo}>
          <Input value={d.trade_no} maxLength={64} placeholder={T.tradeNo} onValueChange={(v) => list.setDraft('trade_no', v.trim())} />
        </FormField>
        <FormField layout="inline" label={T.time}>
          <DateRangePicker
            value={{ from: d.from, to: d.to }}
            onChange={(r) => {
              list.setDraft('from', r.from);
              list.setDraft('to', r.to);
            }}
          />
        </FormField>
      </FilterBar>
      <Card>
        <TableTools extra={<RefreshButton onClick={list.refetch} busy={list.fetching} />}>
          <span className="ad-tools-note" style={{ marginLeft: 0 }}>
            {T.recordsNote}
          </span>
          {list.filters.merchant_id && (
            <ButtonLink size="sm" variant="text" to={`/merchants/${list.filters.merchant_id}`}>
              查看商户 {list.filters.merchant_id}
            </ButtonLink>
          )}
        </TableTools>
        <Table columns={columns} rowKey="id" empty={T.recordsEmpty} caption={T.tabRecords} {...list.tableProps} />
        <Pagination {...list.pagerProps} />
      </Card>
    </>
  );
}
