import {
  Alert,
  Button,
  DateRangePicker,
  Descriptions,
  Drawer,
  FilterBar,
  FormField,
  IconButton,
  Input,
  Money,
  Pagination,
  Select,
  StatCard,
  StatGrid,
  StatusBadge,
  Table,
  TableTools,
  Textarea,
  TwoLine,
  errorMessage,
  formatCount,
  formatMoney,
  formatRate,
  formatTime,
  maskAccount,
  maskName,
  statusLabel,
  statusOptions,
  toast,
  useApi,
  useList,
  usePageMeta,
  useSession,
  type Column,
} from '@goepay/ui';
import { useQueryClient } from '@tanstack/react-query';
import { useMemo, useState } from 'react';
import { Async } from '../../components/Async';
import { Masked } from '../../components/Masked';
import { SensitiveDialog } from '../../components/SensitiveDialog';
import { cleanAmount, compareAmount, isAmount, isZeroAmount, newBizNo, toRange } from '../../lib/format';
import { useDict, useGet, useInvalidate } from '../../lib/query';
import { useDebounced } from '../../lib/useDebounced';
import type { Transfer, TransferConfig } from '../../types';

const T = {
  title: '代付转账',
  crumbs: ['资金管理', '代付转账'],
  balance: '可用余额',
  limit: '单笔限额',
  limitRange: (a: string, b: string) => `${a} – ${b}`,
  limitMin: (a: string) => `${a} 起，不设上限`,
  feeRule: '手续费',
  feeFree: '免手续费',
  feeText: (rate: string, min: string | null) => (min ? `${rate}，最低 ${min}` : rate),
  create: '发起代付',
  notEnabled: '该账号尚未开通代付功能，如需使用请联系平台开通。',
  notOpen: '平台暂未开放代付功能。',
  noChannel: '当前没有可用的代付通道，暂时不能发起代付。',
  bizNo: '代付单号',
  outBizNo: '商户单号',
  exact: '精确匹配',
  payType: '代付方式',
  status: '状态',
  created: '创建时间',
  all: '全部',
  refresh: '刷新',
  total: (n: string) => `共 ${n} 笔`,
  rangeHint: '未选择时间范围时，默认查询最近 90 天',
  colNo: '代付单号',
  colOutNo: '商户单号',
  colPayee: '收款账号',
  colName: '收款人',
  colAmount: '转账金额',
  colCost: '扣减余额',
  colMethod: '方式',
  colStatus: '状态',
  colSource: '来源',
  colCreated: '创建时间',
  colPaid: '完成时间',
  colAct: '操作',
  detail: '详情',
  caption: '代付记录',
  empty: '没有符合条件的代付记录',
  detailTitle: '代付详情',
  remark: '备注',
  result: '处理结果',
  query: '查询结果',
  queried: '已向上游查询，状态已更新',
  stillPending: '上游仍在处理中，请稍后再查',
  processing: '上游正在处理这笔代付，可点击「查询结果」获取最新状态。',
  failed: '代付失败，金额已退回余额',
  close: '关闭',
  // 表单
  formTitle: '发起代付',
  account: '收款账号',
  accountRequired: '请输入收款账号',
  name: '收款人姓名',
  nameRequired: '请输入收款人姓名',
  amount: '转账金额',
  amountRequired: '请输入转账金额',
  amountInvalid: '金额格式不正确，最多两位小数',
  amountMin: (v: string) => `单笔不能低于 ${v}`,
  amountMax: (v: string) => `单笔不能超过 ${v}`,
  payTypeRequired: '请选择代付方式',
  remarkPlaceholder: '选填，最多 200 个字',
  fee: '手续费',
  cost: '从余额扣除',
  calc: '试算中…',
  insufficient: '余额不足',
  warn: '请仔细核对收款账号与姓名。代付提交后无法撤销。',
  submit: '确认代付',
  done: '代付成功',
  pending: '代付已提交，上游处理中，请稍后查询结果',
};

const FILTERS = { biz_no: '', out_biz_no: '', pay_type: '', status: '', created_from: '', created_to: '' };

/** 代付转账：配置（/transfers/config）、发起、记录、详情与查询。 */
export default function Transfers() {
  // 没开通代付的商户侧栏里没有这一项（App.tsx 过滤），从链接直接进入时页签与面包屑由这里声明
  usePageMeta({ title: T.title, crumbs: T.crumbs });
  const cfgQuery = useGet<TransferConfig>('/transfers/config');
  const cfg = cfgQuery.data;
  const dict = useDict();
  const list = useList<Transfer, typeof FILTERS>('/transfers', { filters: FILTERS });
  const d = list.draft;
  const [formOpen, setFormOpen] = useState(false);
  const [viewNo, setViewNo] = useState<string | null>(null);

  const typeLabels = useMemo(() => new Map((dict?.transfer_pay_type ?? []).map((o) => [o.value, o.label])), [dict]);
  const typeName = (v: string) => typeLabels.get(v) ?? v;
  const typeOptions = useMemo(() => [{ value: '', label: T.all }, ...(dict?.transfer_pay_type ?? []).map((o) => ({ value: o.value, label: o.label }))], [dict]);

  const columns: Column<Transfer>[] = [
    {
      key: 'biz_no',
      title: T.colNo,
      subTitle: T.colOutNo,
      render: (r) => (
        <TwoLine
          top={
            <button type="button" className="pa-link pa-mono mc-linkbtn" onClick={() => setViewNo(r.biz_no)}>
              {r.biz_no}
            </button>
          }
          bottom={<span className="pa-mono mc-ellipsis">{r.out_biz_no || '-'}</span>}
        />
      ),
    },
    { key: 'account', title: T.colPayee, subTitle: T.colName, render: (r) => <TwoLine top={<span className="pa-mono">{maskAccount(r.account)}</span>} bottom={maskName(r.name)} /> },
    { key: 'pay_type', title: T.colMethod, render: (r) => typeName(r.pay_type) },
    { key: 'amount', title: T.colAmount, subTitle: T.colCost, align: 'right', render: (r) => <TwoLine top={<Money value={r.amount} accent />} bottom={formatMoney(r.cost_amount)} /> },
    { key: 'status', title: T.colStatus, render: (r) => <StatusBadge kind="transfer" value={r.status} /> },
    { key: 'source', title: T.colSource, render: (r) => statusLabel('transferSource', r.source) },
    { key: 'created_at', title: T.colCreated, subTitle: T.colPaid, render: (r) => <TwoLine top={formatTime(r.created_at)} bottom={formatTime(r.paid_at)} /> },
    { key: 'act', title: T.colAct, actions: true, render: (r) => <IconButton icon="eye" variant="ghost" size="sm" label={`${T.detail} ${r.biz_no}`} onClick={() => setViewNo(r.biz_no)} /> },
  ];

  const blocked = cfg && !cfg.available ? (!cfg.transfer_enabled ? T.notEnabled : !cfg.transfer_open ? T.notOpen : T.noChannel) : null;

  return (
    <>
      {cfgQuery.isError ? (
        <Alert tone="danger" action={<Button size="sm" onClick={() => void cfgQuery.refetch()}>{T.refresh}</Button>}>
          {errorMessage(cfgQuery.error)}
        </Alert>
      ) : (
        <>
          {blocked && <Alert tone="info">{blocked}</Alert>}
          <StatGrid>
            <StatCard label={T.balance} value={formatMoney(cfg?.balance)} icon="wallet" loading={!cfg}>
              <div className="mc-form-actions" style={{ marginTop: 8 }}>
                <Button variant="primary" icon="transfer" disabled={!cfg?.available} onClick={() => setFormOpen(true)}>
                  {T.create}
                </Button>
              </div>
            </StatCard>
            <StatCard
              label={T.limit}
              value={cfg ? (isZeroAmount(cfg.max_amount) ? T.limitMin(formatMoney(cfg.min_amount)) : T.limitRange(formatMoney(cfg.min_amount), formatMoney(cfg.max_amount))) : '-'}
              icon="coin"
              loading={!cfg}
              className="mc-stat-text"
            />
            <StatCard
              label={T.feeRule}
              value={cfg ? (isZeroAmount(cfg.rate_bp) && isZeroAmount(cfg.fee_min) ? T.feeFree : T.feeText(formatRate(cfg.rate_bp), isZeroAmount(cfg.fee_min) ? null : formatMoney(cfg.fee_min))) : '-'}
              icon="chart"
              loading={!cfg}
              className="mc-stat-text"
            />
          </StatGrid>
        </>
      )}

      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching} actionsFullRow>
        <FormField layout="inline" label={T.bizNo}>
          <Input name="biz_no" autoComplete="off" spellCheck={false} placeholder={T.exact} value={d.biz_no} onValueChange={(v) => list.setDraft('biz_no', v.trim())} />
        </FormField>
        <FormField layout="inline" label={T.outBizNo}>
          <Input name="out_biz_no" autoComplete="off" spellCheck={false} placeholder={T.exact} value={d.out_biz_no} onValueChange={(v) => list.setDraft('out_biz_no', v.trim())} />
        </FormField>
        <FormField layout="inline" label={T.payType}>
          <Select options={typeOptions} value={d.pay_type} onChange={(v) => list.setDraft('pay_type', v)} />
        </FormField>
        <FormField layout="inline" label={T.status}>
          <Select options={statusOptions('transfer')} value={d.status} onChange={(v) => list.setDraft('status', v)} />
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
        <Table caption={T.caption} columns={columns} rowKey="biz_no" empty={T.empty} isRowActive={(r) => r.biz_no === viewNo} {...list.tableProps} />
        <Pagination {...list.pagerProps} />
      </div>

      {cfg && <TransferForm open={formOpen} onClose={() => setFormOpen(false)} cfg={cfg} onCreated={(t) => setViewNo(t.biz_no)} />}

      <Drawer open={viewNo !== null} onClose={() => setViewNo(null)} title={T.detailTitle} footer={<Button onClick={() => setViewNo(null)}>{T.close}</Button>}>
        {viewNo !== null && <TransferDetail bizNo={viewNo} typeName={typeName} />}
      </Drawer>
    </>
  );
}

function TransferDetail({ bizNo, typeName }: { bizNo: string; typeName: (v: string) => string }) {
  const api = useApi();
  const qc = useQueryClient();
  const invalidate = useInvalidate();
  const { refresh } = useSession();
  const path = `/transfers/${encodeURIComponent(bizNo)}`;
  const q = useGet<Transfer>(path);
  const [busy, setBusy] = useState(false);

  const query = async () => {
    if (busy) return;
    setBusy(true);
    try {
      const next = await api.post<Transfer>(`${path}/query`, {});
      qc.setQueryData([api.base, path, null], next);
      if (next.status === 0) toast.info(T.stillPending);
      else {
        toast.success(T.queried);
        invalidate('/transfers', '/balance-records', '/account');
        void refresh();
      }
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Async query={q}>
      {(t) => (
        <div className="mc-form">
          {t.status === 0 && (
            <Alert
              tone="info"
              action={
                <Button size="sm" icon="refresh" loading={busy} onClick={() => void query()}>
                  {T.query}
                </Button>
              }
            >
              {T.processing}
            </Alert>
          )}
          {t.status === 2 && (
            <Alert tone="danger" title={T.failed}>
              {t.result || undefined}
            </Alert>
          )}
          <Descriptions
            items={[
              { label: T.colStatus, value: <StatusBadge kind="transfer" value={t.status} /> },
              { label: T.colNo, value: t.biz_no, mono: true },
              { label: T.colOutNo, value: t.out_biz_no || '-', mono: true },
              { label: T.colMethod, value: typeName(t.pay_type) },
              { label: T.colPayee, value: <Masked value={t.account} mask={maskAccount} label={T.colPayee} mono /> },
              { label: T.colName, value: <Masked value={t.name} mask={maskName} label={T.colName} /> },
              { label: T.colAmount, value: <Money value={t.amount} accent /> },
              { label: T.colCost, value: formatMoney(t.cost_amount) },
              { label: T.colSource, value: statusLabel('transferSource', t.source) },
              { label: T.remark, value: t.remark || '-' },
              { label: T.result, value: t.result || '-' },
              { label: T.colCreated, value: formatTime(t.created_at) },
              { label: T.colPaid, value: formatTime(t.paid_at) },
            ]}
          />
        </div>
      )}
    </Async>
  );
}

interface FormProps {
  open: boolean;
  onClose: () => void;
  cfg: TransferConfig;
  onCreated: (t: Transfer) => void;
}

function TransferForm(props: FormProps) {
  return props.open ? <TransferFormBody {...props} /> : null;
}

type Errors = Partial<Record<'pay_type' | 'account' | 'name' | 'amount', string>>;

function TransferFormBody({ onClose, cfg, onCreated }: FormProps) {
  const api = useApi();
  const invalidate = useInvalidate();
  const { refresh } = useSession();
  const [payType, setPayType] = useState(cfg.pay_types[0]?.value ?? '');
  const [account, setAccount] = useState('');
  const [name, setName] = useState('');
  const [amount, setAmount] = useState('');
  const [remark, setRemark] = useState('');
  const [errors, setErrors] = useState<Errors>({});
  // 幂等键：打开表单时生成，网络超时后重试复用，避免重复转账（接口文档 7.2 的建议）
  const [outBizNo] = useState(() => newBizNo('TF'));

  const debounced = useDebounced(amount);
  const custom = isAmount(debounced) ? debounced : '';
  const trial = useGet<TransferConfig>('/transfers/config', { amount: custom }, { enabled: custom !== '' });
  const calculating = amount !== debounced || (custom !== '' && trial.isFetching);
  const calc = custom !== '' && !calculating ? trial.data : undefined;
  const insufficient = calc?.cost_amount != null && compareAmount(calc.cost_amount, cfg.balance) > 0;

  const validate = () => {
    const fe: Errors = {};
    if (!payType) fe.pay_type = T.payTypeRequired;
    if (!account.trim()) fe.account = T.accountRequired;
    if (!name.trim()) fe.name = T.nameRequired;
    if (!amount) fe.amount = T.amountRequired;
    else if (!isAmount(amount)) fe.amount = T.amountInvalid;
    else if (compareAmount(amount, cfg.min_amount) < 0) fe.amount = T.amountMin(formatMoney(cfg.min_amount));
    else if (!isZeroAmount(cfg.max_amount) && compareAmount(amount, cfg.max_amount) > 0) fe.amount = T.amountMax(formatMoney(cfg.max_amount));
    setErrors(fe);
    return Object.keys(fe).length === 0;
  };

  const submit = async (password: string) => {
    const t = await api.post<Transfer>('/transfers', { pay_type: payType, account: account.trim(), name: name.trim(), amount, remark: remark.trim() || undefined, out_biz_no: outBizNo, password });
    if (t.status === 1) toast.success(T.done);
    else toast.info(T.pending);
    invalidate('/transfers', '/balance-records', '/overview', '/account');
    void refresh();
    onClose();
    onCreated(t);
  };

  return (
    <SensitiveDialog open onClose={onClose} title={T.formTitle} confirmText={T.submit} width={520} validate={validate} onSubmit={submit}>
      <FormField label={T.payType} required error={errors.pay_type}>
        <Select options={cfg.pay_types.map((p) => ({ value: p.value, label: p.label }))} value={payType} onChange={setPayType} />
      </FormField>
      <FormField label={T.account} required error={errors.account}>
        <Input name="account" autoComplete="off" spellCheck={false} maxLength={128} value={account} onValueChange={setAccount} data-autofocus />
      </FormField>
      <FormField label={T.name} required error={errors.name}>
        <Input name="payee-name" autoComplete="off" maxLength={64} value={name} onValueChange={setName} />
      </FormField>
      <FormField label={T.amount} required error={errors.amount} help={`${T.balance} ${formatMoney(cfg.balance)}`}>
        <Input name="amount" inputMode="decimal" autoComplete="off" prefix="¥" value={amount} onValueChange={(v) => setAmount(cleanAmount(v))} />
      </FormField>
      {amount !== '' && (
        <div className="mc-mini-stats" aria-live="polite">
          <div className="mc-mini-stat">
            <span>{T.fee}</span>
            <span>{calculating ? T.calc : formatMoney(calc?.fee)}</span>
          </div>
          <div className="mc-mini-stat">
            <span>{T.cost}</span>
            <span className={insufficient ? 'mc-tone-danger' : undefined}>{calculating ? T.calc : formatMoney(calc?.cost_amount)}</span>
          </div>
        </div>
      )}
      {insufficient && <Alert tone="warning">{T.insufficient}</Alert>}
      <FormField label={T.remark}>
        <Textarea name="remark" rows={2} maxLength={200} placeholder={T.remarkPlaceholder} value={remark} onValueChange={setRemark} />
      </FormField>
      <Alert tone="warning">{T.warn}</Alert>
    </SensitiveDialog>
  );
}
