import { DateRangePicker, FilterBar, FormField, IconButton, Input, Pagination, RowActions, Select, StatusBadge, Table, TableTools, TextLink, confirm, errorMessage, formatCount, formatTime, statusOptions, toast, useApi, useList, type Column } from '@goepay/ui';
import { toRange } from '../../lib/format';
import { useInvalidate } from '../../lib/query';
import type { NotifyTask } from '../../types';

const T = {
  tradeNo: '订单号',
  exact: '精确匹配',
  status: '投递状态',
  created: '创建时间',
  refresh: '刷新',
  total: (n: string) => `共 ${n} 条`,
  hint: '平台在订单支付成功后向异步通知地址投递结果；商户服务器返回 success 视为成功，失败会自动重试，超过次数后放弃',
  colTrade: '订单号',
  colStatus: '状态',
  colAttempts: '已尝试',
  colLastAt: '最近投递',
  colCode: 'HTTP 状态码',
  colError: '最近错误',
  colNext: '下次投递',
  colCreated: '创建时间',
  colAct: '操作',
  viewOrder: '查看订单',
  resend: '重发通知',
  resendTitle: '重新发送支付结果通知？',
  resendContent: (no: string) => `将再次向订单 ${no} 的异步通知地址投递支付结果。`,
  resendDone: '已加入通知队列',
  caption: '通知记录',
  empty: '没有符合条件的通知记录',
};

const FILTERS = { created_from: '', created_to: '', trade_no: '', status: '' };

/** 通知记录（GET /notify-tasks）：异步通知的投递状态，可手动重发。 */
export default function NotifyTasks() {
  const api = useApi();
  const invalidate = useInvalidate();
  const list = useList<NotifyTask, typeof FILTERS>('/notify-tasks', { filters: FILTERS });
  const d = list.draft;

  const resend = async (row: NotifyTask) => {
    if (!(await confirm({ title: T.resendTitle, content: T.resendContent(row.trade_no), confirmText: T.resend }))) return;
    try {
      await api.post(`/orders/${row.trade_no}/renotify`, {});
      toast.success(T.resendDone);
      invalidate('/notify-tasks', '/orders');
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const columns: Column<NotifyTask>[] = [
    {
      key: 'trade_no',
      title: T.colTrade,
      render: (r) => (
        <TextLink to={`/orders/${r.trade_no}`} mono>
          {r.trade_no}
        </TextLink>
      ),
    },
    { key: 'status', title: T.colStatus, render: (r) => <StatusBadge kind="notify" value={r.status} /> },
    { key: 'attempts', title: T.colAttempts, align: 'right' },
    { key: 'last_at', title: T.colLastAt, render: (r) => formatTime(r.last_at) },
    { key: 'last_code', title: T.colCode, mono: true, render: (r) => r.last_code || '-' },
    {
      key: 'last_error',
      title: T.colError,
      render: (r) => (
        <span className="mc-ellipsis mc-ellipsis--wide" title={r.last_error}>
          {r.last_error || '-'}
        </span>
      ),
    },
    { key: 'next_at', title: T.colNext, render: (r) => (r.status === 0 ? formatTime(r.next_at) : '-') },
    { key: 'created_at', title: T.colCreated, render: (r) => formatTime(r.created_at) },
    {
      key: 'act',
      title: T.colAct,
      actions: true,
      render: (r) => (
        <RowActions
          items={[
            { key: 'order', label: T.viewOrder, icon: 'eye', to: `/orders/${r.trade_no}` },
            { key: 'resend', label: T.resend, icon: 'send', onSelect: () => void resend(r) },
          ]}
        />
      ),
    },
  ];

  return (
    <>
      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching}>
        <FormField layout="inline" label={T.tradeNo}>
          <Input name="trade_no" autoComplete="off" spellCheck={false} placeholder={T.exact} value={d.trade_no} onValueChange={(v) => list.setDraft('trade_no', v.trim())} />
        </FormField>
        <FormField layout="inline" label={T.status}>
          <Select options={statusOptions('notify')} value={d.status} onChange={(v) => list.setDraft('status', v)} />
        </FormField>
        <FormField layout="inline" label={T.created}>
          <DateRangePicker
            style={{ flex: 1 }}
            value={toRange(d)}
            onChange={(r) => {
              list.setDraft('created_from', r.from);
              list.setDraft('created_to', r.to);
            }}
          />
        </FormField>
      </FilterBar>

      <div className="pa-card">
        <TableTools extra={<IconButton icon="refresh" size="sm" label={T.refresh} onClick={list.refetch} />}>
          <span className="mc-summary">
            {!list.loading && !list.error && <span>{T.total(formatCount(list.total))}</span>}
            <span>{T.hint}</span>
          </span>
        </TableTools>
        <Table caption={T.caption} columns={columns} rowKey="id" empty={T.empty} {...list.tableProps} />
        <Pagination {...list.pagerProps} />
      </div>
    </>
  );
}
