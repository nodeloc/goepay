import {
  Alert,
  Button,
  Can,
  Card,
  DateRangePicker,
  Dropdown,
  FilterBar,
  FormField,
  Input,
  Money,
  Pagination,
  RowActions,
  Select,
  StatCard,
  StatGrid,
  StatusBadge,
  Table,
  TableTools,
  Tabs,
  TextLink,
  TwoLine,
  confirm,
  errorMessage,
  formatCount,
  formatMoney,
  formatRate,
  formatTime,
  maskAccount,
  maskName,
  statusOptions,
  toast,
  useApi,
  useList,
  useSession,
  type Column,
  type RowKey,
} from '@goepay/ui';
import { useState } from 'react';
import { useNavigate, useSearchParams } from 'react-router';
import { ExportButton, MerchantLink, RefreshButton } from '../../components/Bits';
import { formDialog } from '../../components/FormDialog';
import { P } from '../../lib/perms';
import { useGet, useInvalidate } from '../../lib/query';
import type { MoneySummary, PagedExtra, Settlement, SettleBatch, SettingsData, SettlementDetail } from '../../lib/types';
import { CountSegmented, ST, completeDialog, monthStart, payDialog, rejectDialog, useTransferChannels } from './shared';

const T = {
  tabs: '结算视图',
  tabList: '结算单',
  tabBatch: '结算批次',
  kpiPending: '待结算(元)',
  kpiPendingFoot: (n: number) => `${formatCount(n)} 笔待处理`,
  kpiDoing: '处理中(元)',
  kpiDoingFoot: (n: number) => `${formatCount(n)} 笔等待上游打款结果`,
  kpiMonth: '本月已完成(元)',
  kpiMonthFoot: (n: number) => `${formatCount(n)} 笔 · 手续费 `,
  kpiRejected: '已驳回',
  kpiRejectedFoot: '驳回的结算金额已退回商户余额',
  rules: '结算规则',
  settleMode: (v: string) => ({ '0': '已关闭结算', '1': '每日自动结算', '2': '商户手动申请', '3': '每日自动结算 + 商户手动申请' })[v] ?? '-',
  rulesText: (mode: string, hour: string, min: string, rate: string, feeMin: string, feeMax: string) =>
    `${T.settleMode(mode)}；自动结算每日 ${hour.padStart(2, '0')}:00 执行，最低结算金额 ${formatMoney(min)}，手续费 ${formatRate(rate)}（单笔 ${formatMoney(feeMin)} ~ ${formatMoney(feeMax)}）。商户与商户组可单独覆盖费率。`,
  merchant: '商户号',
  merchantPh: '商户号',
  status: '结算状态',
  settleType: '收款方式',
  account: '收款账号',
  accountPh: '精确匹配',
  batchNo: '批次号',
  source: '生成方式',
  sourceOpts: [
    { value: '', label: '全部' },
    { value: '1', label: '自动结算' },
    { value: '0', label: '手动生成' },
  ],
  batched: '归批',
  batchedOpts: [
    { value: '', label: '全部' },
    { value: '1', label: '仅未归批' },
  ],
  time: '申请时间',
  create: '生成结算单',
  autoRun: '立即自动结算',
  moreOps: '更多操作',
  batchMake: '生成批次',
  batchComplete: (n: number) => `批量完成 (${n})`,
  exportList: '导出对账单',
  note: (n: number, amount: string, real: string) => (
    <>
      筛选结果 <b>{formatCount(n)}</b> 笔，结算 <b>{formatMoney(amount)}</b>，实际到账 <b>{formatMoney(real)}</b>
    </>
  ),
  segAll: '全部',
  segLabel: '状态',
  colNo: '结算单号',
  colMerchant: '商户',
  colSource: '生成方式',
  colSourceSub: '批次号',
  auto: '自动结算',
  manual: '手动生成',
  colAmount: '结算金额',
  colFee: '手续费',
  colReal: '实际到账',
  colAccount: '收款账户',
  colTime: '申请时间',
  colTimeSub: '完成时间',
  colStatus: '状态',
  colAct: '操作',
  view: '查看',
  more: '更多操作',
  empty: '没有符合条件的结算单',
  createTitle: '为商户生成结算单',
  createDesc: '后台生成不受结算开关、最低结算金额与商户状态限制，但商户须已填写结算账号且余额足够。生成时即从商户余额扣除结算金额。',
  createMerchant: '商户号',
  createAmount: '结算金额',
  createAmountHelp: '留空或填 0 表示结算该商户的全部余额',
  createOk: (id: number) => `已生成结算单 #${id}`,
  autoTitle: '立即执行一轮自动结算？',
  autoContent: '将跳过「自动结算时间」检查，立即为符合条件的商户生成结算单并扣除余额（每个商户每个业务日最多一张）。此操作会影响真实商户资金，请确认。',
  autoConfirm: '立即执行',
  autoDone: (r: AutoRun) => (r.ran ? `已执行：生成 ${r.created} 张，合计 ${formatMoney(r.amount)}${r.failed ? `，失败 ${r.failed} 个商户` : ''}` : `未执行：${r.reason || '条件不满足'}`),
  batchTitle: '生成结算批次',
  batchDesc: '把「待结算且尚未归批」的结算单按 ID 升序归入一个新批次，导出后可线下统一打款。',
  batchLimit: '最多归入笔数',
  batchLimitHelp: '留空表示不限',
  batchOk: (b: SettleBatch) => `已生成批次 ${b.batch_no}（${b.count} 笔，${formatMoney(b.total_amount)}）`,
  bulkTitle: (n: number) => `批量标记 ${n} 张结算单为已完成？`,
  bulkContent: '仅对「待结算」的结算单生效，表示已在线下打款；不会经代付通道打款。',
  bulkDone: (ok: number, fail: number) => `已完成 ${ok} 张${fail ? `，${fail} 张失败` : ''}`,
  colBatch: '批次号',
  colCount: '笔数',
  colTotal: '总金额',
  colCreated: '生成时间',
  batchEmpty: '暂无结算批次',
  batchExport: '导出明细',
  batchDoneAll: '全部完成',
  batchDoneTitle: (no: string) => `把批次 ${no} 内仍待结算的结算单全部标记为已完成？`,
  batchDoneContent: '表示该批次已在线下统一打款完成，操作不可撤销。',
  batchDoneOk: (n: number) => `已完成 ${n} 张结算单`,
};

interface AutoRun {
  ran: boolean;
  reason: string;
  created: number;
  amount: string;
  failed: number;
}

type ListData = PagedExtra<Settlement, { summary?: MoneySummary; status_counts?: number[] }>;

const SEGMENTS = [
  { value: '', label: T.segAll },
  { value: '0', label: '待结算', index: 0 },
  { value: '2', label: '处理中', index: 2 },
  { value: '1', label: '已完成', index: 1 },
  { value: '3', label: '已驳回', index: 3 },
];

export default function Settlements() {
  const [sp, setSp] = useSearchParams();
  const tab = sp.get('view') === 'batches' ? 'batches' : 'list';
  const setTab = (v: string) =>
    setSp((prev) => {
      const out = new URLSearchParams();
      if (v === 'batches') out.set('view', 'batches');
      else prev.forEach((val, k) => k !== 'view' && !k.startsWith('b_') && out.set(k, val));
      return out;
    });
  return (
    <>
      <Kpis />
      <Rules />
      <Tabs
        aria-label={T.tabs}
        value={tab}
        onChange={setTab}
        items={[
          { key: 'list', label: T.tabList },
          { key: 'batches', label: T.tabBatch },
        ]}
      />
      {tab === 'list' ? <SettlementList /> : <BatchList />}
    </>
  );
}

// ---------- KPI ----------

function useSummary(params: Record<string, string | number>) {
  return useGet<ListData>('/settlements', { ...params, page_size: 1 }, { staleTime: 30_000 });
}

function Kpis() {
  const pending = useSummary({ status: 0 });
  const doing = useSummary({ status: 2 });
  const month = useSummary({ status: 1, from: monthStart() });
  const counts = pending.data?.status_counts;
  return (
    <StatGrid minWidth={160}>
      <StatCard
        label={T.kpiPending}
        icon="wallet"
        tone="warning"
        loading={pending.isPending}
        value={formatMoney(pending.data?.summary?.amount ?? '0')}
        foot={T.kpiPendingFoot(pending.data?.summary?.count ?? 0)}
      />
      <StatCard label={T.kpiDoing} loading={doing.isPending} value={formatMoney(doing.data?.summary?.amount ?? '0')} foot={T.kpiDoingFoot(doing.data?.summary?.count ?? 0)} />
      <StatCard
        label={T.kpiMonth}
        loading={month.isPending}
        value={formatMoney(month.data?.summary?.amount ?? '0')}
        foot={
          <>
            {T.kpiMonthFoot(month.data?.summary?.count ?? 0)}
            <b>{formatMoney(month.data?.summary?.fee ?? '0')}</b>
          </>
        }
      />
      <StatCard label={T.kpiRejected} tone="danger" loading={pending.isPending} value={formatCount(counts?.[3] ?? 0)} foot={T.kpiRejectedFoot} />
    </StatGrid>
  );
}

/** 结算规则提示：来自系统设置的「结算」分组（需要 system.config 权限，没有则不显示）。 */
function Rules() {
  const { can } = useSession();
  const q = useGet<SettingsData>('/settings', undefined, { enabled: can(P.systemConfig), staleTime: 5 * 60_000 });
  const items = q.data?.groups.find((g) => g.name === '结算')?.items;
  if (!items) return null;
  const v = (k: string) => items.find((i) => i.key === k)?.value ?? '';
  return (
    <Alert tone="info" title={T.rules}>
      {T.rulesText(v('settle_open'), v('settle_auto_hour'), v('settle_min_amount'), v('settle_rate_bp'), v('settle_fee_min'), v('settle_fee_max'))}
    </Alert>
  );
}

/** 生成批次：弹窗确认 → 成功后跳到批次详情。 */
function useMakeBatch() {
  const api = useApi();
  const navigate = useNavigate();
  const invalidate = useInvalidate();
  return async () => {
    const b = await formDialog({
      title: T.batchTitle,
      description: T.batchDesc,
      submitText: T.batchMake,
      fields: [{ name: 'limit', label: T.batchLimit, type: 'number', help: T.batchLimitHelp }],
      onSubmit: (v) => api.post<SettleBatch>('/settle-batches', v.limit ? { limit: Number(v.limit) } : {}),
    });
    if (b) {
      toast.success(T.batchOk(b));
      invalidate('/settlements', '/settle-batches');
      navigate(`/settle-batches/${b.batch_no}`);
    }
  };
}

// ---------- 结算单 ----------

function SettlementList() {
  const api = useApi();
  const navigate = useNavigate();
  const invalidate = useInvalidate();
  const { can } = useSession();
  const canOp = can(P.settleOperate);
  const channels = useTransferChannels(canOp);
  const list = useList<Settlement>('/settlements', {
    filters: { merchant_id: '', status: '', settle_type: '', account: '', batch_no: '', auto: '', unbatched: '', from: '', to: '' },
  });
  const data = list.query.data as ListData | undefined;
  const [selected, setSelected] = useState<RowKey[]>([]);
  const [bulkBusy, setBulkBusy] = useState(false);

  const refresh = () => invalidate('/settlements', '/settle-batches', '/badges', '/dashboard');
  const after = (msg: string | ((d: SettlementDetail) => string)) => (d: SettlementDetail | undefined) => {
    if (!d) return;
    toast.success(typeof msg === 'string' ? msg : msg(d));
    refresh();
  };

  const createOne = async () => {
    const r = await formDialog({
      title: T.createTitle,
      description: T.createDesc,
      submitText: T.create,
      fields: [
        { name: 'merchant_id', label: T.createMerchant, type: 'number', required: true },
        { name: 'amount', label: T.createAmount, type: 'money', help: T.createAmountHelp },
      ],
      onSubmit: (v) => api.post<SettlementDetail>('/settlements', { merchant_id: Number(v.merchant_id), ...(v.amount ? { amount: v.amount } : {}) }),
    });
    if (r) {
      toast.success(T.createOk(r.settlement.id));
      refresh();
      navigate(`/settlements/${r.settlement.id}`);
    }
  };

  const autoRun = async () => {
    if (!(await confirm({ title: T.autoTitle, content: T.autoContent, confirmText: T.autoConfirm, tone: 'danger' }))) return;
    try {
      const r = await api.post<AutoRun>('/settlements/auto-run');
      (r.ran ? toast.success : toast.warning)(T.autoDone(r), 6000);
      refresh();
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const makeBatch = useMakeBatch();

  const pendingSelected = list.items.filter((r) => selected.includes(r.id) && r.status === 0);
  const bulkComplete = async () => {
    const ids = pendingSelected.map((r) => r.id);
    if (!ids.length || !(await confirm({ title: T.bulkTitle(ids.length), content: T.bulkContent, confirmText: ST.complete }))) return;
    setBulkBusy(true);
    let ok = 0;
    let fail = 0;
    let lastErr: unknown = null;
    for (const id of ids) {
      try {
        await api.post(`/settlements/${id}/complete`, { result: '后台批量标记完成' });
        ok++;
      } catch (err) {
        fail++;
        lastErr = err;
      }
    }
    setBulkBusy(false);
    setSelected([]);
    if (ok) toast.success(T.bulkDone(ok, fail));
    if (lastErr) toast.error(errorMessage(lastErr));
    refresh();
  };

  const columns: Column<Settlement>[] = [
    { key: 'id', title: T.colNo, render: (r) => <TextLink to={`/settlements/${r.id}`} mono>{`#${r.id}`}</TextLink> },
    { key: 'merchant', title: T.colMerchant, render: (r) => <MerchantLink id={r.merchant_id} name={r.merchant_name} /> },
    {
      key: 'auto',
      title: T.colSource,
      subTitle: T.colSourceSub,
      render: (r) => (
        <TwoLine
          top={r.auto ? T.auto : T.manual}
          bottom={r.batch_no ? <TextLink to={`/settle-batches/${r.batch_no}`} mono>{r.batch_no}</TextLink> : '-'}
        />
      ),
    },
    { key: 'amount', title: T.colAmount, align: 'right', render: (r) => <span className="pa-num">{formatMoney(r.amount)}</span> },
    { key: 'fee', title: T.colFee, align: 'right', render: (r) => <span className="pa-num">{formatMoney(r.fee)}</span> },
    { key: 'real_amount', title: T.colReal, align: 'right', render: (r) => <Money value={r.real_amount} /> },
    {
      key: 'account',
      title: T.colAccount,
      render: (r) => <TwoLine top={`${r.settle_type_text ?? ''} ${maskAccount(r.account)}`} bottom={maskName(r.name)} />,
    },
    { key: 'created_at', title: T.colTime, subTitle: T.colTimeSub, render: (r) => <TwoLine top={formatTime(r.created_at)} bottom={formatTime(r.finished_at)} /> },
    {
      key: 'status',
      title: T.colStatus,
      render: (r) =>
        r.status === 0 && r.result ? (
          <TwoLine top={<StatusBadge kind="settlement" value={r.status} />} bottom={<span className="ad-danger-text" title={r.result}>{r.result.length > 14 ? `${r.result.slice(0, 14)}…` : r.result}</span>} />
        ) : (
          <StatusBadge kind="settlement" value={r.status} />
        ),
    },
    {
      key: 'act',
      title: T.colAct,
      render: (r) =>
        r.status === 0 && canOp ? (
          <span className="gp-row-actions">
            <Button size="sm" variant="primary" onClick={() => void payDialog(api, r, channels).then(after(ST.payOk))}>
              {r.result ? '重新打款' : ST.pay}
            </Button>
            <Button size="sm" onClick={() => void rejectDialog(api, r).then(after(ST.rejectOk))}>
              {ST.reject}
            </Button>
            <RowActions
              label={T.more}
              items={[
                { key: 'complete', label: ST.complete, icon: 'check', onSelect: () => void completeDialog(api, r).then(after(ST.completeOk)) },
                { key: 'view', label: T.view, icon: 'eye', to: `/settlements/${r.id}` },
              ]}
            />
          </span>
        ) : (
          <TextLink to={`/settlements/${r.id}`}>{T.view}</TextLink>
        ),
    },
  ];

  const { filters, draft, setDraft } = list;
  const range = { from: draft.from, to: draft.to };
  const exportParams = { ...filters };

  return (
    <>
      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching} actionsFullRow>
        <FormField layout="inline" label={T.merchant}>
          <Input value={draft.merchant_id} inputMode="numeric" placeholder={T.merchantPh} onValueChange={(v) => setDraft('merchant_id', v.replace(/\D/g, ''))} />
        </FormField>
        <FormField layout="inline" label={T.status}>
          <Select value={draft.status} options={statusOptions('settlement')} onChange={(v) => setDraft('status', v)} />
        </FormField>
        <FormField layout="inline" label={T.settleType}>
          <Select value={draft.settle_type} options={statusOptions('settleType')} onChange={(v) => setDraft('settle_type', v)} />
        </FormField>
        <FormField layout="inline" label={T.account}>
          <Input value={draft.account} placeholder={T.accountPh} onValueChange={(v) => setDraft('account', v)} />
        </FormField>
        <FormField layout="inline" label={T.batchNo}>
          <Input value={draft.batch_no} className="pa-mono" onValueChange={(v) => setDraft('batch_no', v.trim())} />
        </FormField>
        <FormField layout="inline" label={T.source}>
          <Select value={draft.auto} options={T.sourceOpts} onChange={(v) => setDraft('auto', v)} />
        </FormField>
        <FormField layout="inline" label={T.batched}>
          <Select value={draft.unbatched} options={T.batchedOpts} onChange={(v) => setDraft('unbatched', v)} />
        </FormField>
        <FormField layout="inline" label={T.time}>
          <DateRangePicker
            style={{ flex: 1 }}
            value={range}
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
          <Can perm={P.settleOperate}>
            <Button size="sm" variant="primary" icon="check" disabled={pendingSelected.length === 0} loading={bulkBusy} onClick={() => void bulkComplete()}>
              {T.batchComplete(pendingSelected.length)}
            </Button>
          </Can>
          <ExportButton path="/settlements/export" params={exportParams} label={T.exportList} />
          <Can perm={P.settleOperate}>
            <Button size="sm" icon="plus" onClick={() => void createOne()}>
              {T.create}
            </Button>
            <Dropdown
              aria-label={T.moreOps}
              items={[
                { key: 'batch', label: T.batchMake, icon: 'file', onSelect: () => void makeBatch() },
                { key: 'auto', label: T.autoRun, icon: 'bolt', onSelect: () => void autoRun() },
              ]}
              trigger={(p) => (
                <Button {...p} size="sm" iconRight="chevron-down">
                  {T.moreOps}
                </Button>
              )}
            />
          </Can>
          {data?.summary && <span className="ad-tools-note">{T.note(data.summary.count, data.summary.amount, data.summary.real_amount)}</span>}
        </TableTools>
        <Table
          columns={columns}
          rowKey="id"
          {...list.tableProps}
          empty={T.empty}
          caption={T.tabList}
          selection={canOp ? { selected, onChange: setSelected, disabled: (r) => r.status !== 0 } : undefined}
        />
        <Pagination {...list.pagerProps} />
      </Card>
    </>
  );
}

// ---------- 批次 ----------

function BatchList() {
  const api = useApi();
  const invalidate = useInvalidate();
  const list = useList<SettleBatch>('/settle-batches', { prefix: 'b_' });
  const makeBatch = useMakeBatch();

  const doneAll = async (b: SettleBatch) => {
    if (!(await confirm({ title: T.batchDoneTitle(b.batch_no), content: T.batchDoneContent, confirmText: T.batchDoneAll }))) return;
    try {
      const r = await api.post<{ completed: number }>(`/settle-batches/${b.batch_no}/complete`);
      toast.success(T.batchDoneOk(r.completed));
      invalidate('/settle-batches', '/settlements', '/badges', '/dashboard');
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const columns: Column<SettleBatch>[] = [
    { key: 'batch_no', title: T.colBatch, render: (r) => <TextLink to={`/settle-batches/${r.batch_no}`} mono>{r.batch_no}</TextLink> },
    { key: 'count', title: T.colCount, align: 'right', render: (r) => formatCount(r.count) },
    { key: 'total_amount', title: T.colTotal, align: 'right', render: (r) => <Money value={r.total_amount} /> },
    { key: 'status', title: T.colStatus, render: (r) => <StatusBadge kind="settleBatch" value={r.status} /> },
    { key: 'created_at', title: T.colCreated, render: (r) => formatTime(r.created_at) },
    {
      key: 'act',
      title: T.colAct,
      render: (r) => (
        <span className="gp-row-actions">
          <ExportButton path={`/settle-batches/${r.batch_no}/export`} label={T.batchExport} />
          {r.status === 0 && (
            <Can perm={P.settleOperate}>
              <Button size="sm" onClick={() => void doneAll(r)}>
                {T.batchDoneAll}
              </Button>
            </Can>
          )}
          <TextLink to={`/settle-batches/${r.batch_no}`}>{T.view}</TextLink>
        </span>
      ),
    },
  ];

  return (
    <Card>
      <TableTools extra={<RefreshButton onClick={list.refetch} busy={list.fetching} />}>
        <Can perm={P.settleOperate}>
          <Button size="sm" variant="primary" icon="plus" onClick={() => void makeBatch()}>
            {T.batchMake}
          </Button>
        </Can>
        <span className="ad-tools-note">{T.batchDesc}</span>
      </TableTools>
      <Table columns={columns} rowKey="batch_no" {...list.tableProps} empty={T.batchEmpty} caption={T.tabBatch} />
      <Pagination {...list.pagerProps} />
    </Card>
  );
}
