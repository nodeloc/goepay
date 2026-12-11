/* GoePay 买家侧页面脚本。不依赖任何第三方库；为兼容较旧的内置浏览器，只使用 ES5 语法与 XMLHttpRequest。
 * 页面数据由服务端写入 window.__GP__（带 nonce 的内联脚本），本文件按 page 字段分支。 */
(function () {
  'use strict';

  var B = window.__GP__ || {};

  function $(id) { return document.getElementById(id); }

  function go(url) {
    if (url) { window.location.replace(url); }
  }

  function setStatus(text, kind) {
    var box = $('status');
    var label = $('status-text');
    if (label) { label.textContent = text; } else if (box) { box.textContent = text; }
    if (box) {
      box.className = box.className.replace(/\s*is-\w+/g, '') + (kind ? ' is-' + kind : '');
      var spin = box.querySelector('.spinner');
      if (spin) { spin.hidden = !!kind; }
    }
  }

  // ---------------------------------------------------------------- 状态轮询

  // poll 每 2 秒查询一次订单状态；请求失败或被限速时退避到最长 15 秒；页面回到前台时立即查一次。
  function poll(opts) {
    var base = 2000;
    var delay = base;
    var timer = null;
    var busy = false;
    var stopped = false;
    var started = Date.now();

    function schedule(ms) {
      if (stopped) { return; }
      clearTimeout(timer);
      timer = setTimeout(tick, ms);
    }

    function stop() {
      stopped = true;
      clearTimeout(timer);
    }

    function tick() {
      if (stopped || busy || !B.statusUrl) { return; }
      if (opts.maxMs && Date.now() - started > opts.maxMs) {
        stop();
        if (opts.onTimeout) { opts.onTimeout(); }
        return;
      }
      busy = true;
      var xhr = new XMLHttpRequest();
      xhr.open('GET', B.statusUrl, true);
      xhr.setRequestHeader('Accept', 'application/json');
      xhr.timeout = 8000;
      xhr.onreadystatechange = function () {
        if (xhr.readyState !== 4) { return; }
        busy = false;
        var data = null;
        if (xhr.status === 200) {
          try { data = JSON.parse(xhr.responseText); } catch (e) { data = null; }
        }
        if (data && data.paid) {
          stop();
          opts.onPaid(data);
          return;
        }
        if (data && data.expired) {
          stop();
          if (opts.onExpired) { opts.onExpired(); }
          return;
        }
        delay = data ? base : Math.min(delay * 2, 15000);
        schedule(delay);
      };
      xhr.send();
    }

    document.addEventListener('visibilitychange', function () {
      if (!document.hidden && !stopped) { schedule(0); }
    });
    schedule(opts.firstDelay == null ? base : opts.firstDelay);
    return { stop: stop, now: function () { schedule(0); } };
  }

  function paid(data) {
    setStatus('支付成功，正在跳转', 'success');
    setTimeout(function () { go(data.redirect); }, 600);
  }

  function pad(n) { return n < 10 ? '0' + n : String(n); }

  // countdown 显示剩余支付时间。剩余秒数由服务端算好下发，不受本机时钟偏差影响。
  function countdown(onEnd) {
    var el = $('countdown');
    var left = Number(B.expireIn);
    if (!el || !(left >= 0)) { return; }
    var end = Date.now() + left * 1000;
    var label = document.createElement('span');
    var value = document.createElement('b');
    function draw() {
      var s = Math.max(0, Math.round((end - Date.now()) / 1000));
      value.textContent = pad(Math.floor(s / 60)) + ':' + pad(s % 60);
      if (s <= 0) {
        clearInterval(timer);
        if (onEnd) { onEnd(); }
      }
    }
    label.textContent = '剩余支付时间 ';
    el.textContent = '';
    el.appendChild(label);
    el.appendChild(value);
    var timer = setInterval(draw, 1000);
    draw();
  }

  // ---------------------------------------------------------------- 各页面

  var pages = {};

  // 扫码页：倒计时 + 轮询；过期后盖住二维码
  pages.qrcode = function () {
    var done = false;
    function expired() {
      if (done) { return; }
      done = true;
      p.stop();
      var mask = $('qr-mask');
      if (mask) { mask.hidden = false; }
      setStatus('订单已超时，请重新获取二维码', 'warn');
      var cd = $('countdown');
      if (cd) { cd.textContent = '二维码已失效'; }
    }
    var p = poll({ onPaid: function (d) { done = true; paid(d); }, onExpired: expired });
    countdown(function () { p.now(); setTimeout(expired, 3000); });
  };

  // 同步跳转落地页：等待上游确认
  pages.pending = function () {
    poll({
      firstDelay: 1500,
      maxMs: 90000,
      onPaid: paid,
      onExpired: function () { setStatus('订单已关闭，未收到付款。', 'warn'); hideSpin(); },
      onTimeout: function () {
        setStatus('暂时没有收到支付结果。如果您已经付款，请稍后点击「刷新结果」；款项不会丢失。', 'warn');
        hideSpin();
      }
    });
    function hideSpin() {
      var s = $('pending-spin');
      if (s) { s.hidden = true; }
    }
  };

  // 上游表单页：自动提交；按钮文字统一成「继续支付」作为兜底
  pages.form = function () {
    var box = $('upstream');
    var form = box && box.querySelector('form');
    if (!form) { return; }
    var btn = form.querySelector('button, input[type="submit"]');
    if (!btn) {
      btn = document.createElement('button');
      btn.type = 'submit';
      form.appendChild(btn);
    }
    var label = box.getAttribute('data-label') || '继续支付';
    if (btn.tagName === 'INPUT') { btn.value = label; } else { btn.textContent = label; }
    setTimeout(function () {
      try { form.submit(); } catch (e) { /* 留给买家手动点击 */ }
    }, 150);
  };

  // JSAPI 调起页
  pages.jsapi = function () {
    var cfg = B.jsapi || {};
    var btn = $('pay-btn');
    var p = poll({ firstDelay: 3000, onPaid: paid, onExpired: function () { setStatus('订单已超时，请重新下单', 'warn'); } });

    function retry(text, kind) {
      setStatus(text, kind || 'warn');
      if (btn) { btn.hidden = false; btn.disabled = false; }
    }
    function confirming() {
      // 客户端的回调只说明「买家操作完成」，是否到账以服务端为准
      setStatus('正在确认支付结果', '');
      p.stop();
      go(B.returnUrl);
    }

    function wechat() {
      function invoke() {
        window.WeixinJSBridge.invoke('getBrandWCPayRequest', cfg.params || {}, function (res) {
          var msg = (res && (res.err_msg || res.errMsg)) || '';
          if (msg.indexOf(':ok') > -1) {
            confirming();
          } else if (msg.indexOf(':cancel') > -1) {
            retry('已取消支付');
          } else {
            retry('支付未完成，请重试', 'error');
          }
        });
      }
      if (typeof window.WeixinJSBridge === 'undefined') {
        document.addEventListener('WeixinJSBridgeReady', invoke, false);
        setTimeout(function () {
          if (typeof window.WeixinJSBridge === 'undefined') { retry('请在微信内打开本页面完成支付'); }
        }, 4000);
      } else {
        invoke();
      }
    }

    function alipay() {
      function done(res) {
        var code = String((res && res.resultCode) || '');
        if (code === '9000' || code === '8000' || code === '6004') {
          confirming();
        } else if (code === '6001') {
          retry('已取消支付');
        } else {
          retry('支付未完成，请重试', 'error');
        }
      }
      function invoke() {
        if (window.ap && typeof window.ap.tradePay === 'function') {
          window.ap.tradePay({ tradeNO: cfg.tradeNO }, done);
        } else {
          window.AlipayJSBridge.call('tradePay', { tradeNO: cfg.tradeNO }, done);
        }
      }
      if (window.AlipayJSBridge || (window.ap && window.ap.tradePay)) {
        invoke();
      } else {
        document.addEventListener('AlipayJSBridgeReady', invoke, false);
        setTimeout(function () {
          if (!window.AlipayJSBridge) { retry('请在支付宝内打开本页面完成支付'); }
        }, 4000);
      }
    }

    function start() {
      if (btn) { btn.disabled = true; }
      setStatus('正在调起支付', '');
      if (cfg.kind === 'wechat') {
        wechat();
      } else if (cfg.kind === 'alipay') {
        alipay();
      } else if (cfg.kind === 'mock' && cfg.url) {
        window.location.href = cfg.url;
      } else {
        retry('当前环境无法调起支付', 'error');
      }
    }

    if (btn) { btn.addEventListener('click', start); }
    if (cfg.kind === 'mock') {
      // 测试通道没有真实的支付客户端：让测试人员手动点一下
      retry('这是测试通道的订单', '');
    } else {
      start();
    }
  };

  // App 拉起页
  pages.scheme = function () {
    poll({
      firstDelay: 3000,
      onPaid: paid,
      onExpired: function () { setStatus('订单已超时，请重新下单', 'warn'); }
    });
    if (B.openUrl) {
      setTimeout(function () {
        window.location.href = B.openUrl;
        setTimeout(function () { setStatus('如果没有自动打开，请点击下方按钮', ''); }, 2500);
      }, 400);
    }
  };

  // POST 之后的中间页
  pages.forward = function () { go(B.redirect); };

  // 收款码：金额输入只保留数字与两位小数
  pages.paycode = function () {
    var input = $('money');
    if (!input) { return; }
    input.addEventListener('input', function () {
      var v = input.value.replace(/[^\d.]/g, '');
      var dot = v.indexOf('.');
      if (dot > -1) {
        v = v.slice(0, dot + 1) + v.slice(dot + 1).replace(/\./g, '').slice(0, 2);
      }
      if (v.charAt(0) === '.') { v = '0' + v; }
      v = v.replace(/^0+(\d)/, '$1');
      if (v !== input.value) { input.value = v; }
    });
    if (!input.value) {
      try { input.focus(); } catch (e) { /* 忽略 */ }
    }
  };

  // 带 data-once 的表单：提交后禁用按钮，避免连点重复提交
  function guardForms() {
    var forms = document.querySelectorAll('form[data-once]');
    Array.prototype.forEach.call(forms, function (form) {
      form.addEventListener('submit', function (ev) {
        if (form.getAttribute('data-sent')) {
          ev.preventDefault();
          return;
        }
        form.setAttribute('data-sent', '1');
        var btn = form.querySelector('button[type="submit"]');
        if (btn) {
          btn.setAttribute('aria-disabled', 'true');
          btn.textContent = '处理中…';
        }
      });
    });
    // 从后退缓存恢复页面时重新放开
    window.addEventListener('pageshow', function (ev) {
      if (!ev.persisted) { return; }
      Array.prototype.forEach.call(forms, function (form) { form.removeAttribute('data-sent'); });
    });
  }

  function init() {
    guardForms();
    if (pages[B.page]) { pages[B.page](); }
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init);
  } else {
    init();
  }
})();
