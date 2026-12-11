/* 在首屏渲染前确定主题，避免闪烁。保持为独立文件（而非内联脚本）以兼容严格 CSP。逻辑须与 src/theme.ts 一致。 */
(function () {
  var t = 'dark';
  try {
    var m = localStorage.getItem('goepay-theme');
    if (m === 'light' || m === 'dark') t = m;
    else if (window.matchMedia && window.matchMedia('(prefers-color-scheme: light)').matches) t = 'light';
  } catch (e) { /* localStorage 不可用时使用默认深色 */ }
  document.documentElement.setAttribute('data-theme', t);
})();
