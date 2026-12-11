import { Card, Descriptions, Money, Table, Tag, TextLink, formatMoney, formatTime, usePageMeta, type Column } from '@goepay/ui';
import { useParams } from 'react-router';
import { MerchantLink } from '../../components/Bits';
import { Async, DetailHead } from '../../components/Layout';
import { useGet } from '../../lib/query';
import { ACCOUNT_TYPES, bizLink, entriesOf, type LedgerEntryDetail, type LedgerLine } from './types';

const T = {
  title: '凭证详情',
  crumbs: ['财务', '记账凭证', '凭证详情'],
  back: '返回记账凭证',
  sub: (day: string, at: string) => `业务日 ${day} · 记账于 ${at}`,
  info: '凭证信息',
  no: '凭证号',
  day: '业务日',
  biz: '业务类型',
  bizNo: '业务单号',
  sameBiz: '同单号的全部凭证',
  merchant: '主要商户',
  amount: '金额',
  memo: '摘要',
  reversal: '冲销的凭证',
  created: '记账时间',
  lines: '分录',
  total: '合计',
  reversalTag: '冲销凭证',
  cols: { code: '科目代码', name: '科目名称', type: '类型', debit: '借方', credit: '贷方' },
};

const typeName = (t: number) => ACCOUNT_TYPES.find((x) => x.value === String(t))?.label ?? String(t);

export default function LedgerEntryDetailPage() {
  const { key = '' } = useParams();
  usePageMeta({ title: `${T.title} …${key.slice(-6)}`, crumbs: T.crumbs });
  const q = useGet<LedgerEntryDetail>(`/ledger/entries/${encodeURIComponent(key)}`);
  return <Async query={q}>{(d) => <View d={d} />}</Async>;
}

function View({ d }: { d: LedgerEntryDetail }) {
  const to = bizLink(d.biz_type, d.biz_no);
  type Row = LedgerLine | { id: 0; account_code: ''; account_name: ''; account_type: 0; debit: string; credit: string };
  const total: Row = { id: 0, account_code: '', account_name: '', account_type: 0, debit: d.amount, credit: d.amount };
  const rows: Row[] = [...d.lines, total];
  const cols: Column<Row>[] = [
    {
      key: 'code',
      title: T.cols.code,
      render: (r) =>
        r.account_code ? (
          <TextLink to={`/ledger/entries?account=${encodeURIComponent(r.account_code)}&from=${d.day}&to=${d.day}`} mono>
            {r.account_code}
          </TextLink>
        ) : (
          <b>{T.total}</b>
        ),
    },
    { key: 'name', title: T.cols.name, render: (r) => r.account_name },
    { key: 'type', title: T.cols.type, render: (r) => (r.account_type ? <Tag plain>{typeName(r.account_type)}</Tag> : '') },
    { key: 'debit', title: T.cols.debit, align: 'right', render: (r) => (r.debit === '0.00' ? '' : <span className="pa-num">{formatMoney(r.debit)}</span>) },
    { key: 'credit', title: T.cols.credit, align: 'right', render: (r) => (r.credit === '0.00' ? '' : <span className="pa-num">{formatMoney(r.credit)}</span>) },
  ];

  return (
    <>
      <DetailHead
        back="/ledger/entries"
        backLabel={T.back}
        title={d.entry_no}
        mono
        copyText={d.entry_no}
        tags={
          <>
            <Tag plain>{d.biz_name}</Tag>
            {d.reversal_of && <Tag tone="warning">{T.reversalTag}</Tag>}
          </>
        }
        sub={T.sub(d.day, formatTime(d.created_at))}
      />
      <Card title={T.info}>
        <Descriptions
          columns={2}
          items={[
            { label: T.no, value: d.entry_no, mono: true },
            { label: T.day, value: d.day },
            { label: T.biz, value: d.biz_name },
            {
              label: T.bizNo,
              value: d.biz_no ? (
                <>
                  {to ? (
                    <TextLink to={to} mono>
                      {d.biz_no}
                    </TextLink>
                  ) : (
                    <span className="pa-mono">{d.biz_no}</span>
                  )}{' '}
                  · <TextLink to={entriesOf(d.biz_no)}>{T.sameBiz}</TextLink>
                </>
              ) : (
                '-'
              ),
            },
            { label: T.merchant, value: <MerchantLink id={d.merchant_id} /> },
            { label: T.amount, value: <Money value={d.amount} /> },
            {
              label: T.reversal,
              value: d.reversal_of ? (
                <TextLink to={`/ledger/entries/${d.reversal_of}`} mono>{`#${d.reversal_of}`}</TextLink>
              ) : (
                '-'
              ),
            },
            { label: T.created, value: formatTime(d.created_at) },
            { label: T.memo, value: d.memo || '-', wide: true },
          ]}
        />
      </Card>
      <Card title={T.lines}>
        <Table columns={cols} rows={rows} rowKey={(r) => r.id} caption={T.lines} />
      </Card>
    </>
  );
}
