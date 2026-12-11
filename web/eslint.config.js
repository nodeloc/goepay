import js from '@eslint/js';
import reactHooks from 'eslint-plugin-react-hooks';
import tseslint from 'typescript-eslint';

/** 整个 web/ 工作区共用一份 flat config：`pnpm -C web lint`。 */
export default tseslint.config(
  { ignores: ['**/node_modules/**', '**/dist/**', 'packages/ui/public/**'] },
  js.configs.recommended,
  ...tseslint.configs.recommended,
  reactHooks.configs.flat['recommended-latest'],
  {
    rules: {
      '@typescript-eslint/no-unused-vars': ['error', { argsIgnorePattern: '^_', varsIgnorePattern: '^_', caughtErrors: 'none' }],
      '@typescript-eslint/consistent-type-imports': ['error', { fixStyle: 'inline-type-imports' }],
      'no-restricted-imports': [
        'error',
        {
          paths: [{ name: 'react-router-dom', message: '统一从 react-router 导入。' }],
        },
      ],
    },
  },
);
