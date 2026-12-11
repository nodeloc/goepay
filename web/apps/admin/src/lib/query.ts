import { errorMessage, toast, useApi, type QueryParams } from '@goepay/ui';
import { useQuery, useQueryClient, type UseQueryResult } from '@tanstack/react-query';
import { useCallback, useState } from 'react';
import type { Dict } from './types';

export interface UseGetOptions {
  enabled?: boolean;
  staleTime?: number;
  refetchInterval?: number | false;
}

/**
 * GET 查询。queryKey 与 `useList` 同形（`[base, path, params]`），
 * 因此 `useInvalidate()` 可以按路径前缀同时刷新列表与详情。
 */
export function useGet<T>(path: string | null, params?: QueryParams, opts: UseGetOptions = {}): UseQueryResult<T> {
  const api = useApi();
  return useQuery<T>({
    queryKey: [api.base, path ?? '', params ?? null],
    queryFn: ({ signal }) => api.get<T>(path ?? '', params, { signal }),
    enabled: (opts.enabled ?? true) && path !== null,
    staleTime: opts.staleTime,
    refetchInterval: opts.refetchInterval,
  });
}

/**
 * 写操作成功后刷新相关查询：`invalidate('/orders', '/dashboard')`。
 * 按路径前缀匹配（`/orders` 同时命中 `/orders/2026…`）。
 */
export function useInvalidate(): (...prefixes: string[]) => void {
  const api = useApi();
  const qc = useQueryClient();
  return useCallback(
    (...prefixes: string[]) => {
      void qc.invalidateQueries({
        predicate: (q) => {
          const [base, path] = q.queryKey;
          return base === api.base && typeof path === 'string' && prefixes.some((p) => path === p || path.startsWith(`${p}/`) || path.startsWith(`${p}?`));
        },
      });
    },
    [api.base, qc],
  );
}

/** 把接口返回直接写进某个详情查询的缓存（订单操作等接口会返回最新详情）。 */
export function useSetData(): <T>(path: string, data: T, params?: QueryParams) => void {
  const api = useApi();
  const qc = useQueryClient();
  return useCallback(<T,>(path: string, data: T, params?: QueryParams) => qc.setQueryData([api.base, path, params ?? null], data), [api.base, qc]);
}

/** 全局字典（`GET /dict`）：枚举、支付方式、通道、商户组下拉。整个会话内基本不变，缓存 10 分钟。 */
export function useDict(): Dict | undefined {
  return useGet<Dict>('/dict', undefined, { staleTime: 10 * 60_000 }).data;
}

/** 取列表接口在分页结构之外附带的字段（summary / status_counts / range）。 */
export function listExtra<E>(list: { query: { data?: unknown } }): Partial<E> {
  return (list.query.data ?? {}) as Partial<E>;
}

export interface ActionOptions<R> {
  /** 成功提示；函数形式可以按返回值生成。传 false 不提示 */
  success?: string | false | ((r: R) => string | false);
  /** 成功后的回调 */
  onSuccess?: (r: R) => void;
  /** 失败时除了弹 toast 外的处理；返回 true 表示已自行处理、不再弹 toast */
  onError?: (err: unknown) => boolean | void;
}

/**
 * 写操作的通用包装：执行中标记 busy；成功弹提示；失败把后端 `msg` 直出成 toast。
 * 返回 `[run, busy]`；`run` 成功时 resolve 结果，失败时 resolve undefined（不抛出，便于在事件里直接调用）。
 */
export function useAction<A extends unknown[], R>(fn: (...args: A) => Promise<R>, opts: ActionOptions<R> = {}): [(...args: A) => Promise<R | undefined>, boolean] {
  const [busy, setBusy] = useState(false);
  const run = async (...args: A): Promise<R | undefined> => {
    setBusy(true);
    try {
      const r = await fn(...args);
      const msg = typeof opts.success === 'function' ? opts.success(r) : opts.success;
      if (msg) toast.success(msg);
      opts.onSuccess?.(r);
      return r;
    } catch (err) {
      if (!opts.onError?.(err)) toast.error(errorMessage(err));
      return undefined;
    } finally {
      setBusy(false);
    }
  };
  return [run, busy];
}
