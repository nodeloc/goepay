import { createContext, useContext, useEffect, useSyncExternalStore } from 'react';
import { useLocation } from 'react-router';

/** 已打开页面（顶栏页签）的记录。 */
export interface OpenPage {
  /** pathname，作为页签身份 */
  path: string;
  /** 回到该页签时跳转的地址（含查询串，保留筛选条件） */
  to: string;
  /** 页面通过 usePageMeta 声明的标题（覆盖菜单名） */
  title?: string;
  /** 页面声明的面包屑（覆盖菜单推导） */
  crumbs?: string[];
}

export interface PageStore {
  subscribe: (cb: () => void) => () => void;
  get: () => OpenPage[];
  visit: (path: string, to: string) => void;
  setMeta: (path: string, meta: { title?: string; crumbs?: string[] }) => void;
  close: (path: string) => void;
  clear: () => void;
}

const MAX_PAGES = 12;

/** 页签状态：模块外部 store，持久化到 sessionStorage（刷新后保留，关闭标签页即清空）。 */
export function createPageStore(storageKey: string): PageStore {
  let pages: OpenPage[] = [];
  try {
    const raw = sessionStorage.getItem(storageKey);
    const parsed: unknown = raw ? JSON.parse(raw) : [];
    if (Array.isArray(parsed)) pages = parsed.filter((p): p is OpenPage => Boolean(p) && typeof (p as OpenPage).path === 'string' && typeof (p as OpenPage).to === 'string');
  } catch {
    pages = [];
  }
  const subs = new Set<() => void>();
  const commit = (next: OpenPage[]) => {
    pages = next;
    try {
      sessionStorage.setItem(storageKey, JSON.stringify(pages));
    } catch {
      /* 存储不可用时仅保留内存状态 */
    }
    subs.forEach((s) => s());
  };
  return {
    subscribe: (cb) => {
      subs.add(cb);
      return () => subs.delete(cb);
    },
    get: () => pages,
    visit: (path, to) => {
      const i = pages.findIndex((p) => p.path === path);
      if (i >= 0) {
        if (pages[i].to !== to) commit(pages.map((p, j) => (j === i ? { ...p, to } : p)));
        return;
      }
      const next = [...pages, { path, to }];
      commit(next.length > MAX_PAGES ? next.slice(next.length - MAX_PAGES) : next);
    },
    setMeta: (path, meta) => {
      const i = pages.findIndex((p) => p.path === path);
      if (i < 0) {
        commit([...pages, { path, to: path, ...meta }]);
        return;
      }
      const cur = pages[i];
      if (cur.title === meta.title && JSON.stringify(cur.crumbs) === JSON.stringify(meta.crumbs)) return;
      commit(pages.map((p, j) => (j === i ? { ...p, ...meta } : p)));
    },
    close: (path) => commit(pages.filter((p) => p.path !== path)),
    clear: () => commit([]),
  };
}

export const PageStoreCtx = createContext<PageStore | null>(null);

export function usePages(store: PageStore): OpenPage[] {
  return useSyncExternalStore(store.subscribe, store.get, store.get);
}

export interface PageMeta {
  /** 页签与浏览器标题上显示的名称，如「订单详情」 */
  title?: string;
  /** 面包屑，如 `['交易管理', '订单管理', '订单详情']` */
  crumbs?: string[];
}

/**
 * 页面声明自己的标题 / 面包屑（不在菜单里的页面必须调用，如详情页）。
 * `usePageMeta({ title: '订单详情', crumbs: ['交易管理', '订单管理', '订单详情'] })`
 */
export function usePageMeta(meta: PageMeta): void {
  const store = useContext(PageStoreCtx);
  const { pathname } = useLocation();
  const title = meta.title;
  const crumbsKey = meta.crumbs ? meta.crumbs.join('\u0000') : null;
  useEffect(() => {
    store?.setMeta(pathname, { title, crumbs: crumbsKey === null ? undefined : crumbsKey.split('\u0000') });
  }, [store, pathname, title, crumbsKey]);
}
