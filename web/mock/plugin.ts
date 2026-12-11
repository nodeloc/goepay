/**
 * 仅开发用的 API mock：以 Vite 中间件的形式在本地开发服务器里应答 `{base}/api/*`。
 * 只在 `GOEPAY_MOCK=1` 时启用；代码运行在 Node 侧，不会被打进前端产物。
 * mock 数据一律虚构（example.com、192.0.2.x 等保留域名/网段），不得放入任何真实商户数据。
 */
import { randomBytes } from 'node:crypto';
import type { IncomingMessage, ServerResponse } from 'node:http';
import type { Connect, Plugin } from 'vite';

export interface MockRequest {
  method: string;
  /** 去掉 API 前缀后的路径，如 `/auth/login` */
  path: string;
  query: URLSearchParams;
  /** 路径参数（路由里的 `:id`） */
  params: Record<string, string>;
  /** 已解析的 JSON 请求体（没有则为 {}） */
  body: Record<string, unknown>;
  cookies: Record<string, string>;
  headers: IncomingMessage['headers'];
}

export interface MockResponse {
  /** HTTP 状态码，默认 200 */
  status?: number;
  /** 信封 code，默认成功 0、失败取 status */
  code?: number;
  msg?: string;
  data?: unknown;
  /** 追加的 Set-Cookie */
  cookies?: string[];
}

export type MockHandler = (req: MockRequest) => MockResponse | Promise<MockResponse>;

/** 路由表：键为 `METHOD /path`，支持 `:param`，如 `'GET /orders/:trade_no'`。 */
export type MockRoutes = Record<string, MockHandler>;

export const ok = (data?: unknown, extra?: Partial<MockResponse>): MockResponse => ({ status: 200, code: 0, msg: 'ok', data, ...extra });
export const fail = (status: number, msg: string, data?: unknown, code: number = status): MockResponse => ({ status, code, msg, data });

/** 按控制台约定分页：读取 page / page_size，返回 `{items,total,page,page_size}`。 */
export function paginate<T>(all: T[], query: URLSearchParams): { items: T[]; total: number; page: number; page_size: number } {
  const page = Math.max(1, Number.parseInt(query.get('page') ?? '1', 10) || 1);
  const size = Math.min(100, Math.max(1, Number.parseInt(query.get('page_size') ?? '20', 10) || 20));
  return { items: all.slice((page - 1) * size, page * size), total: all.length, page, page_size: size };
}

export const newToken = (bytes = 16): string => randomBytes(bytes).toString('hex');

function parseCookies(header: string | undefined): Record<string, string> {
  const out: Record<string, string> = {};
  for (const part of (header ?? '').split(';')) {
    const i = part.indexOf('=');
    if (i > 0) out[part.slice(0, i).trim()] = decodeURIComponent(part.slice(i + 1).trim());
  }
  return out;
}

async function readBody(req: IncomingMessage): Promise<Record<string, unknown>> {
  const chunks: Buffer[] = [];
  let size = 0;
  for await (const chunk of req) {
    const buf = chunk as Buffer;
    size += buf.length;
    if (size > 1_000_000) break;
    chunks.push(buf);
  }
  if (chunks.length === 0) return {};
  try {
    const parsed: unknown = JSON.parse(Buffer.concat(chunks).toString('utf8'));
    return parsed && typeof parsed === 'object' ? (parsed as Record<string, unknown>) : {};
  } catch {
    return {};
  }
}

interface Compiled {
  method: string;
  re: RegExp;
  keys: string[];
  handler: MockHandler;
}

function compile(routes: MockRoutes): Compiled[] {
  return Object.entries(routes).map(([key, handler]) => {
    const [method, pattern] = key.trim().split(/\s+/, 2);
    const keys: string[] = [];
    const re = new RegExp(
      `^${pattern.replace(/[.*+?^${}()|[\]\\]/g, '\\$&').replace(/:([A-Za-z_]\w*)/g, (_, k: string) => {
        keys.push(k);
        return '([^/]+)';
      })}$`,
    );
    return { method: method.toUpperCase(), re, keys, handler };
  });
}

export interface MockPluginOptions {
  /** API 前缀，如 `/admin/api` */
  apiBase: string;
  routes: MockRoutes;
  enabled: boolean;
  /** 人为延迟（毫秒），便于观察加载态；默认 150 */
  delay?: number;
}

export function mockPlugin(opts: MockPluginOptions): Plugin {
  const compiled = compile(opts.routes);
  const delay = opts.delay ?? 150;

  const middleware: Connect.NextHandleFunction = (req, res, next) => {
    const url = new URL(req.url ?? '/', 'http://mock.invalid');
    if (url.pathname !== opts.apiBase && !url.pathname.startsWith(`${opts.apiBase}/`)) {
      next();
      return;
    }
    void handle(req, res, url);
  };

  async function handle(req: IncomingMessage, res: ServerResponse, url: URL): Promise<void> {
    const path = url.pathname.slice(opts.apiBase.length) || '/';
    const method = (req.method ?? 'GET').toUpperCase();
    let out: MockResponse = fail(404, `mock：未实现 ${method} ${path}`);
    for (const r of compiled) {
      if (r.method !== method) continue;
      const m = r.re.exec(path);
      if (!m) continue;
      const params: Record<string, string> = {};
      r.keys.forEach((k, i) => (params[k] = decodeURIComponent(m[i + 1])));
      try {
        const body = method === 'GET' || method === 'HEAD' ? {} : await readBody(req);
        out = await r.handler({ method, path, query: url.searchParams, params, body, cookies: parseCookies(req.headers.cookie), headers: req.headers });
      } catch (e) {
        out = fail(500, `mock 处理出错：${e instanceof Error ? e.message : String(e)}`);
      }
      break;
    }
    if (delay > 0) await new Promise((r) => setTimeout(r, delay));
    const status = out.status ?? 200;
    res.statusCode = status;
    res.setHeader('Content-Type', 'application/json; charset=utf-8');
    res.setHeader('Cache-Control', 'no-store');
    if (out.cookies?.length) res.setHeader('Set-Cookie', out.cookies);
    res.end(JSON.stringify({ code: out.code ?? (status < 400 ? 0 : status), msg: out.msg ?? (status < 400 ? 'ok' : 'error'), data: out.data }));
  }

  return {
    name: 'goepay-mock',
    apply: () => opts.enabled,
    configureServer(server) {
      server.config.logger.info(`  \u279c  mock：${opts.apiBase}/* 由本地 mock 应答（GOEPAY_MOCK=1）`);
      server.middlewares.use(middleware);
    },
    configurePreviewServer(server) {
      server.middlewares.use(middleware);
    },
  };
}

// ---------- 会话 mock 的公共部分 ----------

export interface MockSession<U> {
  user: U;
  csrf: string;
}

/** 内存会话表 + Cookie 读写 + CSRF 校验。 */
export function createSessions<U>(cookieName: string) {
  const store = new Map<string, MockSession<U>>();
  return {
    get: (req: MockRequest): MockSession<U> | null => store.get(req.cookies[cookieName] ?? '') ?? null,
    start: (user: U): { session: MockSession<U>; cookie: string } => {
      const sid = newToken(32);
      const session = { user, csrf: newToken(16) };
      store.set(sid, session);
      return { session, cookie: `${cookieName}=${sid}; Path=/; HttpOnly; SameSite=Lax` };
    },
    end: (req: MockRequest): string => {
      store.delete(req.cookies[cookieName] ?? '');
      return `${cookieName}=; Path=/; HttpOnly; SameSite=Lax; Max-Age=0`;
    },
    /** 包装需要登录的处理器：未登录 401；写请求校验 X-CSRF-Token，不一致 403。 */
    authed:
      (handler: (req: MockRequest, session: MockSession<U>) => MockResponse | Promise<MockResponse>): MockHandler =>
      (req) => {
        const session = store.get(req.cookies[cookieName] ?? '');
        if (!session) return fail(401, '未登录或登录已失效');
        if (req.method !== 'GET' && req.headers['x-csrf-token'] !== session.csrf) return fail(403, 'CSRF 校验失败，请刷新页面后重试');
        return handler(req, session);
      },
  };
}

export const str = (v: unknown): string => (typeof v === 'string' ? v.trim() : typeof v === 'number' ? String(v) : '');
