import { useApi, type QueryParams } from '@goepay/ui';
import { useQuery, useQueryClient, type UseQueryResult } from '@tanstack/react-query';
import { useCallback } from 'react';
import type { Dict } from '../types';

export interface UseGetOptions {
  enabled?: boolean;
  staleTime?: number;
  refetchInterval?: number | false;
}

/**
 * GET 查询。queryKey 与 `useList` 同形（`[base, path, params]`），
 * 因此 `useInvalidate()` 可以按路径前缀同时刷新列表与详情。
 */
export function useGet<T>(path: string, params?: QueryParams, opts: UseGetOptions = {}): UseQueryResult<T> {
  const api = useApi();
  return useQuery<T>({
    queryKey: [api.base, path, params ?? null],
    queryFn: ({ signal }) => api.get<T>(path, params, { signal }),
    enabled: opts.enabled ?? true,
    staleTime: opts.staleTime,
    refetchInterval: opts.refetchInterval,
  });
}

/**
 * 写操作成功后刷新相关查询：`invalidate('/orders', '/overview')`。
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

/** 枚举字典（`GET /dict`），整个会话内基本不变，缓存 10 分钟。 */
export function useDict(): Dict | undefined {
  return useGet<Dict>('/dict', undefined, { staleTime: 10 * 60_000 }).data;
}

/** 实时余额：取自 `GET /account/profile`（会话里的余额是登录后缓存的，可能滞后）。资金操作后 `invalidate('/account')`。 */
export function useBalance(): string | undefined {
  return useGet<{ balance: string }>('/account/profile').data?.balance;
}
