import { useQueryClient } from '@tanstack/react-query';
import { useEffect, useId, useMemo, useRef, useState, type KeyboardEvent, type ReactNode } from 'react';
import { createPortal } from 'react-dom';
import { Link, useLocation, useNavigate } from 'react-router';
import { useSessionOptional } from '../auth/session';
import { IconButton, IconLink } from '../components/Button';
import { Avatar, Kbd } from '../components/Display';
import { Dropdown, type MenuEntry } from '../components/Dropdown';
import { cx } from '../cx';
import { useBodyScrollLock, useLayer } from '../hooks/overlay';
import { Icon } from '../icons/Icon';
import { M } from '../locale';
import { LogoMark, Wordmark } from '../logo/Logo';
import { useTheme } from '../theme';
import { findMenu, type MenuGroup, type MenuLeaf } from './menu';
import { PageStoreCtx, createPageStore, usePages, type OpenPage } from './pages';

export interface AppShellProps {
  /** 侧边栏菜单数据（各应用的 menu.ts） */
  menu: MenuGroup[];
  /** 品牌副标题：「支付管理中心」/「商户中心」 */
  brandSub: string;
  /** 浏览器标题后缀，如「GoePay 管理后台」 */
  appTitle: string;
  /** 首页路径，默认 `/` */
  homeTo?: string;
  /** 当前用户（侧栏底部与顶栏头像） */
  user: { name: string; role?: string };
  onLogout: () => void;
  /** 顶栏齿轮按钮的去向；不传则不显示 */
  settingsTo?: string;
  /** 菜单徽标数：`{ [leaf.key]: n }`，分组上显示合计 */
  badges?: Record<string, number>;
  /** 顶栏铃铛：未读数与去向；不传则不显示 */
  notice?: { count: number; to: string };
  /** 顶栏搜索框占位文案，如「搜索订单、商户」 */
  searchPlaceholder?: string;
  /** 在快速跳转面板里回车搜索关键字（如跳到订单列表并带上关键字）；不传则只搜菜单 */
  onSearch?: (keyword: string) => void;
  /** 头像下拉菜单里追加的项（显示在「退出登录」之前） */
  userMenu?: MenuEntry[];
  children: ReactNode;
}

const NARROW = '(max-width: 900px)';
const COLLAPSE_KEY = 'goepay-nav-collapsed';

function readCollapsed(): boolean {
  try {
    return localStorage.getItem(COLLAPSE_KEY) === '1';
  } catch {
    return false;
  }
}

/**
 * 控制台骨架：侧边栏（200px）+ 顶栏（48px）+ 页签 + 内容区。
 * 结构与类名严格对应 design/admin/Sidebar.dc.html、Topbar.dc.html；窄屏（≤900px）侧栏收为抽屉。
 */
export function AppShell({ menu, brandSub, appTitle, homeTo = '/', user, onLogout, settingsTo, badges, notice, searchPlaceholder, onSearch, userMenu, children }: AppShellProps) {
  const location = useLocation();
  const navigate = useNavigate();
  const qc = useQueryClient();
  const session = useSessionOptional();
  const theme = useTheme();
  const { pathname, search } = location;

  // —— 权限过滤 ——
  const visibleMenu = useMemo(() => {
    const can = session?.can ?? (() => true);
    return menu
      .filter((g) => can(g.perm))
      .map((g) => (g.items ? { ...g, items: g.items.filter((l) => can(l.perm)) } : g))
      .filter((g) => g.to || (g.items && g.items.some((l) => !l.hidden)));
  }, [menu, session?.can]);

  // —— 当前页 / 页签 ——
  const [store] = useState(() => createPageStore(`goepay-tabs:${appTitle}`));
  const pages = usePages(store);
  const current = findMenu(menu, pathname);
  useEffect(() => {
    store.visit(pathname, pathname + search);
  }, [store, pathname, search]);

  const meta = pages.find((p) => p.path === pathname);
  const pageTitle = meta?.title ?? current?.label ?? null;
  const crumbs = meta?.crumbs ?? (current ? (current.leaf ? current.trail : [M.shell.home, current.label]) : [M.shell.home]);
  useEffect(() => {
    document.title = pageTitle ? `${pageTitle} - ${appTitle}` : appTitle;
  }, [pageTitle, appTitle]);

  const labelOf = (p: OpenPage): string | null => p.title ?? (findMenu(menu, p.path)?.to === p.path ? (findMenu(menu, p.path)?.label ?? null) : null);
  const homeLabel = findMenu(menu, homeTo)?.label ?? M.shell.home;
  const tabs = pages.filter((p) => p.path !== homeTo && labelOf(p) !== null);

  const closeTab = (p: OpenPage) => {
    if (p.path === pathname) {
      const i = tabs.findIndex((t) => t.path === p.path);
      const next = tabs[i + 1] ?? tabs[i - 1];
      navigate(next ? next.to : homeTo);
    }
    store.close(p.path);
  };

  // —— 侧栏折叠 / 抽屉 ——
  const [collapsed, setCollapsed] = useState(readCollapsed);
  const [drawer, setDrawer] = useState(false);
  const toggleNav = () => {
    if (window.matchMedia(NARROW).matches) {
      setDrawer(true);
      return;
    }
    setCollapsed((c) => {
      try {
        localStorage.setItem(COLLAPSE_KEY, c ? '0' : '1');
      } catch {
        /* 忽略 */
      }
      return !c;
    });
  };

  // —— 全屏 ——
  const [full, setFull] = useState(false);
  useEffect(() => {
    const on = () => setFull(Boolean(document.fullscreenElement));
    document.addEventListener('fullscreenchange', on);
    return () => document.removeEventListener('fullscreenchange', on);
  }, []);
  const toggleFull = () => {
    if (document.fullscreenElement) void document.exitFullscreen();
    else void document.documentElement.requestFullscreen?.().catch(() => undefined);
  };

  // —— 快速跳转 ——
  const [palette, setPalette] = useState(false);
  useEffect(() => {
    const onKey = (e: globalThis.KeyboardEvent) => {
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault();
        setPalette(true);
      }
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, []);

  const logout = () => {
    store.clear();
    onLogout();
  };

  const userItems: MenuEntry[] = [
    { type: 'label', label: user.role ? `${user.name} · ${user.role}` : user.name },
    { type: 'separator' },
    { type: 'label', label: M.shell.themeLabel },
    { key: 'theme-light', label: M.shell.themeLight, icon: 'sun', checked: theme.mode === 'light', onSelect: () => theme.setMode('light') },
    { key: 'theme-dark', label: M.shell.themeDark, icon: 'moon', checked: theme.mode === 'dark', onSelect: () => theme.setMode('dark') },
    { key: 'theme-system', label: M.shell.themeSystem, icon: 'monitor', checked: theme.mode === 'system', onSelect: () => theme.setMode('system') },
    { type: 'separator' },
    ...(userMenu ?? []),
    { key: 'logout', label: M.shell.logout, icon: 'logout', danger: true, onSelect: logout },
  ];

  const sidebar = (onNavigate?: () => void) => (
    <Sidebar menu={visibleMenu} pathname={pathname} activeTo={current?.to ?? null} brandSub={brandSub} homeTo={homeTo} badges={badges} user={user} onLogout={logout} onNavigate={onNavigate} />
  );

  return (
    <PageStoreCtx.Provider value={store}>
      <div className={cx('gp-shell', collapsed && 'gp-shell--collapsed')}>
        <a className="gp-skip" href="#gp-main">
          {M.shell.skip}
        </a>
        <aside className="gp-shell-side">{sidebar()}</aside>
        <div className="gp-shell-main">
          <div className="gp-shell-top">
            <header className="pa-topbar">
              <IconButton icon="menu" variant="ghost" label={M.shell.toggleMenu} aria-expanded={!collapsed} onClick={toggleNav} />
              <IconButton icon="refresh" variant="ghost" label={M.shell.refresh} onClick={() => void qc.invalidateQueries()} />
              <nav className="pa-crumbs" aria-label={M.shell.breadcrumb}>
                {crumbs.map((c, i) => (
                  <Crumb key={`${i}-${c}`} text={c} last={i === crumbs.length - 1} />
                ))}
              </nav>
              <div className="pa-topbar-end">
                <button type="button" className="pa-search-trigger" aria-label={searchPlaceholder ?? M.shell.searchTitle} aria-haspopup="dialog" onClick={() => setPalette(true)}>
                  <Icon name="search" />
                  <span>{searchPlaceholder ?? M.shell.searchPlaceholder}</span>
                  <Kbd>Ctrl K</Kbd>
                </button>
                <IconButton className="gp-hide-narrow" icon={full ? 'fullscreen-exit' : 'fullscreen'} variant="ghost" label={full ? M.shell.exitFullscreen : M.shell.fullscreen} onClick={toggleFull} />
                {notice && <IconLink to={notice.to} icon="bell" variant="ghost" label={notice.count > 0 ? `${M.shell.notifications}（${notice.count}）` : M.shell.notifications} className={notice.count > 0 ? 'gp-topbar-dot' : undefined} />}
                {settingsTo && <IconLink className="gp-hide-narrow" to={settingsTo} icon="settings" variant="ghost" label={M.shell.settings} />}
                <IconButton icon={theme.theme === 'dark' ? 'sun' : 'moon'} variant="ghost" label={theme.theme === 'dark' ? M.shell.toLight : M.shell.toDark} onClick={theme.toggle} />
                <Dropdown
                  align="end"
                  aria-label={M.shell.userMenu}
                  items={userItems}
                  trigger={(p) => (
                    <button type="button" className="gp-avatar-btn" aria-label={`${M.shell.userMenu}：${user.name}`} {...p}>
                      <Avatar name={user.name} />
                    </button>
                  )}
                />
              </div>
            </header>
            <nav className="pa-pagetabs" aria-label={M.shell.openPages}>
              <PageTab to={homeTo} label={homeLabel} active={pathname === homeTo} />
              {tabs.map((p) => (
                <PageTab key={p.path} to={p.to} label={labelOf(p) ?? ''} active={p.path === pathname} onClose={() => closeTab(p)} />
              ))}
            </nav>
          </div>
          <main id="gp-main" className="gp-main" tabIndex={-1}>
            {children}
          </main>
        </div>
      </div>
      {drawer && <NavDrawer onClose={() => setDrawer(false)}>{sidebar(() => setDrawer(false))}</NavDrawer>}
      {palette && <Palette menu={visibleMenu} placeholder={searchPlaceholder} onSearch={onSearch} onClose={() => setPalette(false)} />}
    </PageStoreCtx.Provider>
  );
}

function Crumb({ text, last }: { text: string; last: boolean }) {
  return (
    <>
      <span aria-current={last ? 'page' : undefined}>{text}</span>
      {!last && <span aria-hidden="true">/</span>}
    </>
  );
}

function PageTab({ to, label, active, onClose }: { to: string; label: string; active: boolean; onClose?: () => void }) {
  const ref = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (active) ref.current?.scrollIntoView({ block: 'nearest', inline: 'nearest' });
  }, [active]);
  return (
    <div ref={ref} className={cx('pa-pagetab', active && 'is-active', !onClose && 'pa-pagetab--fixed')}>
      <Link to={to} aria-current={active ? 'page' : undefined}>
        {label}
      </Link>
      {onClose && (
        <button type="button" className="pa-pagetab-close" aria-label={M.shell.closeTab(label)} onClick={onClose}>
          <Icon name="close" />
        </button>
      )}
    </div>
  );
}

// ---------- Sidebar ----------

interface SidebarProps {
  menu: MenuGroup[];
  pathname: string;
  /** 当前命中的菜单路径 */
  activeTo: string | null;
  brandSub: string;
  homeTo: string;
  badges?: Record<string, number>;
  user: { name: string; role?: string };
  onLogout: () => void;
  onNavigate?: () => void;
}

function Sidebar({ menu, activeTo, brandSub, homeTo, badges, user, onLogout, onNavigate }: SidebarProps) {
  const [manual, setManual] = useState<Record<string, boolean>>({});
  const uid = useId();
  const badgeOf = (l: MenuLeaf) => badges?.[l.key] ?? 0;

  return (
    <nav className="pa-sidebar" aria-label={M.shell.mainNav}>
      <Link className="pa-brand" to={homeTo} onClick={onNavigate} aria-label={`GoePay ${brandSub}`}>
        <LogoMark size={24} />
        <span className="gp-brand-text">
          <Wordmark size={15} />
          <span className="gp-brand-sub">{brandSub}</span>
        </span>
      </Link>
      {menu.map((g) => {
        if (!g.items) {
          const to = g.to ?? '/';
          return g.external ? (
            <a key={g.key} className="pa-nav-item" href={to} target="_blank" rel="noreferrer">
              <Icon name={g.icon} />
              {g.label}
              <span className="gp-nav-end">
                <Icon name="external" size={12} className="pa-muted" />
              </span>
            </a>
          ) : (
            <Link key={g.key} className="pa-nav-item" to={to} aria-current={activeTo === to ? 'page' : undefined} onClick={onNavigate}>
              <Icon name={g.icon} />
              {g.label}
            </Link>
          );
        }
        const leaves = g.items.filter((l) => !l.hidden);
        const hasActive = g.items.some((l) => l.to === activeTo);
        const open = manual[g.key] ?? hasActive;
        const total = leaves.reduce((s, l) => s + badgeOf(l), 0);
        const subId = `${uid}-${g.key}`;
        return (
          <div key={g.key} className="gp-nav-group">
            <button type="button" className="pa-nav-item" aria-expanded={open} aria-controls={subId} onClick={() => setManual((m) => ({ ...m, [g.key]: !open }))}>
              <Icon name={g.icon} />
              {g.label}
              <span className="gp-nav-end">
                {total > 0 && <span className="pa-nav-badge">{total > 99 ? '99+' : total}</span>}
                <Icon name="chevron-down" className="pa-chev" />
              </span>
            </button>
            {open && (
              <div className="pa-nav-sub" id={subId}>
                {leaves.map((l) => {
                  const n = badgeOf(l);
                  return l.external ? (
                    <a key={l.key} className="pa-nav-item" href={l.to} target="_blank" rel="noreferrer">
                      {l.label}
                      <span className="gp-nav-end">
                        <Icon name="external" size={12} className="pa-muted" />
                      </span>
                    </a>
                  ) : (
                    <Link key={l.key} className="pa-nav-item" to={l.to} aria-current={activeTo === l.to ? 'page' : undefined} onClick={onNavigate}>
                      {l.label}
                      {n > 0 && <span className="pa-nav-badge">{n > 99 ? '99+' : n}</span>}
                    </Link>
                  );
                })}
              </div>
            )}
          </div>
        );
      })}
      <div className="gp-side-foot">
        <Avatar name={user.name} />
        <span className="gp-side-user">
          <span>{user.name}</span>
          {user.role && <span>{user.role}</span>}
        </span>
        <IconButton icon="logout" variant="ghost" size="sm" label={M.shell.logout} onClick={onLogout} />
      </div>
    </nav>
  );
}

function NavDrawer({ onClose, children }: { onClose: () => void; children: ReactNode }) {
  const ref = useRef<HTMLDivElement>(null);
  useLayer(ref, { active: true, onClose, trap: true });
  useBodyScrollLock(true);
  useEffect(() => {
    const mq = window.matchMedia(NARROW);
    const on = () => {
      if (!mq.matches) onClose();
    };
    mq.addEventListener('change', on);
    return () => mq.removeEventListener('change', on);
  }, [onClose]);
  return createPortal(
    <div
      className="pa-scrim gp-overlay gp-overlay--drawer"
      onPointerDown={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div ref={ref} className="gp-drawer gp-drawer--left gp-drawer--nav" role="dialog" aria-modal="true" aria-label={M.shell.mainNav} tabIndex={-1}>
        {children}
      </div>
    </div>,
    document.body,
  );
}

// ---------- 快速跳转（Ctrl K） ----------

interface PaletteProps {
  menu: MenuGroup[];
  placeholder?: string;
  onSearch?: (keyword: string) => void;
  onClose: () => void;
}

function Palette({ menu, placeholder, onSearch, onClose }: PaletteProps) {
  const ref = useRef<HTMLDivElement>(null);
  const navigate = useNavigate();
  const [q, setQ] = useState('');
  const [active, setActive] = useState(0);
  const listId = useId();
  useLayer(ref, { active: true, onClose, trap: true });
  useBodyScrollLock(true);

  const all = useMemo(() => {
    const out: { key: string; label: string; hint: string; to: string }[] = [];
    for (const g of menu) {
      if (g.to && !g.external) out.push({ key: g.key, label: g.label, hint: '', to: g.to });
      for (const l of g.items ?? []) if (!l.external && !l.hidden) out.push({ key: l.key, label: l.label, hint: g.label, to: l.to });
    }
    return out;
  }, [menu]);

  const kw = q.trim().toLowerCase();
  const matches = kw ? all.filter((x) => x.label.toLowerCase().includes(kw) || x.hint.toLowerCase().includes(kw) || x.to.toLowerCase().includes(kw)) : all;
  const rows: { key: string; label: string; hint: string; run: () => void }[] = [
    ...(kw && onSearch ? [{ key: '__search', label: M.shell.searchFor(q.trim()), hint: '', run: () => onSearch(q.trim()) }] : []),
    ...matches.map((m) => ({ key: m.key, label: m.label, hint: m.hint, run: () => navigate(m.to) })),
  ];
  const idx = Math.min(active, Math.max(0, rows.length - 1));

  const run = (i: number) => {
    const row = rows[i];
    if (!row) return;
    onClose();
    row.run();
  };
  const onKeyDown = (e: KeyboardEvent) => {
    if (e.key === 'ArrowDown') {
      e.preventDefault();
      setActive(rows.length ? (idx + 1) % rows.length : 0);
    } else if (e.key === 'ArrowUp') {
      e.preventDefault();
      setActive(rows.length ? (idx - 1 + rows.length) % rows.length : 0);
    } else if (e.key === 'Enter' && !e.nativeEvent.isComposing) {
      e.preventDefault();
      run(idx);
    }
  };
  useEffect(() => {
    document.getElementById(`${listId}-${idx}`)?.scrollIntoView({ block: 'nearest' });
  }, [idx, listId]);

  return createPortal(
    <div
      className="pa-scrim gp-overlay"
      onPointerDown={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div ref={ref} className="pa-modal gp-palette" role="dialog" aria-modal="true" aria-label={M.shell.searchTitle} tabIndex={-1}>
        <label className="pa-input">
          <Icon name="search" />
          <input
            data-autofocus
            value={q}
            placeholder={placeholder ?? M.shell.searchPlaceholder}
            aria-label={placeholder ?? M.shell.searchPlaceholder}
            role="combobox"
            aria-expanded="true"
            aria-controls={listId}
            aria-activedescendant={rows.length ? `${listId}-${idx}` : undefined}
            autoComplete="off"
            onChange={(e) => {
              setQ(e.target.value);
              setActive(0);
            }}
            onKeyDown={onKeyDown}
          />
          <Kbd>Esc</Kbd>
        </label>
        <div className="gp-palette-list" id={listId} role="listbox" aria-label={M.shell.searchTitle}>
          {rows.map((r, i) => (
            <div key={r.key} id={`${listId}-${i}`} role="option" aria-selected={i === idx} className={cx('pa-menu-item', i === idx && 'is-active')} onPointerEnter={() => setActive(i)} onClick={() => run(i)}>
              <span>{r.label}</span>
              {r.hint && <span className="pa-muted" style={{ marginLeft: 'auto', fontSize: 12 }}>{r.hint}</span>}
            </div>
          ))}
          {rows.length === 0 && <div className="gp-palette-empty">{M.shell.searchEmpty}</div>}
        </div>
      </div>
    </div>,
    document.body,
  );
}
