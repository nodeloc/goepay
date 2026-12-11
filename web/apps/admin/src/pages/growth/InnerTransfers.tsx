import { Card, CopyButton, DateRangePicker, Descriptions, Drawer, FilterBar, FormField, Input, Money, Pagination, Table, TableTools, TwoLine, formatCount, formatMoney, formatTime, moneyToNumber, useList, type Column } from '@goepay/ui';
import { useState } from 'react';
import { MerchantLink, RefreshButton } from '../../components/Bits';
import { Async } from '../../components/Layout';
import type { InnerTransfer } from '../../lib/ext-types';
import { digits } from '../../lib/ext';
import { listExtra, useGet } from '../../lib/query';

const T = {
  merchant: '商户号',
  merchantPh: '付款或收款商户',
  from: '付款方',
  to: '收款方',
  no: '转账单号',
  time: '转账时间',
  note: '站内转账由商户在商户中心发起，后台只读。收款方到账金额为「转账金额」，付款方实际支出 = 转账金额 + 手续费。未填单号时默认最近 30 天。',
  summary: (n: string, a: string, f: string) => (
    <>
      共 <b>{n}</b> 笔，转账 <b>{a}</b>，手续费 <b>{f}</b>
    </>
  ),
  colNo: '转账单号',
  colFrom: '付款方',
  colTo: '收款方',
  colAmount: '转账金额',
  colFee: '手续费',
  colRemark: '备注',
  colTime: '时间',
  colDate: '业务日',
  detail: '转账详情',
  ip: '付款方 IP',
  paid: '付款方支出',
  empty: '没有符合条件的站内转账',
};

const FILTERS = { merchant_id: '', from_id: '', to_id: '', transfer_no: '', from: '', to: '' };

export default function InnerTransfers() {
  const list = useList<InnerTransfer, typeof FILTERS>('/inner-transfers', { filters: FILTERS });
  const [open, setOpen] = useState<string | null>(null);
  const extra = listExtra<{ summary: { count: number; amount: string; fee: string } }>(list);
  const d = list.draft;

  const columns: Column<InnerTransfer>[] = [
    {
      key: 'no',
      title: T.colNo,
      render: (r) => (
        <button type="button" className="pa-link pa-mono ad-link-btn" onClick={() => setOpen(r.transfer_no)}>
          {r.transfer_no}
        </button>
      ),
    },
    { key: 'from', title: T.colFrom, render: (r) => <MerchantLink id={r.from_id} name={r.from_name} /> },
    { key: 'to', title: T.colTo, render: (r) => <MerchantLink id={r.to_id} name={r.to_name} /> },
    { key: 'amount', title: T.colAmount, align: 'right', render: (r) => <Money value={r.amount} /> },
    { key: 'fee', title: T.colFee, align: 'right', render: (r) => <span className="pa-num">{formatMoney(r.fee)}</span> },
    { key: 'remark', title: T.colRemark, render: (r) => <span className="ad-ellipsis" title={r.remark || undefined}>{r.remark || '-'}</span> },
    { key: 'time', title: T.colTime, subTitle: T.colDate, render: (r) => <TwoLine top={<span className="pa-num">{formatTime(r.created_at)}</span>} bottom={r.trade_date} /> },
  ];

  return (
    <>
      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching && !list.loading}>
        <FormField layout="inline" label={T.merchant}>
          <Input value={d.merchant_id} inputMode="numeric" placeholder={T.merchantPh} onValueChange={(v) => list.setDraft('merchant_id', digits(v))} />
        </FormField>
        <FormField layout="inline" label={T.from}>
          <Input value={d.from_id} inputMode="numeric" placeholder={T.merchant} onValueChange={(v) => list.setDraft('from_id', digits(v))} />
        </FormField>
        <FormField layout="inline" label={T.to}>
          <Input value={d.to_id} inputMode="numeric" placeholder={T.merchant} onValueChange={(v) => list.setDraft('to_id', digits(v))} />
        </FormField>
        <FormField layout="inline" label={T.no}>
          <Input value={d.transfer_no} maxLength={40} placeholder={T.no} onValueChange={(v) => list.setDraft('transfer_no', v.trim())} />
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
          {extra.summary ? <span className="ad-tools-note" style={{ marginLeft: 0 }}>{T.summary(formatCount(extra.summary.count), formatMoney(extra.summary.amount), formatMoney(extra.summary.fee))}</span> : null}
        </TableTools>
        <p className="ad-hint">{T.note}</p>
        <Table columns={columns} rowKey="transfer_no" empty={T.empty} caption={T.detail} {...list.tableProps} />
        <Pagination {...list.pagerProps} />
      </Card>
      <Drawer open={open !== null} onClose={() => setOpen(null)} title={T.detail}>
        {open && <TransferView no={open} />}
      </Drawer>
    </>
  );
}

function TransferView({ no }: { no: string }) {
  const q = useGet<InnerTransfer>(`/inner-transfers/${encodeURIComponent(no)}`);
  return (
    <Async query={q}>
      {(t) => (
        <Descriptions
          items={[
            {
              label: T.no,
              value: (
                <span className="gp-copy">
                  <span className="pa-mono">{t.transfer_no}</span>
                  <CopyButton text={t.transfer_no} />
                </span>
              ),
            },
            { label: T.colFrom, value: <MerchantLink id={t.from_id} name={t.from_name} /> },
            { label: T.colTo, value: <MerchantLink id={t.to_id} name={t.to_name} /> },
            { label: T.colAmount, value: <Money value={t.amount} /> },
            { label: T.colFee, value: formatMoney(t.fee) },
            { label: T.paid, value: formatMoney((Math.round(moneyToNumber(t.amount) * 100) + Math.round(moneyToNumber(t.fee) * 100)) / 100) },
            { label: T.colRemark, value: t.remark || '-' },
            { label: T.ip, value: t.client_ip || '-', mono: true },
            { label: T.colDate, value: t.trade_date },
            { label: T.colTime, value: formatTime(t.created_at) },
          ]}
        />
      )}
    </Async>
  );
}
