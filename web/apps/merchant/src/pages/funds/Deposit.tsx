import {
  Alert,
  Button,
  DateRangePicker,
  FilterBar,
  FormField,
  IconButton,
  Input,
  Money,
  Pagination,
  ProgressBar,
  Select,
  StatCard,
  StatGrid,
  Table,
  TableTools,
  TextLink,
  TwoLine,
  errorMessage,
  formatCount,
  formatMoney,
  formatRate,
  formatTime,
  toast,
  useApi,
  useList,
  usePageMeta,
  useSession,
  type Column,
} from '@goepay/ui';
import { useState } from 'react';
import { RestrictedAlert } from '../../components/RestrictedAlert';
import { SensitiveDialog } from '../../components/SensitiveDialog';
import { CODE, cleanAmount, compareAmount, isAmount, isCode, isZeroAmount, newRequestId, toRange } from '../../lib/format';
import { useGet, useInvalidate } from '../../lib/query';
import type { DepositRecord, DepositView } from '../../types';

const T = {
  title: '保证金',
  crumbs: ['资金管理', '保证金'],
  intro: '保证金单独记账，不计入可用余额，不能结算、代付或转账；退还与扣罚由平台操作。',
  closed: '平台未启用保证金，下方仅展示已缴金额与历史流水。',
  required: '应缴额度',
  notRequired: '无需缴纳',
  paid: '已缴',
  shortfall: '还需缴纳',
  full: '已缴足',
  progress: '缴纳进度',
  autoHold: (r: string) => `未缴足时，订单收入的 ${r} 会自动划入保证金`,
  noAutoHold: '平台未开启订单收入自动划入，请主动缴纳',
  available: '可用余额',
  pay: '缴纳保证金',
  recharge: '余额不足？去充值',
  bizType: '类型',
  tradeNo: '订单号',
  exact: '精确匹配',
  created: '时间',
  all: '全部',
  refresh: '刷新',
  total: (n: string) => `共 ${n} 条`,
  rangeHint: '未选择时间范围时，默认查询最近 90 天',
  colTime: '时间',
  colType: '类型',
  colAmount: '变动金额',
  colAfter: '变动后',
  colBefore: '变动前',
  colTrade: '关联订单',
  colRemark: '说明',
  caption: '保证金流水',
  empty: '暂无保证金流水',
  // 缴纳
  payTitle: '从余额缴纳保证金',
  amount: '缴纳金额',
  amountRequired: '请输入缴纳金额',
  amountInvalid: '金额格式不正确，最多两位小数',
  amountOver: (v: string) => `不能超过还需缴纳的 ${v}`,
  amountBalance: '可用余额不足',
  payAll: '全部缴足',
  payHelp: (b: string, s: string) => `可用余额 ${b}，还需缴纳 ${s}`,
  payNote: '缴纳后金额从可用余额转入保证金，不能自行取回。',
  submit: '确认缴纳',
  done: (v: string) => `已缴纳 ${v}`,
  replayed: '该笔缴纳已提交过，以下是第一次提交的结果',
  conflict: '请求编号冲突，已为你生成新的编号，请重新确认后提交',
};

const BIZ_TYPES = [
  { value: 'order_hold', label: '订单收入划入' },
  { value: 'pay_in', label: '主动缴纳' },
  { value: 'refund', label: '退还到余额' },
  { value: 'offset', label: '抵扣欠款' },
  { value: 'penalty', label: '扣罚' },
];

const FILTERS = { biz_type: '', trade_no: '', created_from: '', created_to: '' };

/** 保证金（13.3）：应缴 / 已缴 / 还需缴纳、主动缴纳、流水。 */
export default function Deposit() {
  usePageMeta({ title: T.title, crumbs: T.crumbs });
  const q = useGet<DepositView>('/deposit');
  const v = q.data;
  const list = useList<DepositRecord, typeof FILTERS>('/deposit/records', { filters: FILTERS });
  const d = list.draft;
  const [payOpen, setPayOpen] = useState(false);

  const needed = v ? !isZeroAmount(v.required) : false;
  const pct = v && needed ? Math.min(100, Math.round((Number(v.balance) / Number(v.required)) * 100)) : 0;

  const columns: Column<DepositRecord>[] = [
    { key: 'created_at', title: T.colTime, render: (r) => formatTime(r.created_at) },
    { key: 'biz_type', title: T.colType, render: (r) => r.biz_type_name || r.biz_type },
    { key: 'amount', title: T.colAmount, align: 'right', render: (r) => <Money value={r.direction === 2 ? `-${r.amount}` : r.amount} sign accent /> },
    { key: 'balance_after', title: T.colAfter, subTitle: T.colBefore, align: 'right', render: (r) => <TwoLine top={formatMoney(r.balance_after)} bottom={formatMoney(r.balance_before)} /> },
    { key: 'trade_no', title: T.colTrade, render: (r) => (r.trade_no ? <TextLink to={`/orders/${encodeURIComponent(r.trade_no)}`} mono>{r.trade_no}</TextLink> : '-') },
    { key: 'remark', title: T.colRemark, render: (r) => <span className="mc-ellipsis mc-ellipsis--wide" title={r.remark}>{r.remark || '-'}</span> },
  ];

  return (
    <>
      {q.isError ? (
        <Alert tone="danger" action={<Button size="sm" onClick={() => void q.refetch()}>{T.refresh}</Button>}>
          {errorMessage(q.error)}
        </Alert>
      ) : (
        <>
          <RestrictedAlert items={v?.restricted} here="deposit" />
          {v && !v.open && <Alert tone="info">{T.closed}</Alert>}
          <StatGrid>
            <StatCard label={T.required} value={v ? (needed ? formatMoney(v.required) : T.notRequired) : '-'} icon="shield" loading={!v} className={v && !needed ? 'mc-stat-text' : undefined}>
              {v && needed && (
                <div style={{ marginTop: 8 }}>
                  <ProgressBar value={pct / 100} label={T.progress} color={pct >= 100 ? 'success' : 'chart-1'} />
                </div>
              )}
            </StatCard>
            <StatCard label={T.paid} value={formatMoney(v?.balance)} icon="wallet" loading={!v} />
            <StatCard
              label={T.shortfall}
              value={v ? (isZeroAmount(v.shortfall) ? T.full : formatMoney(v.shortfall)) : '-'}
              tone={v && !isZeroAmount(v.shortfall) ? 'warning' : undefined}
              icon="coin"
              loading={!v}
              foot={v && v.open && needed ? (isZeroAmount(v.rate_bp) ? T.noAutoHold : T.autoHold(formatRate(v.rate_bp))) : undefined}
            >
              {v && !isZeroAmount(v.shortfall) && (
                <div className="mc-form-actions" style={{ marginTop: 8 }}>
                  <Button variant="primary" icon="coin" disabled={!v.open} onClick={() => setPayOpen(true)}>
                    {T.pay}
                  </Button>
                </div>
              )}
            </StatCard>
          </StatGrid>
          <p className="mc-hint">{T.intro}</p>
        </>
      )}

      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching}>
        <FormField layout="inline" label={T.bizType}>
          <Select options={[{ value: '', label: T.all }, ...BIZ_TYPES]} value={d.biz_type} onChange={(x) => list.setDraft('biz_type', x)} />
        </FormField>
        <FormField layout="inline" label={T.tradeNo}>
          <Input name="trade_no" autoComplete="off" spellCheck={false} placeholder={T.exact} value={d.trade_no} onValueChange={(x) => list.setDraft('trade_no', x.trim())} />
        </FormField>
        <FormField layout="inline" label={T.created}>
          <DateRangePicker
            style={{ flex: 1 }}
            value={toRange(d)}
            onChange={(r) => {
              list.setDraft('created_from', r.from);
              list.setDraft('created_to', r.to);
            }}
          />
        </FormField>
      </FilterBar>

      <div className="pa-card">
        <TableTools extra={<IconButton icon="refresh" size="sm" label={T.refresh} onClick={list.refetch} />}>
          <span className="mc-summary" aria-live="polite">
            {!list.loading && !list.error && <span>{T.total(formatCount(list.total))}</span>}
            {!list.filters.created_from && !list.filters.created_to && <span>{T.rangeHint}</span>}
          </span>
        </TableTools>
        <Table caption={T.caption} columns={columns} rowKey="id" empty={T.empty} {...list.tableProps} />
        <Pagination {...list.pagerProps} />
      </div>

      {payOpen && v && <PayDialog v={v} onClose={() => setPayOpen(false)} />}
    </>
  );
}

function PayDialog({ v, onClose }: { v: DepositView; onClose: () => void }) {
  const api = useApi();
  const invalidate = useInvalidate();
  const { refresh } = useSession();
  const lowBalance = compareAmount(v.available_balance, v.shortfall) < 0;
  const [amount, setAmount] = useState(lowBalance ? '' : v.shortfall);
  const [error, setError] = useState<string | null>(null);
  const [requestId, setRequestId] = useState(newRequestId);

  const validate = () => {
    let e: string | null = null;
    if (!amount) e = T.amountRequired;
    else if (!isAmount(amount)) e = T.amountInvalid;
    else if (compareAmount(amount, v.shortfall) > 0) e = T.amountOver(formatMoney(v.shortfall));
    else if (compareAmount(amount, v.available_balance) > 0) e = T.amountBalance;
    setError(e);
    return e === null;
  };

  const submit = async (password: string) => {
    let res: { record: DepositRecord; replayed: boolean };
    try {
      res = await api.post('/deposit/pay', { amount, request_id: requestId, password });
    } catch (err) {
      if (isCode(err, CODE.requestConflict)) {
        setRequestId(newRequestId());
        throw new Error(T.conflict, { cause: err });
      }
      throw err;
    }
    if (res.replayed) toast.info(T.replayed);
    else toast.success(T.done(formatMoney(res.record.amount)));
    invalidate('/deposit', '/balance-records', '/account', '/overview', '/inner-transfer');
    void refresh();
    onClose();
  };

  return (
    <SensitiveDialog open onClose={onClose} title={T.payTitle} confirmText={T.submit} validate={validate} onSubmit={submit}>
      <FormField label={T.amount} required error={error} help={T.payHelp(formatMoney(v.available_balance), formatMoney(v.shortfall))}>
        <div className="gp-inline">
          <Input name="amount" inputMode="decimal" autoComplete="off" prefix="¥" value={amount} onValueChange={(x) => setAmount(cleanAmount(x))} wrapStyle={{ flex: 1, minWidth: 0 }} data-autofocus />
          <Button onClick={() => setAmount(v.shortfall)}>{T.payAll}</Button>
        </div>
      </FormField>
      {lowBalance && (
        <Alert tone="warning" action={<TextLink to="/recharge">{T.recharge}</TextLink>}>
          {T.amountBalance}
        </Alert>
      )}
      <p className="mc-hint">{T.payNote}</p>
    </SensitiveDialog>
  );
}
