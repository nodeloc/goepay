import { useQuery, useQueryClient } from '@tanstack/react-query';
import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from 'react';
import { ApiError } from '../api/client';
import { useApi } from '../api/query';

/**
 * `GET {base}/auth/session` 的返回。
 * 约定字段只有 `csrf_token` 与 `permissions`；其余用户信息字段由各应用用泛型补充
 * （以 docs/CONSOLE_API_ADMIN.md、docs/CONSOLE_API_MERCHANT.md 的实际实现为准）。
 */
export interface SessionData {
  csrf_token: string;
  /** 权限点列表；`*` 表示全部权限。商户端可为空 */
  permissions?: string[];
  /** 超级管理员：拥有全部权限 */
  is_super?: boolean;
  [key: string]: unknown;
}

export type SessionStatus = 'loading' | 'authenticated' | 'anonymous' | 'error';

export interface SessionValue<S extends SessionData = SessionData> {
  status: SessionStatus;
  /** 已登录时的会话数据 */
  session: S | null;
  /** 会话探测失败（非 401）时的错误 */
  error: unknown;
  /** 用户刚刚主动退出（区别于会话过期）：此时跳登录页不必带 redirect */
  signedOut: boolean;
  permissions: string[];
  csrfToken: string | null;
  /** 是否拥有权限点；传数组表示「任一」 */
  can: (perm: string | string[] | undefined | null) => boolean;
  /** 调用 `POST /auth/login`，成功后刷新会话 */
  login: (body: Record<string, unknown>) => Promise<void>;
  /** 调用 `POST /auth/logout` 并清空本地缓存 */
  logout: () => Promise<void>;
  /** 重新拉取会话（资料修改后调用） */
  refresh: () => Promise<void>;
}

const Ctx = createContext<SessionValue | null>(null);

export interface SessionProviderProps {
  children: ReactNode;
  /** 会话接口路径，默认 `/auth/session` */
  sessionPath?: string;
  loginPath?: string;
  logoutPath?: string;
}

const SESSION_KEY = 'session';

/** 会话查询的 React Query key（应用层在 401 时用它把会话置空，触发跳登录）。 */
export const sessionQueryKey = (apiBase: string): readonly unknown[] => [apiBase.replace(/\/+$/, ''), SESSION_KEY];

/**
 * 登录接口是否在要求二次验证（TOTP）。
 * 暂行约定：失败响应的 data 里带 `totp_required: true`（mock 即如此）；
 * 后端落地后若约定不同（例如用特定业务码），只需改这里。
 */
export function isTotpRequired(err: unknown): boolean {
  if (!(err instanceof ApiError)) return false;
  const d = err.data;
  return Boolean(d && typeof d === 'object' && ((d as Record<string, unknown>).totp_required === true || (d as Record<string, unknown>).need_totp === true));
}

/** 会话上下文：探测登录态、同步 CSRF 令牌到 API 客户端、提供 login / logout。须在 ApiProvider 与 QueryClientProvider 之内。 */
export function SessionProvider({ children, sessionPath = '/auth/session', loginPath = '/auth/login', logoutPath = '/auth/logout' }: SessionProviderProps) {
  const client = useApi();
  const qc = useQueryClient();
  const key = useMemo(() => sessionQueryKey(client.base), [client.base]);

  const q = useQuery<SessionData | null>({
    queryKey: key,
    queryFn: async ({ signal }) => {
      try {
        return await client.get<SessionData>(sessionPath, undefined, { signal, skipAuthRedirect: true });
      } catch (e) {
        if (e instanceof ApiError && e.status === 401) return null;
        throw e;
      }
    },
    staleTime: 5 * 60_000,
    retry: (count, err) => !(err instanceof ApiError && err.status > 0 && err.status < 500) && count < 2,
  });

  const session = q.data ?? null;
  const [signedOut, setSignedOut] = useState(false);
  const token = session?.csrf_token ?? null;
  useEffect(() => {
    client.setCsrfToken(token);
  }, [client, token]);

  const refresh = useCallback(async () => {
    await qc.invalidateQueries({ queryKey: key });
  }, [qc, key]);

  const login = useCallback(
    async (body: Record<string, unknown>) => {
      await client.post(loginPath, body, { skipAuthRedirect: true });
      client.setCsrfToken(null);
      setSignedOut(false);
      await qc.fetchQuery({
        queryKey: key,
        queryFn: () => client.get<SessionData>(sessionPath, undefined, { skipAuthRedirect: true }),
        staleTime: 0,
      });
    },
    [client, qc, key, loginPath, sessionPath],
  );

  const logout = useCallback(async () => {
    try {
      await client.post(logoutPath, undefined, { skipAuthRedirect: true });
    } finally {
      client.setCsrfToken(null);
      // 先把会话置空（通知本组件的 observer），再清掉其余业务缓存。
      // 不能用 qc.clear()：它直接丢弃 query 而不通知 observer，会话会停留在「已登录」。
      await qc.cancelQueries();
      setSignedOut(true);
      qc.setQueryData(key, null);
      qc.removeQueries({ predicate: (query) => !(query.queryKey[0] === key[0] && query.queryKey[1] === key[1]) });
    }
  }, [client, qc, key, logoutPath]);

  const value = useMemo<SessionValue>(() => {
    const permissions = session?.permissions ?? [];
    const all = session?.is_super === true || permissions.includes('*');
    const status: SessionStatus = q.isPending ? 'loading' : q.isError ? 'error' : session ? 'authenticated' : 'anonymous';
    return {
      status,
      session,
      error: q.isError ? q.error : null,
      signedOut,
      permissions,
      csrfToken: token,
      can: (perm) => {
        if (!perm || (Array.isArray(perm) && perm.length === 0)) return true;
        if (!session) return false;
        if (all) return true;
        return Array.isArray(perm) ? perm.some((p) => permissions.includes(p)) : permissions.includes(perm);
      },
      login,
      logout,
      refresh,
    };
  }, [session, token, signedOut, q.isPending, q.isError, q.error, login, logout, refresh]);

  return <Ctx.Provider value={value}>{children}</Ctx.Provider>;
}

/** 当前会话：`const { session, can, logout } = useSession<AdminSession>()`。 */
export function useSession<S extends SessionData = SessionData>(): SessionValue<S> {
  const v = useContext(Ctx);
  if (!v) throw new Error('useSession 必须在 <SessionProvider> 内使用');
  return v as unknown as SessionValue<S>;
}

/** 可选版本：不在 SessionProvider 内时返回 null（基座内部用）。 */
export function useSessionOptional(): SessionValue | null {
  return useContext(Ctx);
}

export interface CanProps {
  /** 权限点；数组表示拥有任一即可 */
  perm: string | string[];
  /** 无权限时渲染的内容，默认不渲染 */
  fallback?: ReactNode;
  children: ReactNode;
}

/** 按权限点显示内容：`<Can perm="refund.create"><Button>退款</Button></Can>`。 */
export function Can({ perm, fallback = null, children }: CanProps) {
  const { can } = useSession();
  return <>{can(perm) ? children : fallback}</>;
}
