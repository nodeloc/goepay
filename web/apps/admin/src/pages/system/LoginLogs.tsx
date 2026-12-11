import { Card, DateRangePicker, FilterBar, FormField, Input, Pagination, Select, Table, TableTools, Tag, formatCount, formatTime, statusLabel, statusOptions, useList, type Column } from '@goepay/ui';
import { RefreshButton, StatusTabs } from '../../components/Bits';
import type { AuditLog } from '../../lib/types';
import { AuditDetailButton, detailSummary } from './audit';
import './system.css';

const T = {
  title: '登录日志',
  tabs: '结果',
  all: '全部登录',
  ok: '登录成功',
  fail: '登录失败',
  out: '退出登录',
  actorType: '账号类型',
  target: '账号',
  targetPh: '管理员账号 / 商户邮箱或手机号',
  actorId: '账号 ID',
  time: '时间',
  rangeHint: '未选择时间时默认查询最近 7 天。',
  colTime: '时间',
  colType: '账号类型',
  colTarget: '账号',
  colResult: '结果',
  colIp: 'IP',
  colNote: '说明',
  colAct: '操作',
  total: (n: string) => `共 ${n} 条`,
  empty: '没有符合条件的登录记录',
};

const RESULT: Record<string, { label: string; tone: 'success' | 'danger' | 'neutral' }> = {
  login: { label: T.ok, tone: 'success' },
  login_fail: { label: T.fail, tone: 'danger' },
  logout: { label: T.out, tone: 'neutral' },
};

const FILTERS = { action: 'login%', actor_type: '', actor_id: '', target: '', from: '', to: '' };

/** 登录日志：审计日志里 login / login_fail / logout 的视图（管理员与商户）。 */
export default function LoginLogs() {
  const list = useList<AuditLog, typeof FILTERS>('/audit-logs', { filters: FILTERS });
  const d = list.draft;

  const columns: Column<AuditLog>[] = [
    { key: 'time', title: T.colTime, width: 170, render: (r) => <span className="pa-num">{formatTime(r.created_at)}</span> },
    { key: 'type', title: T.colType, render: (r) => r.actor_type_name || statusLabel('actor', r.actor_type) },
    { key: 'target', title: T.colTarget, render: (r) => <span className="pa-mono">{r.target || r.actor_name || (r.actor_id ? String(r.actor_id) : '-')}</span> },
    {
      key: 'result',
      title: T.colResult,
      render: (r) => {
        const m = RESULT[r.action];
        return m ? <Tag tone={m.tone}>{m.label}</Tag> : <span className="pa-mono">{r.action}</span>;
      },
    },
    { key: 'ip', title: T.colIp, mono: true, render: (r) => r.ip || '-' },
    { key: 'note', title: T.colNote, render: (r) => <span className="sys-detail-inline" title={detailSummary(r.detail)}>{detailSummary(r.detail) || '-'}</span> },
    { key: 'act', title: T.colAct, align: 'center', width: 72, render: (r) => <AuditDetailButton log={r} /> },
  ];

  return (
    <>
      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching}>
        <FormField layout="inline" label={T.actorType}>
          <Select value={d.actor_type} options={statusOptions('actor').filter((o) => o.value !== '0')} onChange={(v) => list.setDraft('actor_type', v)} />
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
        <StatusTabs
          label={T.tabs}
          value={list.filters.action}
          onChange={(v) => list.setFilters({ action: v })}
          items={[
            { value: 'login%', label: T.all },
            { value: 'login', label: T.ok },
            { value: 'login_fail', label: T.fail },
            { value: 'logout', label: T.out },
          ]}
        />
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
