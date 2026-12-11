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
  Segmented,
  StatCard,
  StatGrid,
  Table,
  TableTools,
  Tag,
  Textarea,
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
import { Async } from '../../components/Async';
import { SensitiveDialog } from '../../components/SensitiveDialog';
import { CODE, cleanAmount, compareAmount, isAmount, isCode, isZeroAmount, newRequestId, toRange } from '../../lib/format';
import { useGet, useInvalidate } from '../../lib/query';
import type { InnerTransfer, InnerTransferConfig, InnerTransferPayee } from '../../types';

const T = {
  title: '站内转账',
  crumbs: ['资金管理', '站内转账'],
  intro: '用余额给平台内的其它商户转账，对方立即到账；手续费由转出方在转账金额之外另付。',
  closed: '平台暂未开放站内转账，下方仅展示历史记录。',
  balance: '可用余额',
  create: '发起转账',
  limit: '单笔限额',
  limitAny: '不限',
  limitRange: (a: string, b: string) => `${a} – ${b}`,
  limitMin: (a: string) => `${a} 起，不设上限`,
  dayLeft: '今日剩余额度',
  dayUsed: (v: string) => `今日已转出 ${v}`,
  fee: '手续费',
  feeFree: '免手续费',
  feeText: (r: string) => `转账金额的 ${r}`,
  direction: '方向',
  all: '全部',
  out: '转出',
  in: '转入',
  transferNo: '转账单号',
  exact: '精确匹配',
  created: '时间',
  refresh: '刷新',
  total: (n: string) => `共 ${n} 笔`,
  rangeHint: '未选择时间范围时，默认查询最近 90 天',
  colNo: '转账单号',
  colDir: '方向',
  colParty: '对方商户',
  colAmount: '到账金额',
  colFee: '手续费',
  colTotal: '余额变动',
  colRemark: '备注',
  colTime: '时间',
  colAct: '操作',
  detail: '详情',
  caption: '站内转账记录',
  empty: '没有符合条件的转账记录',
  detailTitle: '转账详情',
  close: '关闭',
  // 发起
  step1: '发起转账',
  payeeAccount: '收款方',
  payeePlaceholder: '对方的商户 ID、邮箱或手机号',
  payeeRequired: '请输入收款方的商户 ID、邮箱或手机号',
  lookup: '查找',
  payeeFound: '请核对收款方信息',
  payeeId: '商户 ID',
  payeeName: '名称',
  payeeAcc: '账号',
  noName: '（未实名）',
  change: '更换',
  amount: '转账金额',
  amountRequired: '请输入转账金额',
  amountInvalid: '金额格式不正确，最多两位小数',
  amountMin: (v: string) => `单笔不能低于 ${v}`,
  amountMax: (v: string) => `单笔不能超过 ${v}`,
  amountDay: (v: string) => `超过今日剩余额度 ${v}`,
  remark: '备注',
  remarkPlaceholder: '选填，双方都能看到，最多 100 个字',
  feeCalc: '手续费',
  cost: '从余额扣除',
  insufficient: '余额不足（含手续费）',
  warn: '转账立即到账，无法撤回。请确认收款方无误。',
  submit: '确认转账',
  needPayee: '请先查找并确认收款方',
  done: (v: string) => `已转出 ${v}`,
  replayed: '该笔转账已提交过，以下是第一次提交的结果',
  conflict: '请求编号冲突，已为你生成新的编号，请重新确认后提交',
};

const FILTERS = { direction: '', transfer_no: '', created_from: '', created_to: '' };

/** 站内转账（13.1）：规则、发起（查收款方 → 确认遮挡名 → 二次验证）、记录与详情。 */
export default function InnerTransfers() {
  usePageMeta({ title: T.title, crumbs: T.crumbs });
  const cfgQ = useGet<InnerTransferConfig>('/inner-transfer/config');
  const cfg = cfgQ.data;
  const list = useList<InnerTransfer, typeof FILTERS>('/inner-transfers', { filters: FILTERS });
  const d = list.draft;
  const [formOpen, setFormOpen] = useState(false);
  const [view, setView] = useState<string | null>(null);

  const columns: Column<InnerTransfer>[] = [
    {
      key: 'transfer_no',
      title: T.colNo,
      render: (r) => (
        <button type="button" className="pa-link pa-mono mc-linkbtn" onClick={() => setView(r.transfer_no)}>
          {r.transfer_no}
        </button>
      ),
    },
    { key: 'direction', title: T.colDir, render: (r) => <Tag tone={r.direction === 'out' ? 'warning' : 'success'}>{r.direction === 'out' ? T.out : T.in}</Tag> },
    { key: 'party', title: T.colParty, render: (r) => <TwoLine top={r.counterparty_name || T.noName} bottom={<span className="pa-mono">{r.counterparty_id}</span>} /> },
    { key: 'amount', title: T.colAmount, subTitle: T.colFee, align: 'right', render: (r) => <TwoLine top={<Money value={r.amount} />} bottom={r.direction === 'out' ? formatMoney(r.fee) : '-'} /> },
    { key: 'total', title: T.colTotal, align: 'right', render: (r) => <Money value={r.direction === 'out' ? `-${r.total}` : r.total} sign accent /> },
    { key: 'remark', title: T.colRemark, render: (r) => <span className="mc-ellipsis">{r.remark || '-'}</span> },
    { key: 'created_at', title: T.colTime, render: (r) => formatTime(r.created_at) },
    { key: 'act', title: T.colAct, actions: true, render: (r) => <IconButton icon="eye" variant="ghost" size="sm" label={`${T.detail} ${r.transfer_no}`} onClick={() => setView(r.transfer_no)} /> },
  ];

  return (
    <>
      {cfgQ.isError ? (
        <Alert tone="danger" action={<Button size="sm" onClick={() => void cfgQ.refetch()}>{T.refresh}</Button>}>
          {errorMessage(cfgQ.error)}
        </Alert>
      ) : (
        <>
          {cfg && !cfg.open && <Alert tone="info">{T.closed}</Alert>}
          <StatGrid>
            <StatCard label={T.balance} value={formatMoney(cfg?.balance)} icon="wallet" loading={!cfg}>
              <div className="mc-form-actions" style={{ marginTop: 8 }}>
                <Button variant="primary" icon="send" disabled={!cfg?.open} onClick={() => setFormOpen(true)}>
                  {T.create}
                </Button>
              </div>
            </StatCard>
            <StatCard
              label={T.limit}
              value={cfg ? (isZeroAmount(cfg.max) ? T.limitMin(formatMoney(cfg.min)) : T.limitRange(formatMoney(cfg.min), formatMoney(cfg.max))) : '-'}
              icon="coin"
              loading={!cfg}
              className="mc-stat-text"
            />
            <StatCard label={T.dayLeft} value={cfg ? (cfg.day_left == null ? T.limitAny : formatMoney(cfg.day_left)) : '-'} foot={cfg ? T.dayUsed(formatMoney(cfg.day_used)) : undefined} icon="calendar" loading={!cfg} className="mc-stat-text" />
            <StatCard label={T.fee} value={cfg ? (isZeroAmount(cfg.rate_bp) ? T.feeFree : T.feeText(formatRate(cfg.rate_bp))) : '-'} icon="chart" loading={!cfg} className="mc-stat-text" />
          </StatGrid>
        </>
      )}

      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching}>
        <FormField layout="inline" label={T.direction}>
          <Segmented
            aria-label={T.direction}
            value={d.direction}
            onChange={(v) => list.setDraft('direction', v)}
            options={[
              { value: '', label: T.all },
              { value: 'out', label: T.out },
              { value: 'in', label: T.in },
            ]}
          />
        </FormField>
        <FormField layout="inline" label={T.transferNo}>
          <Input name="transfer_no" autoComplete="off" spellCheck={false} placeholder={T.exact} value={d.transfer_no} onValueChange={(v) => list.setDraft('transfer_no', v.trim())} />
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
        <Table caption={T.caption} columns={columns} rowKey="transfer_no" empty={T.empty} isRowActive={(r) => r.transfer_no === view} {...list.tableProps} />
        <Pagination {...list.pagerProps} />
      </div>

      {formOpen && cfg && <TransferForm cfg={cfg} onClose={() => setFormOpen(false)} onDone={(no) => setView(no)} />}

      <Drawer open={view !== null} onClose={() => setView(null)} title={T.detailTitle} footer={<Button onClick={() => setView(null)}>{T.close}</Button>}>
        {view !== null && <Detail no={view} />}
      </Drawer>
    </>
  );
}

function Detail({ no }: { no: string }) {
  const q = useGet<InnerTransfer>(`/inner-transfers/${encodeURIComponent(no)}`);
  return (
    <Async query={q}>
      {(t) => (
        <Descriptions
          items={[
            { label: T.colNo, value: t.transfer_no, mono: true },
            { label: T.colDir, value: <Tag tone={t.direction === 'out' ? 'warning' : 'success'}>{t.direction === 'out' ? T.out : T.in}</Tag> },
            { label: T.colParty, value: `${t.counterparty_name || T.noName} · ${t.counterparty_id}` },
            { label: T.colAmount, value: <Money value={t.amount} accent /> },
            { label: T.colFee, value: t.direction === 'out' ? formatMoney(t.fee) : '-' },
            { label: T.colTotal, value: <Money value={t.direction === 'out' ? `-${t.total}` : t.total} sign /> },
            { label: T.colRemark, value: t.remark || '-' },
            { label: T.colTime, value: formatTime(t.created_at) },
          ]}
        />
      )}
    </Async>
  );
}

type Errors = Partial<Record<'account' | 'amount', string>>;

/** 发起转账：查收款方（遮挡名确认）→ 金额与备注 → 二次验证。request_id 在打开时生成，失败重试沿用。 */
function TransferForm({ cfg, onClose, onDone }: { cfg: InnerTransferConfig; onClose: () => void; onDone: (no: string) => void }) {
  const api = useApi();
  const invalidate = useInvalidate();
  const { refresh } = useSession();
  const [account, setAccount] = useState('');
  const [payee, setPayee] = useState<InnerTransferPayee | null>(null);
  const [looking, setLooking] = useState(false);
  const [amount, setAmount] = useState('');
  const [remark, setRemark] = useState('');
  const [errors, setErrors] = useState<Errors>({});
  const [requestId, setRequestId] = useState(newRequestId);

  // 手续费按 rate_bp 估算（四舍五入到分，以后端为准）
  const fee = isAmount(amount) && !isZeroAmount(cfg.rate_bp) ? estimateFee(amount, cfg.rate_bp) : '0.00';
  const cost = isAmount(amount) ? addCents(amount, fee) : '';
  const insufficient = cost !== '' && compareAmount(cost, cfg.balance) > 0;

  const lookup = async () => {
    if (!account.trim()) return setErrors({ account: T.payeeRequired });
    setLooking(true);
    setErrors({});
    try {
      setPayee(await api.post<InnerTransferPayee>('/inner-transfer/payee', { account: account.trim() }));
    } catch (err) {
      setErrors({ account: errorMessage(err) });
    } finally {
      setLooking(false);
    }
  };

  const validate = () => {
    const fe: Errors = {};
    if (!payee) fe.account = T.needPayee;
    if (!amount) fe.amount = T.amountRequired;
    else if (!isAmount(amount)) fe.amount = T.amountInvalid;
    else if (compareAmount(amount, cfg.min) < 0) fe.amount = T.amountMin(formatMoney(cfg.min));
    else if (!isZeroAmount(cfg.max) && compareAmount(amount, cfg.max) > 0) fe.amount = T.amountMax(formatMoney(cfg.max));
    else if (cfg.day_left != null && compareAmount(amount, cfg.day_left) > 0) fe.amount = T.amountDay(formatMoney(cfg.day_left));
    setErrors(fe);
    return Object.keys(fe).length === 0;
  };

  const submit = async (password: string) => {
    if (!payee) return;
    let t: InnerTransfer;
    try {
      t = await api.post<InnerTransfer>('/inner-transfers', { to_id: payee.id, amount, remark: remark.trim(), request_id: requestId, password });
    } catch (err) {
      if (isCode(err, CODE.requestConflict)) {
        setRequestId(newRequestId());
        throw new Error(T.conflict, { cause: err });
      }
      if (isCode(err, CODE.overLimit)) {
        setErrors({ amount: errorMessage(err) });
        return;
      }
      throw err;
    }
    if (t.replayed) toast.info(T.replayed);
    else toast.success(T.done(formatMoney(t.amount)));
    invalidate('/inner-transfers', '/inner-transfer', '/balance-records', '/overview', '/account', '/deposit', '/group');
    void refresh();
    onClose();
    onDone(t.transfer_no);
  };

  return (
    <SensitiveDialog open onClose={onClose} title={T.step1} confirmText={T.submit} width={520} validate={validate} onSubmit={submit}>
      <FormField label={T.payeeAccount} required error={errors.account}>
        {payee ? (
          <div className="mc-payee">
            <Descriptions
              items={[
                { label: T.payeeId, value: payee.id, mono: true },
                { label: T.payeeName, value: payee.name || T.noName },
                { label: T.payeeAcc, value: payee.account || '-', mono: true },
              ]}
            />
            <Button
              size="sm"
              variant="text"
              onClick={() => {
                setPayee(null);
                setErrors({});
              }}
            >
              {T.change}
            </Button>
          </div>
        ) : (
          <div className="gp-inline">
            <Input
              name="payee"
              autoComplete="off"
              spellCheck={false}
              maxLength={64}
              placeholder={T.payeePlaceholder}
              value={account}
              onValueChange={setAccount}
              onKeyDown={(e) => {
                if (e.key === 'Enter') {
                  e.preventDefault();
                  void lookup();
                }
              }}
              wrapStyle={{ flex: 1, minWidth: 0 }}
              data-autofocus
            />
            <Button icon="search" loading={looking} onClick={() => void lookup()}>
              {T.lookup}
            </Button>
          </div>
        )}
      </FormField>
      {payee && <Alert tone="info">{T.payeeFound}</Alert>}
      <FormField label={T.amount} required error={errors.amount} help={`${T.balance} ${formatMoney(cfg.balance)}${cfg.day_left != null ? ` · ${T.dayLeft} ${formatMoney(cfg.day_left)}` : ''}`}>
        <Input name="amount" inputMode="decimal" autoComplete="off" prefix="¥" value={amount} onValueChange={(v) => setAmount(cleanAmount(v))} />
      </FormField>
      {isAmount(amount) && (
        <div className="mc-mini-stats" aria-live="polite">
          <div className="mc-mini-stat">
            <span>{T.feeCalc}</span>
            <span>{formatMoney(fee)}</span>
          </div>
          <div className="mc-mini-stat">
            <span>{T.cost}</span>
            <span className={insufficient ? 'mc-tone-danger' : undefined}>{formatMoney(cost)}</span>
          </div>
        </div>
      )}
      {insufficient && <Alert tone="warning">{T.insufficient}</Alert>}
      <FormField label={T.remark}>
        <Textarea name="remark" rows={2} maxLength={100} placeholder={T.remarkPlaceholder} value={remark} onValueChange={setRemark} />
      </FormField>
      <Alert tone="warning">{T.warn}</Alert>
    </SensitiveDialog>
  );
}

/** 元字符串 → 分（BigInt），不经过浮点。 */
function cents(v: string): bigint {
  const m = /^(\d+)(?:\.(\d{0,2}))?/.exec(v.trim());
  return m ? BigInt(m[1]) * 100n + BigInt((m[2] ?? '').padEnd(2, '0')) : 0n;
}
const yuan = (c: bigint) => `${c / 100n}.${String(c % 100n).padStart(2, '0')}`;
const addCents = (a: string, b: string) => yuan(cents(a) + cents(b));

/** 手续费 = 金额 × 费率%，四舍五入到分（仅用于提示，实际以后端为准）。 */
function estimateFee(amount: string, rateBP: string): string {
  // rate_bp 是百分比字符串（两位小数），金额 × 费率% = 分 × (rate×100) / 10000
  const a = cents(amount);
  const r = cents(rateBP);
  return yuan((a * r + 5000n) / 10000n);
}
