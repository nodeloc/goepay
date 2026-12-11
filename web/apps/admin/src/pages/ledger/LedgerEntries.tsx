import { Card, DateRangePicker, FilterBar, FormField, Input, Pagination, Select, Table, TableTools, TextLink, formatCount, formatMoney, formatTime, useList, usePageMeta, type Column } from '@goepay/ui';
import { ExportButton, MerchantLink, RefreshButton } from '../../components/Bits';
import { enumOptions } from '../../lib/options';
import { listExtra, useDict } from '../../lib/query';
import { JOURNAL_BIZ, bizLink, type LedgerEntry } from './types';

/** 财务 / 总账：记账凭证列表（GET /ledger/entries）。 */
const T = {
  title: '记账凭证',
  range: '业务日',
  rangeNote: '未选时默认最近 7 天；按业务单号查询时不限日期',
  biz: '业务类型',
  bizNo: '业务单号',
  merchant: '商户号',
  account: '科目代码',
  accountPh: '如 INC:ORDER_FEE',
  total: (n: string) => `共 ${n} 张凭证`,
  shown: (from: string, to: string) => `业务日 ${from} 至 ${to}`,
  reversal: '冲销',
  cols: {
    no: '凭证号',
    day: '业务日',
    biz: '业务类型',
    bizNo: '业务单号',
    merchant: '商户',
    amount: '金额',
    memo: '摘要',
    time: '记账时间',
  },
};

const FILTERS = { from: '', to: '', biz_type: '', biz_no: '', merchant_id: '', account: '' };

export default function LedgerEntries() {
  usePageMeta({ title: T.title });
  const list = useList<LedgerEntry, typeof FILTERS>('/ledger/entries', { filters: FILTERS });
  const dict = useDict();
  const d = list.draft;
  const extra = listExtra<{ from: string; to: string }>(list);
  const bizOptions = [...enumOptions(dict, 'balance_biz'), ...JOURNAL_BIZ];

  const columns: Column<LedgerEntry>[] = [
    {
      key: 'no',
      title: T.cols.no,
      render: (r) => (
        <TextLink to={`/ledger/entries/${r.entry_no}`} mono>
          {r.entry_no}
        </TextLink>
      ),
    },
    { key: 'day', title: T.cols.day, render: (r) => <span className="pa-num">{r.day}</span> },
    { key: 'biz', title: T.cols.biz, render: (r) => (r.reversal_of ? `${r.biz_name}（${T.reversal}）` : r.biz_name) },
    {
      key: 'biz_no',
      title: T.cols.bizNo,
      render: (r) => {
        const to = bizLink(r.biz_type, r.biz_no);
        if (!r.biz_no) return '-';
        return to ? (
          <TextLink to={to} mono>
            {r.biz_no}
          </TextLink>
        ) : (
          <span className="pa-mono">{r.biz_no}</span>
        );
      },
    },
    { key: 'm', title: T.cols.merchant, render: (r) => <MerchantLink id={r.merchant_id} /> },
    { key: 'amount', title: T.cols.amount, align: 'right', render: (r) => <span className="pa-money">{formatMoney(r.amount)}</span> },
    { key: 'memo', title: T.cols.memo, wrap: true, render: (r) => r.memo || '-' },
    { key: 'ct', title: T.cols.time, render: (r) => <span className="pa-num">{formatTime(r.created_at)}</span> },
  ];

  return (
    <>
      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching && !list.loading}>
        <FormField layout="inline" label={T.range} help={d.from || d.to ? undefined : T.rangeNote}>
          <DateRangePicker
            value={{ from: d.from, to: d.to }}
            onChange={(r) => {
              list.setDraft('from', r.from);
              list.setDraft('to', r.to);
            }}
          />
        </FormField>
        <FormField layout="inline" label={T.biz}>
          <Select value={d.biz_type} options={bizOptions} onChange={(v) => list.setDraft('biz_type', v)} />
        </FormField>
        <FormField layout="inline" label={T.bizNo}>
          <Input value={d.biz_no} maxLength={64} placeholder={T.bizNo} onValueChange={(v) => list.setDraft('biz_no', v.trim())} />
        </FormField>
        <FormField layout="inline" label={T.merchant}>
          <Input value={d.merchant_id} inputMode="numeric" placeholder={T.merchant} onValueChange={(v) => list.setDraft('merchant_id', v.replace(/\D/g, ''))} />
        </FormField>
        <FormField layout="inline" label={T.account}>
          <Input value={d.account} maxLength={64} placeholder={T.accountPh} onValueChange={(v) => list.setDraft('account', v.trim().toUpperCase())} />
        </FormField>
      </FilterBar>
      <Card>
        <TableTools extra={<RefreshButton onClick={list.refetch} busy={list.fetching} />}>
          <ExportButton path="/ledger/entries/export" params={{ ...list.filters }} />
          {extra.from && !list.filters.biz_no && <span className="ad-tools-note">{T.shown(extra.from, extra.to ?? '')}</span>}
        </TableTools>
        <Table columns={columns} rowKey="id" caption={T.total(formatCount(list.total))} {...list.tableProps} />
        <Pagination {...list.pagerProps} />
      </Card>
    </>
  );
}
