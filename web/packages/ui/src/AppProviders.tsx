import { QueryClientProvider, type QueryClient } from '@tanstack/react-query';
import type { ReactNode } from 'react';
import type { ApiClient } from './api/client';
import { ApiProvider } from './api/query';
import { SessionProvider } from './auth/session';
import { OverlayHost } from './components/Toast';

export interface AppProvidersProps {
  client: ApiClient;
  queryClient: QueryClient;
  children: ReactNode;
}

/** 应用根部的 Provider 组合：React Query + API 客户端 + 会话 + 全局弹层（toast / confirm）。放在 Router 之内。 */
export function AppProviders({ client, queryClient, children }: AppProvidersProps) {
  return (
    <QueryClientProvider client={queryClient}>
      <ApiProvider client={client}>
        <SessionProvider>
          {children}
          <OverlayHost />
        </SessionProvider>
      </ApiProvider>
    </QueryClientProvider>
  );
}
