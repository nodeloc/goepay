import '@goepay/ui/styles.css';
import './styles.css';
import { AppProviders } from '@goepay/ui';
import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import { BrowserRouter } from 'react-router';
import { api, queryClient } from './api';
import { App } from './App';

const root = document.getElementById('root');
if (!root) throw new Error('#root not found');

// base 为 /merchant/（vite.config.ts），路由 basename 去掉结尾斜杠
const basename = import.meta.env.BASE_URL.replace(/\/$/, '');

createRoot(root).render(
  <StrictMode>
    <BrowserRouter basename={basename}>
      <AppProviders client={api} queryClient={queryClient}>
        <App />
      </AppProviders>
    </BrowserRouter>
  </StrictMode>,
);
