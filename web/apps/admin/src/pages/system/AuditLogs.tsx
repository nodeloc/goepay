import { Card, DateRangePicker, FilterBar, FormField, Input, Pagination, Select, Table, TableTools, TwoLine, formatCount, formatTime, statusOptions, useList, type Column } from '@goepay/ui';
import { RefreshButton } from '../../components/Bits';
import type { AuditLog } from '../../lib/types';
import { AuditDetailButton, actionText, actorText, detailSummary } from './audit';
import './system.css';

const T = {
  title: '操作日志',
  actorType: '操作人类型',
  actorId: '操作人 ID',
  actorIdPh: '管理员 ID / 商户号',
  action: '动作',
  actionPh: '如 merchant.balance.adjust 或 merchant.%',
  target: '操作对象',
  targetPh: '订单号、商户号、账号…',
  time: '时间',
  rangeHint: '未选择时间、且没有同时指定操作人类型与 ID 时，默认查询最近 7 天。',
  colTime: '时间',
  colActor: '操作人',
  colAction: '动作',
  colTarget: '操作对象',
  colIp: 'IP',
  colDetail: '内容',
  colAct: '操作',
  total: (n: string) => `共 ${n} 条`,
  empty: '没有符合条件的日志',
};

const FILTERS = { actor_type: '', actor_id: '', action: '', target: '', from: '', to: '' };

export default function AuditLogs() {
  const list = useList<AuditLog, typeof FILTERS>('/audit-logs', { filters: FILTERS });
  const d = list.draft;

  const columns: Column<AuditLog>[] = [
    { key: 'time', title: T.colTime, width: 170, render: (r) => <span className="pa-num">{formatTime(r.created_at)}</span> },
    { key: 'actor', title: T.colActor, render: (r) => actorText(r) },
    { key: 'action', title: T.colAction, render: (r) => <TwoLine top={actionText(r.action)} bottom={<span className="pa-mono">{r.action}</span>} /> },
    { key: 'target', title: T.colTarget, mono: true, render: (r) => r.target || '-' },
    { key: 'ip', title: T.colIp, mono: true, render: (r) => r.ip || '-' },
    { key: 'detail', title: T.colDetail, render: (r) => <span className="sys-detail-inline" title={detailSummary(r.detail)}>{detailSummary(r.detail) || '-'}</span> },
    { key: 'act', title: T.colAct, align: 'center', width: 72, render: (r) => <AuditDetailButton log={r} /> },
  ];

  return (
    <>
      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching} actionsFullRow>
        <FormField layout="inline" label={T.actorType}>
          <Select value={d.actor_type} options={statusOptions('actor')} onChange={(v) => list.setDraft('actor_type', v)} />
        </FormField>
        <FormField layout="inline" label={T.actorId}>
          <Input value={d.actor_id} inputMode="numeric" placeholder={T.actorIdPh} onValueChange={(v) => list.setDraft('actor_id', v.replace(/\D/g, ''))} />
        </FormField>
        <FormField layout="inline" label={T.action}>
          <Input value={d.action} placeholder={T.actionPh} onValueChange={(v) => list.setDraft('action', v.trim())} />
        </FormField>
        <FormField layout="inline" label={T.target}>
          <Input value={d.target} placeholder={T.targetPh} onValueChange={(v) => list.setDraft('target', v.trim())} />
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
          <span className="ad-tools-note" style={{ marginLeft: 0 }}>
            {T.total(formatCount(list.total))}
          </span>
          {!list.filters.from && !list.filters.to && <span className="ad-tools-note">{T.rangeHint}</span>}
        </TableTools>
        <Table columns={columns} rowKey="id" {...list.tableProps} empty={T.empty} caption={T.title} />
        <Pagination {...list.pagerProps} />
      </Card>
    </>
  );
}
