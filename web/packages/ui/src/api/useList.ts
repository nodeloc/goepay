import { keepPreviousData, useQuery, type UseQueryResult } from '@tanstack/react-query';
import { useCallback, useMemo, useState } from 'react';
import { useSearchParams } from 'react-router';
import type { ApiClient, Paged, QueryParams } from './client';
import { useApi } from './query';

export type ListFilters = Record<string, string>;

export interface UseListOptions<F extends ListFilters> {
  /**
   * 过滤项及其默认值（都是字符串；空串表示不过滤）。只有在这里声明的键才会与 URL 同步。
   * 例：`{ status: '', merchant_id: '', from: '', to: '' }`
   */
  filters?: F;
  /** 默认每页条数，默认 20（后端上限 100） */
  pageSize?: number;
  /** 附加到每次请求但不进 URL 的固定参数 */
  params?: QueryParams;
  /** 同一页面有多个列表时用于区分 URL 参数，如 `prefix: 'r_'` */
  prefix?: string;
  /** 为 false 时暂不请求 */
  enabled?: boolean;
  /** 指定客户端；默认取 ApiProvider 注入的 */
  client?: ApiClient;
  /** 自动轮询间隔（毫秒） */
  refetchInterval?: number;
}

export interface UseListResult<T, F extends ListFilters> {
  /** 当前页数据（加载中为 []） */
  items: T[];
  total: number;
  page: number;
  pageSize: number;
  /** 已生效（已同步到 URL、已用于请求）的过滤项 */
  filters: F;
  /** 筛选栏里尚未提交的编辑值 */
  draft: F;
  /** 修改草稿中的一项（不触发请求） */
  setDraft: <K extends keyof F>(key: K, value: F[K]) => void;
  /** 提交草稿：写入 URL、回到第 1 页并请求（绑到「查询」按钮 / 表单 submit） */
  submit: () => void;
  /** 清空全部过滤项（绑到「重置」按钮） */
  reset: () => void;
  /** 立即生效地修改过滤项（分段选择、状态快捷筛选用），回到第 1 页 */
  setFilters: (patch: Partial<F>) => void;
  setPage: (page: number) => void;
  setPageSize: (size: number) => void;
  /** 首次加载（还没有任何数据） */
  loading: boolean;
  /** 任意一次请求进行中（含翻页、刷新） */
  fetching: boolean;
  error: unknown;
  refetch: () => void;
  /** 原始 React Query 结果 */
  query: UseQueryResult<Paged<T>>;
  /** 直接展开到 <Table>：`rows / loading / fetching / error / onRetry` */
  tableProps: { rows: T[]; loading: boolean; fetching: boolean; error: unknown; onRetry: () => void };
  /** 直接展开到 <Pagination> */
  pagerProps: { page: number; pageSize: number; total: number; onPageChange: (p: number) => void; onPageSizeChange: (s: number) => void };
}

const MAX_PAGE_SIZE = 100;

function toInt(v: string | null, fallback: number): number {
  const n = v ? Number.parseInt(v, 10) : NaN;
  return Number.isFinite(n) && n > 0 ? n : fallback;
}

/**
 * 分页列表查询：`page` / `page_size` / 过滤项与 URL 查询串双向同步（可刷新、可分享、可后退）。
 *
 * ```tsx
 * const list = useList<Order>('/orders', { filters: { status: '', trade_no: '' } });
 * <FilterBar onSubmit={list.submit} onReset={list.reset}>…list.draft / list.setDraft…</FilterBar>
 * <Table columns={cols} rowKey="trade_no" {...list.tableProps} />
 * <Pagination {...list.pagerProps} />
 * ```
 */
export function useList<T, F extends ListFilters = ListFilters>(path: string, options: UseListOptions<F> = {}): UseListResult<T, F> {
  const ctxClient = useApi();
  const client = options.client ?? ctxClient;
  const prefix = options.prefix ?? '';
  const defaultSize = options.pageSize ?? 20;
  const [sp, setSp] = useSearchParams();

  // 过滤项默认值只取首次传入的，避免调用方每次渲染新建对象导致抖动
  const [defaults] = useState<F>(() => ({ ...(options.filters ?? ({} as F)) }));
  const keys = useMemo(() => Object.keys(defaults) as (keyof F & string)[], [defaults]);

  const page = toInt(sp.get(`${prefix}page`), 1);
  const pageSize = Math.min(toInt(sp.get(`${prefix}page_size`), defaultSize), MAX_PAGE_SIZE);
  const spKey = sp.toString();
  const filters = useMemo(() => {
    const cur = new URLSearchParams(spKey);
    const out = { ...defaults };
    for (const k of keys) {
      const v = cur.get(prefix + k);
      if (v !== null) (out as ListFilters)[k] = v;
    }
    return out;
  }, [spKey, defaults, keys, prefix]);

  // 草稿：URL 里的过滤项变化（后退、外部跳转）时重置为已生效值
  const filtersKey = JSON.stringify(filters);
  const [draftState, setDraftState] = useState<{ base: string; value: F }>({ base: filtersKey, value: filters });
  const draft = draftState.base === filtersKey ? draftState.value : filters;

  const write = useCallback(
    (next: { page?: number; pageSize?: number; filters?: ListFilters }, replace = false) => {
      setSp(
        (prev) => {
          const out = new URLSearchParams(prev);
          const set = (k: string, v: string, def: string) => {
            if (v === def) out.delete(prefix + k);
            else out.set(prefix + k, v);
          };
          if (next.filters) for (const k of keys) set(k, next.filters[k] ?? '', defaults[k]);
          if (next.page !== undefined) set('page', String(next.page), '1');
          if (next.pageSize !== undefined) set('page_size', String(next.pageSize), String(defaultSize));
          return out;
        },
        { replace },
      );
    },
    [setSp, prefix, keys, defaults, defaultSize],
  );

  const params: QueryParams = { ...options.params, ...filters, page, page_size: pageSize };
  const query = useQuery<Paged<T>>({
    queryKey: [client.base, path, params],
    queryFn: ({ signal }) => client.get<Paged<T>>(path, params, { signal }),
    placeholderData: keepPreviousData,
    enabled: options.enabled ?? true,
    refetchInterval: options.refetchInterval,
  });

  const setDraft = useCallback(
    <K extends keyof F>(key: K, value: F[K]) => {
      setDraftState((s) => ({ base: filtersKey, value: { ...(s.base === filtersKey ? s.value : filters), [key]: value } }));
    },
    [filtersKey, filters],
  );
  const { refetch } = query;
  const submit = useCallback(() => {
    const same = JSON.stringify(draft) === filtersKey && page === 1;
    if (same) void refetch();
    else write({ filters: draft, page: 1 });
  }, [draft, filtersKey, page, refetch, write]);
  const reset = useCallback(() => {
    setDraftState({ base: JSON.stringify(defaults), value: defaults });
    write({ filters: defaults, page: 1 });
  }, [defaults, write]);
  const setFilters = useCallback((patch: Partial<F>) => write({ filters: { ...filters, ...patch } as ListFilters, page: 1 }), [filters, write]);
  const setPage = useCallback((p: number) => write({ page: Math.max(1, p) }), [write]);
  const setPageSize = useCallback((s: number) => write({ pageSize: Math.min(s, MAX_PAGE_SIZE), page: 1 }), [write]);
  const doRefetch = useCallback(() => void refetch(), [refetch]);

  const items = query.data?.items ?? [];
  const total = query.data?.total ?? 0;
  const loading = query.isPending && query.fetchStatus !== 'idle';
  const error = query.isError ? query.error : null;

  return {
    items,
    total,
    page,
    pageSize,
    filters,
    draft,
    setDraft,
    submit,
    reset,
    setFilters,
    setPage,
    setPageSize,
    loading,
    fetching: query.isFetching,
    error,
    refetch: doRefetch,
    query,
    tableProps: { rows: items, loading, fetching: query.isFetching, error, onRetry: doRefetch },
    pagerProps: { page, pageSize, total, onPageChange: setPage, onPageSizeChange: setPageSize },
  };
}
