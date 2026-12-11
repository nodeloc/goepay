import {
  Alert,
  Button,
  ButtonLink,
  Card,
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
  StatusBadge,
  Table,
  TableTools,
  Tag,
  TwoLine,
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
  useSession,
  type Column,
} from '@goepay/ui';
import { useState, type FormEvent } from 'react';
import { Async } from '../../components/Async';
import { Masked } from '../../components/Masked';
import { SensitiveDialog } from '../../components/SensitiveDialog';
import { cleanAmount, compareAmount, isAmount, isZeroAmount, toRange } from '../../lib/format';
import { useGet, useInvalidate } from '../../lib/query';
import { useDebounced } from '../../lib/useDebounced';
import type { SettleConfig, Settlement } from '../../types';

const T = {
  apply: '申请结算',
  applySub: '把余额结算到已保存的结算账户',
  balance: '可结算余额',
  pending: (n: number, v: string) => `另有 ${n} 笔结算待打款，合计 ${v}`,
  amount: '结算金额',
  amountPlaceholder: '留空表示结算全部余额',
  all: '全部',
  amountInvalid: '金额格式不正确，最多两位小数',
  amountOver: '不能超过当前余额',
  amountMin: (v: string) => `不能低于最低结算金额 ${v}`,
  fee: '手续费',
  real: '实际到账',
  calc: '试算中…',
  submit: '申请结算',
  confirmTitle: '确认申请结算？',
  confirmContent: (amount: string, real: string, account: string) => `结算金额 ${amount}，预计到账 ${real}，收款账户 ${account}。提交后金额会立即从余额中扣除。`,
  done: '结算申请已提交',
  cannot: '暂时不能申请结算',
  rules: '结算规则',
  mode: '结算方式',
  modeText: { 0: '平台暂未开放结算', 1: '每日自动结算', 2: '手动申请结算', 3: '每日自动结算，也可手动申请' } as Record<number, string>,
  minAmount: '最低结算金额',
  rate: '手续费率',
  feeRange: '单笔手续费',
  feeMin: (v: string) => `最低 ${v}`,
  feeMax: (v: string) => `最高 ${v}`,
  feeNoMax: '不封顶',
  account: '结算账户',
  accountType: '收款方式',
  accountNo: '收款账号',
  accountName: '收款人',
  accountEmpty: '还没有填写结算账户，填写后才能结算。',
  edit: '修改',
  fill: '去填写',
  records: '结算记录',
  status: '状态',
  created: '申请时间',
  refresh: '刷新',
  total: (n: string) => `共 ${n} 笔`,
  colId: '结算单号',
  colType: '类型',
  auto: '自动结算',
  manual: '手动申请',
  colAccount: '收款账户',
  colAmount: '结算金额',
  colFee: '手续费',
  colReal: '到账金额',
  colStatus: '状态',
  colCreated: '申请时间',
  colFinished: '完成时间',
  colResult: '处理结果',
  colAct: '操作',
  detail: '详情',
  caption: '结算记录',
  empty: '还没有结算记录',
  detailTitle: (id: number) => `结算单 #${id}`,
  rejected: '结算被驳回，金额已退回余额',
  close: '关闭',
};

const FILTERS = { status: '', created_from: '', created_to: '' };

/** 结算管理：规则与申请（/settle/config、/settle/apply）+ 结算记录（/settlements）。 */
export default function Settlements() {
  const list = useList<Settlement, typeof FILTERS>('/settlements', { filters: FILTERS });
  const d = list.draft;
  const [viewId, setViewId] = useState<number | null>(null);

  const columns: Column<Settlement>[] = [
    {
      key: 'id',
      title: T.colId,
      subTitle: T.colType,
      render: (r) => (
        <TwoLine
          top={
            <button type="button" className="pa-link pa-mono mc-linkbtn" onClick={() => setViewId(r.id)}>
              #{r.id}
            </button>
          }
          bottom={r.auto ? T.auto : T.manual}
        />
      ),
    },
    { key: 'account', title: T.colAccount, render: (r) => <TwoLine top={statusLabel('settleType', r.settle_type)} bottom={<span className="pa-mono">{maskAccount(r.account)}</span>} /> },
    { key: 'amount', title: T.colAmount, subTitle: T.colFee, align: 'right', render: (r) => <TwoLine top={<Money value={r.amount} />} bottom={formatMoney(r.fee)} /> },
    { key: 'real_amount', title: T.colReal, align: 'right', render: (r) => <Money value={r.real_amount} accent /> },
    { key: 'status', title: T.colStatus, render: (r) => <StatusBadge kind="settlement" value={r.status} /> },
    { key: 'created_at', title: T.colCreated, subTitle: T.colFinished, render: (r) => <TwoLine top={formatTime(r.created_at)} bottom={formatTime(r.finished_at)} /> },
    {
      key: 'result',
      title: T.colResult,
      render: (r) => (
        <span className="mc-ellipsis" title={r.result}>
          {r.result || '-'}
        </span>
      ),
    },
    { key: 'act', title: T.colAct, actions: true, render: (r) => <IconButton icon="eye" variant="ghost" size="sm" label={`${T.detail} #${r.id}`} onClick={() => setViewId(r.id)} /> },
  ];

  return (
    <>
      <ApplyPanel />

      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching}>
        <FormField layout="inline" label={T.status}>
          <Select options={statusOptions('settlement')} value={d.status} onChange={(v) => list.setDraft('status', v)} />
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
          <h3 className="pa-card-title">{T.records}</h3>
          <span className="mc-summary" aria-live="polite">
            {!list.loading && !list.error && <span>{T.total(formatCount(list.total))}</span>}
          </span>
        </TableTools>
        <Table caption={T.caption} columns={columns} rowKey="id" empty={T.empty} isRowActive={(r) => r.id === viewId} {...list.tableProps} />
        <Pagination {...list.pagerProps} />
      </div>

      <Drawer open={viewId !== null} onClose={() => setViewId(null)} title={viewId !== null ? T.detailTitle(viewId) : ''} footer={<Button onClick={() => setViewId(null)}>{T.close}</Button>}>
        {viewId !== null && <SettlementDetail id={viewId} />}
      </Drawer>
    </>
  );
}

function SettlementDetail({ id }: { id: number }) {
  const q = useGet<Settlement>(`/settlements/${id}`);
  return (
    <Async query={q}>
      {(s) => (
        <div className="mc-form">
          {s.status === 3 && (
            <Alert tone="danger" title={T.rejected}>
              {s.result || undefined}
            </Alert>
          )}
          <Descriptions
            items={[
              { label: T.colStatus, value: <StatusBadge kind="settlement" value={s.status} /> },
              { label: T.colType, value: s.auto ? T.auto : T.manual },
              { label: T.colAmount, value: formatMoney(s.amount) },
              { label: T.colFee, value: formatMoney(s.fee) },
              { label: T.colReal, value: <Money value={s.real_amount} accent /> },
              { label: T.accountType, value: statusLabel('settleType', s.settle_type) },
              { label: T.accountNo, value: <Masked value={s.account} mask={maskAccount} label={T.accountNo} mono /> },
              { label: T.accountName, value: <Masked value={s.name} mask={maskName} label={T.accountName} /> },
              { label: T.colCreated, value: formatTime(s.created_at) },
              { label: T.colFinished, value: formatTime(s.finished_at) },
              { label: T.colResult, value: s.result || '-' },
            ]}
          />
        </div>
      )}
    </Async>
  );
}

/** 申请结算 + 规则 + 结算账户。 */
function ApplyPanel() {
  const q = useGet<SettleConfig>('/settle/config');
  return (
    <Card title={T.apply} sub={T.applySub}>
      <Async query={q}>{(cfg) => <ApplyForm cfg={cfg} />}</Async>
    </Card>
  );
}

function ApplyForm({ cfg }: { cfg: SettleConfig }) {
  const api = useApi();
  const invalidate = useInvalidate();
  const { refresh } = useSession();
  const [amount, setAmount] = useState('');
  const [error, setError] = useState<string | null>(null);
  /** 待确认的申请（确认弹窗里的说明文字）；null 表示没有打开确认弹窗 */
  const [confirming, setConfirming] = useState<string | null>(null);

  // 试算：输入合法金额后向后端取手续费与到账金额；留空则用规则接口里「全部余额」的试算结果
  const debounced = useDebounced(amount);
  const custom = isAmount(debounced) ? debounced : '';
  // 超过余额时不再试算，直接在输入框下提示（提交时 validate 还会再查一次）
  const over = custom !== '' && compareAmount(custom, cfg.balance) > 0;
  const trial = useGet<SettleConfig>('/settle/config', { amount: custom }, { enabled: custom !== '' && !over });
  const calc = over ? undefined : custom !== '' ? trial.data : cfg;
  const calculating = amount !== debounced || (custom !== '' && !over && trial.isFetching);

  const validate = (): boolean => {
    let err: string | null = null;
    if (amount) {
      if (!isAmount(amount)) err = T.amountInvalid;
      else if (compareAmount(amount, cfg.balance) > 0) err = T.amountOver;
      else if (compareAmount(amount, cfg.min_amount) < 0) err = T.amountMin(formatMoney(cfg.min_amount));
    }
    setError(err);
    return err === null;
  };

  // 提交前先弹出确认（金额、到账、收款账户）并二次验证登录密码：把余额结算出去的操作不能只凭已登录的会话完成
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!cfg.can_apply) return;
    if (!validate()) return;
    const want = amount || cfg.balance;
    const real = calc && !calculating ? formatMoney(calc.real_amount) : '-';
    setConfirming(T.confirmContent(formatMoney(want), real, `${statusLabel('settleType', cfg.settle_type)} ${maskAccount(cfg.account)}`));
  };

  const apply = async (password: string) => {
    await api.post<Settlement>('/settle/apply', amount ? { amount, password } : { password });
    toast.success(T.done);
    setConfirming(null);
    setAmount('');
    invalidate('/settle', '/settlements', '/balance-records', '/overview', '/account');
    void refresh();
  };

  const feeRange = [isZeroAmount(cfg.fee_min) ? null : T.feeMin(formatMoney(cfg.fee_min)), isZeroAmount(cfg.fee_max) ? T.feeNoMax : T.feeMax(formatMoney(cfg.fee_max))].filter(Boolean).join('，');

  return (
    <div className="mc-cols">
      <form className="mc-col-main mc-form" onSubmit={submit} noValidate>
        <div className="mc-balance">
          <div className="mc-balance-main">
            <span className="mc-balance-label">{T.balance}</span>
            <span className="mc-balance-value">{formatMoney(cfg.balance)}</span>
            {cfg.pending_count > 0 && <span className="mc-hint">{T.pending(cfg.pending_count, formatMoney(cfg.pending_amount))}</span>}
          </div>
        </div>
        {!cfg.can_apply && (
          <Alert tone={cfg.manual_open ? 'warning' : 'info'} title={T.cannot} action={!cfg.account_filled ? <ButtonLink to="/account/profile" size="sm">{T.fill}</ButtonLink> : undefined}>
            {cfg.reason || undefined}
          </Alert>
        )}
        {cfg.manual_open && (
          <>
            <FormField label={T.amount} error={error ?? (over && amount === debounced ? T.amountOver : null)} className="mc-form--narrow">
              <Input
                name="amount"
                inputMode="decimal"
                autoComplete="off"
                prefix="¥"
                placeholder={T.amountPlaceholder}
                disabled={!cfg.can_apply}
                value={amount}
                onValueChange={(v) => {
                  setAmount(cleanAmount(v));
                  setError(null);
                }}
                suffix={
                  <Button size="sm" variant="text" disabled={!cfg.can_apply} onClick={() => setAmount(cfg.balance)}>
                    {T.all}
                  </Button>
                }
              />
            </FormField>
            <div className="mc-mini-stats mc-form--narrow" aria-live="polite">
              <div className="mc-mini-stat">
                <span>{T.amount}</span>
                <span>{calculating ? T.calc : formatMoney(calc?.amount)}</span>
              </div>
              <div className="mc-mini-stat">
                <span>{T.fee}</span>
                <span>{calculating ? T.calc : formatMoney(calc?.fee)}</span>
              </div>
              <div className="mc-mini-stat">
                <span>{T.real}</span>
                <span className="mc-tone-success">{calculating ? T.calc : formatMoney(calc?.real_amount)}</span>
              </div>
            </div>
            <div className="mc-form-actions">
              <Button type="submit" variant="primary" icon="settle" disabled={!cfg.can_apply}>
                {T.submit}
              </Button>
            </div>
          </>
        )}
      </form>
      <SensitiveDialog open={confirming !== null} onClose={() => setConfirming(null)} title={T.confirmTitle} confirmText={T.submit} onSubmit={apply}>
        <p>{confirming}</p>
      </SensitiveDialog>

      <div className="mc-col-side">
        <section aria-label={T.rules} className="mc-form">
          <h4 className="pa-card-title">{T.rules}</h4>
          <Descriptions
            items={[
              {
                label: T.mode,
                value: (
                  <span className="gp-copy">
                    {T.modeText[cfg.settle_open] ?? '-'}
                    {cfg.settle_status === 0 && <Tag tone="danger">{statusLabel('merchantSettle', 0)}</Tag>}
                  </span>
                ),
              },
              { label: T.minAmount, value: formatMoney(cfg.min_amount) },
              { label: T.rate, value: formatRate(cfg.rate_bp) },
              { label: T.feeRange, value: feeRange || '-' },
            ]}
          />
        </section>
        <section aria-label={T.account} className="mc-form">
          <div className="pa-card-head">
            <h4 className="pa-card-title">{T.account}</h4>
            <div className="pa-card-tools">
              <ButtonLink to="/account/profile" size="sm" variant="text" icon="edit">
                {cfg.account_filled ? T.edit : T.fill}
              </ButtonLink>
            </div>
          </div>
          {cfg.account_filled ? (
            <Descriptions
              items={[
                { label: T.accountType, value: statusLabel('settleType', cfg.settle_type) },
                { label: T.accountNo, value: <Masked value={cfg.account} mask={maskAccount} label={T.accountNo} mono /> },
                { label: T.accountName, value: <Masked value={cfg.name} mask={maskName} label={T.accountName} /> },
              ]}
            />
          ) : (
            <p className="mc-hint">{T.accountEmpty}</p>
          )}
        </section>
      </div>
    </div>
  );
}
