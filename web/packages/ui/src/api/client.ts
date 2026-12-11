import { M } from '../locale';

/** 控制台 API 的统一错误：HTTP 非 2xx 或信封 code 非 0 时抛出。 */
export class ApiError extends Error {
  /** HTTP 状态码；网络错误为 0 */
  readonly status: number;
  /** 信封里的业务码；无法解析时为 -1 */
  readonly code: number;
  /** 可直接展示给用户的中文消息 */
  readonly msg: string;
  /** 失败响应里附带的 data（如有） */
  readonly data: unknown;

  constructor(status: number, code: number, msg: string, data?: unknown) {
    super(msg);
    this.name = 'ApiError';
    this.status = status;
    this.code = code;
    this.msg = msg;
    this.data = data;
  }
}

/** 后端 CSRF 令牌缺失或不匹配时的业务码（HTTP 403）。与「没有权限」的 403 区分：遇到时重新取会话拿新令牌并重试一次。 */
export const CODE_CSRF = 1005;

/** 把任意异常转成可展示的文案。 */
export function errorMessage(err: unknown, fallback: string = M.api.unknown): string {
  if (err instanceof ApiError) return err.msg || fallback;
  if (err instanceof Error && err.message) return err.message;
  return fallback;
}

export type QueryValue = string | number | boolean | null | undefined;
export type QueryParams = Record<string, QueryValue | QueryValue[]>;

/** 列表接口的 data 形状（docs/architecture.md 7.2）。 */
export interface Paged<T> {
  items: T[];
  total: number;
  page: number;
  page_size: number;
}

export interface RequestOptions {
  /** 查询参数；undefined / null / 空字符串会被忽略 */
  params?: QueryParams;
  /** JSON 请求体（FormData 原样发送） */
  body?: unknown;
  signal?: AbortSignal;
  /** 401 时不触发全局「跳登录」（会话探测、登录接口自身使用） */
  skipAuthRedirect?: boolean;
  headers?: Record<string, string>;
}

export interface ClientOptions {
  /** API 前缀，如 `/admin/api`、`/merchant/api` */
  base: string;
  /** 取 CSRF 令牌的会话接口，默认 `/auth/session` */
  sessionPath?: string;
  /** 不需要 CSRF 令牌的写接口（登录前调用的），默认 `/auth/login` 等 */
  csrfExempt?: string[];
  /** 收到 401 时的处理（默认什么都不做，由应用注入「跳登录」） */
  onUnauthorized?: (err: ApiError) => void;
}

export interface ApiClient {
  readonly base: string;
  request<T = unknown>(method: string, path: string, opts?: RequestOptions): Promise<T>;
  get<T = unknown>(path: string, params?: QueryParams, opts?: Omit<RequestOptions, 'params' | 'body'>): Promise<T>;
  post<T = unknown>(path: string, body?: unknown, opts?: Omit<RequestOptions, 'body'>): Promise<T>;
  put<T = unknown>(path: string, body?: unknown, opts?: Omit<RequestOptions, 'body'>): Promise<T>;
  patch<T = unknown>(path: string, body?: unknown, opts?: Omit<RequestOptions, 'body'>): Promise<T>;
  delete<T = unknown>(path: string, opts?: RequestOptions): Promise<T>;
  /** 拼出带查询串的完整 URL（导出 CSV 等直接下载的链接用） */
  url(path: string, params?: QueryParams): string;
  /** 由会话层写入 / 清除 CSRF 令牌 */
  setCsrfToken(token: string | null): void;
  getCsrfToken(): string | null;
  /** 运行时替换 401 处理器（应用在路由就绪后注入） */
  setUnauthorizedHandler(fn: ((err: ApiError) => void) | undefined): void;
  /** 不经 request 发出的请求（如文件下载）收到 401 时调用：清除 CSRF 令牌并触发统一的「跳登录」处理 */
  notifyUnauthorized(err: ApiError): void;
}

const DEFAULT_EXEMPT = ['/auth/login', '/auth/register', '/auth/send-code', '/auth/reset-password'];

/** 序列化查询参数：跳过空值，数组展开为重复键。 */
export function toQuery(params?: QueryParams): string {
  if (!params) return '';
  const sp = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) {
    const list = Array.isArray(v) ? v : [v];
    for (const item of list) {
      if (item === undefined || item === null || item === '') continue;
      sp.append(k, String(item));
    }
  }
  const s = sp.toString();
  return s ? `?${s}` : '';
}

function statusMessage(status: number): string {
  if (status === 401) return M.api.unauthorized;
  if (status === 403) return M.api.forbidden;
  if (status === 404) return M.api.notFound;
  if (status === 429) return M.api.tooMany;
  if (status >= 500) return M.api.server;
  return M.api.unknown;
}

interface Envelope {
  code?: unknown;
  msg?: unknown;
  data?: unknown;
}

/**
 * 创建控制台 API 客户端。
 * - 解析 `{code,msg,data}` 信封，成功时直接返回 data；
 * - HTTP 非 2xx 或 code 非 0 抛 `ApiError{status,code,msg}`；
 * - 写请求自动带 `X-CSRF-Token`（令牌来自会话接口，缺失时先取一次）；
 * - `credentials: 'same-origin'`；401 时调用 `onUnauthorized`；
 * - 写请求收到 CSRF 失败（403 + `CODE_CSRF`）时重新取会话拿新令牌并重试一次。
 */
export function createClient(options: ClientOptions): ApiClient {
  const base = options.base.replace(/\/+$/, '');
  const sessionPath = options.sessionPath ?? '/auth/session';
  const exempt = options.csrfExempt ?? DEFAULT_EXEMPT;
  let csrf: string | null = null;
  let csrfInflight: Promise<void> | null = null;
  let onUnauthorized = options.onUnauthorized;

  const url = (path: string, params?: QueryParams) => `${base}${path.startsWith('/') ? path : `/${path}`}${toQuery(params)}`;

  async function send<T>(method: string, path: string, opts: RequestOptions): Promise<T> {
    const headers: Record<string, string> = { Accept: 'application/json', ...opts.headers };
    let body: BodyInit | undefined;
    if (opts.body !== undefined && opts.body !== null) {
      if (typeof FormData !== 'undefined' && opts.body instanceof FormData) body = opts.body;
      else {
        headers['Content-Type'] = 'application/json';
        body = JSON.stringify(opts.body);
      }
    }
    if (method !== 'GET' && method !== 'HEAD' && csrf) headers['X-CSRF-Token'] = csrf;

    let res: Response;
    try {
      res = await fetch(url(path, opts.params), { method, headers, body, credentials: 'same-origin', signal: opts.signal });
    } catch (e) {
      if (e instanceof DOMException && e.name === 'AbortError') throw e;
      throw new ApiError(0, -1, M.api.network);
    }

    let env: Envelope | null = null;
    if (res.status !== 204) {
      const text = await res.text();
      if (text) {
        try {
          const parsed: unknown = JSON.parse(text);
          if (parsed && typeof parsed === 'object') env = parsed as Envelope;
        } catch {
          env = null;
        }
      }
    }

    const code = env && typeof env.code === 'number' ? env.code : res.ok && res.status === 204 ? 0 : -1;
    if (res.ok && code === 0) return (env ? env.data : undefined) as T;

    const msg = env && typeof env.msg === 'string' && env.msg ? env.msg : res.ok ? M.api.badResponse : statusMessage(res.status);
    const err = new ApiError(res.status, code, msg, env?.data);
    if (res.status === 401 && !opts.skipAuthRedirect) unauthorized(err);
    throw err;
  }

  function unauthorized(err: ApiError) {
    csrf = null;
    onUnauthorized?.(err);
  }

  /** 写请求前确保拿到 CSRF 令牌；取不到（未登录）时照常发出，由后端决定。 */
  async function ensureCsrf(path: string): Promise<void> {
    if (csrf || exempt.some((p) => path === p || path.startsWith(`${p}/`))) return;
    csrfInflight ??= send<{ csrf_token?: string }>('GET', sessionPath, { skipAuthRedirect: true })
      .then((s) => {
        if (s && typeof s.csrf_token === 'string') csrf = s.csrf_token;
      })
      .catch(() => undefined)
      .finally(() => {
        csrfInflight = null;
      });
    await csrfInflight;
  }

  async function request<T>(method: string, path: string, opts: RequestOptions = {}): Promise<T> {
    const m = method.toUpperCase();
    const write = m !== 'GET' && m !== 'HEAD';
    if (write) await ensureCsrf(path);
    try {
      return await send<T>(m, path, opts);
    } catch (err) {
      // CSRF 令牌过期（如会话在别处重建）：丢弃旧令牌、重新取会话，拿到新令牌后重试一次；
      // 「没有权限」的 403 不重试
      if (write && err instanceof ApiError && err.status === 403 && err.code === CODE_CSRF) {
        csrf = null;
        await ensureCsrf(path);
        if (csrf) return send<T>(m, path, opts);
      }
      throw err;
    }
  }

  return {
    base,
    request,
    get: (path, params, opts) => request('GET', path, { ...opts, params }),
    post: (path, body, opts) => request('POST', path, { ...opts, body }),
    put: (path, body, opts) => request('PUT', path, { ...opts, body }),
    patch: (path, body, opts) => request('PATCH', path, { ...opts, body }),
    delete: (path, opts) => request('DELETE', path, opts),
    url,
    setCsrfToken: (token) => {
      csrf = token;
    },
    getCsrfToken: () => csrf,
    setUnauthorizedHandler: (fn) => {
      onUnauthorized = fn;
    },
    notifyUnauthorized: unauthorized,
  };
}
