import {
  Alert,
  Button,
  Card,
  Descriptions,
  Input,
  PayMethod,
  Select,
  Table,
  Tag,
  TextLink,
  errorMessage,
  formatCount,
  formatTime,
  toast,
  useApi,
  usePageMeta,
  useSession,
  type Column,
} from '@goepay/ui';
import { useState } from 'react';
import { useParams } from 'react-router';
import { Async, DetailHead } from '../../components/Layout';
import { channelOptions } from '../../lib/options';
import { P } from '../../lib/perms';
import { useDict, useGet, useInvalidate } from '../../lib/query';
import type { Dict, Group, GroupRule, Roll } from '../../lib/types';
import { overrideText, useGroupEditor } from './Groups';
import './merchants.css';

const T = {
  title: '商户组详情',
  crumbs: ['商户管理', '商户组', '支付规则'],
  back: '返回商户组列表',
  defaultTag: '默认组',
  edit: '编辑',
  info: '基本信息',
  id: 'ID',
  remark: '备注',
  count: '商户数',
  viewMerchants: '查看商户',
  overrides: '结算 / 代付覆盖',
  created: '创建时间',
  rules: '支付规则',
  rulesSub: '为每个支付方式指定该组商户的选路方式与分成比例；「默认」表示不单独配置（等同自动选路、使用通道费率）。',
  payType: '支付方式',
  mode: '选路方式',
  target: '通道 / 轮询组',
  rate: '分成比例（%）',
  ratePh: '使用通道费率',
  modeDefault: '默认（自动）',
  pickChannel: '请选择通道',
  pickRoll: '请选择轮询组',
  noTarget: '-',
  save: '保存规则',
  reset: '撤销修改',
  saved: '支付规则已保存',
  dirty: '有未保存的修改',
  needChannel: (n: string) => `「${n}」请选择通道`,
  needRoll: (n: string) => `「${n}」请选择轮询组`,
  badRate: (n: string) => `「${n}」的分成比例须为 0 ~ 100，最多两位小数`,
  modeAria: (n: string) => `${n} 选路方式`,
  targetAria: (n: string) => `${n} 通道或轮询组`,
  rateAria: (n: string) => `${n} 分成比例`,
  disabledPt: '已停用',
};

interface Row {
  pay_type_id: number;
  name: string;
  show: string;
  /** 'default' 表示不配置；否则为 rule_mode 0~3 */
  mode: string;
  channel_id: string;
  roll_id: string;
  rate_bp: string;
}

function toRows(rules: GroupRule[]): Row[] {
  return rules.map((r) => ({
    pay_type_id: r.pay_type_id,
    name: r.pay_type_name,
    show: r.pay_type_show_name,
    mode: r.explicit ? String(r.mode) : 'default',
    channel_id: r.channel_id ? String(r.channel_id) : '',
    roll_id: r.roll_id ? String(r.roll_id) : '',
    rate_bp: r.rate_bp ?? '',
  }));
}

export default function GroupDetail() {
  const { id = '' } = useParams();
  usePageMeta({ title: `${T.title} ${id}`, crumbs: T.crumbs });
  const q = useGet<{ group: Group; rules: GroupRule[] }>(`/groups/${id}`);
  return <Async query={q}>{(d) => <View group={d.group} rules={d.rules} />}</Async>;
}

function View({ group, rules }: { group: Group; rules: GroupRule[] }) {
  const { can } = useSession();
  const editGroup = useGroupEditor();
  return (
    <>
      <DetailHead
        back="/merchant-groups"
        backLabel={T.back}
        title={group.name}
        tags={
          <>
            <span className="pa-mono ad-muted">#{group.id}</span>
            {group.is_default && <Tag tone="info" plain>{T.defaultTag}</Tag>}
          </>
        }
        sub={group.remark || undefined}
        actions={
          can(P.merchantEdit) ? (
            <Button icon="edit" onClick={() => void editGroup(group)}>
              {T.edit}
            </Button>
          ) : undefined
        }
      />
      <Card title={T.info}>
        <Descriptions
          columns={2}
          items={[
            { label: T.id, value: group.id, mono: true },
            { label: T.count, value: <TextLink to={`/merchants?group_id=${group.id}`}>{formatCount(group.merchant_count)}</TextLink> },
            { label: T.overrides, value: overrideText(group.settings), wide: true },
            { label: T.created, value: formatTime(group.created_at) },
          ]}
        />
      </Card>
      <RulesEditor key={JSON.stringify(rules)} groupId={group.id} rules={rules} editable={can(P.merchantEdit)} />
    </>
  );
}

const RATE = /^\d+(\.\d{1,2})?$/;

function targetOptions(dict: Dict | undefined, rolls: Roll[] | undefined, r: Row) {
  if (r.mode === '2') return channelOptions(dict, false, r.pay_type_id);
  if (r.mode === '3') return (rolls ?? []).filter((x) => x.pay_type_id === r.pay_type_id).map((x) => ({ value: String(x.id), label: `${x.name}${x.status ? '' : '（已停用）'}` }));
  return [];
}

function RulesEditor({ groupId, rules, editable }: { groupId: number; rules: GroupRule[]; editable: boolean }) {
  const api = useApi();
  const dict = useDict();
  const invalidate = useInvalidate();
  const rolls = useGet<{ items: Roll[] }>('/rolls', undefined, { enabled: editable }).data?.items;
  const [initial] = useState(() => toRows(rules));
  const [rows, setRows] = useState(initial);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const dirty = JSON.stringify(rows) !== JSON.stringify(initial);
  const patch = (id: number, p: Partial<Row>) => {
    setError(null);
    setRows((rs) => rs.map((r) => (r.pay_type_id === id ? { ...r, ...p } : r)));
  };

  const modeOptions = [{ value: 'default', label: T.modeDefault }, ...(dict?.enums.rule_mode ?? []).map((o) => ({ value: String(o.value), label: o.label }))];

  const save = async () => {
    setError(null);
    const out: Record<string, unknown>[] = [];
    for (const r of rows) {
      if (r.mode === 'default') continue;
      const rate = r.rate_bp.trim();
      if (rate && (!RATE.test(rate) || Number(rate) > 100)) return setError(T.badRate(r.show));
      const item: Record<string, unknown> = { pay_type_id: r.pay_type_id, mode: Number(r.mode), rate_bp: rate === '' ? null : rate };
      if (r.mode === '2') {
        if (!r.channel_id) return setError(T.needChannel(r.show));
        item.channel_id = Number(r.channel_id);
      }
      if (r.mode === '3') {
        if (!r.roll_id) return setError(T.needRoll(r.show));
        item.roll_id = Number(r.roll_id);
      }
      out.push(item);
    }
    setBusy(true);
    try {
      await api.put(`/groups/${groupId}/rules`, { rules: out });
      toast.success(T.saved);
      invalidate('/groups');
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  const columns: Column<Row>[] = [
    {
      key: 'pt',
      title: T.payType,
      render: (r) => (
        <span className="gp-copy">
          <PayMethod name={r.name} showName={r.show} />
          {dict?.pay_types.find((p) => p.id === r.pay_type_id)?.status === 0 && <Tag tone="neutral">{T.disabledPt}</Tag>}
        </span>
      ),
    },
    {
      key: 'mode',
      title: T.mode,
      width: 180,
      render: (r) => <Select aria-label={T.modeAria(r.show)} value={r.mode} options={modeOptions} disabled={!editable} onChange={(v) => patch(r.pay_type_id, { mode: v })} />,
    },
    {
      key: 'target',
      title: T.target,
      width: 260,
      render: (r) =>
        r.mode === '2' || r.mode === '3' ? (
          <Select
            aria-label={T.targetAria(r.show)}
            value={r.mode === '2' ? r.channel_id : r.roll_id}
            options={targetOptions(dict, rolls, r)}
            placeholder={r.mode === '2' ? T.pickChannel : T.pickRoll}
            disabled={!editable}
            invalid={!(r.mode === '2' ? r.channel_id : r.roll_id) && Boolean(error)}
            onChange={(v) => patch(r.pay_type_id, r.mode === '2' ? { channel_id: v } : { roll_id: v })}
          />
        ) : (
          <span className="ad-muted">{T.noTarget}</span>
        ),
    },
    {
      key: 'rate',
      title: T.rate,
      width: 180,
      render: (r) =>
        r.mode === 'default' || r.mode === '0' ? (
          <span className="ad-muted">{T.noTarget}</span>
        ) : (
          <Input aria-label={T.rateAria(r.show)} value={r.rate_bp} suffix="%" inputMode="decimal" placeholder={T.ratePh} disabled={!editable} onValueChange={(v) => patch(r.pay_type_id, { rate_bp: v.replace(/[^\d.]/g, '') })} />
        ),
    },
  ];

  return (
    <Card
      title={T.rules}
      sub={T.rulesSub}
      footer={
        editable ? (
          <div className="mx-rule-row" style={{ justifyContent: 'flex-end', width: '100%' }}>
            {dirty && <span className="ad-hint">{T.dirty}</span>}
            <Button disabled={!dirty || busy} onClick={() => setRows(initial)}>
              {T.reset}
            </Button>
            <Button variant="primary" loading={busy} disabled={!dirty} onClick={() => void save()}>
              {T.save}
            </Button>
          </div>
        ) : undefined
      }
    >
      <Table columns={columns} rowKey="pay_type_id" rows={rows} />
      {error && <Alert tone="danger">{error}</Alert>}
    </Card>
  );
}
