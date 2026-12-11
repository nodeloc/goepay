import {
  Button,
  Can,
  DateRangePicker,
  Empty,
  ErrorState,
  Icon,
  Pagination,
  SearchInput,
  Segmented,
  Select,
  Skeleton,
  StatusBadge,
  Tag,
  formatCount,
  formatMoney,
  formatRelative,
  formatTime,
  useApi,
  toast,
  useList,
  type SelectOption,
} from '@goepay/ui';
import { useEffect, useRef, useState } from 'react';
import { useSearchParams } from 'react-router';
import { formDialog } from '../../components/FormDialog';
import { merchantText } from '../../lib/options';
import { P } from '../../lib/perms';
import { listExtra, useDict, useInvalidate } from '../../lib/query';
import type { Complaint } from '../../lib/types';
import { ComplaintPanel } from './ComplaintPanel';
import './complaints.css';

/** 文案（对应 design/admin/Complaints.dc.html）。 */
const T = {
  title: '投诉列表',
  pending: (n: number) => `${formatCount(n)} 待处理`,
  search: '投诉单号 / 订单号 / 商户号',
  searchHelp: '纯数字 10 位以内按商户号、更长按订单号，其它按上游投诉单号精确查询',
  status: '状态',
  channel: '通道',
  allChannels: '全部通道',
  range: '投诉时间',
  statuses: [
    { value: '', label: '全部' },
    { value: '0', label: '待处理' },
    { value: '1', label: '处理中' },
    { value: '2', label: '已完成' },
  ],
  sync: '同步投诉',
  syncTitle: '从上游同步投诉',
  syncDesc: '向支持投诉接口的通道拉取最近 30 天的投诉（定时任务也会周期性执行）。不选通道则同步全部已开启的通道。',
  syncChannel: '通道',
  syncAll: '全部已开启的通道',
  syncSubmit: '开始同步',
  syncResult: (r: SyncResult) => `同步完成：${r.channels} 个通道，新增 ${r.created} 条，更新 ${r.updated} 条${r.failed ? `，${r.failed} 个通道失败` : ''}`,
  empty: '没有符合条件的投诉',
  pick: '在左侧选择一条投诉查看详情',
  count: (n: number) => `共 ${formatCount(n)} 条`,
};

interface SyncResult {
  channels: number;
  created: number;
  updated: number;
  failed: number;
  errors: { channel_id: number; channel_name: string; msg: string }[];
}

type Filters = { status: string; merchant_id: string; channel_id: string; trade_no: string; third_id: string; from: string; to: string };
const EMPTY: Filters = { status: '', merchant_id: '', channel_id: '', trade_no: '', third_id: '', from: '', to: '' };

/** 把统一搜索框的输入拆到对应的精确查询参数。 */
function splitKeyword(v: string): Pick<Filters, 'merchant_id' | 'trade_no' | 'third_id'> {
  const s = v.trim();
  if (!s) return { merchant_id: '', trade_no: '', third_id: '' };
  if (/^\d{1,10}$/.test(s)) return { merchant_id: s, trade_no: '', third_id: '' };
  if (/^\d{11,}$/.test(s)) return { merchant_id: '', trade_no: s, third_id: '' };
  return { merchant_id: '', trade_no: '', third_id: s };
}

export default function Complaints() {
  const api = useApi();
  const dict = useDict();
  const invalidate = useInvalidate();
  const [sp, setSp] = useSearchParams();
  const list = useList<Complaint, Filters>('/complaints', { filters: EMPTY });
  const extra = listExtra<{ status_counts: number[] }>(list);
  const counts = extra.status_counts;
  const selected = sp.get('id');
  const keywordNow = list.filters.merchant_id || list.filters.trade_no || list.filters.third_id;
  const [kw, setKw] = useState<{ base: string; value: string }>({ base: keywordNow, value: keywordNow });
  const keyword = kw.base === keywordNow ? kw.value : keywordNow;

  const scrollToDetail = useRef(false);
  const select = (id: number) => {
    setSp(
      (prev) => {
        const n = new URLSearchParams(prev);
        n.set('id', String(id));
        return n;
      },
      { replace: true },
    );
    // 窄屏时详情在列表下方，选中后（渲染完成再）滚动过去
    scrollToDetail.current = window.matchMedia('(max-width: 900px)').matches;
  };
  useEffect(() => {
    if (!scrollToDetail.current) return;
    scrollToDetail.current = false;
    document.getElementById('cp-detail')?.scrollIntoView({ behavior: 'smooth', block: 'start' });
  }, [selected]);

  const complaintChannels: SelectOption[] = [{ value: '', label: T.allChannels }, ...(dict?.channels ?? []).map((c) => ({ value: String(c.id), label: `#${c.id} ${c.name}` }))];

  // 后端只同步已开启的通道（指定已停用通道会 422），这里只列已开启的
  const syncChannels: SelectOption[] = (dict?.channels ?? []).filter((c) => c.status === 1).map((c) => ({ value: String(c.id), label: `#${c.id} ${c.name}` }));

  const sync = async () => {
    const r = await formDialog<SyncResult>({
      title: T.syncTitle,
      description: T.syncDesc,
      submitText: T.syncSubmit,
      fields: [{ name: 'channel_id', label: T.syncChannel, type: 'select', value: '', options: [{ value: '', label: T.syncAll }, ...syncChannels] }],
      onSubmit: (v) => api.post<SyncResult>('/complaints/sync', v.channel_id ? { channel_id: Number(v.channel_id) } : undefined),
    });
    if (!r) return;
    invalidate('/complaints', '/badges');
    if (r.failed > 0) toast.warning(T.syncResult(r), 8000);
    else toast.success(T.syncResult(r), 6000);
    for (const e of r.errors) toast.error(`${e.channel_name || `#${e.channel_id}`}：${e.msg}`, 10000);
  };

  const statusOpts = T.statuses.map((s, i) => ({ value: s.value, label: counts && i > 0 ? `${s.label} ${formatCount(counts[i - 1] ?? 0)}` : s.label }));

  return (
    <div className="cp-layout">
      <section className="pa-card cp-list" aria-label={T.title}>
        <div className="cp-list-head">
          <h2>{T.title}</h2>
          <div className="cp-head-end">
            {counts && counts[0] > 0 && <Tag tone="danger">{T.pending(counts[0])}</Tag>}
            <Can perm={P.complaintOperate}>
              <Button size="sm" icon="refresh" onClick={() => void sync()}>
                {T.sync}
              </Button>
            </Can>
          </div>
        </div>
        <SearchInput
          aria-label={T.search}
          placeholder={T.search}
          title={T.searchHelp}
          value={keyword}
          onValueChange={(v) => setKw({ base: keywordNow, value: v })}
          onSearch={(v) => list.setFilters(splitKeyword(v))}
        />
        <Segmented aria-label={T.status} className="gp-segmented-block" options={statusOpts} value={list.filters.status} onChange={(v) => list.setFilters({ status: v })} />
        <div className="cp-filters">
          <Select aria-label={T.channel} value={list.filters.channel_id} options={complaintChannels} onChange={(v) => list.setFilters({ channel_id: v })} />
          <DateRangePicker value={{ from: list.filters.from, to: list.filters.to }} onChange={(r) => list.setFilters({ from: r.from, to: r.to })} />
        </div>
        {list.loading ? (
          <div className="cp-items">
            {Array.from({ length: 4 }, (_, i) => (
              <Skeleton key={i} height={72} />
            ))}
          </div>
        ) : list.error && list.items.length === 0 ? (
          <ErrorState error={list.error} onRetry={list.refetch} />
        ) : list.items.length === 0 ? (
          <Empty>{T.empty}</Empty>
        ) : (
          <ul className="cp-items" aria-busy={list.fetching || undefined}>
            {list.items.map((c) => (
              <li key={c.id}>
                <button type="button" className="cp-item" aria-current={String(c.id) === selected} onClick={() => select(c.id)}>
                  <span className="cp-item-top">
                    <span>{c.title || c.kind || `#${c.id}`}</span>
                    <StatusBadge kind="complaint" value={c.status} />
                  </span>
                  <span className="cp-item-meta">
                    {merchantText(c.merchant_id, c.merchant_name)} · {formatMoney(c.amount)} · {c.channel_name || `#${c.channel_id}`}
                  </span>
                  <span className="cp-item-meta">
                    <Icon name="clock" />
                    <span className="pa-num">{formatTime(c.created_at)}</span> · {formatRelative(c.updated_at)}更新
                  </span>
                </button>
              </li>
            ))}
          </ul>
        )}
        {list.total > 0 && <Pagination {...list.pagerProps} onPageSizeChange={undefined} showJump={false} summary={T.count(list.total)} />}
      </section>

      <section id="cp-detail" className={selected ? 'pa-card cp-detail' : 'pa-card cp-detail cp-detail--empty'} aria-label="投诉详情">
        {selected ? (
          <ComplaintPanel key={selected} id={selected} />
        ) : (
          <div className="cp-empty-detail">
            <Empty>{T.pick}</Empty>
          </div>
        )}
      </section>
    </div>
  );
}
