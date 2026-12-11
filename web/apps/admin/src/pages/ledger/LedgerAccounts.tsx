import { Alert, Card, DateRangePicker, FilterBar, FormField, Input, Table, TableTools, Tag, TextLink, formatMoney, usePageMeta, type Column } from '@goepay/ui';
import { useState } from 'react';
import { useSearchParams } from 'react-router';
import { ExportButton, MerchantLink, RefreshButton } from '../../components/Bits';
import { useGet } from '../../lib/query';
import type { TrialBalance, TrialRow } from './types';

/** 财务 / 总账：科目余额表（GET /ledger/accounts）。 */
const T = {
  title: '科目余额表',
  merchant: '商户号',
  range: '业务日',
  rangeNote: '未选时默认本月 1 日至今天',
  balanced: '借贷平衡',
  unbalanced: '借贷不平衡',
  unbalancedNote: '期初、本期或期末的借贷合计不相等，请到「账本对账」立即对账并排查。',
  note: '负债、收入、权益类科目的正常余额在贷方，资产、费用类在借方。不指定商户时，各商户的明细科目按种类汇总成一行；余额按科目逐个计算后再汇总，欠款商户不会与其它商户相互抵消。',
  rolled: (d: string) => `已日结到 ${d}，之后的日子直接汇总分录`,
  notRolled: '尚未日结，余额直接汇总分录',
  total: '合计',
  caption: (from: string, to: string) => `${from} 至 ${to}`,
  cols: {
    code: '科目代码',
    name: '科目名称',
    type: '类型',
    accounts: '科目数',
    openDr: '期初借方',
    openCr: '期初贷方',
    periodDr: '本期借方',
    periodCr: '本期贷方',
    closeDr: '期末借方',
    closeCr: '期末贷方',
  },
};

const KEYS = ['from', 'to', 'merchant_id'] as const;
type Params = Record<(typeof KEYS)[number], string>;

function money(v: string) {
  return v === '0.00' ? <span className="ad-muted">-</span> : <span className="pa-num">{formatMoney(v)}</span>;
}

export default function LedgerAccounts() {
  usePageMeta({ title: T.title });
  const [sp, setSp] = useSearchParams();
  const applied = Object.fromEntries(KEYS.map((k) => [k, sp.get(k) ?? ''])) as Params;
  const [draft, setDraft] = useState<Params>(applied);
  const params = Object.fromEntries(Object.entries(applied).filter(([, v]) => v !== ''));
  const q = useGet<TrialBalance>('/ledger/accounts', params);
  const data = q.data;

  const submit = () => setSp(Object.fromEntries(Object.entries(draft).filter(([, v]) => v !== '')));
  const reset = () => {
    setDraft({ from: '', to: '', merchant_id: '' });
    setSp({});
  };

  const cols: Column<TrialRow>[] = [
    {
      key: 'code',
      title: T.cols.code,
      render: (r) =>
        !r.code ? (
          <b>{T.total}</b>
        ) : r.code.includes('*') ? (
          <span className="pa-mono">{r.code}</span>
        ) : (
          <TextLink to={`/ledger/entries?account=${encodeURIComponent(r.code)}&from=${data?.from ?? ''}&to=${data?.to ?? ''}`} mono>
            {r.code}
          </TextLink>
        ),
    },
    { key: 'name', title: T.cols.name, render: (r) => (r.code ? r.name : '') },
    { key: 'type', title: T.cols.type, render: (r) => (r.code ? <Tag plain>{r.type_name}</Tag> : '') },
    { key: 'accounts', title: T.cols.accounts, align: 'right', render: (r) => <span className="pa-num">{r.accounts}</span> },
    { key: 'od', title: T.cols.openDr, align: 'right', render: (r) => money(r.open_debit) },
    { key: 'oc', title: T.cols.openCr, align: 'right', render: (r) => money(r.open_credit) },
    { key: 'pd', title: T.cols.periodDr, align: 'right', render: (r) => money(r.period_debit) },
    { key: 'pc', title: T.cols.periodCr, align: 'right', render: (r) => money(r.period_credit) },
    { key: 'cd', title: T.cols.closeDr, align: 'right', render: (r) => money(r.close_debit) },
    { key: 'cc', title: T.cols.closeCr, align: 'right', render: (r) => money(r.close_credit) },
  ];
  const rows = data ? (data.rows.length ? [...data.rows, data.total] : []) : undefined;

  return (
    <>
      <FilterBar onSubmit={submit} onReset={reset} loading={q.isFetching && !q.isPending}>
        <FormField layout="inline" label={T.range} help={draft.from || draft.to ? undefined : T.rangeNote}>
          <DateRangePicker value={{ from: draft.from, to: draft.to }} onChange={(r) => setDraft((d) => ({ ...d, from: r.from, to: r.to }))} />
        </FormField>
        <FormField layout="inline" label={T.merchant}>
          <Input value={draft.merchant_id} inputMode="numeric" placeholder={T.merchant} onValueChange={(v) => setDraft((d) => ({ ...d, merchant_id: v.replace(/\D/g, '') }))} />
        </FormField>
      </FilterBar>
      {data && !data.balanced && <Alert tone="danger" title={T.unbalanced}>{T.unbalancedNote}</Alert>}
      <Card>
        <TableTools extra={<RefreshButton onClick={() => void q.refetch()} busy={q.isFetching} />}>
          <ExportButton path="/ledger/accounts/export" params={params} />
          {data && (
            <>
              <Tag tone={data.balanced ? 'success' : 'danger'}>{data.balanced ? T.balanced : T.unbalanced}</Tag>
              {data.merchant_id > 0 && <MerchantLink id={data.merchant_id} />}
              <span className="ad-tools-note">{data.rolled_through ? T.rolled(data.rolled_through) : T.notRolled}</span>
            </>
          )}
        </TableTools>
        <Table
          columns={cols}
          rows={rows}
          rowKey={(r) => r.code || 'total'}
          loading={q.isPending}
          fetching={q.isFetching}
          error={q.isError ? q.error : null}
          onRetry={() => void q.refetch()}
          caption={data ? T.caption(data.from, data.to) : T.title}
        />
      </Card>
      <Alert tone="info">{T.note}</Alert>
    </>
  );
}
