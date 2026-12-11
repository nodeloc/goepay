import type { IconName } from '../icons/Icon';

/** 侧边栏二级菜单项。 */
export interface MenuLeaf {
  /** 唯一标识；同时用于徽标数 `badges[key]` */
  key: string;
  label: string;
  /** 站内路由路径（相对应用 basename），如 `/orders`；外链填完整地址并设 `external` */
  to: string;
  /** 所需权限点（任一）；无权限时不显示 */
  perm?: string | string[];
  /** 额外归属本项的路径前缀。`/orders/123` 会自动归属 `/orders`，只有前缀不同的子页面才需要填 */
  match?: string[];
  /** 外部链接：新窗口打开，不进页签 */
  external?: boolean;
  /** 不在侧栏显示，但参与面包屑/页签标题解析（详情页、子页面） */
  hidden?: boolean;
}

/** 侧边栏一级项：带 `items` 为可折叠分组，带 `to` 为直达链接。 */
export interface MenuGroup {
  key: string;
  label: string;
  icon: IconName;
  to?: string;
  items?: MenuLeaf[];
  perm?: string | string[];
  match?: string[];
  external?: boolean;
}

export interface MenuMatch {
  group: MenuGroup;
  leaf: MenuLeaf | null;
  /** 命中的展示名 */
  label: string;
  /** 面包屑（不含「首页」） */
  trail: string[];
  /** 规范路径（菜单里登记的 to） */
  to: string;
}

function score(pathname: string, to: string, match?: string[]): number {
  if (pathname === to) return 10_000 + to.length;
  if (to !== '/' && pathname.startsWith(to.endsWith('/') ? to : `${to}/`)) return to.length;
  for (const m of match ?? []) if (pathname === m || pathname.startsWith(m.endsWith('/') ? m : `${m}/`)) return m.length;
  return -1;
}

/** 按路径找到所属菜单项（最长前缀优先）；详情页 `/orders/123` 归属 `/orders`。 */
export function findMenu(menu: MenuGroup[], pathname: string): MenuMatch | null {
  let best: MenuMatch | null = null;
  let bestScore = -1;
  for (const group of menu) {
    if (group.to && !group.external) {
      const sc = score(pathname, group.to, group.match);
      if (sc > bestScore) {
        bestScore = sc;
        best = { group, leaf: null, label: group.label, trail: [group.label], to: group.to };
      }
    }
    for (const leaf of group.items ?? []) {
      if (leaf.external) continue;
      const sc = score(pathname, leaf.to, leaf.match);
      if (sc > bestScore) {
        bestScore = sc;
        best = { group, leaf, label: leaf.label, trail: [group.label, leaf.label], to: leaf.to };
      }
    }
  }
  return best;
}

/** 菜单里登记的全部站内路径（用于生成占位路由）。 */
export function menuPaths(menu: MenuGroup[]): { path: string; label: string }[] {
  const out: { path: string; label: string }[] = [];
  for (const g of menu) {
    if (g.to && !g.external) out.push({ path: g.to, label: g.label });
    for (const l of g.items ?? []) if (!l.external) out.push({ path: l.to, label: l.label });
  }
  return out;
}
