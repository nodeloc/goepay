import { Card, DateRangePicker, FilterBar, FormField, Input, Pagination, Select, Table, TableTools, Tag, formatTime, useList, type Column, type Tone } from '@goepay/ui';
import { MerchantLink, RefreshButton } from '../../components/Bits';
import { enumOptions } from '../../lib/options';
import { useDict } from '../../lib/query';
import type { RiskEvent } from '../../lib/types';

const T = {
  merchant: '商户号',
  merchantPh: '商户号',
  kind: '类型',
  time: '时间',
  caption: '风控记录',
  note: '风控记录只读：由下单风控（违禁词、黑名单、未授权域名、频率限制）与对账（金额不符、关闭后到账、通知失败）自动写入。未选时间时默认最近 30 天。',
  colTime: '时间',
  colMerchant: '商户',
  colKind: '类型',
  colContent: '内容',
  colUrl: '来源地址',
  empty: '没有符合条件的风控记录',
};

const KIND_TONE: Record<string, Tone> = {
  keyword: 'danger',
  blacklist: 'danger',
  domain: 'warning',
  rate_limit: 'warning',
  notify_fail: 'neutral',
  amount_mismatch: 'danger',
  closed_paid: 'warning',
};

export default function RiskEvents() {
  const dict = useDict();
  const list = useList<RiskEvent>('/risk-events', { filters: { merchant_id: '', kind: '', from: '', to: '' } });
  const { draft, setDraft } = list;

  const columns: Column<RiskEvent>[] = [
    { key: 'created_at', title: T.colTime, render: (r) => formatTime(r.created_at) },
    { key: 'merchant', title: T.colMerchant, render: (r) => <MerchantLink id={r.merchant_id} name={r.merchant_name} /> },
    { key: 'kind', title: T.colKind, render: (r) => <Tag tone={KIND_TONE[r.kind] ?? 'neutral'}>{r.kind_text || r.kind}</Tag> },
    { key: 'content', title: T.colContent, wrap: true, render: (r) => <span className="ad-break">{r.content || '-'}</span> },
    {
      key: 'url',
      title: T.colUrl,
      render: (r) =>
        r.url ? (
          <span className="pa-mono" title={r.url} style={{ display: 'inline-block', maxWidth: 320, overflow: 'hidden', textOverflow: 'ellipsis', verticalAlign: 'bottom' }}>
            {r.url}
          </span>
        ) : (
          '-'
        ),
    },
  ];

  return (
    <>
      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching} minItemWidth={300}>
        <FormField layout="inline" label={T.merchant}>
          <Input value={draft.merchant_id} inputMode="numeric" placeholder={T.merchantPh} onValueChange={(v) => setDraft('merchant_id', v.replace(/\D/g, ''))} />
        </FormField>
        <FormField layout="inline" label={T.kind}>
          <Select value={draft.kind} options={enumOptions(dict, 'risk_kind')} onChange={(v) => setDraft('kind', v)} />
        </FormField>
        <FormField layout="inline" label={T.time}>
          <DateRangePicker
            style={{ flex: 1 }}
            value={{ from: draft.from, to: draft.to }}
            onChange={(r) => {
              setDraft('from', r.from);
              setDraft('to', r.to);
            }}
          />
        </FormField>
      </FilterBar>
      <Card>
        <TableTools extra={<RefreshButton onClick={list.refetch} busy={list.fetching} />}>
          <span className="ad-tools-note" style={{ marginLeft: 0 }}>
            {T.note}
          </span>
        </TableTools>
        <Table columns={columns} rowKey="id" {...list.tableProps} empty={T.empty} caption={T.caption} />
        <Pagination {...list.pagerProps} />
      </Card>
    </>
  );
}
