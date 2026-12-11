import { Button, ButtonLink, Can, Card, RowActions, Table, TableTools, Tag, TextLink, confirm, errorMessage, formatCount, formatMoney, formatRate, formatTime, toast, useApi, useSession, type Column, type MenuEntry } from '@goepay/ui';
import { RefreshButton } from '../../components/Bits';
import { formDialog, type DialogField, type FormValues } from '../../components/FormDialog';
import { P } from '../../lib/perms';
import { useGet, useInvalidate } from '../../lib/query';
import type { Group } from '../../lib/types';

const T = {
  title: '商户组',
  add: '新增商户组',
  edit: '编辑商户组',
  rules: '支付规则',
  del: '删除',
  delTitle: (n: string) => `删除商户组「${n}」？`,
  delContent: '组下没有商户时才能删除；删除后该组的支付规则一并移除。',
  deleted: '已删除',
  saved: '已保存',
  created: '已创建',
  id: 'ID',
  name: '名称',
  remark: '备注',
  sort: '排序',
  count: '商户数',
  overrides: '结算 / 代付覆盖',
  createdAt: '创建时间',
  act: '操作',
  defaultTag: '默认',
  inherit: '沿用系统设置',
  more: '商户组操作',
  note: '商户组决定商户可用的支付方式与通道（支付规则），并可覆盖结算 / 代付费率；ID 0 是默认组，可以编辑但不能删除。',
  sectionBasic: '基本信息',
  sortHelp: '数字越小越靠前',
  settleRate: '结算费率（%）',
  transferRate: '代付费率（%）',
  settleFeeMin: '结算手续费下限（元）',
  settleFeeMax: '结算手续费上限（元）',
  settleMin: '最低结算金额（元）',
  transferFeeMin: '代付手续费下限（元）',
  overrideHelp: '留空表示沿用系统设置',
  badRate: '请输入 0 ~ 100 之间的数，最多两位小数',
  badMoney: '请输入正确的金额（最多两位小数）',
};

/** settings 里可覆盖的键（文档第 9 节）。 */
export const OVERRIDES: { key: string; label: string; kind: 'bp' | 'amount' }[] = [
  { key: 'settle_rate_bp', label: T.settleRate, kind: 'bp' },
  { key: 'settle_fee_min', label: T.settleFeeMin, kind: 'amount' },
  { key: 'settle_fee_max', label: T.settleFeeMax, kind: 'amount' },
  { key: 'settle_min_amount', label: T.settleMin, kind: 'amount' },
  { key: 'transfer_rate_bp', label: T.transferRate, kind: 'bp' },
  { key: 'transfer_fee_min', label: T.transferFeeMin, kind: 'amount' },
];

const MONEY = /^\d+(\.\d{1,2})?$/;

/** 新增 / 编辑商户组的弹窗字段。 */
function groupFields(g?: Group): DialogField[] {
  return [
    { name: 'name', label: T.name, required: true, maxLength: 64, value: g?.name ?? '' },
    { name: 'remark', label: T.remark, maxLength: 200, value: g?.remark ?? '' },
    { name: 'sort', label: T.sort, type: 'number', value: String(g?.sort ?? 0), help: T.sortHelp },
    ...OVERRIDES.map<DialogField>((o) => ({
      name: o.key,
      label: o.label,
      value: g?.settings?.[o.key] ?? '',
      placeholder: T.overrideHelp,
      suffix: o.kind === 'bp' ? '%' : '元',
      validate: (v) => {
        const s = typeof v === 'string' ? v.trim() : '';
        if (!s) return undefined;
        if (!MONEY.test(s)) return o.kind === 'bp' ? T.badRate : T.badMoney;
        if (o.kind === 'bp' && Number(s) > 100) return T.badRate;
        return undefined;
      },
    })),
  ];
}

function groupBody(v: FormValues) {
  const settings: Record<string, string | null> = {};
  for (const o of OVERRIDES) {
    const s = String(v[o.key] ?? '').trim();
    settings[o.key] = s === '' ? null : s;
  }
  return { name: v.name, remark: v.remark, sort: Number(v.sort || 0), settings };
}

export function overrideText(settings: Record<string, string> | null | undefined): string {
  const parts = OVERRIDES.filter((o) => settings?.[o.key] !== undefined && settings?.[o.key] !== '').map((o) => {
    const val = settings![o.key];
    return `${o.label.replace(/（.*）/, '')} ${o.kind === 'bp' ? formatRate(val) : formatMoney(val)}`;
  });
  return parts.length ? parts.join('，') : T.inherit;
}

/** 新增 / 编辑商户组（GroupDetail 也用）。 */
export function useGroupEditor() {
  const api = useApi();
  const invalidate = useInvalidate();
  return async (g?: Group) => {
    const r = await formDialog<Group>({
      title: g ? `${T.edit}「${g.name}」` : T.add,
      width: 560,
      fields: groupFields(g),
      onSubmit: (v) => (g ? api.put<Group>(`/groups/${g.id}`, groupBody(v)) : api.post<Group>('/groups', groupBody(v))),
    });
    if (r) {
      toast.success(g ? T.saved : T.created);
      invalidate('/groups', '/dict', '/merchants');
    }
    return r;
  };
}

export default function Groups() {
  const api = useApi();
  const q = useGet<{ items: Group[] }>('/groups');
  const invalidate = useInvalidate();
  const { can } = useSession();
  const editGroup = useGroupEditor();
  const canEdit = can(P.merchantEdit);

  const del = async (g: Group) => {
    if (!(await confirm({ title: T.delTitle(g.name), content: T.delContent, tone: 'danger', confirmText: T.del }))) return;
    try {
      await api.delete(`/groups/${g.id}`);
      toast.success(T.deleted);
      invalidate('/groups', '/dict');
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const actions = (g: Group): MenuEntry[] => [
    { key: 'rules', label: T.rules, icon: 'api', to: `/merchant-groups/${g.id}` },
    ...(canEdit
      ? ([
          { key: 'edit', label: T.edit, icon: 'edit', onSelect: () => void editGroup(g) },
          { type: 'separator', key: 's' },
          { key: 'del', label: T.del, icon: 'trash', danger: true, disabled: g.is_default || g.merchant_count > 0, onSelect: () => void del(g) },
        ] as MenuEntry[])
      : []),
  ];

  const columns: Column<Group>[] = [
    { key: 'id', title: T.id, mono: true, width: 60, render: (g) => g.id },
    {
      key: 'name',
      title: T.name,
      render: (g) => (
        <span className="gp-copy">
          <TextLink to={`/merchant-groups/${g.id}`}>{g.name}</TextLink>
          {g.is_default && <Tag tone="info" plain>{T.defaultTag}</Tag>}
        </span>
      ),
    },
    { key: 'remark', title: T.remark, wrap: true, render: (g) => g.remark || '-' },
    { key: 'count', title: T.count, align: 'right', render: (g) => <TextLink to={`/merchants?group_id=${g.id}`}>{formatCount(g.merchant_count)}</TextLink> },
    { key: 'ov', title: T.overrides, wrap: true, render: (g) => <span className={Object.keys(g.settings ?? {}).length ? undefined : 'ad-muted'}>{overrideText(g.settings)}</span> },
    { key: 'sort', title: T.sort, align: 'right', render: (g) => g.sort },
    { key: 'ct', title: T.createdAt, render: (g) => <span className="pa-num">{formatTime(g.created_at)}</span> },
    {
      key: 'act',
      title: T.act,
      align: 'right',
      width: 140,
      render: (g) => (
        <span className="gp-row-actions">
          <ButtonLink size="sm" to={`/merchant-groups/${g.id}`}>
            {T.rules}
          </ButtonLink>
          <RowActions items={actions(g)} label={T.more} />
        </span>
      ),
    },
  ];

  return (
    <Card>
      <TableTools extra={<RefreshButton onClick={() => void q.refetch()} busy={q.isFetching} />}>
        <Can perm={P.merchantEdit}>
          <Button size="sm" variant="primary" icon="plus" onClick={() => void editGroup()}>
            {T.add}
          </Button>
        </Can>
        <span className="ad-tools-note">{T.note}</span>
      </TableTools>
      <Table columns={columns} rowKey="id" rows={q.data?.items} loading={q.isPending} fetching={q.isFetching} error={q.error} onRetry={() => void q.refetch()} caption={T.title} />
    </Card>
  );
}
