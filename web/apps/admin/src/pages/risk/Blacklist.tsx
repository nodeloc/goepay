import { Button, Card, FilterBar, FormField, Input, Pagination, Select, StatusBadge, Table, TableTools, Tag, confirm, errorMessage, formatTime, statusOptions, toast, useApi, useList, type Column } from '@goepay/ui';
import { RefreshButton } from '../../components/Bits';
import { formDialog } from '../../components/FormDialog';
import { useInvalidate } from '../../lib/query';
import type { BlacklistItem } from '../../lib/types';

const T = {
  kind: '类型',
  keyword: '关键字',
  keywordPh: 'IP 或支付账号',
  add: '添加黑名单',
  caption: '黑名单',
  colKind: '类型',
  colContent: '内容',
  colRemark: '备注',
  colExpire: '过期时间',
  colCreated: '添加时间',
  colAct: '操作',
  forever: '永久',
  expired: '已过期',
  remove: '移除',
  removeTitle: (c: string) => `从黑名单移除「${c}」？`,
  removeContent: '移除后该支付账号 / IP 可以立即重新下单。',
  removeOk: '已移除',
  empty: '黑名单为空',
  note: '黑名单中的买家支付账号或下单 IP 会被拒绝下单；同类型同内容重复添加会覆盖备注与过期时间。',
  addTitle: '添加黑名单',
  fKind: '类型',
  fContent: '内容',
  fContentHelpIp: '合法的 IPv4 / IPv6 地址',
  fContentHelpAcc: '买家支付账号（如支付宝账号、openid）',
  fRemark: '备注',
  fExpire: '有效期',
  fDays: '天数',
  expireOpts: [
    { value: '0', label: '永久' },
    { value: '1', label: '1 天' },
    { value: '7', label: '7 天' },
    { value: '30', label: '30 天' },
    { value: '90', label: '90 天' },
    { value: '365', label: '1 年' },
    { value: 'custom', label: '自定义天数' },
  ],
  daysBad: '请输入 1 ~ 3650 之间的天数',
  addOk: '已添加到黑名单',
};

export default function Blacklist() {
  const api = useApi();
  const invalidate = useInvalidate();
  const list = useList<BlacklistItem>('/blacklist', { filters: { kind: '', keyword: '' } });
  const { draft, setDraft } = list;

  const add = async () => {
    const r = await formDialog({
      title: T.addTitle,
      submitText: T.add,
      fields: [
        { name: 'kind', label: T.fKind, type: 'radio', value: '1', options: statusOptions('blacklistKind', false) },
        { name: 'content', label: T.fContent, required: true, maxLength: 128, help: `${T.fContentHelpIp}；或${T.fContentHelpAcc}` },
        { name: 'remark', label: T.fRemark, maxLength: 200 },
        { name: 'expire', label: T.fExpire, type: 'select', value: '0', options: T.expireOpts },
        {
          name: 'days',
          label: T.fDays,
          type: 'number',
          suffix: '天',
          required: true,
          visible: (v) => v.expire === 'custom',
          validate: (v) => (Number(v) >= 1 && Number(v) <= 3650 ? undefined : T.daysBad),
        },
      ],
      onSubmit: (v) =>
        api.post<BlacklistItem>('/blacklist', {
          kind: Number(v.kind),
          content: v.content,
          remark: v.remark || '',
          expire_days: Number(v.expire === 'custom' ? v.days : v.expire),
        }),
    });
    if (r) {
      toast.success(T.addOk);
      invalidate('/blacklist');
    }
  };

  const remove = async (b: BlacklistItem) => {
    if (!(await confirm({ title: T.removeTitle(b.content), content: T.removeContent, confirmText: T.remove, tone: 'danger' }))) return;
    try {
      await api.delete(`/blacklist/${b.id}`);
      toast.success(T.removeOk);
      invalidate('/blacklist');
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const columns: Column<BlacklistItem>[] = [
    { key: 'kind', title: T.colKind, render: (r) => <StatusBadge kind="blacklistKind" value={r.kind} plain /> },
    { key: 'content', title: T.colContent, mono: true, render: (r) => <span className="ad-break">{r.content}</span> },
    { key: 'remark', title: T.colRemark, wrap: true, render: (r) => r.remark || '-' },
    {
      key: 'expire_at',
      title: T.colExpire,
      render: (r) =>
        r.expire_at ? (
          <span className="gp-row-actions">
            {formatTime(r.expire_at)}
            {r.expired && <Tag tone="neutral">{T.expired}</Tag>}
          </span>
        ) : (
          T.forever
        ),
    },
    { key: 'created_at', title: T.colCreated, render: (r) => formatTime(r.created_at) },
    {
      key: 'act',
      title: T.colAct,
      render: (r) => (
        <Button size="sm" variant="text" onClick={() => void remove(r)} aria-label={`${T.remove} ${r.content}`}>
          {T.remove}
        </Button>
      ),
    },
  ];

  return (
    <>
      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching}>
        <FormField layout="inline" label={T.kind}>
          <Select value={draft.kind} options={statusOptions('blacklistKind')} onChange={(v) => setDraft('kind', v)} />
        </FormField>
        <FormField layout="inline" label={T.keyword}>
          <Input value={draft.keyword} placeholder={T.keywordPh} onValueChange={(v) => setDraft('keyword', v)} />
        </FormField>
      </FilterBar>
      <Card>
        <TableTools extra={<RefreshButton onClick={list.refetch} busy={list.fetching} />}>
          <Button size="sm" variant="primary" icon="plus" onClick={() => void add()}>
            {T.add}
          </Button>
          <span className="ad-tools-note">{T.note}</span>
        </TableTools>
        <Table columns={columns} rowKey="id" {...list.tableProps} empty={T.empty} caption={T.caption} />
        <Pagination {...list.pagerProps} />
      </Card>
    </>
  );
}
