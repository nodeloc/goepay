import {
  Alert,
  Button,
  ButtonLink,
  Card,
  DateRangePicker,
  Descriptions,
  FilterBar,
  FormField,
  Input,
  Pagination,
  ProgressBar,
  Select,
  Table,
  TableTools,
  Tag,
  formatCount,
  formatTime,
  toast,
  useApi,
  useList,
  useSession,
  type Column,
} from '@goepay/ui';
import { MerchantLink, RefreshButton } from '../../components/Bits';
import { formDialog } from '../../components/FormDialog';
import { Columns } from '../../components/Layout';
import type { SmsLog, SmsStatus } from '../../lib/ext-types';
import { SEND_TONE, digits } from '../../lib/ext';
import { P } from '../../lib/perms';
import { useGet, useInvalidate } from '../../lib/query';

const T = {
  status: '短信服务',
  statusSub: '验证码短信用于手机号注册、短信登录、找回密码与绑定手机',
  provider: '服务商',
  off: '未配置',
  ready: '可用状态',
  readyYes: '可以发送',
  readyNo: '配置不完整',
  readyNoHint: '服务商、账号、密钥、签名、模板都填写后才能真正发出短信。未配置时：生产环境商户端发送验证码会失败；其它环境验证码只写入服务端日志。',
  today: '今日已发送',
  limit: (n: number) => (n > 0 ? `全站每日上限 ${formatCount(n)} 条` : '全站每日不限'),
  config: '修改配置',
  test: '测试发送',
  testTitle: '发送测试短信',
  testDesc: '用验证码 123456 向指定号码发一条短信，检验服务商配置。服务商拒绝时同样会记一条失败的发送记录。',
  phone: '手机号',
  scene: '使用模板',
  scenes: [
    { value: 'register', label: '注册' },
    { value: 'login', label: '登录' },
    { value: 'reset', label: '找回密码' },
    { value: 'bind', label: '绑定手机' },
  ],
  sentOk: '测试短信已发出',
  sentFail: (e: string) => `服务商拒绝：${e || '未知原因'}`,
  badPhone: '请输入 11 位手机号',
  logs: '发送记录',
  logsNote: '记录不含验证码；手机号只存遮挡值，按完整号码精确检索。登录 / 找回密码时号码没有对应的已验证账号则不发送也不记录（防枚举）。未选时间时默认最近 30 天。',
  fPhone: '手机号',
  fPhonePh: '完整手机号',
  fScene: '场景',
  fStatus: '结果',
  fMerchant: '商户号',
  fTime: '时间',
  colTime: '时间',
  colPhone: '手机号',
  colScene: '场景',
  colProvider: '服务商',
  colTpl: '模板',
  colMerchant: '商户',
  colStatus: '结果',
  colError: '失败原因',
  colIp: 'IP',
  empty: '没有短信发送记录',
  statusOpts: [
    { value: '', label: '全部' },
    { value: '1', label: '已发送' },
    { value: '2', label: '失败' },
  ],
  sceneName: { register: '注册', login: '登录', reset: '找回密码', bind: '绑定手机', test: '测试' } as Record<string, string>,
};

export default function Sms() {
  const api = useApi();
  const invalidate = useInvalidate();
  const { can } = useSession();
  const q = useGet<SmsStatus>('/messaging/sms/status', undefined, { staleTime: 30_000 });
  const st = q.data;
  const provider = st?.providers.find((p) => p.name === st.provider);

  const test = async () => {
    const r = await formDialog<SmsLog>({
      title: T.testTitle,
      description: T.testDesc,
      submitText: T.test,
      fields: [
        { name: 'phone', label: T.phone, required: true, maxLength: 11, autoComplete: 'off', validate: (v) => (typeof v === 'string' && /^1\d{10}$/.test(v) ? undefined : T.badPhone) },
        { name: 'scene', label: T.scene, type: 'select', value: 'register', options: T.scenes },
      ],
      onSubmit: (v) => api.post<SmsLog>('/messaging/sms/test', { phone: v.phone, scene: v.scene }),
    });
    if (r) {
      if (r.status === 1) toast.success(T.sentOk);
      else toast.error(T.sentFail(r.error));
      invalidate('/messaging/sms');
    }
  };

  const used = st && st.daily_limit > 0 ? Math.min(1, st.today_sent / st.daily_limit) : 0;
  return (
    <>
      <Columns
        main={
          <Card
            title={T.status}
            sub={T.statusSub}
            tools={
              <span className="gp-row-actions">
                {can(P.systemConfig) && (
                  <ButtonLink size="sm" to={`/settings?tab=${encodeURIComponent('短信')}`} icon="settings">
                    {T.config}
                  </ButtonLink>
                )}
                {can(P.messagingEdit) && (
                  <Button size="sm" variant="primary" icon="send" disabled={!st || st.provider === 'off'} onClick={() => void test()}>
                    {T.test}
                  </Button>
                )}
              </span>
            }
          >
            {st && (
              <>
                <Descriptions
                  columns={2}
                  items={[
                    { label: T.provider, value: st.provider === 'off' ? <Tag tone="neutral">{T.off}</Tag> : (provider?.title ?? st.provider) },
                    { label: T.ready, value: st.ready ? <Tag tone="success">{T.readyYes}</Tag> : <Tag tone="warning">{T.readyNo}</Tag> },
                  ]}
                />
                {!st.ready && <Alert tone="warning">{T.readyNoHint}</Alert>}
              </>
            )}
          </Card>
        }
        side={
          <Card title={T.today}>
            {st && (
              <div className="ad-form-section" style={{ gap: 8 }}>
                <b style={{ fontSize: 24 }} className="pa-num">
                  {formatCount(st.today_sent)}
                </b>
                {st.daily_limit > 0 && <ProgressBar value={used} color={used >= 0.9 ? 'danger' : used >= 0.7 ? 'warning' : undefined} label={T.today} />}
                <span className="ad-hint">{T.limit(st.daily_limit)}</span>
              </div>
            )}
          </Card>
        }
      />
      <Logs />
    </>
  );
}

const FILTERS = { phone: '', scene: '', status: '', merchant_id: '', created_from: '', created_to: '' };

function Logs() {
  const list = useList<SmsLog, typeof FILTERS>('/messaging/sms/logs', { filters: FILTERS });
  const d = list.draft;
  const columns: Column<SmsLog>[] = [
    { key: 't', title: T.colTime, render: (r) => <span className="pa-num">{formatTime(r.created_at)}</span> },
    { key: 'p', title: T.colPhone, mono: true, render: (r) => r.phone_mask },
    { key: 's', title: T.colScene, render: (r) => T.sceneName[r.scene] ?? r.scene },
    { key: 'pv', title: T.colProvider, render: (r) => r.provider || '-' },
    { key: 'tpl', title: T.colTpl, render: (r) => <span className="ad-ellipsis pa-mono" title={r.template_id}>{r.template_id || '-'}</span> },
    { key: 'm', title: T.colMerchant, render: (r) => (r.merchant_id ? <MerchantLink id={r.merchant_id} /> : '-') },
    { key: 'st', title: T.colStatus, render: (r) => <Tag tone={SEND_TONE[r.status] ?? 'neutral'}>{r.status === 1 ? '已发送' : '失败'}</Tag> },
    { key: 'e', title: T.colError, wrap: true, render: (r) => r.error || '-' },
    { key: 'ip', title: T.colIp, mono: true, render: (r) => r.ip || '-' },
  ];
  return (
    <>
      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching && !list.loading}>
        <FormField layout="inline" label={T.fPhone}>
          <Input value={d.phone} inputMode="numeric" maxLength={11} placeholder={T.fPhonePh} onValueChange={(v) => list.setDraft('phone', digits(v))} />
        </FormField>
        <FormField layout="inline" label={T.fScene}>
          <Select value={d.scene} options={[{ value: '', label: '全部' }, ...T.scenes, { value: 'test', label: '测试' }]} onChange={(v) => list.setDraft('scene', v)} />
        </FormField>
        <FormField layout="inline" label={T.fStatus}>
          <Select value={d.status} options={T.statusOpts} onChange={(v) => list.setDraft('status', v)} />
        </FormField>
        <FormField layout="inline" label={T.fMerchant}>
          <Input value={d.merchant_id} inputMode="numeric" placeholder={T.fMerchant} onValueChange={(v) => list.setDraft('merchant_id', digits(v))} />
        </FormField>
        <FormField layout="inline" label={T.fTime}>
          <DateRangePicker
            value={{ from: d.created_from, to: d.created_to }}
            onChange={(r) => {
              list.setDraft('created_from', r.from);
              list.setDraft('created_to', r.to);
            }}
          />
        </FormField>
      </FilterBar>
      <Card title={T.logs}>
        <TableTools extra={<RefreshButton onClick={list.refetch} busy={list.fetching} />}>
          <span className="ad-tools-note" style={{ marginLeft: 0 }}>
            {T.logsNote}
          </span>
        </TableTools>
        <Table columns={columns} rowKey="id" empty={T.empty} caption={T.logs} {...list.tableProps} />
        <Pagination {...list.pagerProps} />
      </Card>
    </>
  );
}
