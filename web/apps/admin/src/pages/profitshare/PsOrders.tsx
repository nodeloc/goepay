import {
  Card,
  DateRangePicker,
  FilterBar,
  FormField,
  Input,
  Money,
  Pagination,
  Select,
  StatCard,
  StatGrid,
  Table,
  TableTools,
  Tag,
  TextLink,
  TwoLine,
  formatCount,
  formatDate,
  formatMoney,
  formatTime,
  moneyToNumber,
  useList,
  type Column,
} from '@goepay/ui';
import { MerchantLink, OrderLink, RefreshButton } from '../../components/Bits';
import type { PsChannel, PsOrder, PsSummary } from '../../lib/ext-types';
import { PS_FINISH_TONE, PS_TONE, digits, optOptions, usePsDict } from '../../lib/ext';
import { listExtra, useGet } from '../../lib/query';

const T = {
  merchant: '商户号',
  channel: '通道',
  receiver: '接收方 ID',
  shareNo: '分账单号',
  tradeNo: '订单号',
  status: '状态',
  finish: '解冻状态',
  time: '生成时间',
  kTotal: '分账单',
  kTotalFoot: (a: string) => `应分合计 ${a}`,
  kSuccess: '分账成功',
  kSuccessFoot: (a: string) => `已分出 ${a}`,
  kPending: '待分账 / 处理中',
  kFailed: '分账失败',
  kReturned: '已回退金额',
  range: (f: string, t: string) => `统计区间 ${f} ~ ${t}（未填单号、商户、接收方时默认最近 30 天）`,
  colNo: '分账单号',
  colTrade: '订单号',
  colMerchant: '商户',
  colChannel: '通道',
  colOrder: '订单实付',
  colAmount: '分账金额',
  colReceivers: '接收方',
  colStatus: '状态',
  colFinish: '解冻',
  colTime: '生成 / 计划发起',
  sub: (id: number) => `子通道 #${id}`,
  returned: (a: string) => `已回退 ${a}`,
  reserved: (a: string) => `预扣 ${a}`,
  empty: '没有分账单',
  caption: '分账记录',
};

const FILTERS = { merchant_id: '', channel_id: '', receiver_id: '', share_no: '', trade_no: '', status: '', finish_status: '', from: '', to: '' };

export default function PsOrders() {
  const dict = usePsDict();
  const channels = useGet<{ items: PsChannel[] }>('/profit-share/channels', undefined, { staleTime: 60_000 }).data?.items;
  const list = useList<PsOrder, typeof FILTERS>('/profit-share/orders', { filters: FILTERS });
  const extra = listExtra<{ summary: PsSummary; range: { from: string; to: string } }>(list);
  const s = extra.summary;
  const d = list.draft;
  const channelOpts = [{ value: '', label: '全部' }, ...(channels ?? []).map((c) => ({ value: String(c.id), label: `#${c.id} ${c.name}${c.profit_sharing ? '' : '（未开启分账）'}` }))];

  const columns: Column<PsOrder>[] = [
    {
      key: 'no',
      title: T.colNo,
      subTitle: T.colTrade,
      render: (o) => (
        <TwoLine
          top={
            <TextLink to={`/profit-sharing/records/${o.share_no}`} mono>
              {o.share_no}
            </TextLink>
          }
          bottom={<OrderLink tradeNo={o.trade_no} />}
        />
      ),
    },
    { key: 'm', title: T.colMerchant, subTitle: T.colChannel, render: (o) => <TwoLine top={<MerchantLink id={o.merchant_id} name={o.merchant_name} />} bottom={`${o.channel_name || `#${o.channel_id}`}${o.sub_channel_id ? ` · ${T.sub(o.sub_channel_id)}` : ''}`} /> },
    { key: 'oa', title: T.colOrder, align: 'right', render: (o) => <span className="pa-num">{formatMoney(o.order_amount)}</span> },
    {
      key: 'a',
      title: T.colAmount,
      align: 'right',
      render: (o) => (
        <TwoLine
          top={<Money value={o.amount} />}
          bottom={moneyToNumber(o.returned) > 0 ? <span className="ad-danger-text">{T.returned(formatMoney(o.returned))}</span> : moneyToNumber(o.reserved) > 0 ? T.reserved(formatMoney(o.reserved)) : undefined}
        />
      ),
    },
    { key: 'r', title: T.colReceivers, render: (o) => <span className="ad-ellipsis">{(o.items ?? []).map((it) => `${it.account_mask}（${it.rate_bp}%）`).join('、') || '-'}</span> },
    { key: 'st', title: T.colStatus, subTitle: T.colFinish, render: (o) => <TwoLine top={<Tag tone={PS_TONE[o.status] ?? 'neutral'}>{o.status_text}</Tag>} bottom={o.finish_status ? <Tag tone={PS_FINISH_TONE[o.finish_status] ?? 'neutral'} plain>{o.finish_status_text}</Tag> : undefined} /> },
    { key: 't', title: T.colTime, render: (o) => <TwoLine top={<span className="pa-num">{formatTime(o.created_at)}</span>} bottom={<span className="pa-num">{formatTime(o.submitted_at ?? o.due_at)}</span>} /> },
  ];

  return (
    <>
      <StatGrid>
        <StatCard label={T.kTotal} value={formatCount(s?.count ?? 0)} foot={T.kTotalFoot(formatMoney(s?.amount ?? '0'))} loading={!s} />
        <StatCard label={T.kSuccess} value={formatCount(s?.success_count ?? 0)} foot={T.kSuccessFoot(formatMoney(s?.success_amount ?? '0'))} tone="success" loading={!s} />
        <StatCard label={T.kPending} value={formatCount(s?.pending_count ?? 0)} foot={`${T.kReturned} ${formatMoney(s?.returned_amount ?? '0')}`} loading={!s} />
        <StatCard label={T.kFailed} value={formatCount(s?.failed_count ?? 0)} tone={s && s.failed_count > 0 ? 'danger' : undefined} loading={!s} />
      </StatGrid>
      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching && !list.loading}>
        <FormField layout="inline" label={T.tradeNo}>
          <Input value={d.trade_no} maxLength={40} placeholder={T.tradeNo} onValueChange={(v) => list.setDraft('trade_no', v.trim())} />
        </FormField>
        <FormField layout="inline" label={T.shareNo}>
          <Input value={d.share_no} maxLength={40} placeholder={T.shareNo} onValueChange={(v) => list.setDraft('share_no', v.trim())} />
        </FormField>
        <FormField layout="inline" label={T.merchant}>
          <Input value={d.merchant_id} inputMode="numeric" placeholder={T.merchant} onValueChange={(v) => list.setDraft('merchant_id', digits(v))} />
        </FormField>
        <FormField layout="inline" label={T.channel}>
          <Select value={d.channel_id} options={channelOpts} onChange={(v) => list.setDraft('channel_id', v)} />
        </FormField>
        <FormField layout="inline" label={T.receiver}>
          <Input value={d.receiver_id} inputMode="numeric" placeholder={T.receiver} onValueChange={(v) => list.setDraft('receiver_id', digits(v))} />
        </FormField>
        <FormField layout="inline" label={T.status}>
          <Select value={d.status} options={optOptions(dict?.ps_status)} onChange={(v) => list.setDraft('status', v)} />
        </FormField>
        <FormField layout="inline" label={T.finish}>
          <Select value={d.finish_status} options={optOptions(dict?.ps_finish)} onChange={(v) => list.setDraft('finish_status', v)} />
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
          {extra.range && (
            <span className="ad-tools-note" style={{ marginLeft: 0 }}>
              {T.range(formatDate(extra.range.from), formatDate(new Date(Date.parse(extra.range.to) - 1000).toISOString()))}
            </span>
          )}
        </TableTools>
        <Table columns={columns} rowKey="share_no" empty={T.empty} caption={T.caption} {...list.tableProps} />
        <Pagination {...list.pagerProps} />
      </Card>
    </>
  );
}
