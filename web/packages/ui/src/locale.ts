/**
 * 基座组件的内置文案，集中在此以便日后 i18n：
 * 需要其它语言时提供同结构的对象并调用 `setMessages()`（应在应用启动、首次渲染前调用）。
 * 状态字典的文案在 format/status.ts，同样集中管理。
 */
export const zhCN = {
  common: {
    close: '关闭',
    confirm: '确定',
    cancel: '取消',
    reset: '重置',
    search: '查询',
    retry: '重试',
    loading: '加载中…',
    empty: '暂无数据',
    all: '全部',
    more: '更多操作',
    copy: '复制',
    copied: '已复制',
    copyFailed: '复制失败，请手动复制',
    clear: '清空',
    expand: '展开',
    collapse: '收起',
    notice: '通知',
    closeNotice: '关闭通知',
    showPassword: '显示密码',
    hidePassword: '隐藏密码',
    selectPlaceholder: '请选择',
    noOptions: '暂无选项',
    loadFailed: '加载失败',
    selectAll: '全选',
    selectRow: '选择此行',
    actions: '操作',
  },
  pager: {
    label: '分页',
    prev: '上一页',
    next: '下一页',
    summary: (from: number, to: number, total: string) => `第 ${from}–${to} 条，共 ${total} 条`,
    total: (total: string) => `共 ${total} 条`,
    perPage: (n: number) => `${n} 条/页`,
    perPageLabel: '每页条数',
    jumpBefore: '前往',
    jumpAfter: '页',
    jumpLabel: '页码',
    page: (n: number) => `第 ${n} 页`,
  },
  date: {
    start: '开始日期',
    end: '结束日期',
    to: '至',
    presets: '快捷范围',
    today: '今天',
    yesterday: '昨天',
    last7: '近7天',
    last30: '近30天',
    clear: '清除日期',
  },
  time: {
    justNow: '刚刚',
    secondsAgo: (n: number) => `${n} 秒前`,
    minutesAgo: (n: number) => `${n} 分钟前`,
    hoursAgo: (n: number) => `${n} 小时前`,
    daysAgo: (n: number) => `${n} 天前`,
    inSeconds: (n: number) => `${n} 秒后`,
    inMinutes: (n: number) => `${n} 分钟后`,
    inHours: (n: number) => `${n} 小时后`,
    inDays: (n: number) => `${n} 天后`,
  },
  shell: {
    skip: '跳到主要内容',
    mainNav: '主导航',
    breadcrumb: '面包屑',
    home: '首页',
    toggleMenu: '折叠菜单',
    openMenu: '打开菜单',
    refresh: '刷新页面',
    fullscreen: '全屏',
    exitFullscreen: '退出全屏',
    notifications: '通知',
    settings: '设置',
    toggleTheme: '切换主题',
    toLight: '切换到浅色主题',
    toDark: '切换到深色主题',
    themeLabel: '主题',
    themeLight: '浅色',
    themeDark: '深色',
    themeSystem: '跟随系统',
    userMenu: '用户菜单',
    logout: '退出登录',
    openPages: '已打开的页面',
    closeTab: (name: string) => `关闭 ${name}`,
    searchPlaceholder: '搜索菜单',
    searchEmpty: '没有匹配的页面',
    searchFor: (q: string) => `搜索「${q}」`,
    searchTitle: '快速跳转',
  },
  api: {
    network: '网络异常，请检查连接后重试',
    badResponse: '服务器返回了无法识别的内容',
    unauthorized: '登录已失效，请重新登录',
    forbidden: '没有权限执行此操作',
    notFound: '请求的资源不存在',
    tooMany: '操作过于频繁，请稍后再试',
    server: '服务器开小差了，请稍后重试',
    unknown: '请求失败',
  },
  chart: {
    empty: '暂无数据',
    total: '总计',
  },
};

export type Messages = typeof zhCN;

/** 当前文案表。组件内以 `M.common.close` 的形式读取。 */
export let M: Messages = zhCN;

/** 替换文案表（i18n 预留）。 */
export function setMessages(next: Messages): void {
  M = next;
}
