import { Alert, Button, Can, Card, Descriptions, Pagination, Table, TableTools, Tag, TextLink, confirm, errorMessage, formatCount, formatMoney, formatTime, toast, useApi, useList, usePageMeta, type Column } from '@goepay/ui';
import { useState } from 'react';
import { MerchantLink, RefreshButton } from '../../components/Bits';
import { formDialog } from '../../components/FormDialog';
import { P } from '../../lib/perms';
import { listExtra, useInvalidate } from '../../lib/query';
import { PROBLEM_KINDS, type LedgerCheck, type LedgerProblem, type LedgerRollup } from './types';

/** 财务 / 总账：账本对账记录、手动对账、重新日结（GET/POST /ledger/checks、POST /ledger/rollup）。 */
const T = {
  title: '账本对账',
  run: '立即对账',
  runTitle: '立即对账？',
  runBody: '检查全局借贷、上次对账之后的凭证、各商户可用余额 / 保证金 / 冻结款与在途款项、余额流水衔接与日结。数据量大时可能需要几十秒。',
  runOk: '对账通过',
  runBad: (n: number) => `对账发现 ${n} 处问题`,
  rollup: '重新日结',
  rollupTitle: '重新日结',
  rollupNote: '按分录重算这些业务日的科目发生额。只能选择已经结束的业务日，并且必须与已日结的日期连续（从已日结到的那天或更早开始）。',
  from: '开始日期',
  to: '结束日期',
  datePh: 'YYYY-MM-DD',
  dateBad: '日期格式为 YYYY-MM-DD',
  rollupOk: (days: number) => `已重新日结 ${days} 天`,
  latest: '最近一次对账',
  none: '还没有对账记录。对账任务（ledger_verify）每天执行一次，也可以立即对账。',
  ok: '通过',
  bad: '不通过',
  trigger: (t: string, op: string) => (t === 'admin' ? `后台手动（${op || '-'}）` : '定时任务'),
  fields: {
    time: '对账时间',
    trigger: '触发方式',
    debit: '全部借方合计',
    credit: '全部贷方合计',
    entries: '本次检查的新凭证',
    merchants: '商户数',
    lastEntry: '检查到的凭证',
    duration: '耗时',
  },
  problems: '发现的问题',
  noProblems: '没有发现问题',
  pCols: { kind: '种类', merchant: '商户', account: '科目', entry: '凭证', msg: '说明' },
  history: '对账记录',
  rollups: '最近日结',
  rCols: { day: '业务日', entries: '凭证数', debit: '借方发生额', credit: '贷方发生额', at: '日结时间' },
  noRollups: '尚未日结',
  hCols: { time: '对账时间', result: '结果', trigger: '触发方式', problems: '问题数', entries: '新凭证', duration: '耗时' },
  total: (n: string) => `共 ${n} 次对账`,
};

const DATE_RE = /^\d{4}-\d{2}-\d{2}$/;

function ResultTag({ c }: { c: LedgerCheck }) {
  return <Tag tone={c.ok ? 'success' : 'danger'}>{c.ok ? T.ok : T.bad}</Tag>;
}

function ProblemTable({ items }: { items: LedgerProblem[] }) {
  const cols: Column<LedgerProblem>[] = [
    {
      key: 'kind',
      title: T.pCols.kind,
      render: (p) => {
        const k = PROBLEM_KINDS[p.kind] ?? { label: p.kind, tone: 'neutral' as const };
        return <Tag tone={k.tone}>{k.label}</Tag>;
      },
    },
    { key: 'm', title: T.pCols.merchant, render: (p) => (p.merchant_id ? <MerchantLink id={p.merchant_id} /> : '-') },
    {
      key: 'acct',
      title: T.pCols.account,
      render: (p) =>
        p.account ? (
          <TextLink to={`/ledger/entries?account=${encodeURIComponent(p.account)}`} mono>
            {p.account}
          </TextLink>
        ) : (
          '-'
        ),
    },
    { key: 'entry', title: T.pCols.entry, render: (p) => (p.entry_id ? <TextLink to={`/ledger/entries/${p.entry_id}`} mono>{`#${p.entry_id}`}</TextLink> : '-') },
    { key: 'msg', title: T.pCols.msg, wrap: true, render: (p) => p.msg },
  ];
  return <Table columns={cols} rows={items} rowKey={(p) => `${p.kind}-${p.merchant_id ?? 0}-${p.account ?? ''}-${p.entry_id ?? 0}-${p.msg}`} empty={T.noProblems} caption={T.problems} />;
}

export default function LedgerChecks() {
  usePageMeta({ title: T.title });
  const api = useApi();
  const invalidate = useInvalidate();
  const list = useList<LedgerCheck>('/ledger/checks', { pageSize: 10 });
  const rollups = listExtra<{ rollups: LedgerRollup[] }>(list).rollups;
  const [running, setRunning] = useState(false);
  const latest = list.page === 1 ? list.items[0] : undefined;

  const run = async () => {
    if (!(await confirm({ title: T.runTitle, content: T.runBody, confirmText: T.run }))) return;
    setRunning(true);
    try {
      const c = await api.post<LedgerCheck>('/ledger/checks');
      const n = c.problems?.filter((p) => p.kind !== 'warn').length ?? 0;
      (c.ok ? toast.success : toast.error)(c.ok ? T.runOk : T.runBad(n));
      list.setPage(1);
      invalidate('/ledger/checks');
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setRunning(false);
    }
  };

  const rollup = async () => {
    const valid = (v: unknown) => (DATE_RE.test(String(v)) ? undefined : T.dateBad);
    const r = await formDialog({
      title: T.rollupTitle,
      description: <Alert tone="info">{T.rollupNote}</Alert>,
      submitText: T.rollup,
      fields: [
        { name: 'from', label: T.from, required: true, placeholder: T.datePh, maxLength: 10, validate: valid },
        { name: 'to', label: T.to, required: true, placeholder: T.datePh, maxLength: 10, validate: valid },
      ],
      onSubmit: (v) => api.post<{ days: number }>('/ledger/rollup', { from: v.from, to: v.to }),
    });
    if (r) {
      toast.success(T.rollupOk(r.days));
      invalidate('/ledger');
    }
  };

  const hCols: Column<LedgerCheck>[] = [
    { key: 'time', title: T.hCols.time, render: (c) => <span className="pa-num">{formatTime(c.created_at)}</span> },
    { key: 'result', title: T.hCols.result, render: (c) => <ResultTag c={c} /> },
    { key: 'trigger', title: T.hCols.trigger, render: (c) => T.trigger(c.trigger, c.operator) },
    { key: 'problems', title: T.hCols.problems, align: 'right', render: (c) => formatCount(c.problems?.length ?? 0) },
    { key: 'entries', title: T.hCols.entries, align: 'right', render: (c) => formatCount(c.entries) },
    { key: 'duration', title: T.hCols.duration, align: 'right', render: (c) => `${formatCount(c.duration_ms)} ms` },
  ];
  const rCols: Column<LedgerRollup>[] = [
    { key: 'day', title: T.rCols.day, render: (r) => <span className="pa-num">{r.day}</span> },
    { key: 'entries', title: T.rCols.entries, align: 'right', render: (r) => formatCount(r.entries) },
    { key: 'debit', title: T.rCols.debit, align: 'right', render: (r) => <span className="pa-num">{formatMoney(r.debit)}</span> },
    { key: 'credit', title: T.rCols.credit, align: 'right', render: (r) => <span className="pa-num">{formatMoney(r.credit)}</span> },
    { key: 'at', title: T.rCols.at, render: (r) => <span className="pa-num">{formatTime(r.rolled_at)}</span> },
  ];

  return (
    <>
      <Card
        title={T.latest}
        tools={
          <Can perm={P.systemConfig}>
            <Button icon="refresh" variant="primary" loading={running} onClick={() => void run()}>
              {T.run}
            </Button>
            <Button icon="calendar" onClick={() => void rollup()}>
              {T.rollup}
            </Button>
          </Can>
        }
      >
        {!list.loading && !latest && list.page === 1 ? (
          <Alert tone="info">{T.none}</Alert>
        ) : latest ? (
          <>
            <Descriptions
              columns={2}
              items={[
                { label: T.fields.time, value: formatTime(latest.created_at) },
                { label: T.fields.trigger, value: <>{T.trigger(latest.trigger, latest.operator)} <ResultTag c={latest} /></> },
                { label: T.fields.debit, value: <span className="pa-num">{formatMoney(latest.total_debit)}</span> },
                { label: T.fields.credit, value: <span className="pa-num">{formatMoney(latest.total_credit)}</span> },
                { label: T.fields.entries, value: formatCount(latest.entries) },
                { label: T.fields.merchants, value: formatCount(latest.merchants) },
                { label: T.fields.lastEntry, value: latest.last_entry_id ? <TextLink to={`/ledger/entries/${latest.last_entry_id}`} mono>{`#${latest.last_entry_id}`}</TextLink> : '-' },
                { label: T.fields.duration, value: `${formatCount(latest.duration_ms)} ms` },
              ]}
            />
            <ProblemTable items={latest.problems ?? []} />
          </>
        ) : null}
      </Card>
      <Card title={T.rollups}>
        <Table columns={rCols} rows={rollups ?? (list.loading ? undefined : [])} rowKey="day" loading={list.loading} empty={T.noRollups} caption={T.rollups} />
      </Card>
      <Card title={T.history}>
        <TableTools extra={<RefreshButton onClick={list.refetch} busy={list.fetching} />} />
        <Table columns={hCols} rowKey="id" caption={T.total(formatCount(list.total))} {...list.tableProps} />
        <Pagination {...list.pagerProps} />
      </Card>
    </>
  );
}
