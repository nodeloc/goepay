import { Button, Card, Descriptions, Icon, StatCard, StatGrid, Table, Tag, formatTime, type Column } from '@goepay/ui';
import { Async } from '../../components/Layout';
import { useGet } from '../../lib/query';
import type { Capabilities, Plugin, SystemInfo as Info } from '../../lib/types';
import './system.css';

const T = {
  refresh: '刷新',
  health: '运行状态',
  healthy: '正常',
  unhealthy: '异常',
  uptime: '已运行',
  version: '版本',
  jobs: '定时任务',
  jobsFoot: (failed: number) => (failed ? `${failed} 个最近失败` : '最近均成功'),
  goroutines: 'Goroutines',
  basics: '运行环境',
  goVersion: 'Go 版本',
  osArch: '系统 / 架构',
  started: '启动时间',
  serverTime: '服务器时间',
  timezone: '业务时区',
  siteUrl: '站点地址',
  deps: '依赖服务',
  postgres: 'PostgreSQL',
  redis: 'Redis',
  latency: (ms: number) => `${ms} ms`,
  migrations: '数据库迁移',
  migrationsSub: (pending: number) => (pending ? `${pending} 个迁移尚未执行，请运行 goepay migrate` : '全部迁移已执行'),
  migVersion: '版本',
  migState: '状态',
  migAt: '执行时间',
  applied: '已执行',
  pending: '未执行',
  plugins: '通道插件',
  pluginsSub: '已注册的通道插件及其可选能力',
  pName: '插件',
  pPayTypes: '支付方式',
  pTransTypes: '代付方式',
  pCaps: '能力',
  none: '-',
  ok: '正常',
  down: '不可用',
};

const CAP_TEXT: Record<keyof Capabilities, string> = { query: '查单', refund: '退款', close: '关单', transfer: '代付', complaint: '投诉', profit_share: '分账' };

function uptimeText(s: number): string {
  const d = Math.floor(s / 86400);
  const h = Math.floor((s % 86400) / 3600);
  const m = Math.floor((s % 3600) / 60);
  if (d) return `${d} 天 ${h} 小时`;
  if (h) return `${h} 小时 ${m} 分`;
  return `${m} 分钟`;
}

function Health({ ok, text }: { ok: boolean; text?: string }) {
  return (
    <span className="sys-health">
      <Tag tone={ok ? 'success' : 'danger'}>{ok ? T.ok : T.down}</Tag>
      {text && <span className="ad-muted">{text}</span>}
    </span>
  );
}

export default function SystemInfo() {
  const q = useGet<Info>('/system/info', undefined, { refetchInterval: 30_000 });
  return (
    <Async query={q}>
      {(info) => {
        const migCols: Column<Info['migrations']['items'][number]>[] = [
          { key: 'v', title: T.migVersion, mono: true, render: (r) => r.version },
          { key: 's', title: T.migState, render: (r) => <Tag tone={r.applied ? 'success' : 'warning'}>{r.applied ? T.applied : T.pending}</Tag> },
          { key: 'a', title: T.migAt, render: (r) => <span className="pa-num">{formatTime(r.applied_at)}</span> },
        ];
        const plugCols: Column<Plugin>[] = [
          { key: 'n', title: T.pName, render: (r) => <span>{r.title} <span className="pa-mono ad-muted">{r.name}</span></span> },
          { key: 'p', title: T.pPayTypes, mono: true, render: (r) => r.pay_types?.join(', ') || T.none },
          { key: 't', title: T.pTransTypes, mono: true, render: (r) => r.trans_types?.join(', ') || T.none },
          {
            key: 'c',
            title: T.pCaps,
            wrap: true,
            render: (r) => (
              <span className="sys-cap-list">
                {(Object.keys(CAP_TEXT) as (keyof Capabilities)[])
                  .filter((k) => r.capabilities?.[k])
                  .map((k) => (
                    <Tag key={k} tone="info" plain>
                      {CAP_TEXT[k]}
                    </Tag>
                  ))}
              </span>
            ),
          },
        ];
        return (
          <>
            <StatGrid>
              <StatCard label={T.health} icon="server" tone={info.healthy ? 'success' : 'danger'} value={info.healthy ? T.healthy : T.unhealthy} foot={`${T.uptime} ${uptimeText(info.uptime_seconds)}`} />
              <StatCard label={T.version} icon="code" value={<span className="pa-mono">{info.version}</span>} foot={info.go_version} />
              <StatCard label={T.jobs} icon="clock" tone={info.jobs_failed ? 'danger' : undefined} value={info.jobs_total} foot={T.jobsFoot(info.jobs_failed)} />
              <StatCard label={T.goroutines} icon="chart" value={info.goroutines} foot={formatTime(info.server_time)} />
            </StatGrid>
            <div className="ad-cols">
              <div className="ad-col-half">
                <Card
                  title={T.basics}
                  tools={
                    <Button size="sm" icon="refresh" onClick={() => void q.refetch()} loading={q.isFetching}>
                      {T.refresh}
                    </Button>
                  }
                >
                  <Descriptions
                    items={[
                      { label: T.version, value: info.version, mono: true },
                      { label: T.goVersion, value: info.go_version, mono: true },
                      { label: T.osArch, value: info.os_arch, mono: true },
                      { label: T.started, value: formatTime(info.started_at) },
                      { label: T.serverTime, value: formatTime(info.server_time) },
                      { label: T.timezone, value: info.timezone },
                      { label: T.siteUrl, value: info.site_url || '-', mono: true },
                    ]}
                  />
                </Card>
              </div>
              <div className="ad-col-half">
                <Card title={T.deps}>
                  <Descriptions
                    items={[
                      { label: T.postgres, value: <Health ok={info.postgres.ok} text={info.postgres.ok ? T.latency(info.postgres.latency_ms) : info.postgres.error} /> },
                      { label: T.redis, value: <Health ok={info.redis.ok} text={info.redis.ok ? T.latency(info.redis.latency_ms) : info.redis.error} /> },
                    ]}
                  />
                </Card>
                <Card
                  title={T.migrations}
                  sub={
                    <span className={info.migrations.pending ? 'ad-danger-text' : undefined}>
                      {info.migrations.pending > 0 && <Icon name="warning" size={12} />} {info.migrations.error || T.migrationsSub(info.migrations.pending)}
                    </span>
                  }
                >
                  <Table columns={migCols} rows={info.migrations.items} rowKey="version" caption={T.migrations} />
                </Card>
              </div>
            </div>
            <Card title={T.plugins} sub={T.pluginsSub}>
              <Table columns={plugCols} rows={info.plugins} rowKey="name" caption={T.plugins} />
            </Card>
          </>
        );
      }}
    </Async>
  );
}
