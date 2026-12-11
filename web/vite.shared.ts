import path from 'node:path';
import react from '@vitejs/plugin-react';
import { defineConfig, type UserConfigFnObject } from 'vite';
import { mockPlugin, type MockRoutes } from './mock/plugin.ts';

export interface AppConfigOptions {
  /** 应用名：决定 base（/admin/、/merchant/）、API 前缀与构建输出目录 */
  name: 'admin' | 'merchant';
  /** 应用根目录（vite.config.ts 里传 import.meta.dirname） */
  root: string;
  /** 开发服务器端口（项目约定只用 8190–8199；8190 是后端） */
  port: number;
  /** 开发用 mock 路由（仅在 GOEPAY_MOCK=1 时启用，不会进入生产构建） */
  mock: MockRoutes;
}

const WEB_ROOT = import.meta.dirname;

/**
 * 两个应用共用的 Vite 配置。
 * - `pnpm dev:admin`：/admin/api 代理到后端（默认 http://127.0.0.1:8190，可用 GOEPAY_API 覆盖）
 * - `pnpm mock:admin`：GOEPAY_MOCK=1，由 mock 中间件应答，不需要后端
 * - `pnpm build`：产物输出到 internal/webui/dist/<name>（由 Go 端 embed）
 */
export function appConfig(opts: AppConfigOptions): UserConfigFnObject {
  const base = `/${opts.name}/`;
  const apiBase = `/${opts.name}/api`;
  return defineConfig(() => {
    const useMock = process.env.GOEPAY_MOCK === '1';
    const target = process.env.GOEPAY_API || 'http://127.0.0.1:8190';
    const server = {
      host: '127.0.0.1',
      port: opts.port,
      strictPort: true,
      proxy: useMock ? undefined : { [apiBase]: { target, changeOrigin: false } },
    };
    return {
      root: opts.root,
      base,
      publicDir: path.resolve(WEB_ROOT, 'packages/ui/public'),
      plugins: [react(), mockPlugin({ apiBase, routes: opts.mock, enabled: useMock })],
      server,
      preview: server,
      build: {
        outDir: path.resolve(WEB_ROOT, '../internal/webui/dist', opts.name),
        emptyOutDir: true,
        sourcemap: false,
        target: 'es2022',
      },
    };
  });
}
