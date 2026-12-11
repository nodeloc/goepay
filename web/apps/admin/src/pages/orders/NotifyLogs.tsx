import {
  Button,
  Card,
  DateRangePicker,
  FilterBar,
  FormField,
  Input,
  Pagination,
  Select,
  StatusBadge,
  Table,
  TableTools,
  TwoLine,
  confirm,
  errorMessage,
  formatTime,
  statusOptions,
  toast,
  useApi,
  useList,
  useSession,
  type Column,
} from '@goepay/ui';
import { MerchantLink, OrderLink, RefreshButton } from '../../components/Bits';
import { formDialog } from '../../components/FormDialog';
import { P } from '../../lib/perms';
import { useInvalidate } from '../../lib/query';
import type { NotifyTask } from '../../lib/types';

/** 文案：通知记录（无设计稿，沿用订单列表的设计语言）。 */
const T = {
  tradeNo: '订单号',
  merchant: '商户号',
  status: '通知状态',
  time: '创建时间',
  defaultRange: '未指定时间时默认最近 7 天',
  resendFailed: '批量重发已放弃的通知',
  resendFailedDesc: '把指定范围内「已放弃」的通知重新排入投递队列（按订单创建日期，默认最近 3 天）。',
  rfMerchant: '商户号',
  rfMerchantHelp: '留空表示全部商户',
  rfFrom: '开始日期',
  rfTo: '结束日期',
  rfDateHelp: '格式 YYYY-MM-DD',
  rfLimit: '最多条数',
  rfLimitHelp: '默认 200，最大 500',
  rfDone: (n: number, f: number) => `已重新排队 ${n} 条${f ? `，失败 ${f} 条` : ''}`,
  colTrade: '订单号',
  colMerchant: '商户',
  colStatus: '状态',
  colAttempts: '次数',
  colLast: '最近通知',
  colNext: '下次重试',
  colCode: 'HTTP 状态',
  colError: '最近返回 / 错误',
  colCreated: '创建时间',
  colAct: '操作',
  resend: '重发',
  resendTitle: '重发通知',
  resendContent: (t: string) => `把订单 ${t} 的异步通知重新排入投递队列。`,
  resendOk: '已重新排入通知队列',
  badDate: '日期格式应为 YYYY-MM-DD',
};

const FILTERS = { trade_no: '', merchant_id: '', status: '', from: '', to: '' };
const DATE = /^\d{4}-\d{2}-\d{2}$/;

export default function NotifyLogs() {
  const api = useApi();
  const { can } = useSession();
  const invalidate = useInvalidate();
  const list = useList<NotifyTask, typeof FILTERS>('/notify-tasks', { filters: FILTERS });
  const d = list.draft;

  const resend = async (n: NotifyTask) => {
    if (!(await confirm({ title: T.resendTitle, content: T.resendContent(n.trade_no), confirmText: T.resend }))) return;
    try {
      await api.post(`/notify-tasks/${n.id}/resend`);
      toast.success(T.resendOk);
      invalidate('/notify-tasks', `/orders/${n.trade_no}`);
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const resendFailed = async () => {
    const r = await formDialog<{ resent: number; failed: number }>({
      title: T.resendFailed,
      description: T.resendFailedDesc,
      submitText: '重发',
      fields: [
        { name: 'merchant_id', label: T.rfMerchant, type: 'number', help: T.rfMerchantHelp, value: list.filters.merchant_id },
        { name: 'from', label: T.rfFrom, placeholder: '默认 2 天前', help: T.rfDateHelp, validate: (v) => (v && !DATE.test(String(v)) ? T.badDate : undefined) },
        { name: 'to', label: T.rfTo, placeholder: '默认今天', help: T.rfDateHelp, validate: (v) => (v && !DATE.test(String(v)) ? T.badDate : undefined) },
        { name: 'limit', label: T.rfLimit, type: 'number', value: '200', help: T.rfLimitHelp },
      ],
      onSubmit: (v) =>
        api.post<{ resent: number; failed: number }>('/notify-tasks/resend-failed', {
          merchant_id: v.merchant_id ? Number(v.merchant_id) : undefined,
          from: v.from || undefined,
          to: v.to || undefined,
          limit: v.limit ? Number(v.limit) : undefined,
        }),
    });
    if (r) {
      (r.failed ? toast.warning : toast.success)(T.rfDone(r.resent, r.failed));
      invalidate('/notify-tasks');
    }
  };

  const columns: Column<NotifyTask>[] = [
    { key: 'trade_no', title: T.colTrade, render: (n) => <OrderLink tradeNo={n.trade_no} /> },
    { key: 'merchant', title: T.colMerchant, render: (n) => <MerchantLink id={n.merchant_id} name={n.merchant_name} /> },
    { key: 'status', title: T.colStatus, render: (n) => <StatusBadge kind="notify" value={n.status} /> },
    { key: 'attempts', title: T.colAttempts, align: 'right', render: (n) => n.attempts },
    {
      key: 'last',
      title: T.colLast,
      subTitle: T.colNext,
      render: (n) => <TwoLine top={<span className="pa-num">{formatTime(n.last_at)}</span>} bottom={<span className="pa-num">{n.status === 0 ? formatTime(n.next_at) : '-'}</span>} />,
    },
    { key: 'code', title: T.colCode, mono: true, render: (n) => (n.last_code ? n.last_code : '-') },
    { key: 'error', title: T.colError, render: (n) => <span className="pa-mono ad-ellipsis" title={n.last_error}>{n.last_error || (n.status === 1 ? 'success' : '-')}</span> },
    { key: 'created', title: T.colCreated, render: (n) => <span className="pa-num">{formatTime(n.created_at)}</span> },
    {
      key: 'act',
      title: T.colAct,
      render: (n) =>
        can(P.orderOperate) ? (
          <Button size="sm" variant="text" icon="send" onClick={() => void resend(n)}>
            {T.resend}
          </Button>
        ) : (
          '-'
        ),
    },
  ];

  return (
    <>
      <FilterBar onSubmit={list.submit} onReset={list.reset} loading={list.fetching}>
        <FormField layout="inline" label={T.tradeNo}>
          <Input value={d.trade_no} placeholder={T.tradeNo} maxLength={64} onValueChange={(v) => list.setDraft('trade_no', v.trim())} />
        </FormField>
        <FormField layout="inline" label={T.merchant}>
          <Input value={d.merchant_id} placeholder={T.merchant} inputMode="numeric" onValueChange={(v) => list.setDraft('merchant_id', v.replace(/\D/g, ''))} />
        </FormField>
        <FormField layout="inline" label={T.status}>
          <Select value={d.status} options={statusOptions('notify')} onChange={(v) => list.setDraft('status', v)} />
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
          {can(P.orderOperate) && (
            <Button size="sm" variant="soft" icon="send" onClick={() => void resendFailed()}>
              {T.resendFailed}
            </Button>
          )}
          {!list.filters.from && !list.filters.to && <span className="ad-tools-note gp-hide-narrow">{T.defaultRange}</span>}
        </TableTools>
        <Table columns={columns} rowKey="id" {...list.tableProps} caption="通知记录" />
        <Pagination {...list.pagerProps} />
      </Card>
    </>
  );
}
