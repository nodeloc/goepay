import { defineConfig } from 'vitest/config';

/** 前端单元测试（`pnpm -C web test`）：只测纯函数（金额、脱敏、表单校验等），不渲染组件、不需要浏览器环境。 */
export default defineConfig({
  test: {
    include: ['packages/*/src/**/*.test.ts', 'apps/*/src/**/*.test.ts'],
    environment: 'node',
  },
});
