import {
  Button,
  Can,
  Card,
  FilterBar,
  FormField,
  Input,
  Pagination,
  RowActions,
  Segmented,
  Select,
  Table,
  TableTools,
  Tag,
  TwoLine,
  formatCount,
  formatTime,
  useApi,
  useList,
  useSession,
  type Column,
  type MenuEntry,
} from '@goepay/ui';
import { useState } from 'react';
import { MerchantLink, RefreshButton } from '../../components/Bits';
import type { SubChannel } from '../../lib/ext-types';
import { SUB_TONE, digits } from '../../lib/ext';
import { channelOptions } from '../../lib/options';
import { P } from '../../lib/perms';
import { useDict, useGet, useInvalidate } from '../../lib/query';
import { SCT, SubChannelEditor, deleteSub, reviewSub, subRange, toggleSub } from './SubChannelEditor';

const T = {
  merchant: '商户号',
  channel: '通道',
  source: '来源',
  keyword: '名称 / ID',
  status: '状态',
  statusAll: '全部',
  pending: '待审核',
  on: '已启用',
  off: '已停用',
  rejected: '已驳回',
  sources: [
    { value: '', label: '全部' },
    { value: '0', label: '后台添加' },
    { value: '1', label: '商户自助添加' },
  ],
  note: '子通道是商户自有的通道参数（如子商户号、收款密钥），挂在平台通道下：商户在该通道下有可用子通道时，下单会按金额区间与权重选一个，把子通道参数叠加到平台通道参数上收款。停用的子通道不再参与新订单，已下的订单仍按它退款、查单。',
  colName: '子通道',
  colMerchant: '商户',
  colChannel: '所属通道',
  colWeight: '权重',
  colRange: '金额区间',
  colParams: '覆盖参数',
  colStatus: '状态',
  colSource: '来源',
  colUpdated: '更新时间',
  colAct: '操作',
  more: '子通道操作',
  empty: '没有子通道',
  total: (n: string) => `共 ${n} 个子通道`,
  direct: '商户直清',
};

const FILTERS = { merchant_id: '', channel_id: '', status: '', source: '', keyword: '' };

export default function SubChannels() {
  const api = useApi();
  const dict = useDict();
  const invalidate = useInvalidate();
  const { can } = useSession();
  const canEdit = can(P.subchannelEdit);
  const list = useList<SubChannel, typeof FILTERS>('/sub-channels', { filters: FILTERS });
  const pending = useGet<{ count: number }>('/sub-channels/pending-count', undefined, { staleTime: 30_000 }).data?.count ?? 0;
  const [editing, setEditing] = useState<SubChannel | 'new' | null>(null);
  const d = list.draft;
  const refresh = () => invalidate('/sub-channels');

  const actions = (s: SubChannel): MenuEntry[] => [
    { key: 'edit', label: SCT.edit, icon: 'edit', onSelect: () => setEditing(s) },
    ...(s.status === 2 ? [{ key: 'review', label: SCT.review, icon: 'check-circle' as const, onSelect: () => void reviewSub(api, s).then((ok) => ok && refresh()) }] : []),
    s.status === 1
      ? { key: 'off', label: SCT.disable, icon: 'minus' as const, onSelect: () => void toggleSub(api, s, false).then((ok) => ok && refresh()) }
      : { key: 'on', label: SCT.enable, icon: 'plus' as const, onSelect: () => void toggleSub(api, s, true).then((ok) => ok && refresh()) },
    { type: 'separator', key: 's' },
    { key: 'del', label: SCT.del, icon: 'trash', danger: true, onSelect: () => void deleteSub(api, s).then((ok) => ok && refresh()) },
  ];

  const columns: Column<SubChannel>[] = [
    { key: 'name', title: T.colName, render: (s) => <TwoLine top={s.name} bottom={<span className="pa-mono">#{s.id}</span>} /> },
    { key: 'm', title: T.colMerchant, render: (s) => <MerchantLink id={s.merchant_id} name={s.merchant_name} /> },
    { key: 'ch', title: T.colChannel, render: (s) => <TwoLine top={`#${s.channel_id} ${s.channel_name}`} bottom={`${s.pay_type_show_name || s.pay_type_name}${s.channel_mode === 1 ? ` · ${T.direct}` : ''}`} /> },
    { key: 'w', title: T.colWeight, align: 'right', render: (s) => <span className="pa-num">{s.weight}</span> },
    { key: 'r', title: T.colRange, render: (s) => <span className="pa-num">{subRange(s)}</span> },
    {
      key: 'p',
      title: T.colParams,
      render: (s) =>
        s.config_error ? (
          <Tag tone="danger">参数无法解密</Tag>
        ) : (
          <span className="ad-chips">
            {Object.entries(s.config_set ?? {})
              .filter(([, v]) => v)
              .map(([k]) => (
                <Tag key={k} tone="neutral" plain>
                  {k}
                </Tag>
              ))}
          </span>
        ),
    },
    { key: 'st', title: T.colStatus, render: (s) => <TwoLine top={<Tag tone={SUB_TONE[s.status] ?? 'neutral'}>{s.status_text}</Tag>} bottom={s.status === 3 && s.review_note ? <span className="ad-ellipsis" title={s.review_note}>{s.review_note}</span> : undefined} /> },
    { key: 'src', title: T.colSource, render: (s) => <Tag tone={s.source === 1 ? 'info' : 'neutral'} plain>{s.source_text}</Tag> },
    { key: 'u', title: T.colUpdated, render: (s) => <span className="pa-num">{formatTime(s.updated_at)}</span> },
    {
      key: 'act',
      title: T.colAct,
      align: 'right',
      width: 120,
      hidden: !canEdit,
      render: (s) => (
        <span className="gp-row-actions">
          {s.status === 2 && (
            <Button size="sm" variant="primary" onClick={() => void reviewSub(api, s).then((ok) => ok && refresh())}>
              {SCT.review}
            </Button>
          )}
          <RowActions items={actions(s)} label={T.more} />
        </span>
      ),
    },
  ];

  return (
    <>
      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching && !list.loading}>
        <FormField layout="inline" label={T.merchant}>
          <Input value={d.merchant_id} inputMode="numeric" placeholder={T.merchant} onValueChange={(v) => list.setDraft('merchant_id', digits(v))} />
        </FormField>
        <FormField layout="inline" label={T.channel}>
          <Select value={d.channel_id} options={channelOptions(dict)} onChange={(v) => list.setDraft('channel_id', v)} />
        </FormField>
        <FormField layout="inline" label={T.source}>
          <Select value={d.source} options={T.sources} onChange={(v) => list.setDraft('source', v)} />
        </FormField>
        <FormField layout="inline" label={T.keyword}>
          <Input value={d.keyword} maxLength={30} placeholder={T.keyword} onValueChange={(v) => list.setDraft('keyword', v)} />
        </FormField>
      </FilterBar>
      <Card>
        <TableTools extra={<RefreshButton onClick={list.refetch} busy={list.fetching} />}>
          <Can perm={P.subchannelEdit}>
            <Button size="sm" variant="primary" icon="plus" onClick={() => setEditing('new')}>
              {SCT.add}
            </Button>
          </Can>
          <div className="ad-seg-scroll">
            <Segmented
              aria-label={T.status}
              value={list.filters.status}
              onChange={(v) => list.setFilters({ status: v })}
              options={[
                { value: '', label: T.statusAll },
                { value: '2', label: pending ? `${T.pending} ${formatCount(pending)}` : T.pending },
                { value: '1', label: T.on },
                { value: '0', label: T.off },
                { value: '3', label: T.rejected },
              ]}
            />
          </div>
        </TableTools>
        <p className="ad-hint">{T.note}</p>
        <Table columns={columns} rowKey="id" empty={T.empty} caption={T.total(formatCount(list.total))} {...list.tableProps} />
        <Pagination {...list.pagerProps} summary={T.total(formatCount(list.total))} />
      </Card>
      {editing !== null && (
        <SubChannelEditor
          api={api}
          sub={editing === 'new' ? null : editing}
          merchantId={undefined}
          channelId={list.filters.channel_id ? Number(list.filters.channel_id) : undefined}
          onClose={() => setEditing(null)}
          onSaved={() => {
            setEditing(null);
            refresh();
          }}
        />
      )}
    </>
  );
}
