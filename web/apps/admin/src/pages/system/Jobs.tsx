import { Card, Empty, Icon, RowActions, StatusBadge, Switch, Table, TableTools, TwoLine, confirm, formatRelative, formatTime, toast, useApi, type Column } from '@goepay/ui';
import { RefreshButton } from '../../components/Bits';
import { formDialog } from '../../components/FormDialog';
import { useAction, useGet, useInvalidate } from '../../lib/query';
import type { Job } from '../../lib/types';
import { useIsSuper } from '../../session';
import './system.css';

const T = {
  title: '定时任务',
  sub: '任务由 worker 进程按间隔执行（多实例时经 Redis 锁保证只有一个实例运行）；这里可以立即触发一次。启停与调整间隔仅超级管理员可用。',
  superOnly: '仅超级管理员可用',
  runSuperOnly: '立即运行（清理类任务仅超级管理员）',
  intervalSuperOnly: '调整间隔（仅超级管理员）',
  colJob: '任务',
  colEnabled: '启用',
  colInterval: '间隔',
  colLast: '上次运行',
  colResult: '结果',
  colNext: '下次运行',
  colAct: '操作',
  duration: (ms: number) => `耗时 ${ms < 1000 ? `${ms} ms` : `${(ms / 1000).toFixed(1)} s`}`,
  never: '从未运行',
  run: '立即运行',
  runTitle: (t: string) => `立即运行「${t}」？`,
  runDesc: '任务会由 worker 进程尽快执行一次（接口不等待结果），稍后刷新查看运行结果。未运行 worker 时不会执行。',
  runDone: '已提交，worker 将尽快执行；稍后刷新查看结果',
  interval: '调整间隔',
  intervalTitle: (t: string) => `调整「${t}」的运行间隔`,
  intervalLabel: '间隔（秒）',
  intervalHelp: '5 秒 ~ 30 天（2592000 秒）',
  intervalBad: '间隔范围 5 ~ 2592000 秒',
  saved: '已保存',
  enabled: '已启用',
  disabled: '已停用',
  toggleLabel: (t: string) => `启用 ${t}`,
  empty: '还没有任务：任务由 worker 进程首次启动时登记，请确认已运行 worker（server --with-worker 或单独的 worker 进程）。',
  failed: (n: number) => `${n} 个任务最近一次运行失败`,
  count: (n: number) => `共 ${n} 个任务`,
};

function humanInterval(s: number): string {
  if (s % 86400 === 0) return `${s / 86400} 天`;
  if (s % 3600 === 0) return `${s / 3600} 小时`;
  if (s % 60 === 0) return `${s / 60} 分钟`;
  return `${s} 秒`;
}

/** 手动运行会删除历史数据的任务：仅超级管理员可触发（与后端 destructiveJobs 一致）。 */
const DESTRUCTIVE = new Set(['cleanup', 'messaging_clean']);

export default function Jobs() {
  const api = useApi();
  const isSuper = useIsSuper();
  const invalidate = useInvalidate();
  const q = useGet<{ items: Job[] }>('/jobs', undefined, { refetchInterval: 15_000 });
  const rows = q.data?.items ?? [];
  const failed = rows.filter((j) => j.enabled && j.last_status === 2).length;
  const refresh = () => invalidate('/jobs');

  const [toggle] = useAction((j: Job, enabled: boolean) => api.put<Job>(`/jobs/${encodeURIComponent(j.name)}`, { enabled }), { success: (r) => (r.enabled ? T.enabled : T.disabled), onSuccess: refresh });
  const [run] = useAction((j: Job) => api.post<Job>(`/jobs/${encodeURIComponent(j.name)}/run`), { success: T.runDone, onSuccess: refresh });

  const editInterval = (j: Job) =>
    void formDialog({
      title: T.intervalTitle(j.title),
      fields: [
        {
          name: 'interval',
          label: T.intervalLabel,
          type: 'number',
          required: true,
          suffix: '秒',
          help: T.intervalHelp,
          value: String(j.interval_seconds),
          validate: (v) => {
            const n = Number(v);
            return n >= 5 && n <= 2592000 ? undefined : T.intervalBad;
          },
        },
      ],
      onSubmit: (v) => api.put<Job>(`/jobs/${encodeURIComponent(j.name)}`, { interval_seconds: Number(v.interval) }),
    }).then((r) => {
      if (r) {
        toast.success(T.saved);
        refresh();
      }
    });

  const columns: Column<Job>[] = [
    { key: 'job', title: T.colJob, render: (r) => <TwoLine top={r.title} bottom={<span className="pa-mono">{r.name}</span>} /> },
    { key: 'enabled', title: T.colEnabled, render: (r) => <Switch checked={r.enabled} disabled={!isSuper} title={isSuper ? undefined : T.superOnly} aria-label={T.toggleLabel(r.title)} onCheckedChange={(c) => void toggle(r, c)} /> },
    { key: 'interval', title: T.colInterval, render: (r) => humanInterval(r.interval_seconds) },
    {
      key: 'last',
      title: T.colLast,
      render: (r) => (r.last_run_at ? <TwoLine top={<span className="pa-num">{formatTime(r.last_run_at)}</span>} bottom={T.duration(r.last_duration_ms)} /> : <span className="ad-muted">{T.never}</span>),
    },
    {
      key: 'result',
      title: T.colResult,
      wrap: true,
      render: (r) => (
        <div style={{ display: 'flex', flexDirection: 'column', gap: 4 }}>
          <span>
            <StatusBadge kind="job" value={r.last_status} />
          </span>
          {r.last_error && <span className="ad-danger-text ad-break" style={{ fontSize: 12 }}>{r.last_error}</span>}
        </div>
      ),
    },
    { key: 'next', title: T.colNext, render: (r) => (r.enabled && r.next_run_at ? <span title={formatTime(r.next_run_at)}>{formatRelative(r.next_run_at)}</span> : '-') },
    {
      key: 'act',
      title: T.colAct,
      actions: true,
      render: (r) => (
        <RowActions
          items={[
            {
              key: 'run',
              label: DESTRUCTIVE.has(r.name) && !isSuper ? T.runSuperOnly : T.run,
              icon: 'bolt',
              disabled: !r.enabled || (DESTRUCTIVE.has(r.name) && !isSuper),
              onSelect: () => void confirm({ title: T.runTitle(r.title), content: T.runDesc, confirmText: T.run }).then((ok) => ok && void run(r)),
            },
            { key: 'interval', label: isSuper ? T.interval : T.intervalSuperOnly, icon: 'clock', disabled: !isSuper, onSelect: () => editInterval(r) },
          ]}
        />
      ),
    },
  ];

  return (
    <Card title={T.title} sub={T.sub}>
      <TableTools extra={<RefreshButton onClick={() => void q.refetch()} busy={q.isFetching} />}>
        <span className="ad-tools-note" style={{ marginLeft: 0 }}>
          {T.count(rows.length)}
        </span>
        {failed > 0 && (
          <span className="ad-tools-note ad-danger-text" style={{ display: 'inline-flex', alignItems: 'center', gap: 4 }}>
            <Icon name="warning" size={14} />
            {T.failed(failed)}
          </span>
        )}
      </TableTools>
      <Table
        columns={columns}
        rows={rows}
        rowKey="name"
        loading={q.isPending}
        fetching={q.isFetching}
        error={q.isError ? q.error : null}
        onRetry={() => void q.refetch()}
        empty={<Empty>{T.empty}</Empty>}
        caption={T.title}
      />
    </Card>
  );
}
