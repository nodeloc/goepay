import { QueryClient } from '@tanstack/react-query';
import { createContext, useContext, type ReactNode } from 'react';
import { ApiError, type ApiClient } from './client';

/**
 * React Query 默认配置：
 * - 4xx（参数、权限、未登录、业务拒绝）不重试；网络/5xx 重试 1 次；
 * - 不在窗口聚焦时自动刷新（后台数据以手动刷新为主）；staleTime 10s；
 * - 写操作不重试（避免重复提交）。
 */
export function createQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: {
        staleTime: 10_000,
        gcTime: 5 * 60_000,
        refetchOnWindowFocus: false,
        retry: (count, err) => {
          if (err instanceof ApiError && err.status >= 400 && err.status < 500) return false;
          return count < 1;
        },
      },
      mutations: { retry: false },
    },
  });
}

const ApiCtx = createContext<ApiClient | null>(null);

/** 注入当前应用的 API 客户端（useList、useSession 等从这里取）。 */
export function ApiProvider({ client, children }: { client: ApiClient; children: ReactNode }) {
  return <ApiCtx.Provider value={client}>{children}</ApiCtx.Provider>;
}

/** 取当前应用的 API 客户端。 */
export function useApi(): ApiClient {
  const c = useContext(ApiCtx);
  if (!c) throw new Error('useApi 必须在 <ApiProvider> 内使用');
  return c;
}
