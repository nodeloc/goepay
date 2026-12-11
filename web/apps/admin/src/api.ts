import { createClient, createQueryClient, sessionQueryKey } from '@goepay/ui';

/** 管理后台 API 前缀（docs/architecture.md 7.2）。 */
export const API_BASE = '/admin/api';

export const queryClient = createQueryClient();

/**
 * 全站共用的 API 客户端。页面里通过 `useApi()` 取，或直接 import。
 * 任意接口返回 401 时把会话置空，RequireAuth 会带着当前地址跳到登录页。
 */
export const api = createClient({
  base: API_BASE,
  onUnauthorized: () => queryClient.setQueryData(sessionQueryKey(API_BASE), null),
});
