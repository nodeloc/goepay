import { useSyncExternalStore } from 'react';

/** 主题：`system` 跟随操作系统；`light` / `dark` 为手动选择（持久化到 localStorage）。 */
export type ThemeMode = 'system' | 'light' | 'dark';
export type Theme = 'light' | 'dark';

/** 与 public/theme-init.js 保持一致。 */
export const THEME_STORAGE_KEY = 'goepay-theme';

const listeners = new Set<() => void>();
let media: MediaQueryList | null = null;
let wired = false;

function readMode(): ThemeMode {
  try {
    const v = localStorage.getItem(THEME_STORAGE_KEY);
    return v === 'light' || v === 'dark' ? v : 'system';
  } catch {
    return 'system';
  }
}

function systemTheme(): Theme {
  return typeof matchMedia === 'function' && matchMedia('(prefers-color-scheme: light)').matches ? 'light' : 'dark';
}

function resolve(mode: ThemeMode): Theme {
  return mode === 'system' ? systemTheme() : mode;
}

let snapshot: ThemeState = { mode: 'system', theme: 'dark' };

export interface ThemeState {
  mode: ThemeMode;
  theme: Theme;
}

function sync(): void {
  const mode = readMode();
  const theme = resolve(mode);
  if (typeof document !== 'undefined') document.documentElement.setAttribute('data-theme', theme);
  if (mode !== snapshot.mode || theme !== snapshot.theme) {
    snapshot = { mode, theme };
    listeners.forEach((l) => l());
  }
}

function wire(): void {
  if (wired || typeof window === 'undefined') return;
  wired = true;
  media = matchMedia('(prefers-color-scheme: light)');
  media.addEventListener('change', sync);
  window.addEventListener('storage', (e) => {
    if (e.key === THEME_STORAGE_KEY) sync();
  });
  sync();
}

/** 设置主题模式并持久化；传 `system` 清除手动选择。 */
export function setThemeMode(mode: ThemeMode): void {
  try {
    if (mode === 'system') localStorage.removeItem(THEME_STORAGE_KEY);
    else localStorage.setItem(THEME_STORAGE_KEY, mode);
  } catch {
    /* 隐私模式下无法持久化，仅本次生效 */
  }
  if (mode !== 'system' && readMode() !== mode) {
    // localStorage 不可用：直接应用
    snapshot = { mode, theme: mode };
    document.documentElement.setAttribute('data-theme', mode);
    listeners.forEach((l) => l());
    return;
  }
  sync();
}

/** 在当前生效主题上取反（手动选择）。 */
export function toggleTheme(): void {
  wire();
  setThemeMode(snapshot.theme === 'dark' ? 'light' : 'dark');
}

function subscribe(cb: () => void): () => void {
  wire();
  listeners.add(cb);
  return () => listeners.delete(cb);
}

function getSnapshot(): ThemeState {
  wire();
  return snapshot;
}

/** 当前主题与切换方法。 */
export function useTheme(): ThemeState & { setMode: (m: ThemeMode) => void; toggle: () => void } {
  const state = useSyncExternalStore(subscribe, getSnapshot, () => snapshot);
  return { ...state, setMode: setThemeMode, toggle: toggleTheme };
}
