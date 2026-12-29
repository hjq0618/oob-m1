/* app.js — M1 前端交互唯一入口（原生 JS，无框架、无构建、无外链）
 * 唯一真源：project/frontend/static/app.js；由 //go:embed 内嵌，配合 CSP script-src 'self'。
 * 只做 6 件事：CSRF 头注入 / 提交锁双路径解锁 / htmx:load 委托 / Toast 自动消失 /
 *              对话框与探活说明交互 / 文件上传轻量校验。
 * 禁止：片段内联脚本标签、循环定时器、自动探活、外部网络请求、硬编码 token。
 * 设计依据：02_m1_ui_spec.md §10.4、05_m1_api_contract.md §15.2、03_m1_architecture.md DEC-03/D-03。
 */
(function () {
  'use strict';

  /* =========================================================================
   * 文案槽位集中映射（M-07 / UI §9.1、§9.2、§9.3）
   * frozen:true  = 主理人冻结原文，一字不改；模板内直接渲染，JS 不覆盖。
   * frozen:false = 「槽位 + 编号待核对」，值保持占位标记；禁止自行编造与 PRD 冲突的说法。
   *               applyTexts 遇到占位值时保留模板内的中性控件降级标签，仅标注编号；
   *               v1.1 取得 PRD 原文后只改本映射的 value，模板零改动。
   * 严禁出现：「在线 / 健康 / 服务可用」「显示密码」「可撤销」等冲突词。
   * ========================================================================= */
  var TEXTS = {
    'TXT.WARN_NO_AUTH':          { frozen: true, value: '未启用认证，仅限本机可信环境使用' },
    'TXT.PROBE_NOTICE':          { frozen: true, value: '当前仅检测 TCP 端口连通性，不代表 IPMI/Redfish 服务可用或凭据正确。IPMI 常用 UDP/623，TCP 探测结果仅供参考。' },
    'TXT.PWD_PLACEHOLDER_EDIT':  { frozen: true, value: '留空表示不修改' },
    'TXT.CRED_SET':              { frozen: true, value: '已设置' },
    'TXT.CRED_UNSET':            { frozen: true, value: '未设置' },
    'TXT.PROBE_REACHABLE':       { frozen: true, value: '可达' },
    'TXT.PROBE_UNREACHABLE':     { frozen: true, value: '不可达' },
    'TXT.PROBE_UNKNOWN':         { frozen: true, value: '未探测' },
    'TXT.DELETE_IRREVERSIBLE':   { frozen: true, value: '不可恢复' },
    'TXT.CSV_IMPORT_HEADER':     { frozen: true, value: 'name,bmc_ip,protocol,vendor,username,password,group,port,tags' },
    'TXT.BUSY_GENERIC':          { frozen: true, value: '处理中…' },
    'TXT.BUSY_LOADING':          { frozen: true, value: '加载中…' },

    'TXT.NAV_DASHBOARD':         { frozen: false, ref: 'T-xx', value: '[待核对 T-xx] TXT.NAV_DASHBOARD' },
    'TXT.NAV_ASSETS':            { frozen: false, ref: 'T-xx', value: '[待核对 T-xx] TXT.NAV_ASSETS' },
    'TXT.NAV_IMPORT':            { frozen: false, ref: 'T-xx', value: '[待核对 T-xx] TXT.NAV_IMPORT' },
    'TXT.BTN_ADD':               { frozen: false, ref: 'T-xx', value: '[待核对 T-xx] TXT.BTN_ADD' },
    'TXT.BTN_EDIT':              { frozen: false, ref: 'T-xx', value: '[待核对 T-xx] TXT.BTN_EDIT' },
    'TXT.BTN_DELETE':            { frozen: false, ref: 'T-xx', value: '[待核对 T-xx] TXT.BTN_DELETE' },
    'TXT.BTN_SAVE':              { frozen: false, ref: 'T-xx', value: '[待核对 T-xx] TXT.BTN_SAVE' },
    'TXT.BTN_CANCEL':            { frozen: false, ref: 'T-xx', value: '[待核对 T-xx] TXT.BTN_CANCEL' },
    'TXT.BTN_RESET':             { frozen: false, ref: 'T-xx', value: '[待核对 T-xx] TXT.BTN_RESET' },
    'TXT.BTN_IMPORT':            { frozen: false, ref: 'T-xx', value: '[待核对 T-xx] TXT.BTN_IMPORT' },
    'TXT.BTN_EXPORT':            { frozen: false, ref: 'T-xx', value: '[待核对 T-xx] TXT.BTN_EXPORT' },
    'TXT.BTN_PROBE':             { frozen: false, ref: 'T-xx', value: '[待核对 T-xx] TXT.BTN_PROBE' },
    'TXT.BTN_PROBE_ALL':         { frozen: false, ref: 'T-xx', value: '[待核对 T-xx] TXT.BTN_PROBE_ALL' },
    'TXT.BTN_REFRESH':           { frozen: false, ref: 'T-xx', value: '[待核对 T-xx] TXT.BTN_REFRESH' },
    'TXT.BTN_RETRY':             { frozen: false, ref: 'T-xx', value: '[待核对 T-xx] TXT.BTN_RETRY' },
    'TXT.OK_CREATE':             { frozen: false, ref: 'T-xx', value: '[待核对 T-xx] TXT.OK_CREATE' },
    'TXT.OK_UPDATE':             { frozen: false, ref: 'T-xx', value: '[待核对 T-xx] TXT.OK_UPDATE' },
    'TXT.OK_DELETE':             { frozen: false, ref: 'T-xx', value: '[待核对 T-xx] TXT.OK_DELETE' },
    'TXT.EMPTY_NO_ASSETS':       { frozen: false, ref: 'T-xx', value: '[待核对 T-xx] TXT.EMPTY_NO_ASSETS' },
    'TXT.EMPTY_NO_MATCH':        { frozen: false, ref: 'T-xx', value: '[待核对 T-xx] TXT.EMPTY_NO_MATCH' },
    'TXT.ERR_SUMMARY':           { frozen: false, ref: 'T-xx', value: '[待核对 T-xx] TXT.ERR_SUMMARY' },
    'TXT.ERR_SERVER':            { frozen: false, ref: 'T-22', value: '[待核对 T-22] TXT.ERR_SERVER' },
    'TXT.ERR_NETWORK':           { frozen: false, ref: 'T-11', value: '[待核对 T-11] TXT.ERR_NETWORK' },
    'TXT.ERR_FORBIDDEN':         { frozen: false, ref: 'T-11', value: '[待核对 T-11] TXT.ERR_FORBIDDEN' },
    'TXT.CONFIRM_DELETE_TITLE':  { frozen: false, ref: 'T-xx', value: '[待核对 T-xx] TXT.CONFIRM_DELETE_TITLE' },
    'TXT.CONFIRM_DELETE_BODY':   { frozen: false, ref: 'T-xx', value: '[待核对 T-xx] TXT.CONFIRM_DELETE_BODY' },
    'TXT.IMPORT_HEADER_HINT':    { frozen: false, ref: 'T-xx', value: '[待核对 T-xx] TXT.IMPORT_HEADER_HINT' },
    'TXT.CRED_HINT':             { frozen: false, ref: 'T-xx', value: '[待核对 T-xx] TXT.CRED_HINT' },
    'TXT.BIND_LOCAL':            { frozen: false, ref: 'T-xx', value: '[待核对 T-xx] TXT.BIND_LOCAL' }
  };

  function textValue(key) {
    var entry = TEXTS[key];
    return entry ? entry.value : key;
  }

  /* 文案槽位应用：片段内的非冻结提示不自行编造，只登记编号，保留中性降级标签 */
  function applyTexts(root) {
    var scope = root && root.querySelectorAll ? root : document;
    var nodes = scope.querySelectorAll('[data-i18n]');
    for (var i = 0; i < nodes.length; i++) {
      var node = nodes[i];
      var key = node.getAttribute('data-i18n');
      var entry = TEXTS[key];
      if (!entry) { node.setAttribute('data-i18n-missing', key); continue; }
      if (entry.frozen) { continue; }
      if (entry.value.indexOf('[待核对') === 0) {
        node.setAttribute('data-i18n-pending', entry.ref || key);
        continue;
      }
      node.textContent = entry.value;
    }
  }

  /* =========================================================================
   * 1) CSRF：htmx:configRequest 对非 GET/HEAD/OPTIONS 注入 X-CSRF-Token
   *    token 只从 <meta name="csrf-token"> 读取，禁止硬编码。
   *    导出用原生 <form method="post"> 提交，不经 htmx，靠表单隐藏字段兜底（DEC-03 双通道）。
   * ========================================================================= */
  document.body.addEventListener('htmx:configRequest', function (evt) {
    var detail = evt.detail || {};
    var verb = String(detail.verb || 'GET').toUpperCase();
    if (verb === 'GET' || verb === 'HEAD' || verb === 'OPTIONS') { return; }
    var meta = document.querySelector('meta[name="csrf-token"]');
    var token = meta ? meta.getAttribute('content') : '';
    if (token) { detail.headers['X-CSRF-Token'] = token; }
  });

  /* =========================================================================
   * 2) 提交锁：beforeRequest 上锁；afterRequest 与 responseError 无条件解锁
   * ========================================================================= */
  function findSubmitButton(elt) {
    if (!elt || !elt.closest) { return null; }
    if (elt.matches && elt.matches('[data-wb-submit]')) { return elt; }
    var form = elt.closest('form');
    var scope = form || elt;
    return scope.querySelector ? scope.querySelector('[data-wb-submit]') : null;
  }

  function lock(elt) {
    var btn = findSubmitButton(elt);
    if (!btn || btn.getAttribute('data-inflight') === '1') { return; }
    btn.setAttribute('data-inflight', '1');
    btn.disabled = true;
    btn.setAttribute('aria-busy', 'true');
    var label = btn.querySelector('[data-wb-label]');
    if (label) {
      btn.setAttribute('data-wb-prev-label', label.textContent);
      label.textContent = textValue('TXT.BUSY_GENERIC');
    }
    var region = btn.closest('[data-wb-busy-region]');
    if (region) { region.setAttribute('aria-busy', 'true'); }
  }

  function unlockAll() {
    var buttons = document.querySelectorAll('[data-inflight="1"]');
    for (var i = 0; i < buttons.length; i++) {
      var btn = buttons[i];
      btn.removeAttribute('data-inflight');
      btn.disabled = false;
      btn.removeAttribute('aria-busy');
      var label = btn.querySelector('[data-wb-label]');
      if (label && btn.hasAttribute('data-wb-prev-label')) {
        label.textContent = btn.getAttribute('data-wb-prev-label');
        btn.removeAttribute('data-wb-prev-label');
      }
      var region = btn.closest('[data-wb-busy-region]');
      if (region) { region.removeAttribute('aria-busy'); }
    }
  }

  /* 仅当产生 success Toast 的请求来自 #dialog-slot 内的确认表单时，才允许兜底关闭
     确认框；避免「非对话框操作的成功 Toast」误关一个本该保留的对话框。 */
  var dialogSubmitInFlight = false;

  document.body.addEventListener('htmx:beforeRequest', function (evt) {
    var elt = evt.detail && evt.detail.elt;
    /* Windows 产品密钥只在「一键装机」时按次填写（不进方案、不入库）：
       提交前按后端 normalizeWinProductKey 同口径做格式预检，非法即阻断请求。 */
    var pkEl = document.querySelector('#pxe-oneclick-form [name="product_key"]');
    if (pkEl && elt && elt.closest && elt.closest('#pxe-oneclick-form')) {
      var pkv = String(pkEl.value || '').replace(/\s+/g, '');
      if (pkv !== '' && !/^[A-Za-z0-9]{5}(?:-[A-Za-z0-9]{5}){4}$/.test(pkv) && !/^[A-Za-z0-9]{25}$/.test(pkv)) {
        pkEl.setCustomValidity('产品密钥应为 25 位（XXXXX-XXXXX-XXXXX-XXXXX-XXXXX），只含字母和数字');
        try { pkEl.reportValidity(); } catch (e) { /* 老浏览器降级 */ }
        evt.preventDefault();
        return;
      }
      pkEl.setCustomValidity('');
    }
    /* 记录本次请求是否由对话框内确认表单发起（供 success Toast 兜底关框判定）。 */
    dialogSubmitInFlight = !!(elt && elt.closest && elt.closest('#dialog-slot'));
    lock(elt);
  });
  document.body.addEventListener('htmx:afterRequest', unlockAll);
  document.body.addEventListener('htmx:responseError', function (evt) {
    unlockAll();
    /* 安全边界失败 / 网络异常兜底：仅显示槽位文案，不含输入值、口令、堆栈 */
    var xhr = evt.detail && evt.detail.xhr;
    var status = xhr ? xhr.status : 0;
    var key = (status === 403 || status === 400 || status === 405)
      ? 'TXT.ERR_FORBIDDEN' : (status >= 500 ? 'TXT.ERR_SERVER' : 'TXT.ERR_NETWORK');
    pushToast(textValue(key), 'warning');
  });

  /* =========================================================================
   * 3) Toast：统一反馈通道（E-18）。服务端 OOB 渲染；本处仅兜底与自动消失。
   *    绝不接受任何输入值 / 口令 / 密文 / 密钥 / 堆栈 / 失败行字段值。
   * ========================================================================= */
  function pushToast(message, kind) {
    var stack = document.getElementById('toast-stack');
    if (!stack) { return; }
    var el = document.createElement('div');
    el.className = 'wb-toast wb-toast--' + (kind || 'info');
    el.setAttribute('role', 'status');
    el.setAttribute('aria-live', 'polite');
    el.textContent = message;
    stack.appendChild(el);
    scheduleToasts();
  }

  /* 3–5s 自动消失：使用一次性 setTimeout，不使用循环定时器、不触发任何探活 */
  function scheduleToasts() {
    var stack = document.getElementById('toast-stack');
    if (!stack) { return; }
    var nodes = stack.querySelectorAll('.wb-toast');
    for (var i = 0; i < nodes.length; i++) {
      var node = nodes[i];
      if (node.getAttribute('data-wb-dismiss-scheduled') === '1') { continue; }
      node.setAttribute('data-wb-dismiss-scheduled', '1');
      (function (target) {
        window.setTimeout(function () {
          if (target.parentNode) { target.parentNode.removeChild(target); }
        }, 4000);
      })(node);
    }
  }

  /* =========================================================================
   * 3b) 顶栏高亮同步：htmx 局部换页不整页刷新，服务端 active class 无法更新，
   *     故在 pushState / 前进后退 / 首屏三处按当前 path 重算 .wb-nav__link--active。
   *     匹配口径：href 相等，或当前 path 以 href + '/' 开头（/assets/12/ipmi → /assets）。
   * ========================================================================= */
  function normalizePath(path) {
    var p = String(path || location.pathname || '/');
    var q = p.indexOf('?');
    if (q >= 0) { p = p.slice(0, q); }
    var h = p.indexOf('#');
    if (h >= 0) { p = p.slice(0, h); }
    if (p === '/' || p === '') { p = '/dashboard'; }
    return p;
  }

  function syncNavActive(path) {
    var current = normalizePath(path);
    var links = document.querySelectorAll('.wb-nav__link');
    for (var i = 0; i < links.length; i++) {
      var href = links[i].getAttribute('href') || '';
      if (!href) { continue; }
      var matched = (current === href) || (current.indexOf(href + '/') === 0);
      links[i].classList.toggle('wb-nav__link--active', matched);
    }
  }

  document.body.addEventListener('htmx:pushedIntoHistory', function (evt) {
    syncNavActive((evt.detail && evt.detail.path) || location.pathname);
  });
  window.addEventListener('popstate', function () {
    syncNavActive(location.pathname);
  });
  document.addEventListener('DOMContentLoaded', function () {
    syncNavActive(location.pathname);
  });

  /* =========================================================================
   * 3c) HX-Trigger showToast 监听：把服务端成功/失败提示接到 pushToast。
   *     htmx 把 HX-Trigger 的 JSON 逐个 key 派发到 body：
   *       - {"showToast":{"level":"success","message":"x"}} → e.detail 直接含 level/message
   *       - {"showToast":[{...},{...}]}                    → e.detail 为数组
   *       - 标量被 htmx 包成 {value: ...}                  → 兼容 e.detail.value
   *       - 另有 e.detail.showToast 再包一层的情况，一并兼容。
   *     去重：writeSuccess / handleDelete 会同时下发 OOB .wb-toast 与 HX-Trigger，
   *     若同一 message 最近 1200ms 内已由 OOB 渲染，则跳过，避免双弹。
   *     用一次性 setTimeout(0) 把判重推迟到本次响应 OOB swap 完成之后，
   *     不依赖 htmx 内部 trigger / swap 的先后顺序。
   * ========================================================================= */
  var TOAST_DEDUP_MS = 1200;

  function mapToastKind(level) {
    var lv = String(level || '').toLowerCase();
    if (lv === 'success') { return 'success'; }
    if (lv === 'error' || lv === 'danger') { return 'error'; }
    if (lv === 'warning') { return 'warning'; }
    return 'info';
  }

  /* 给 OOB 渲染进 #toast-stack 的节点打上出现时间，供去重窗口判定；
     不改动 scheduleToasts / pushToast 的行为。 */
  function stampToasts() {
    var stack = document.getElementById('toast-stack');
    if (!stack) { return; }
    var now = Date.now();
    var nodes = stack.querySelectorAll('.wb-toast');
    for (var i = 0; i < nodes.length; i++) {
      if (!nodes[i].hasAttribute('data-wb-at')) {
        nodes[i].setAttribute('data-wb-at', String(now));
      }
    }
  }

  function collectToastPayloads(detail) {
    var out = [];
    function unwrap(v) {
      if (v === null || v === undefined) { return; }
      if (Object.prototype.toString.call(v) === '[object Array]') {
        for (var j = 0; j < v.length; j++) { unwrap(v[j]); }
        return;
      }
      if (typeof v === 'object') {
        if (v.level !== undefined || v.message !== undefined) { out.push(v); return; }
        if (v.showToast !== undefined) { unwrap(v.showToast); return; }
        if (v.value !== undefined) { unwrap(v.value); return; }
        return;
      }
      if (typeof v === 'string' && v) { out.push({ level: 'info', message: v }); }
    }
    unwrap(detail);
    return out;
  }

  function toastAlreadyShown(message) {
    var stack = document.getElementById('toast-stack');
    if (!stack) { return false; }
    var now = Date.now();
    var nodes = stack.querySelectorAll('.wb-toast');
    for (var i = 0; i < nodes.length; i++) {
      if ((nodes[i].textContent || '').trim() !== message) { continue; }
      var ts = Number(nodes[i].getAttribute('data-wb-at')) || 0;
      if (ts && (now - ts) <= TOAST_DEDUP_MS) { return true; }
    }
    return false;
  }

  document.body.addEventListener('htmx:afterSwap', stampToasts);
  document.body.addEventListener('htmx:oobAfterSwap', stampToasts);

  document.body.addEventListener('showToast', function (evt) {
    var payloads = collectToastPayloads(evt.detail);
    var allowDialogClose = dialogSubmitInFlight;
    var hadSuccess = false;
    window.setTimeout(function () {
      for (var i = 0; i < payloads.length; i++) {
        var message = String(payloads[i].message || '').trim();
        if (!message) { continue; }
        var kind = mapToastKind(payloads[i].level);
        if (toastAlreadyShown(message)) { continue; }
        pushToast(message, kind);
        if (kind === 'success') { hadSuccess = true; }
        /* 成功写动作后幂等兜底关闭仍残留的二次确认框：后端通常已 OOB 清空，
           此处防止并行开发的新 handler 漏下发清空片段导致「确认框不关闭」。
           仅在 success 且本次请求确实由对话框确认表单发起时执行；失败提示保留
           确认框供用户重试；非对话框操作的成功 Toast 不误关任何对话框。 */
        if (kind === 'success' && allowDialogClose) { closeDialog(); }
      }
      /* 成功提交后清除上一轮留下的字段级错误高亮；失败 Toast 保留高亮供重试。 */
      if (hadSuccess) { clearFieldErrors(); }
      dialogSubmitInFlight = false;
    }, 0);
  });

  /* =========================================================================
   * 3d) HX-Trigger wbError：服务端字段级错误高亮。
   *     契约（toast.go WbErrorTrigger）：
   *       {"showToast":{...},"wbError":{"code":"T-1xx","field":"<表单 name>"}}
   *     htmx 按顶层 key 派发 body 事件；detail 可能是对象、数组或 {value} 包装。
   *     行为：命中 [name=field] 的控件加 aria-invalid + .wb-input--invalid，
   *     控件容器内插入/更新一行 .wb-field-error 提示；成功提交、再次发起
   *     请求或用户修改该字段后清除标记。
   * ========================================================================= */
  function collectWbErrorPayloads(detail) {
    var out = [];
    function unwrap(v) {
      if (v === null || v === undefined) { return; }
      if (Object.prototype.toString.call(v) === '[object Array]') {
        for (var j = 0; j < v.length; j++) { unwrap(v[j]); }
        return;
      }
      if (typeof v === 'object') {
        if (v.field !== undefined) { out.push(v); return; }
        if (v.wbError !== undefined) { unwrap(v.wbError); return; }
        if (v.value !== undefined) { unwrap(v.value); return; }
        return;
      }
    }
    unwrap(detail);
    return out;
  }

  function clearFieldErrors(scope) {
    var root = scope && scope.querySelectorAll ? scope : document;
    var marked = root.querySelectorAll('[data-wb-wb-error="1"]');
    for (var i = 0; i < marked.length; i++) {
      marked[i].removeAttribute('aria-invalid');
      marked[i].classList.remove('wb-input--invalid');
      marked[i].removeAttribute('data-wb-wb-error');
    }
    var hints = root.querySelectorAll('[data-wb-wb-error-hint]');
    for (var h = 0; h < hints.length; h++) {
      if (hints[h].parentNode) { hints[h].parentNode.removeChild(hints[h]); }
    }
  }

  function escapeFieldName(name) {
    if (typeof CSS !== 'undefined' && CSS.escape) { return CSS.escape(name); }
    return String(name).replace(/"/g, '\\"');
  }

  function markFieldError(payload) {
    var field = String(payload.field || '').trim();
    if (!field) { return; }
    var el = document.querySelector('[name="' + escapeFieldName(field) + '"]');
    if (!el) { return; }
    el.setAttribute('aria-invalid', 'true');
    el.classList.add('wb-input--invalid');
    el.setAttribute('data-wb-wb-error', '1');
    var msg = String(payload.message || payload.code || '').trim();
    var container = el.closest('.wb-form__field, .wb-field, label') || el.parentNode;
    if (!container) { return; }
    var hint = container.querySelector('[data-wb-wb-error-hint="' + escapeFieldName(field) + '"]');
    if (!hint) {
      hint = document.createElement('p');
      hint.className = 'wb-field-error';
      hint.setAttribute('data-wb-wb-error-hint', field);
      container.appendChild(hint);
    }
    hint.textContent = msg;
  }

  document.body.addEventListener('wbError', function (evt) {
    var payloads = collectWbErrorPayloads(evt.detail);
    for (var i = 0; i < payloads.length; i++) { markFieldError(payloads[i]); }
  });

  /* 再次发起请求前清掉本表单上一轮的残留标记；用户修改出错字段后也即时清除。 */
  document.body.addEventListener('htmx:configRequest', function (evt) {
    var elt = evt && evt.detail && evt.detail.elt;
    var form = elt && elt.closest ? elt.closest('form') : null;
    if (form) { clearFieldErrors(form); }
  });
  document.addEventListener('input', function (evt) {
    var t = evt.target;
    if (t && t.hasAttribute && t.hasAttribute('data-wb-wb-error')) {
      clearFieldErrors(t.closest('form') || t.parentNode || document);
    }
  });

  /* =========================================================================
   * 4) htmx:load 委托：文案槽位、Toast、对话框焦点、探活说明折叠态
   *    注意：此处绝不触发任何探活请求；统计刷新与批量探活均为用户手动点击（E-03/E-17）。
   * ========================================================================= */
  function focusDialog() {
    var dlg = document.querySelector('#dialog-slot [role="dialog"]');
    if (!dlg) { return; }
    var first = dlg.querySelector('[data-wb-autofocus]') || dlg.querySelector('button');
    if (first && first.focus) { first.focus(); }
  }

  function onHtmxLoad(evt) {
    var target = (evt && evt.detail && evt.detail.elt) || document;
    applyTexts(target);
    scheduleToasts();
    focusDialog();
    var notice = document.getElementById('probe-notice');
    if (notice && !notice.hasAttribute('data-wb-notice-bound')) {
      notice.setAttribute('data-wb-notice-bound', '1');
      /* <details> 原生折叠，折叠后 <summary> 摘要仍常驻；不隐藏、不彻底移除 */
      notice.addEventListener('toggle', function () {
        notice.setAttribute('data-wb-notice-collapsed', notice.open ? '0' : '1');
        notice.hidden = false;
      });
    }
  }
  document.body.addEventListener('htmx:load', onHtmxLoad);
  document.body.addEventListener('htmx:afterSwap', scheduleToasts);
  document.body.addEventListener('htmx:oobAfterSwap', scheduleToasts);

  /* HX-Trigger: {"assetSaved":true} → 清空表单挂载点（服务端已 OOB 刷新表格/统计/Toast） */
  document.body.addEventListener('assetSaved', function () {
    var slot = document.getElementById('form-slot');
    if (slot) { slot.innerHTML = ''; }
  });

  /* HX-Trigger: {"profileSaved":true} → 关闭 Profile 二级窗口（服务端已 OOB 刷新列表） */
  document.body.addEventListener('profileSaved', function () {
    var slot = document.getElementById('form-slot');
    if (slot) { slot.innerHTML = ''; }
  });
  /* HX-Trigger: {"driverSaved":true} → 关闭厂商驱动表单槽（列表已由服务端刷新）。 */
  document.body.addEventListener('driverSaved', function () {
    var slot = document.getElementById('form-slot');
    if (slot) { slot.innerHTML = ''; }
  });

  /* 二级窗口里的「取消」：清空 #form-slot（表单自带 data-wb-slot-close） */
  document.addEventListener('click', function (evt) {
    var t = evt.target && evt.target.closest ? evt.target.closest('[data-wb-slot-close]') : null;
    if (!t) { return; }
    var slot = document.getElementById('form-slot');
    if (slot) { slot.innerHTML = ''; }
  });

  /* 页面级切换（#main 被整体替换）时清空二级窗口与对话框：
     两个挂载点位于 #main 之外，不清的话「新增资产」表单会跟着带到装机模板 / 装机服务等页面。 */
  document.body.addEventListener('htmx:afterSwap', function (evt) {
    var tgt = evt.detail && evt.detail.target;
    if (!tgt || tgt.id !== 'main') { return; }
    var formSlot = document.getElementById('form-slot');
    if (formSlot) { formSlot.innerHTML = ''; }
    closeDialog();
  });

  /* 新增/编辑资产表单弹出后聚焦第一个输入框；点浮层空白处（非表单内部）关闭 */
  document.body.addEventListener('htmx:afterSwap', function (evt) {
    var tgt = evt.detail && evt.detail.target;
    if (!tgt || tgt.id !== 'form-slot') { return; }
    var first = tgt.querySelector('input:not([type="hidden"]), select, textarea');
    if (first && first.focus) { first.focus(); }
  });
  document.addEventListener('click', function (evt) {
    var slot = document.getElementById('form-slot');
    if (!slot || !slot.firstChild) { return; }
    if (evt.target !== slot) { return; }
    slot.innerHTML = '';
  });
  document.addEventListener('keydown', function (evt) {
    if (evt.key !== 'Escape') { return; }
    var slot = document.getElementById('form-slot');
    if (slot && slot.firstChild && !slot.contains(evt.target)) { slot.innerHTML = ''; }
  });

  /* 资产页内「导入 CSV」：不再跳到独立 /import 页面，直接滚到本页的导入面板并聚焦文件框 */
  document.addEventListener('click', function (evt) {
    var t = evt.target;
    if (!t || !t.closest) { return; }
    var gotoImport = t.closest('[data-wb-goto-import]');
    if (!gotoImport) { return; }
    evt.preventDefault();
    var panel = document.getElementById('asset-import');
    if (!panel) { window.location.href = '/import'; return; }
    if (panel.scrollIntoView) { panel.scrollIntoView({ behavior: 'smooth', block: 'start' }); }
    var file = panel.querySelector('input[type="file"]');
    if (file && file.focus) { file.focus(); }
  });

  /* =========================================================================
   * 5) 事件委托：导出原生提交 / 重置筛选 / 对话框关闭 / 文件轻量校验
   * ========================================================================= */
  var lastFocused = null;

  function closeDialog() {
    var slot = document.getElementById('dialog-slot');
    if (!slot) { return; }
    slot.innerHTML = '';
    if (lastFocused && lastFocused.focus) { lastFocused.focus(); lastFocused = null; }
  }

  document.addEventListener('click', function (evt) {
    var target = evt.target;
    if (!target || !target.closest) { return; }

    /* E-15：导出必须走隐藏 <form method="post"> 原生提交，不走 htmx、不走 GET */
    var exportBtn = target.closest('[data-wb-export]');
    if (exportBtn) {
      var form = document.getElementById('export-form');
      if (form) { form.submit(); }
      return;
    }

    /* 重置筛选：清空控件并回到第 1 页（page 由 hx-vals 固定为 1） */
    var resetBtn = target.closest('[data-wb-reset]');
    if (resetBtn) {
      var filter = document.getElementById('asset-filter');
      if (filter) {
        filter.reset();
        if (typeof filter.requestSubmit === 'function') { filter.requestSubmit(); }
        else if (window.htmx) { window.htmx.trigger(filter, 'submit'); }
      }
      return;
    }

    /* 对话框：取消按钮 / 仅点遮罩本身才关闭；对话框内部点击不得冒泡关闭，焦点归位 */
    var closeBtn = target.closest('[data-wb-dialog-close]');
    if (closeBtn) {
      var isOverlay = closeBtn.classList && closeBtn.classList.contains('wb-dialog-overlay');
      if (isOverlay && target !== closeBtn) { return; }
      closeDialog();
      return;
    }

    var opener = target.closest('[data-wb-dialog-opener]');
    if (opener) { lastFocused = opener; return; }

    /* 表单取消：清空固定挂载点，不发起任何请求 */
    var clearBtn = target.closest('[data-wb-clear-slot]');
    if (clearBtn) {
      var slot = document.getElementById(clearBtn.getAttribute('data-wb-clear-slot'));
      if (slot) { slot.innerHTML = ''; }
      return;
    }

    /* 表头排序：设置筛选表单的 sort 后重新提交 E-05（page 由 hx-vals 固定为 1），
       避免 hx-vals 与 hx-include 同名参数覆盖歧义；状态仍全部序列化进 URL */
    var sortBtn = target.closest('[data-wb-sort]');
    if (sortBtn) {
      var sortForm = document.getElementById('asset-filter');
      var sortSelect = sortForm ? sortForm.querySelector('[name="sort"]') : null;
      if (sortForm && sortSelect) {
        sortSelect.value = sortBtn.getAttribute('data-wb-sort');
        if (typeof sortForm.requestSubmit === 'function') { sortForm.requestSubmit(); }
        else if (window.htmx) { window.htmx.trigger(sortForm, 'submit'); }
      }
      return;
    }

    /* 加载失败重试：重新发起一次 E-05 请求，保留筛选条件，不自动执行 */
    var retryBtn = target.closest('[data-wb-retry]');
    if (retryBtn) {
      var retryForm = document.getElementById('asset-filter');
      if (retryForm) {
        if (typeof retryForm.requestSubmit === 'function') { retryForm.requestSubmit(); }
        else if (window.htmx) { window.htmx.trigger(retryForm, 'submit'); }
      }
      return;
    }
  });

  document.addEventListener('keydown', function (evt) {
    if (evt.key === 'Escape' && document.querySelector('#dialog-slot [role="dialog"]')) {
      closeDialog();
    }
  });

  /* 文件上传前轻量校验：只提示不阻止提交（UI §5.2：服务端为唯一权威） */
  document.addEventListener('change', function (evt) {
    var input = evt.target;
    if (!input || !input.matches || !input.matches('[data-wb-file]')) { return; }
    var hint = document.querySelector('[data-wb-file-hint]');
    if (!hint) { return; }
    var file = input.files && input.files[0];
    var bad = !!file && (!/\.csv$/i.test(file.name) || file.size > 5 * 1024 * 1024);
    hint.hidden = !bad;
    if (bad) { input.setAttribute('aria-invalid', 'true'); }
    else { input.removeAttribute('aria-invalid'); }
  });

  /* 结构化安装配置：target_os / partition / ip_mode 等 select 变化时切换条件字段。
     事件委托，不依赖 htmx 换页后的重新绑定，也不使用内联脚本。
     target_os 变化时统一走 syncProfileOsVisibility（含 OS 相关提示与 os:!windows 取反分组）。 */
  document.addEventListener('change', function (evt) {
    var field = evt.target;
    if (!field || !field.matches) { return; }
    var form = field.closest('form');
    if (field.matches('[data-wb-profile-field]')) {
      if (form) {
        if (form.hasAttribute('data-wb-profile-form')) { syncProfileOsVisibility(form); }
        else { syncProfileVisibility(form); }
        syncOsOnlyGroups(form);
        syncWinVolumeOptions(form);
        syncOverrideSummary(form);
      }
      /* 用户改动后清掉上次预校验留下的自定义错误，避免浏览器原生校验残留拦截。 */
      if (field.setCustomValidity) { field.setCustomValidity(''); }
      return;
    }
    /* target_os 在任一表单（含不带 data-wb-profile-form 的 /pxe 一键装机）切换时，
       都要重刷 OS-only 显隐、卷选项联动与摘要徽标。 */
    if (field.name === 'target_os' && form) {
      syncProfileVisibility(form);
      syncOsOnlyGroups(form);
      if (form.hasAttribute('data-wb-profile-form')) { syncProfileOsVisibility(form); }
      syncWinVolumeOptions(form);
      syncOverrideSummary(form);
    }
  });

  /* 用户键入时同步清理字段级预校验错误（T-79：粘错字段要能立刻改回来）。 */
  document.addEventListener('input', function (evt) {
    var field = evt.target;
    if (!field || !field.matches) { return; }
    if (field.matches('[data-wb-profile-field]') && field.setCustomValidity) {
      field.setCustomValidity('');
    }
    /* 摘要徽标随键入刷新（第二层版本 / 容量 / 桌面 / 资产 / 镜像，第三层填写态）。 */
    var form = field.closest ? field.closest('form') : null;
    if (form) {
      syncOverrideSummary(form);
      if (field.name === 'netmask') { syncProfileNetmaskHint(form); }
    }
  });

  /* 方案级 Windows 驱动注入（2026-11-29 重构）：
     ① 主开关不勾 = 方案不启用驱动（提交 win_drivers_mode=off）；
     ② 勾上后「全部注入 / 自定义注入」二选一（radio 互斥）；
     ③ 自定义注入走弹框勾选，选中的包写在 [data-wb-driver-selected] 的隐藏 input 里。 */
  function wbDriverEnable(form) {
    return form ? form.querySelector('[data-wb-driver-enable]') : null;
  }

  function wbDriverMode(form) {
    var pick = form ? form.querySelector('[data-wb-driver-mode-pick]:checked') : null;
    return pick ? pick.value : 'all';
  }

  function wbDriverSelected(form) {
    var box = form ? form.querySelector('[data-wb-driver-selected]') : null;
    var out = [];
    if (!box) { return out; }
    var inputs = box.querySelectorAll('input[type="hidden"]');
    for (var i = 0; i < inputs.length; i++) { out.push(inputs[i].value); }
    return out;
  }

  function wbDriverSetSelected(form, names) {
    var box = form ? form.querySelector('[data-wb-driver-selected]') : null;
    if (!box) { return; }
    box.innerHTML = '';
    var list = Array.isArray(names) ? names : [];
    for (var i = 0; i < list.length; i++) {
      var inp = document.createElement('input');
      inp.type = 'hidden';
      inp.setAttribute('data-wb-driver-pick', '');
      inp.value = list[i];
      box.appendChild(inp);
    }
    wbDriverRenderPicked(form);
  }

  function wbDriverRenderPicked(form) {
    var hint = form ? form.querySelector('[data-wb-driver-picked]') : null;
    if (!hint) { return; }
    var names = wbDriverSelected(form);
    if (!names.length) { hint.textContent = '未选择驱动包（自定义注入会一个都不带）'; return; }
    var shown = names.slice(0, 3).join('、');
    hint.textContent = '已选 ' + names.length + ' 个包：' + shown + (names.length > 3 ? ' 等' : '');
  }

  /* 三态联动：未启用 → 隐藏模式与自定义区；启用+全部 → 隐藏自定义区；启用+自定义 → 显示。 */
  function wbDriverSyncForm(form) {
    var en = wbDriverEnable(form);
    if (!en) { return; }
    var modeBox = form.querySelector('[data-wb-driver-mode]');
    var customBox = form.querySelector('[data-wb-driver-custom]');
    var openBtn = form.querySelector('[data-wb-driver-pick-open]');
    if (modeBox) { modeBox.hidden = !en.checked; }
    var custom = en.checked && wbDriverMode(form) === 'custom';
    if (customBox) { customBox.hidden = !custom; }
    if (openBtn) { openBtn.disabled = !custom; }
  }

  /* 驱动勾选弹框：数据来自 [data-wb-driver-catalog]（页面渲染时已带上判定文本），
     支持按驱动名 / INF / 段名 / 适用版本搜索；确认后把勾中的包写回表单。 */
  function wbDriverCatalog(form) {
    var cat = form ? form.querySelector('[data-wb-driver-catalog]') : null;
    if (!cat) { return []; }
    var spans = cat.querySelectorAll('[data-drv-name]');
    var out = [];
    for (var i = 0; i < spans.length; i++) {
      var s = spans[i];
      out.push({
        name: s.getAttribute('data-drv-name'),
        infs: s.getAttribute('data-drv-inf') || '',
        tier: s.getAttribute('data-drv-tier') || '',
        detail: s.getAttribute('data-drv-detail') || '',
        target: s.getAttribute('data-drv-target') || '',
        media: s.getAttribute('data-drv-media') || '',
        mediaFull: s.getAttribute('data-drv-media-full') || '',
        files: s.getAttribute('data-drv-files') || '',
        size: s.getAttribute('data-drv-size') || '',
        sections: s.getAttribute('data-drv-sections') || '',
        valid: s.getAttribute('data-drv-valid') === '1'
      });
    }
    return out;
  }

  function openDriverPicker(form) {
    var slot = document.getElementById('dialog-slot');
    if (!slot) { return; }
    var catalog = wbDriverCatalog(form);
    var selected = wbDriverSelected(form);
    function node(tag, cls, text) {
      var n = document.createElement(tag);
      if (cls) { n.className = cls; }
      if (text !== undefined) { n.textContent = text; }
      return n;
    }
    slot.innerHTML = '';
    var overlay = node('div', 'wb-dialog-overlay');
    overlay.setAttribute('data-wb-dialog-close', '');
    var dlg = node('div', 'wb-dialog wb-dialog--wide');
    dlg.setAttribute('role', 'dialog');
    dlg.setAttribute('aria-modal', 'true');
    var title = node('h2', 'wb-dialog__title', '选择要注入的 Windows 驱动包（' + catalog.length + ' 个）');
    var body = node('div', 'wb-dialog__body');

    var searchWrap = node('div', 'wb-field');
    var search = node('input', 'wb-input');
    search.type = 'search';
    search.setAttribute('data-wb-drv-filter', '');
    search.setAttribute('placeholder', '搜索驱动名或适用版本（如 i40e / 2019 / 17763）');
    search.setAttribute('aria-label', '搜索驱动包');
    searchWrap.appendChild(search);
    var filterHint = node('p', 'wb-field__hint', '按包名、INF 名、段名、适用版本与判定结论匹配，空格分词表示同时命中。');
    searchWrap.appendChild(filterHint);
    body.appendChild(searchWrap);

    var listWrap = node('div', 'wb-table-wrap wb-table-wrap--compact');
    var table = node('table', 'wb-table wb-table--compact');
    var thead = node('thead');
    var hr = node('tr');
    var heads = ['', '驱动包', '适用性', '文件 / 大小', '硬件 ID'];
    for (var h = 0; h < heads.length; h++) { hr.appendChild(node('th', '', heads[h])); }
    thead.appendChild(hr);
    table.appendChild(thead);
    var tbody = node('tbody');
    var rows = [];
    for (var i = 0; i < catalog.length; i++) {
      var c = catalog[i];
      var tr = node('tr');
      var tdPick = node('td', 'wb-nowrap');
      var cb = node('input');
      cb.type = 'checkbox';
      cb.value = c.name;
      cb.setAttribute('data-wb-drv-pick', c.name);
      cb.checked = selected.indexOf(c.name) >= 0;
      cb.disabled = !c.valid;
      tdPick.appendChild(cb);
      tr.appendChild(tdPick);

      var tdName = node('td');
      tdName.appendChild(node('span', 'wb-mono wb-nowrap', c.name));
      if (c.infs) { tdName.appendChild(node('span', 'wb-sub', c.infs)); }
      tr.appendChild(tdName);

      var tdTier = node('td');
      tdTier.appendChild(node('span', 'wb-badge ' + (c.valid ? 'wb-badge--neutral' : 'wb-badge--danger'), c.tier));
      // 适用性列要写清「适配哪几个版本」：media 是服务端按全部已导入介质逐份判定后
      // 生成的清单（「✓ 2019 (10.0.17763)、✓ 2022 (10.0.20348)」），每版单独一行。
      // 重新校验会整体重渲染目录块，下次打开弹框即拿到新清单，无需额外缓存。
      if (c.media) {
        var vers = c.media.split('、');
        for (var v = 0; v < vers.length; v++) {
          var versText = vers[v].replace(/\s+/g, ' ').trim();
          if (versText) { tdTier.appendChild(node('span', 'wb-sub', versText)); }
        }
      } else if (c.target || c.detail) {
        tdTier.appendChild(node('span', 'wb-sub', c.detail || c.target));
      }
      var tierTitle = [c.detail || c.target, c.mediaFull].filter(function (x) { return x; }).join('；');
      if (tierTitle) { tdTier.setAttribute('title', tierTitle); }
      tr.appendChild(tdTier);
      tr.appendChild(node('td', 'wb-nowrap', c.files + ' 个文件 · ' + c.size));
      var tdSec = node('td', 'wb-nowrap', (c.sections ? c.sections.split(/\s+/).filter(function (x) { return x; }).length : 0) + ' 段');
      tdSec.setAttribute('title', c.sections);
      tr.appendChild(tdSec);
      tr.setAttribute('data-wb-drv-hay', [c.name, c.infs, c.sections, c.tier, c.detail, c.target, c.media, c.mediaFull, c.size].join(' ').toLowerCase());
      rows.push(tr);
      tbody.appendChild(tr);
    }
    if (!catalog.length) {
      var empty = node('tr');
      var emptyCell = node('td', 'wb-empty', '驱动库为空：先在「介质」页下方的 Windows 驱动库上传驱动包。');
      emptyCell.colSpan = 5;
      empty.appendChild(emptyCell);
      tbody.appendChild(empty);
    }
    table.appendChild(tbody);
    listWrap.appendChild(table);
    body.appendChild(listWrap);

    var noMatch = node('p', 'wb-field__hint', '没有匹配的驱动包：清空搜索框或换个关键词。');
    noMatch.hidden = true;
    noMatch.setAttribute('data-wb-drv-nomatch', '');
    body.appendChild(noMatch);

    var actions = node('div', 'wb-dialog__actions');
    var picked = node('span', 'wb-field__hint', '');
    picked.setAttribute('data-wb-drv-count', '');
    var cancel = node('button', 'wb-btn', '取消');
    cancel.type = 'button';
    cancel.setAttribute('data-wb-dialog-close', '');
    var ok = node('button', 'wb-btn wb-btn--primary', '确定');
    ok.type = 'button';
    ok.setAttribute('data-wb-drv-confirm', '');
    actions.appendChild(picked);
    actions.appendChild(cancel);
    actions.appendChild(ok);
    body.appendChild(actions);

    function countPicked() {
      var cbs = tbody.querySelectorAll('[data-wb-drv-pick]:checked');
      var n = 0;
      for (var k = 0; k < cbs.length; k++) { if (!cbs[k].disabled) { n++; } }
      picked.textContent = '已勾选 ' + n + ' 个包';
      return n;
    }
    function applyFilter() {
      var terms = (search.value || '').toLowerCase().split(/\s+/);
      var hitCount = 0;
      for (var r = 0; r < rows.length; r++) {
        var hay = rows[r].getAttribute('data-wb-drv-hay') || '';
        var hit = true;
        for (var t = 0; t < terms.length; t++) {
          if (terms[t] && hay.indexOf(terms[t]) < 0) { hit = false; break; }
        }
        rows[r].hidden = !hit;
        if (hit) { hitCount++; }
      }
      noMatch.hidden = hitCount > 0 || !rows.length;
    }
    search.addEventListener('input', applyFilter);
    tbody.addEventListener('change', function (evt) {
      var tgt = evt.target;
      if (tgt && tgt.matches && tgt.matches('[data-wb-drv-pick]')) { countPicked(); }
    });
    ok.addEventListener('click', function () {
      var cbs = tbody.querySelectorAll('[data-wb-drv-pick]:checked');
      var names = [];
      for (var k = 0; k < cbs.length; k++) {
        if (!cbs[k].disabled) { names.push(cbs[k].value); }
      }
      wbDriverSetSelected(form, names);
      closeDialog();
    });

    overlay.appendChild(dlg);
    dlg.appendChild(title);
    dlg.appendChild(body);
    slot.appendChild(overlay);
    countPicked();
    search.focus();
  }

  document.addEventListener('change', function (evt) {
    var field = evt.target;
    if (!field || !field.matches) { return; }
    if (!field.matches('[data-wb-driver-enable]') && !field.matches('[data-wb-driver-mode-pick]')) { return; }
    var form = field.closest ? field.closest('form') : null;
    if (form) { wbDriverSyncForm(form); }
  });

  document.addEventListener('click', function (evt) {
    var target = evt.target;
    if (!target || !target.closest) { return; }
    var openBtn = target.closest('[data-wb-driver-pick-open]');
    if (openBtn) {
      var form = openBtn.closest('form');
      if (!form) { return; }
      var customPick = form.querySelector('[data-wb-driver-mode-pick][value="custom"]');
      if (customPick && !customPick.checked) { customPick.checked = true; wbDriverSyncForm(form); }
      openDriverPicker(form);
    }
  });

  /* =========================================================================
   * 5b) 驱动库搜索：纯前端实时过滤（不发请求）。
   *     每行由服务端带 data-wb-drv-hay（包名/INF/段名/结论/适用版本/体积的小写串），
   *     input 事件里就地按「空格分词、全部命中」过滤；旧实现每键 hx-post 刷新整片、
   *     既慢又会把输入框整个换掉（焦点丢失），故改为本地过滤。
   *     关键词仍随 hx-vals 透传，校验 / 删除 / 上传后由服务端按同一词过滤并回填。
   * ========================================================================= */
  function applyDriverLibraryFilter(root) {
    if (!root) { return; }
    var input = root.querySelector('[data-wb-drv-filter]');
    if (!input) { return; }
    var rows = root.querySelectorAll('tbody tr[data-wb-drv-hay]');
    var terms = String(input.value || '').toLowerCase().split(/\s+/).filter(function (t) { return t; });
    var hit = 0;
    for (var i = 0; i < rows.length; i++) {
      var hay = (rows[i].getAttribute('data-wb-drv-hay') || '').toLowerCase();
      var ok = true;
      for (var t = 0; t < terms.length; t++) {
        if (hay.indexOf(terms[t]) < 0) { ok = false; break; }
      }
      rows[i].hidden = !ok;
      if (ok) { hit++; }
    }
    var nomatch = root.querySelector('[data-wb-drv-nomatch]');
    if (nomatch) {
      nomatch.hidden = !(rows.length > 0 && hit === 0);
      var slot = nomatch.querySelector('[data-wb-drv-q]');
      if (slot) { slot.textContent = String(input.value || '').trim(); }
    }
    var summary = root.querySelector('[data-wb-drv-summary]');
    if (summary && rows.length) {
      var baseText = summary.getAttribute('data-wb-drv-base') || '';
      if (!baseText) { baseText = summary.textContent; summary.setAttribute('data-wb-drv-base', baseText); }
      summary.textContent = terms.length
        ? ('筛出 ' + hit + ' / 共 ' + rows.length + ' 个包')
        : baseText;
    }
  }

  document.addEventListener('input', function (evt) {
    var tgt = evt.target;
    if (!tgt || !tgt.matches || !tgt.matches('[data-wb-drv-filter]')) { return; }
    applyDriverLibraryFilter(tgt.closest('#pxe-drivers'));
  });
  document.body.addEventListener('htmx:afterSwap', function () {
    applyDriverLibraryFilter(document.querySelector('#pxe-drivers'));
  });
  document.addEventListener('DOMContentLoaded', function () {
    applyDriverLibraryFilter(document.querySelector('#pxe-drivers'));
  });

  /* iPXE 内置菜单正文预览：下拉切系统时从镜像节点换正文，纯 DOM 读取不发请求 */
  document.addEventListener('change', function (evt) {
    var field = evt.target;
    if (!field || !field.matches || !field.matches('[data-wb-ipxe-preview-select]')) { return; }
    syncIpxeMenuPreview();
  });

  /* =========================================================================
   * 6) SOL 串口控制台：EventSource 接收 BMC 串口回显（E-24）。
   *    受控连接：仅当文档中存在 [data-wb-sol-stream] 时才建立；导航离开或
   *    终端被替换（关闭态）即关闭，避免泄漏/自动重连死循环。
   *    回显以 textContent 追加（绝不用 innerHTML），杜绝 BMC 数据 XSS。
   *    不使用循环定时器、不自动重连：服务端主动 event:closed / event:error
   *    即关闭本端连接；连接意外断开也关闭本端（避免 EventSource 无限重连）。
   * ========================================================================= */
  var solSource = null;
  var solOut = null;

  function closeSol() {
    if (solSource) {
      try { solSource.close(); } catch (e) { /* 忽略重复关闭 */ }
      solSource = null;
    }
    solOut = null;
  }

  function appendSol(text) {
    if (!solOut) { return; }
    solOut.textContent += text;
    /* 自动滚到底部（一次性操作，非循环定时器） */
    solOut.scrollTop = solOut.scrollHeight;
  }

  function openSol(url, out) {
    closeSol();
    solOut = out;
    var es = new EventSource(url);
    solSource = es;
    es.addEventListener('data', function (evt) {
      appendSol((evt.data || '') + '\n');
    });
    es.addEventListener('status', function (evt) {
      appendSol((evt.data || '') + '\n');
    });
    es.addEventListener('closed', function (evt) {
      appendSol((evt.data || '会话已关闭') + '\n');
      closeSol();
    });
    es.addEventListener('error', function (evt) {
      /* 服务端主动 error 事件：关闭本端，避免 EventSource 自动重连死循环 */
      appendSol((evt.data || 'SOL 连接结束') + '\n');
      closeSol();
    });
    /* 原生 error（连接断开/网络异常）：同样关闭本端，不自动重连 */
    es.onerror = function () {
      appendSol('SOL 连接已断开\n');
      closeSol();
    };
  }

  function reconcileSol() {
    var term = document.querySelector('[data-wb-sol-stream]');
    if (!term) {
      closeSol();
      return;
    }
    var url = term.getAttribute('data-wb-sol-stream');
    var out = term.querySelector('#sol-output');
    if (!out) { closeSol(); return; }
    if (solSource && solOut === out && solSource._wbURL === url) { return; }
    openSol(url, out);
    if (solSource) { solSource._wbURL = url; }
  }

  document.body.addEventListener('htmx:load', function () {
    reconcileSol();
  });
  document.body.addEventListener('htmx:afterSwap', function () {
    reconcileSol();
  });
  document.body.addEventListener('htmx:beforeSwap', function () {
    /* #main 整体替换（导航离开控制台）时，提前关闭 SOL 连接 */
    reconcileSol();
  });
  window.addEventListener('beforeunload', closeSol);

  /* =========================================================================
   * 7) Wave 1：JSON API 消费（装机配置模板 / 批量装机模板 / PXE 预检 / 审计时间）
   *    同源请求（/ui/templates、/ui/pxe/preflight），非外部网络、非 SSRF；
   *    仅用 XHR（不引入 fetch()，保持离线 / 无外链门禁）。写操作仍走 htmx hx-post。
   *    模板列表 / 下拉为 GET JSON；预检为 GET JSON；删除为 XHR POST；
   *    创建 / 更新为 htmx hx-post，body 由 configRequest 序列化为 JSON。
   * ========================================================================= */
  function wave1Token() {
    var meta = document.querySelector('meta[name="csrf-token"]');
    return meta ? meta.getAttribute('content') : '';
  }

  function getJSON(url, cb) {
    var xhr = new XMLHttpRequest();
    xhr.open('GET', url, true);
    xhr.setRequestHeader('Accept', 'application/json');
    xhr.onload = function () {
      if (xhr.status >= 200 && xhr.status < 300) {
        try { cb(null, JSON.parse(xhr.responseText)); }
        catch (e) { cb(new Error('JSON 解析失败')); }
      } else { cb(new Error('请求失败 ' + xhr.status)); }
    };
    xhr.onerror = function () { cb(new Error('网络错误')); };
    xhr.send();
  }

  function postForm(url, params, cb) {
    var xhr = new XMLHttpRequest();
    xhr.open('POST', url, true);
    xhr.setRequestHeader('Content-Type', 'application/x-www-form-urlencoded');
    xhr.setRequestHeader('Accept', 'application/json');
    var token = wave1Token();
    if (token) { xhr.setRequestHeader('X-CSRF-Token', token); }
    var parts = [];
    params = params || {};
    if (token) { params.csrf_token = token; }
    for (var k in params) {
      if (Object.prototype.hasOwnProperty.call(params, k)) {
        parts.push(encodeURIComponent(k) + '=' + encodeURIComponent(params[k] == null ? '' : params[k]));
      }
    }
    xhr.onload = function () {
      if (xhr.status >= 200 && xhr.status < 300) { cb(null, xhr.responseText); }
      else { cb(new Error('请求失败 ' + xhr.status)); }
    };
    xhr.onerror = function () { cb(new Error('网络错误')); };
    xhr.send(parts.join('&'));
  }

  var templateCache = {};

  /* =========================================================================
   * 7b) 结构化安装配置模板：同属 kind=answer，body 为 {"__fmt":"profile", ...}。
   *     与纯文本应答模板共用列表 / 端点，按 body 形态分流到不同表单；
   *     root 口令只留在内存，绝不回填到 DOM 输入框或模板属性。
   * ========================================================================= */
  var profilePasswordKeep = {};

  function parseProfileBody(body) {
    var obj = body;
    if (typeof obj === 'string') {
      try { obj = JSON.parse(obj); } catch (e) { return null; }
    }
    if (obj && typeof obj === 'object' && obj.__fmt === 'profile') { return obj; }
    return null;
  }

  function profileFieldEl(form, key) {
    return form.querySelector('[data-wb-profile-field="' + key + '"]');
  }

  function profileFieldValue(form, key) {
    var el = profileFieldEl(form, key);
    return el ? String(el.value || '') : '';
  }

  /* C3：OS-only 容器判据。沿祖先链找最近的 data-wb-os-only="linux|windows"，
     返回该侧标记；未标记返回 ''。序列化时据此排除与当前 target_os 不匹配的字段，
     判据来自片段容器是否存在/匹配，不依赖控件 disabled 状态（隐藏与不渲染两种形态都适用）。 */
  function profileFieldOsSide(el) {
    var node = el;
    while (node && node.getAttribute) {
      var side = node.getAttribute('data-wb-os-only');
      if (side) { return side; }
      node = node.parentElement;
    }
    return '';
  }

  /* Windows 自定义分区行编辑器：行字段统一用 data-wb-partition-field，
     绝不挂 data-wb-profile-field（后者 querySelector 只取第一个，数组会被标量循环覆盖）。
     模板 HTML 中的初始行作为克隆原型缓存在 form 上，动态增删不影响原型结构。 */
  function partitionRowsBox(form) {
    return form ? form.querySelector('[data-wb-partition-rows]') : null;
  }

  function partitionProtoRow(form) {
    if (!form) { return null; }
    if (!form.__wbPartitionProto) {
      var box = partitionRowsBox(form);
      form.__wbPartitionProto = box ? box.querySelector('[data-wb-partition-row]') : null;
    }
    return form.__wbPartitionProto;
  }

  function resetPartitionRow(row) {
    if (!row) { return; }
    var fields = row.querySelectorAll('[data-wb-partition-field]');
    var defaults = { type: 'primary', size_gb: '0', fs: 'ntfs', letter: 'C', label: '' };
    for (var i = 0; i < fields.length; i++) {
      var k = fields[i].getAttribute('data-wb-partition-field');
      if (defaults[k] !== undefined) { fields[i].value = defaults[k]; }
    }
  }

  function nextPartitionLetter(form) {
    var used = {};
    var rows = form ? form.querySelectorAll('[data-wb-partition-row]') : [];
    for (var i = 0; i < rows.length; i++) {
      var el = rows[i].querySelector('[data-wb-partition-field="letter"]');
      if (el) { used[String(el.value || '').toUpperCase()] = true; }
    }
    for (var c = 67; c <= 90; c++) { /* C..Z，避开保留的 A/B */
      var L = String.fromCharCode(c);
      if (!used[L]) { return L; }
    }
    return '';
  }

  function makePartitionRow(form, values, letter) {
    var proto = partitionProtoRow(form);
    if (!proto) { return null; }
    var row = proto.cloneNode(true);
    resetPartitionRow(row);
    if (letter !== undefined && letter !== null) {
      var le = row.querySelector('[data-wb-partition-field="letter"]');
      if (le) { le.value = letter; }
    }
    if (values && typeof values === 'object') {
      var fields = row.querySelectorAll('[data-wb-partition-field]');
      for (var i = 0; i < fields.length; i++) {
        var k = fields[i].getAttribute('data-wb-partition-field');
        if (values[k] !== undefined && values[k] !== null) { fields[i].value = values[k]; }
      }
    }
    /* 老模板可能省略 recovery 行的 letter 键；克隆默认的 C 必须清掉，
       否则「recovery 带盘符」会被后端 T-79 拒绝。 */
    if (values && values.type === 'recovery' && (values.letter === undefined || values.letter === null)) {
      var rle = row.querySelector('[data-wb-partition-field="letter"]');
      if (rle) { rle.value = ''; }
    }
    return row;
  }

  function clearPartitionRows(form) {
    var box = partitionRowsBox(form);
    if (!box) { return null; }
    /* 必须在清空 DOM 之前缓存初始行原型，否则首次清空后 querySelector 再也取不到 */
    partitionProtoRow(form);
    box.textContent = '';
    return box;
  }

  function ensureOnePartitionRow(form) {
    var box = clearPartitionRows(form);
    if (!box) { return; }
    var row = makePartitionRow(form, null, 'C');
    if (row) { box.appendChild(row); }
  }

  /* 与后端 normalizeProfileNetmask 同口径：严格点分四段、无前导 0、高位连续 1，
     前缀 1–31。返回前缀长度，非法返回 -1。 */
  function netmaskPrefix(s) {
    if (!/^\d{1,3}(\.\d{1,3}){3}$/.test(s)) { return -1; }
    var parts = s.split('.');
    var mask = 0;
    for (var i = 0; i < parts.length; i++) {
      if (parts[i].length > 1 && parts[i].charAt(0) === '0') { return -1; }
      var n = Number(parts[i]);
      if (n < 0 || n > 255) { return -1; }
      mask = (mask * 256) + n;
    }
    var inv = (4294967295 - mask) >>> 0;
    if ((inv & ((inv + 1) >>> 0)) !== 0) { return -1; }
    var prefix = 0;
    for (var b = 0; b < 32; b++) {
      if (Math.floor(mask / Math.pow(2, 31 - b)) % 2 === 1) { prefix++; }
    }
    if (prefix < 1 || prefix > 31) { return -1; }
    return prefix;
  }

  function syncProfileNetmaskHint(form) {
    var el = profileFieldEl(form, 'netmask');
    var hint = form ? form.querySelector('[data-wb-netmask-prefix]') : null;
    if (!el || !hint) { return; }
    var v = String(el.value || '').trim();
    if (!v) { hint.textContent = '当前按 /24'; return; }
    var p = netmaskPrefix(v);
    hint.textContent = p > 0 ? ('当前按 /' + p) : '掩码格式不正确，应为连续的点分掩码';
  }

  /* 与后端 validIPv4 同口径：严格点分四段、每段 0-255、无前导 0、非 0.0.0.0。 */
  function isValidIPv4(s) {
    if (!/^\d{1,3}(\.\d{1,3}){3}$/.test(s)) { return false; }
    var parts = s.split('.');
    var unspecified = true;
    for (var i = 0; i < parts.length; i++) {
      if (parts[i].length > 1 && parts[i].charAt(0) === '0') { return false; }
      var n = Number(parts[i]);
      if (n > 255) { return false; }
      if (n !== 0) { unspecified = false; }
    }
    return !unspecified;
  }

  /* 条件字段：容器 data-wb-profile-group="key:value"，当前值不等即 hidden；
     值以 ! 开头表示取反（如 "os:!windows"：非 Windows 时显示）。
     只切 hidden，不写内联样式、不移除字段（契约字段集合恒定）。 */
  function syncProfileVisibility(form) {
    var groups = form.querySelectorAll('[data-wb-profile-group]');
    for (var i = 0; i < groups.length; i++) {
      var rule = String(groups[i].getAttribute('data-wb-profile-group') || '');
      var pos = rule.indexOf(':');
      if (pos < 0) { continue; }
      var expected = rule.slice(pos + 1);
      var negate = expected.charAt(0) === '!';
      if (negate) { expected = expected.slice(1); }
      /* 允许 os:ubuntu|debian 这类多值规则：命中任一即视为匹配。 */
      var expectedValues = expected.split('|');
      /* 分组名 os:* 是 target_os 的短别名；其余分组名即字段名（partition / ip_mode）。 */
      var fieldKey = rule.slice(0, pos);
      if (fieldKey === 'os') { fieldKey = 'target_os'; }
      var actual = profileFieldValue(form, fieldKey);
      var matched = expectedValues.indexOf(actual) >= 0;
      groups[i].hidden = negate ? matched : !matched;
    }
  }

  /* 应答格式随 OS 约束：preseed 仅 Ubuntu/Debian，autoyast 仅 SUSE。
     非法选项置灰；当前值被置灰时回到「自动」，避免提交后被后端 T-79 拒绝。 */
  function syncProfileAnswerFormat(form, os) {
    var sel = profileFieldEl(form, 'answer_format');
    if (!sel) { return; }
    var options = sel.options || sel.querySelectorAll('option');
    for (var i = 0; i < options.length; i++) {
      var v = String(options[i].value || '');
      if (v === 'preseed') { options[i].disabled = (os === 'suse'); }
      else if (v === 'autoyast') { options[i].disabled = (os !== 'suse'); }
    }
    if (sel.value === 'preseed' && os === 'suse') { sel.value = ''; }
    if (sel.value === 'autoyast' && os !== 'suse') { sel.value = ''; }
  }

  /* 目标系统联动入口：条件分组由 syncProfileVisibility 统一处理（含 os:ubuntu /
     os:windows / os:!windows），这里按 OS 联动桌面环境选项并给出中文说明。 */
  function syncProfileOsVisibility(form) {
    if (!form || !form.querySelectorAll) { return; }
    syncProfileVisibility(form);
    var os = profileFieldValue(form, 'target_os') || 'kylin';
    syncProfileAnswerFormat(form, os);
    /* SUSE 的自动 LVM / 表单 LVM 尚未实现（AutoYaST 的 LVM 结构另有一套 schema）：
       置灰 auto_lvm 与 LVM 子开关，已选 auto_lvm 时回退 auto_plain；advanced 的自定义
       XML 仍可自行写 LVM 节点，不受此限制。 */
    var pm = profileFieldEl(form, 'partition_mode');
    if (pm) {
      var pmOpts = pm.options || pm.querySelectorAll('option');
      for (var pi = 0; pi < pmOpts.length; pi++) {
        if (String(pmOpts[pi].value || '') === 'auto_lvm') { pmOpts[pi].disabled = (os === 'suse'); }
      }
      if (os === 'suse' && String(pm.value || '') === 'auto_lvm') { pm.value = 'auto_plain'; }
    }
    var lvmBox = profileFieldEl(form, 'lvm');
    if (lvmBox) {
      if (os === 'suse') { lvmBox.checked = false; lvmBox.disabled = true; }
      else { lvmBox.disabled = false; }
    }
    var isWin = os === 'windows';
    var hideDesktop = isWin || os === 'openeuler';
    var desktop = profileFieldEl(form, 'desktop');
    var corrected = false;
    if (desktop) {
      /* 与后端 profile_answer.go#desktopAllowedForOS 同口径：none 任意 OS；
         ukui 仅 kylin/uos，gnome 仅 centos-rhel，ubuntu-desktop 仅 ubuntu；
         windows / openEuler（及未知 OS）只有 none，且字段整体隐藏。
         openEuler comps 只有 gnome-desktop 组、没有 gnome-desktop-environment 环境，
         图形桌面必找不到组，因此产品上固定最小系统命令行。 */
      var allowed = ['none'];
      if (os === 'kylin' || os === 'uos') { allowed = ['none', 'ukui']; }
      else if (os === 'centos-rhel') { allowed = ['none', 'gnome']; }
      else if (os === 'ubuntu') { allowed = ['none', 'ubuntu-desktop']; }
      else if (os === 'debian') { allowed = ['none', 'debian-desktop']; }
      else if (os === 'suse') { allowed = ['none', 'suse-desktop']; }
      var options = desktop.options || desktop.querySelectorAll('option');
      var current = String(desktop.value || '');
      corrected = allowed.indexOf(current) < 0;
      for (var i = 0; i < options.length; i++) {
        var enabled = allowed.indexOf(String(options[i].value || '')) >= 0;
        options[i].disabled = !enabled;
        /* 非法组合自动纠偏到 none，避免提交时被 T-79 拒绝。
           只改 selected 不改 defaultSelected，form.reset() 仍回到默认 none。 */
        if (corrected && String(options[i].value || '') === 'none') { options[i].selected = true; }
      }
      var field = desktop.closest ? desktop.closest('.wb-form__field') : null;
      if (field) { field.hidden = hideDesktop; }
      else { desktop.hidden = hideDesktop; }
    }
    var hint = form.querySelector('[data-wb-profile-hint="desktop"]');
    if (hint) {
      var text = '';
      if (os === 'windows') {
        text = 'Windows 应答文件不使用桌面环境选项，该字段已隐藏并固定为「最小系统命令行」。';
      } else if (os === 'openeuler') {
        text = 'openEuler 默认不安装图形桌面，只安装 @core 最小系统命令行；该字段已隐藏并固定为「最小系统命令行」。';
      } else if (os === 'ubuntu') {
        text = '选择「Ubuntu Desktop 图形桌面」时，Ubuntu autoinstall 将安装 ubuntu-desktop 图形桌面；默认「最小系统命令行」。';
      } else if (os === 'debian') {
        text = '选择「Debian 图形桌面」时，preseed 将安装 Debian task-desktop；默认「最小系统命令行」。';
      } else if (os === 'suse') {
        text = '选择「SUSE GNOME 图形桌面」时，AutoYaST 将加入 gnome_desktop pattern；默认「最小系统命令行」。';
      } else if (os === 'centos-rhel') {
        text = 'CentOS / RHEL 可选「GNOME 图形桌面」；默认「最小系统命令行」。';
      } else if (os === 'kylin') {
        text = '麒麟可选「麒麟 UKUI 图形桌面」（comps 环境 kylin-desktop-environment）；默认「最小系统命令行」。';
      } else if (os === 'uos') {
        text = '统信 UOS 20 的桌面是 DDE（深度桌面环境），选「图形桌面」时按工作站环境 workstation-product-environment 安装；默认「最小系统命令行」。';
      } else {
        text = '当前目标系统仅支持「最小系统命令行」。';
      }
      if (corrected) { text = '桌面选项与当前目标系统不匹配，已自动回退到「最小系统命令行」；' + text; }
      hint.textContent = text;
      hint.hidden = hideDesktop;
    }

    /* F-08：Windows 不消费通用「分区方式 / LVM / 桌面环境」控件（后端渲染契约不变）。
       置灰并在序列化时排除，避免隐藏控件里的残留值被写进应答模板 body；
       切回 Linux 等其它 OS 时恢复可编辑。Windows 专属分区走 win_partition_mode /
       win_partitions，桌面环境在 Windows 下固定 none（最小系统命令行）。 */
    var winDisabledKeys = ['partition', 'lvm', 'desktop'];
    for (var di = 0; di < winDisabledKeys.length; di++) {
      var dEl = profileFieldEl(form, winDisabledKeys[di]);
      if (dEl) {
        dEl.disabled = isWin ||
          (winDisabledKeys[di] === 'desktop' && hideDesktop) ||
          (winDisabledKeys[di] === 'lvm' && os === 'suse');
      }
    }
    /* 1.5：OS-only 容器侧别显隐（与 data-wb-profile-group 规则正交）。
       旧缺陷：Linux 侧 data-wb-os-only 容器在 Windows 下只做了序列化过滤、视觉仍可见；
       这里按侧别标记真隐藏（hidden 属性，CSS [hidden]{display:none !important} 兜底）。 */
    syncOsOnlyGroups(form);
    /* 2.6：卷候选下拉按镜像选择方式切换提交值（index 提交序号 / name 提交名称）。 */
    syncWinVolumeOptions(form);
    syncProfileNetmaskHint(form);
  }

  /* 1.5：按当前 target_os 刷所有 data-wb-os-only 容器的 hidden。
     判据只看侧别标记（linux/windows），不依赖控件 disabled；初始渲染与切换后各刷一次。
     target_os 为空（首屏未选）按 Linux 侧处理，与服务端默认 Linux 组一致。 */
  function syncOsOnlyGroups(form) {
    if (!form || !form.querySelectorAll) { return; }
    var os = profileFieldValue(form, 'target_os') || 'kylin';
    var curWin = os === 'windows';
    var boxes = form.querySelectorAll('[data-wb-os-only]');
    for (var i = 0; i < boxes.length; i++) {
      var side = boxes[i].getAttribute('data-wb-os-only');
      var sideWin = side === 'windows';
      boxes[i].hidden = sideWin !== curWin;
    }
  }

  /* 2.6：win_image_key 为卷候选下拉时，按 win_image_mode 切换 option.value：
     index 模式提交序号（data-wim-index），name 模式提交镜像名（data-wim-name）。
     文本输入态不处理；选项文案（index — name (edition)）保持不变。 */
  function syncWinVolumeOptions(form) {
    if (!form) { return; }
    var mode = profileFieldEl(form, 'win_image_mode');
    var key = profileFieldEl(form, 'win_image_key');
    if (!key || key.tagName !== 'SELECT') { return; }
    var nameMode = mode && mode.value === 'name';
    var opts = key.querySelectorAll('option');
    for (var i = 0; i < opts.length; i++) {
      if (nameMode) { opts[i].value = opts[i].dataset.wimName || ''; }
      else { opts[i].value = opts[i].dataset.wimIndex || opts[i].value; }
    }
  }

  /* 1.2：第二层 / 第三层 summary 右侧常驻当前生效值（方案带入 > 表单当前值 > 默认值）。
     方案带入值由 pxe_console.js 回填进控件后，本函数读到的即方案值；空值回退默认选项文案。
     product_key / custom_part 不在摘要里回显明文，只标注已填写 / 未填写。 */
  function syncOverrideSummary(form) {
    if (!form || !form.querySelectorAll) { return; }
    var badges = form.querySelectorAll('[data-wb-summary]');
    if (!badges.length) { return; }
    var labels = {
      os_version: '版本', partition_mode: '分区', partition: '分区', desktop: '桌面', asset_id: '资产',
      win_image_key: '镜像', custom_part: '手写分区', product_key: '安装密钥'
    };
    for (var i = 0; i < badges.length; i++) {
      var key = badges[i].getAttribute('data-wb-summary');
      var el = profileFieldEl(form, key);
      var v = el ? String(el.value || '').trim() : '';
      if (key === 'product_key' || key === 'custom_part') {
        badges[i].textContent = (labels[key] || key) + '：' + (v ? '已填写' : '未填写');
        continue;
      }
      /* 下拉字段摘要取「所选选项文案」而不是 value：value 是机器码（如 none / auto_plain），
         直接回显会在中文界面上露出英文枚举值。空选项才回退首项文案。 */
      if (el && el.tagName === 'SELECT' && el.options && el.options.length) {
        if (el.selectedIndex >= 0 && el.options[el.selectedIndex]) {
          v = String(el.options[el.selectedIndex].text || '').trim();
        } else if (!v) {
          v = String(el.options[0].text || '').trim();
        }
      }
      badges[i].textContent = (labels[key] || key) + '：' + (v || '—');
    }
  }

  /* 字段级预校验：T-79 由「笼统失败」改为「当场定位到具体字段」。
     与后端 profile_answer.go 同口径：hostname 白名单 / size ^\d+$<=65536 /
     static 模式三元组 IPv4。用浏览器原生 setCustomValidity + reportValidity 提示中文，
     不拼中文进 HTTP 头或 URL，避免乱码；校验失败返回 false 由调用方 preventDefault。 */
  function validateProfileForm(form) {
    var all = form.querySelectorAll('[data-wb-profile-field]');
    for (var a = 0; a < all.length; a++) { all[a].setCustomValidity(''); }
    /* 数组行字段独立于标量字段，单独清空上一次校验残留 */
    var pRows0 = form.querySelectorAll('[data-wb-partition-row]');
    for (var pr0 = 0; pr0 < pRows0.length; pr0++) {
      var pCells0 = pRows0[pr0].querySelectorAll('[data-wb-partition-field]');
      for (var pq0 = 0; pq0 < pCells0.length; pq0++) { pCells0[pq0].setCustomValidity(''); }
    }
    var firstInvalid = null;
    function fail(el, msg) {
      el.setCustomValidity(msg);
      if (!firstInvalid) { firstInvalid = el; }
    }

    /* 1) hostname：字母数字 . - _ / :，禁止空格 / = / 换行 / 粘入的分区指令 */
    var hostname = profileFieldEl(form, 'hostname');
    if (hostname) {
      var hv = String(hostname.value || '');
      if (hv && !/^[A-Za-z0-9._/:-]+$/.test(hv)) {
        fail(hostname, '主机名只能包含字母、数字和 . - _ / :（禁止空格、= 等字符）');
      }
    }

    /* 2) 分区大小：空=0；否则必须是十进制整数且不超过 65536 GB */
    var sizeKeys = ['root_size', 'boot_size', 'swap_size', 'home_size'];
    for (var s = 0; s < sizeKeys.length; s++) {
      var sizeEl = profileFieldEl(form, sizeKeys[s]);
      if (!sizeEl) { continue; }
      var sv = String(sizeEl.value || '').trim();
      if (sv && (!/^\d+$/.test(sv) || Number(sv) > 65536)) {
        fail(sizeEl, '容量必须是 0~65536 的整数（GB），0 表示不创建或用满剩余');
      }
    }

    /* 2b) 磁盘容量声明：空=未声明；否则 0~4096 的十进制整数（GB，与后端 T-79 口径一致） */
    var diskEl = profileFieldEl(form, 'disk_size_gb');
    if (diskEl) {
      var dv = String(diskEl.value || '').trim();
      if (dv && (!/^\d+$/.test(dv) || Number(dv) > 4096)) {
        fail(diskEl, '磁盘容量必须是 0~4096 的整数（GB），留空表示未声明');
      }
    }

    /* 3) 静态 IP 模式：IP / 网关 / DNS 必须是合法 IPv4；掩码另按连续点分掩码校验 */
    var ipMode = profileFieldEl(form, 'ip_mode');
    if (ipMode && ipMode.value === 'static') {
      var ipKeys = ['static_ip', 'gateway', 'dns'];
      for (var p = 0; p < ipKeys.length; p++) {
        var ipEl = profileFieldEl(form, ipKeys[p]);
        if (!ipEl) { continue; }
        if (!isValidIPv4(String(ipEl.value || '').trim())) {
          fail(ipEl, '请填写合法的 IPv4 地址（如 192.168.17.222）');
        }
      }
      var maskEl = profileFieldEl(form, 'netmask');
      var maskRaw = maskEl ? String(maskEl.value || '').trim() : '';
      if (maskRaw && netmaskPrefix(maskRaw) < 0) {
        fail(maskEl, '请填写连续的点分掩码（如 255.255.255.0 或 255.255.252.0），不要填 /22');
      }
    }

    /* 5) Windows 产品密钥：必填（与后端 T-141 同口径）。发布版镜像不带密钥时首启
       必停在「现在该输入产品密钥了」，硬跳过会留在半 OOBE（能设口令但登不进去），
       故这里当场拦下，不再等备料失败。格式与 normalizeWinProductKey 一致。 */
    var pkInput = profileFieldEl(form, 'product_key');
    if (pkInput) {
      var winPane = form.querySelector('[data-wb-os-only="windows"]');
      var isWinTarget = winPane ? !winPane.hidden : false;
      var pkv = String(pkInput.value || '').replace(/\s+/g, '');
      if (isWinTarget && !pkv) {
        fail(pkInput, 'Windows 装机必须填写安装密钥（25 位，如 XXXXX-XXXXX-XXXXX-XXXXX-XXXXX），否则系统首次开机会停在密钥页且无法登录。该密钥仅用于安装，不代表激活');
      } else if (pkv && !/^[A-Za-z0-9]{5}(?:-[A-Za-z0-9]{5}){4}$/.test(pkv) && !/^[A-Za-z0-9]{25}$/.test(pkv)) {
        fail(pkInput, '产品密钥应为 25 位（XXXXX-XXXXX-XXXXX-XXXXX-XXXXX），只含字母和数字');
      }
    }

    /* 4) Windows 自定义分区：仅 custom 模式校验。严格对齐后端
       profile_answer.go#parseWinPartitions / winVolumeLabelValid / validProfileSize：
       第 0 项必须 primary+非空盘符；primary 盘符 A-Z 且 fs∈{ntfs,fat32}；
       recovery 盘符必须留空；卷标白名单 [A-Za-z0-9 _.-]；size 空串=0=用满剩余。 */
    var winMode = profileFieldEl(form, 'win_partition_mode');
    if (winMode && winMode.value === 'custom') {
      var wRows = form.querySelectorAll('[data-wb-partition-row]');
      if (!wRows.length) { fail(winMode, '自定义分区至少需要一行'); }
      /* 后端上限 126（GPT 128 分区减去 EFI/MSR 固定 2 个） */
      if (wRows.length > 126) { fail(winMode, 'Windows 自定义分区最多 126 行'); }
      var seenExtend = false;
      for (var r = 0; r < wRows.length; r++) {
        var f = {};
        var cells = wRows[r].querySelectorAll('[data-wb-partition-field]');
        for (var c = 0; c < cells.length; c++) {
          f[cells[c].getAttribute('data-wb-partition-field')] = cells[c];
        }
        var type = f.type ? String(f.type.value || '') : '';
        if (type !== 'primary' && type !== 'recovery') {
          if (f.type) { fail(f.type, '分区类型只能是 primary 或 recovery'); }
        }
        /* 后端 L239-241：数组第 0 项为系统分区，必须 primary 且盘符为大写字母。
           这里单独给第 0 行更明确的提示；第 1+ 行走下方通用盘符校验，避免同一元素重复 setCustomValidity。 */
        if (r === 0) {
          if (type !== 'primary' && f.type) {
            fail(f.type, '第一个分区必须是系统盘 primary');
          }
          /* 第0行为 recovery 时 letter 已被 change 委托清空，属正确状态，
             不再报「必须有大写盘符」；该场景仅由上方 type 提示负责。 */
          if (type === 'primary' && f.letter && !/^[A-Z]$/.test(String(f.letter.value || ''))) {
            fail(f.letter, '第一个分区（系统盘）必须有大写盘符，如 C');
          }
        }
        /* 后端 validProfileSize：空串=0；否则 ^\d+$ 且 ≤65536。前端不 trim，
           与后端逐字节同口径（" 200 " 必须被拒，不能校验 trim 后却提交原值）。 */
        var sz = f.size_gb ? String(f.size_gb.value || '') : '';
        if (sz && (!/^\d+$/.test(sz) || Number(sz) > 65536)) {
          if (f.size_gb) { fail(f.size_gb, '容量必须是 0~65536 的整数（GB），0 或留空表示用满剩余'); }
        }
        if (sz === '' || sz === '0') {
          if (seenExtend || r !== wRows.length - 1) {
            if (f.size_gb) { fail(f.size_gb, '用满剩余（0 或留空）只能有一个，且必须是最后一行'); }
          }
          seenExtend = true;
        }
        /* 盘符：primary 必须单个大写字母；recovery 必须留空（后端显式拒绝带盘符的 recovery） */
        if (type === 'primary') {
          if (r !== 0 && f.letter && !/^[A-Z]$/.test(String(f.letter.value || ''))) {
            fail(f.letter, '主分区盘符必须是单个大写字母（如 C）');
          }
          if (f.fs && !/^(ntfs|fat32)$/.test(String(f.fs.value || ''))) {
            fail(f.fs, '主分区文件系统只能是 ntfs 或 fat32');
          }
        } else if (type === 'recovery') {
          if (f.letter && String(f.letter.value || '') !== '') {
            fail(f.letter, 'recovery 分区不能分配盘符，请清空');
          }
        }
        /* 卷标：空串合法；非空 ≤32 字节且仅 ASCII 字母数字空格 -_.（后端 winVolumeLabelValid） */
        if (f.label) {
          var lab = String(f.label.value || '');
          if (lab.length > 32 || (lab !== '' && !/^[A-Za-z0-9 _.-]+$/.test(lab))) {
            fail(f.label, '卷标不超过 32 字符，只能用英文字母、数字、空格和 -_.（不支持中文和标点）');
          }
        }
      }
    }

    /* Windows 镜像版本：与后端 win_image_mode / win_image_key / win_source_path 契约同口径。
       index 模式 key 非空必须是十进制数字；name 模式 key 与 source_path 禁止 XML 元字符
       （& < > 双引号 单引号）及换行 / 回车 / 制表符；source_path 非空且不超过 260 字符。
       空串均合法：key 缺省按 1，source_path 留空则不写 <Path>。 */
    var winImageMode = profileFieldEl(form, 'win_image_mode');
    var winImageKey = profileFieldEl(form, 'win_image_key');
    var winImageKeyValue = winImageKey ? String(winImageKey.value || '') : '';
    var xmlMeta = /[&<>"'\n\r\t]/;
    if (winImageMode && winImageMode.value === 'index' && winImageKeyValue) {
      if (!/^\d+$/.test(winImageKeyValue)) {
        fail(winImageKey, '按索引安装时，镜像索引必须填十进制数字（留空默认 1）');
      }
    } else if (winImageMode && winImageMode.value === 'name' && winImageKeyValue && xmlMeta.test(winImageKeyValue)) {
      fail(winImageKey, '镜像名称不能包含 & < > 双引号、单引号或换行、回车、制表符');
    }
    var winSourcePath = profileFieldEl(form, 'win_source_path');
    if (winSourcePath) {
      var wsv = String(winSourcePath.value || '');
      if (wsv.length > 260) {
        fail(winSourcePath, '安装源路径不能超过 260 个字符');
      } else if (wsv && xmlMeta.test(wsv)) {
        fail(winSourcePath, '安装源路径不能包含 & < > 双引号、单引号或换行、回车、制表符');
      }
    }

    /* 产品密钥不参与方案保存：它只在「一键装机」时按次填写并直接注入当次应答，
       绝不写进模板 body（否则会落库成明文）。 */


    if (firstInvalid) {
      try { firstInvalid.reportValidity(); } catch (e) { /* 老浏览器降级：仅设置自定义错误 */ }
      return false;
    }
    return true;
  }

  function syncAllProfileForms(root) {
    var scope = root && root.querySelectorAll ? root : document;
    var forms = scope.querySelectorAll('form[data-wb-profile-form]');
    for (var i = 0; i < forms.length; i++) { syncProfileOsVisibility(forms[i]); }
    /* 1.5：非 profile-form 的表单（如 /pxe 一键装机）也要刷 OS-only 容器显隐；
       初始渲染 DOM 就绪即刷一次，不只依赖 change 事件。 */
    var allForms = scope.querySelectorAll('form');
    for (var f = 0; f < allForms.length; f++) {
      syncProfileVisibility(allForms[f]);
      syncOsOnlyGroups(allForms[f]);
      syncWinVolumeOptions(allForms[f]);
      syncOverrideSummary(allForms[f]);
    }
  }

  function renderTemplateList(ul, kind, items) {
    ul.textContent = '';
    if (!items || !items.length) {
      var empty = document.createElement('li');
      empty.className = 'wb-template-empty';
      empty.textContent = '暂无模板';
      ul.appendChild(empty);
      return;
    }
    for (var i = 0; i < items.length; i++) {
      (function (it) {
        var li = document.createElement('li');
        li.className = 'wb-template-item';
        var main = document.createElement('div');
        main.className = 'wb-template-item__main';
        var name = document.createElement('span');
        name.className = 'wb-template-item__name';
        name.textContent = it.name || ('#' + it.id);
        main.appendChild(name);
        if (it.description) {
          var desc = document.createElement('span');
          desc.className = 'wb-template-item__desc';
          desc.textContent = it.description;
          main.appendChild(desc);
        }
        /* ISO 模板行补一行关键信息（介质指纹 + os_key），一眼看清锁定的是哪份 ISO */
        if (kind === 'iso') {
          var isoBody = null;
          try { isoBody = typeof it.body === 'string' ? JSON.parse(it.body) : it.body; } catch (err) { isoBody = null; }
          if (isoBody && typeof isoBody === 'object') {
            var bits = [];
            if (isoBody.iso_sha12) { bits.push('sha12 ' + isoBody.iso_sha12); }
            if (isoBody.os_key) { bits.push('os_key ' + isoBody.os_key); }
            if (bits.length) {
              var meta = document.createElement('span');
              meta.className = 'wb-template-item__meta';
              meta.textContent = bits.join(' · ');
              main.appendChild(meta);
            }
          }
        }
        li.appendChild(main);
        var actions = document.createElement('span');
        actions.className = 'wb-row-actions';
        var editBtn = document.createElement('button');
        editBtn.type = 'button';
        editBtn.className = 'wb-btn wb-btn--sm wb-btn--link';
        editBtn.textContent = '编辑 / 重命名';
        editBtn.setAttribute('data-wb-template-edit', String(it.id));
        editBtn.setAttribute('data-wb-template-kind', kind);
        actions.appendChild(editBtn);
        var delBtn = document.createElement('button');
        delBtn.type = 'button';
        delBtn.className = 'wb-btn wb-btn--sm wb-btn--link';
        delBtn.textContent = '删除';
        delBtn.setAttribute('data-wb-template-delete', String(it.id));
        delBtn.setAttribute('data-wb-template-kind', kind);
        actions.appendChild(delBtn);
        li.appendChild(actions);
        ul.appendChild(li);
      })(items[i]);
    }
  }

  function loadTemplateList(kind, ul) {
    getJSON('/ui/templates?kind=' + encodeURIComponent(kind), function (err, items) {
      if (err) {
        ul.textContent = '';
        var li = document.createElement('li');
        li.className = 'wb-template-error';
        li.textContent = '模板列表加载失败';
        ul.appendChild(li);
        return;
      }
      templateCache[kind] = items || [];
      renderTemplateList(ul, kind, templateCache[kind]);
      var badge = document.querySelector('[data-wb-template-count="' + kind + '"]');
      if (badge) { badge.textContent = String(templateCache[kind].length); }
    });
  }

  function refreshTemplateLists() {
    var lists = document.querySelectorAll('[data-wb-template-list]');
    for (var i = 0; i < lists.length; i++) {
      loadTemplateList(lists[i].getAttribute('data-wb-template-list'), lists[i]);
    }
  }

  function populateTemplateSelect(select) {
    var prev = select.value;
    var kind = select.getAttribute('data-wb-template-select');
    getJSON('/ui/templates?kind=' + encodeURIComponent(kind), function (err, items) {
      if (err) { return; }
      var placeholder = document.createElement('option');
      placeholder.value = '';
      /* ipxe 下拉的空值=未指定=用内置模板；文案明确为「默认模板（内置）」，其它 kind 保持原样 */
      placeholder.textContent = kind === 'ipxe' ? '默认模板（内置）' : '请选择模板';
      select.innerHTML = '';
      select.appendChild(placeholder);
      items = items || [];
      for (var i = 0; i < items.length; i++) {
        var opt = document.createElement('option');
        opt.value = String(items[i].id);
        opt.textContent = items[i].name || ('#' + items[i].id);
        select.appendChild(opt);
      }
      /* 保留用户已选模板：仅当旧值仍存在于新选项中才恢复；空值不回写 */
      if (prev) {
        for (var j = 0; j < select.options.length; j++) {
          if (select.options[j].value === prev) { select.value = prev; break; }
        }
      }
    });
  }

  function refreshTemplateSelects() {
    var selects = document.querySelectorAll('[data-wb-template-select]');
    for (var i = 0; i < selects.length; i++) { populateTemplateSelect(selects[i]); }
  }

  function loadTemplateIntoForm(kind, id) {
    var items = templateCache[kind] || [];
    var item = null;
    for (var i = 0; i < items.length; i++) {
      if (String(items[i].id) === String(id)) { item = items[i]; break; }
    }
    if (!item) { return; }
    /* ISO / iPXE 模板改用弹层编辑：这里只做兜底转发，避免回落到已下线的常驻表单 */
    if (kind === 'iso') { openIsoTemplateDialog(item); return; }
    if (kind === 'ipxe') { openIpxeTemplateDialog(item); return; }
    /* answer 同时存在纯文本 / 结构化两种表单：按 body 形态选中其中一个 */
    var profile = kind === 'answer' ? parseProfileBody(item.body) : null;
    var selector = '[data-wb-template-form]:not([data-wb-quick-form])[data-wb-template-kind="' + kind + '"]';
    if (kind === 'answer') { selector += profile ? '[data-wb-profile-form]' : ':not([data-wb-profile-form])'; }
    var form = document.querySelector(selector);
    if (!form) { return; }
    /* 两个 answer 表单互斥：先复位另一个，避免残留 edit-id 让下一次保存误更新旧记录 */
    if (kind === 'answer') {
      var siblings = document.querySelectorAll('[data-wb-template-kind="answer"]:not([data-wb-quick-form])');
      for (var s = 0; s < siblings.length; s++) {
        if (siblings[s] !== form) { resetTemplateFormForCreate(siblings[s]); }
      }
    }
    /* 结构化表单回填前恢复模板默认选项/默认值：老模板缺新字段时自动落到
       target_os=kylin、size 默认、lvm=false、custom_part 空，避免残留上次编辑值。 */
    if (profile) { form.reset(); }
    var nameEl = form.querySelector('[name="name"]');
    if (nameEl) { nameEl.value = item.name || ''; }
    var descEl = form.querySelector('[name="description"]');
    if (descEl) { descEl.value = item.description || ''; }
    if (profile) {
      var pfields = form.querySelectorAll('[data-wb-profile-field]');
      for (var f = 0; f < pfields.length; f++) {
        var key = pfields[f].getAttribute('data-wb-profile-field');
        /* root 口令永不写入 DOM；仅在内存里保留，提交留空时原值透传 */
        if (key === 'root_password') { continue; }
        var pv = profile[key];
        if (pv !== undefined && pv !== null) {
          /* lvm 是 JSON boolean；老模板里可能存成 "true"/"false"，两种都兼容回填 */
          if (pfields[f].type === 'checkbox') {
            pfields[f].checked = (pv === true || pv === 'true' || pv === 1 || pv === '1');
          } else if (pfields[f].tagName === 'SELECT' && String(pv) === '') {
            /* 老模板里 target_os 等 select 存成空串时，不要写入空值：
               写入会让 selectedIndex 变成 -1（下拉显示空白且无占位项），
               用户看不见「到底选中了什么」。保留页面默认选项即可，
               后端对空 target_os 的默认值（kylin）与默认选项一致。 */
          } else {
            pfields[f].value = pv;
          }
        }
      }
      profilePasswordKeep[String(id)] = String(profile.root_password || '');
      /* 旧模板（无 partition_mode）按后端归一化口径反推四模式：
         partition=custom + 有 custom_part → advanced；custom 无手写 → custom_plain；
         partition=auto + lvm=true → auto_lvm；其余 auto_plain。
         这样打开老模板不会把「高级手写」静默降级成自动分区。 */
      var pmSel = form.querySelector('[data-wb-profile-field="partition_mode"]');
      if (pmSel && !profile.partition_mode) {
        var legacyMode = 'auto_plain';
        var legacyPart = String(profile.partition || '');
        var legacyLvm = profile.lvm === true || profile.lvm === 'true' || profile.lvm === 1 || profile.lvm === '1';
        var legacyPartText = String(profile.custom_part || '').trim();
        if (legacyPart === 'custom') {
          legacyMode = legacyPartText !== '' ? 'advanced' : 'custom_plain';
        } else if (legacyLvm) {
          legacyMode = 'auto_lvm';
        }
        pmSel.value = legacyMode;
      }
      /* Windows 自定义分区：win_partitions 是数组，绝不能走上面的标量循环
         （querySelector 只取第一个，会让所有行被同一个值覆盖）。先清空行容器，
         再按数组逐行克隆初始行结构回填；无数组/空数组则留一个默认空行。 */
      var partsBox = clearPartitionRows(form);
      if (partsBox) {
        var parts = profile.win_partitions;
        if (parts && Object.prototype.toString.call(parts) === '[object Array]' && parts.length) {
          for (var pi = 0; pi < parts.length; pi++) {
            var prow = makePartitionRow(form, parts[pi]);
            if (prow) { partsBox.appendChild(prow); }
          }
        } else {
          var emptyRow = makePartitionRow(form, null, 'C');
          if (emptyRow) { partsBox.appendChild(emptyRow); }
        }
      }
      syncProfileOsVisibility(form);
    } else {
      var rawEl = form.querySelector('[data-wb-body-field="__raw__"]');
      if (rawEl) {
        /* ipxe 新 body 为 JSON 信封 {target_os,__raw__}：编辑回填时拆开，避免把整段
           JSON 塞进 textarea 后再次保存被二次包装；老纯文本 body 原样回填（后端兼容）。 */
        var ipxeBody = null;
        if (kind === 'ipxe' && typeof item.body === 'string') {
          try { ipxeBody = JSON.parse(item.body); } catch (e) { ipxeBody = null; }
        }
        /* target_os 每次编辑都先归零，避免「编辑信封模板后再编辑老纯文本模板」残留上一次的绑定值 */
        var ipxeTosEl = form.querySelector('[data-wb-body-field="target_os"]');
        if (kind === 'ipxe' && ipxeTosEl) { ipxeTosEl.value = ''; }
        if (ipxeBody && typeof ipxeBody === 'object' && typeof ipxeBody.__raw__ === 'string') {
          rawEl.value = ipxeBody.__raw__;
          if (ipxeTosEl) { ipxeTosEl.value = ipxeBody.target_os ? String(ipxeBody.target_os) : ''; }
        } else if (kind === 'answer' && typeof item.body === 'string' && item.body.charAt(0) === '{') {
          /* 纯文本应答模板的新 body 包裹在信封 {__fmt:"raw",answer_format,text} 里：
             回填时拆出正文与格式，避免整段 JSON 进 textarea 被二次包装。老裸文本模板
             （无信封）按下方的 else 分支原样回填，格式下拉保持默认 kickstart。 */
          var answerEnv = null;
          try { answerEnv = JSON.parse(item.body); } catch (e) { answerEnv = null; }
          var answerFmtEl = form.querySelector('[data-wb-answer-format]');
          if (answerFmtEl) { answerFmtEl.value = 'kickstart'; }
          if (answerEnv && answerEnv.__fmt === 'raw' && typeof answerEnv.text === 'string') {
            rawEl.value = answerEnv.text;
            if (answerFmtEl && (answerEnv.answer_format === 'kickstart' || answerEnv.answer_format === 'preseed')) {
              answerFmtEl.value = answerEnv.answer_format;
            }
          } else {
            rawEl.value = item.body;
          }
        } else {
          rawEl.value = (item.body && typeof item.body === 'string') ? item.body
            : (typeof item.body === 'object' ? JSON.stringify(item.body) : '');
        }
      } else {
        var bodyObj = item.body;
        if (typeof bodyObj === 'string') { try { bodyObj = JSON.parse(bodyObj); } catch (e) { bodyObj = null; } }
        if (bodyObj && typeof bodyObj === 'object') {
          var fields = form.querySelectorAll('[data-wb-body-field]');
          for (var b = 0; b < fields.length; b++) {
            var bk = fields[b].getAttribute('data-wb-body-field');
            var bv = bodyObj[bk];
            if (bv !== undefined && bv !== null) { fields[b].value = bv; }
          }
          /* 方案级 Windows 驱动注入回填（2026-11-29 三态）：
             win_drivers_mode=off → 主开关不勾；all → 勾上 + 全部注入；
             custom → 勾上 + 自定义注入，并把 win_drivers 回填到隐藏 input。
             老方案（没有 mode 字段）：有非空 win_drivers 视为自定义，否则视为历史「全部注入」。 */
          var drvEnableEl = form.querySelector('[data-wb-driver-enable]');
          if (drvEnableEl) {
            var drvMode = bodyObj.win_drivers_mode;
            var drvSel = Array.isArray(bodyObj.win_drivers) ? bodyObj.win_drivers : [];
            if (drvMode === 'off') {
              drvEnableEl.checked = false;
            } else if (drvMode === 'all' || drvMode === 'custom') {
              drvEnableEl.checked = true;
            } else {
              drvEnableEl.checked = true;
              drvMode = drvSel.length ? 'custom' : 'all';
            }
            var drvRadio = form.querySelector('[data-wb-driver-mode-pick][value="' + drvMode + '"]');
            if (drvRadio && drvMode !== 'off') { drvRadio.checked = true; }
            wbDriverSetSelected(form, drvMode === 'custom' ? drvSel : []);
            wbDriverSyncForm(form);
          }
        }
      }
    }
    form.setAttribute('hx-post', '/templates/' + id + '/update');
    var idInput = form.querySelector('input[name="id"]');
    if (!idInput) {
      idInput = document.createElement('input');
      idInput.type = 'hidden';
      idInput.name = 'id';
      form.appendChild(idInput);
    }
    idInput.value = String(id);
    form.setAttribute('data-wb-template-edit-id', String(id));
    var cancel = form.querySelector('[data-wb-template-cancel]');
    if (cancel) { cancel.hidden = false; }
    /* 折叠区里的表单（纯文本应答补充区）编辑时必须先展开，否则回填后用户看不到目标表单 */
    var ownerDetails = form.closest ? form.closest('details') : null;
    if (ownerDetails && typeof ownerDetails.open !== 'undefined') { ownerDetails.open = true; }
    if (form.scrollIntoView) { form.scrollIntoView({ behavior: 'smooth' }); }
    /* 重命名入口：加载后聚焦名称框并全选，用户可直接改名字 */
    if (nameEl) { nameEl.focus(); nameEl.select(); }
  }

  function resetTemplateForm(form) {
    var oldId = form.getAttribute('data-wb-template-edit-id');
    if (oldId && profilePasswordKeep[oldId]) { delete profilePasswordKeep[oldId]; }
    form.setAttribute('hx-post', '/templates');
    var idInput = form.querySelector('input[name="id"]');
    if (idInput) { idInput.parentNode.removeChild(idInput); }
    form.removeAttribute('data-wb-template-edit-id');
    var cancel = form.querySelector('[data-wb-template-cancel]');
    if (cancel) { cancel.hidden = true; }
  }

  /* 更新成功后彻底回到「新建」态：只改 hx-post/id 不够，残留的旧 name/body 会误导下一次新增 */
  function resetTemplateFormForCreate(form) {
    resetTemplateForm(form);
    var fields = form.querySelectorAll('input[name="name"], input[name="description"], [data-wb-body-field]');
    for (var i = 0; i < fields.length; i++) { fields[i].value = ''; }
    if (form.hasAttribute('data-wb-profile-form')) {
      /* 恢复 select 默认选项与主机名 / 时区等默认值，条件字段回到初始可见态 */
      form.reset();
      /* form.reset() 不移除动态增删的分区行：清空后插回一个默认行，避免残留上一次编辑的数组 */
      ensureOnePartitionRow(form);
      syncProfileOsVisibility(form);
    } else {
      /* 纯文本应答表单：格式下拉回到 kickstart 默认，避免下一次新增继承上一次编辑的 preseed */
      var fmtReset = form.querySelector('[data-wb-answer-format]');
      if (fmtReset) { fmtReset.value = 'kickstart'; }
    }
  }

  /* 一键另存为模板：把当前配置 / 生成结果写入对应隐藏表单，提交到既有 POST /templates。
     不新增端点；body 序列化、CSRF、ASCII Toast、列表刷新均复用 data-wb-template-form 链路。 */
  var QUICK_TEMPLATE_LABELS = {
    iso: 'ISO镜像', answer: '应答文件', ipxe: 'iPXE脚本'
  };

  function quickTemplateName(kind) {
    var d = new Date();
    var p = function (n) { return n < 10 ? '0' + n : String(n); };
    var stamp = String(d.getFullYear()) + p(d.getMonth() + 1) + p(d.getDate())
      + '-' + p(d.getHours()) + p(d.getMinutes()) + p(d.getSeconds());
    var rand = String(Math.floor(Math.random() * 900) + 100);
    return (QUICK_TEMPLATE_LABELS[kind] || kind) + '-' + stamp + '-' + rand;
  }

  function quickFieldValue(root, name) {
    var el = root ? root.querySelector('[name="' + name + '"]') : null;
    return el ? String(el.value || '').trim() : '';
  }

  function quickText(selector) {
    var el = document.querySelector(selector);
    return el ? String(el.textContent || '') : '';
  }

  function quickTableRow(selector) {
    var rows = document.querySelectorAll(selector + ' tbody tr');
    return rows.length ? rows : [];
  }

  function collectCurrentForQuickSave(kind, override) {
    var out = {};
    override = override || {};
    if (kind === 'iso') {
      /* override.sha256 来自每行「存为模板」按钮的 data-iso-sha256，优先于扫描表格；
         全局「将当前 ISO 产物存为模板」按钮不带 override，走原扫描逻辑兜底。 */
      var isoSha = override.sha256 ? String(override.sha256).trim() : '';
      if (!isoSha) {
        var irows = quickTableRow('#pxe-iso');
        for (var j = 0; j < irows.length; j++) {
          var c = irows[j].cells;
          var k = c[1] ? String(c[1].textContent || '').trim().toLowerCase() : '';
          if (k.indexOf('iso') >= 0 && k.indexOf('kernel') < 0 && k.indexOf('initrd') < 0) {
            isoSha = c[3] ? String(c[3].textContent || '').trim() : '';
            break;
          }
        }
        if (!isoSha) {
          for (var m = 0; m < irows.length; m++) {
            var s = irows[m].cells[3] ? String(irows[m].cells[3].textContent || '').trim() : '';
            if (/^[0-9a-f]{64}$/i.test(s)) { isoSha = s; break; }
          }
        }
      }
      if (!isoSha) { pushToast('请先导入 ISO 或查看已导入产物', 'error'); return null; }
      /* iso_sha12 = 整盘 ISO SHA256 前 12 位小写 hex（后端 iso_service.go:120-126 的落盘目录 iso/<sha12>/）。
         必须在前端算出并写入模板，模板才能锁定具体介质；非法值直接拒绝，绝不落半成品。 */
      var isoSha12 = isoSha.toLowerCase().slice(0, 12);
      if (!/^[0-9a-f]{12}$/.test(isoSha12)) {
        pushToast('ISO SHA256 无法提取有效的 12 位介质标识', 'error'); return null;
      }
      /* os_key 只由「存为模板」弹层给出（预填该行解析结果，可改或选不指定）。
         不再从页面上的下拉兜底：导入表单已去掉该字段，避免默认值悄悄写错 os_key。 */
      var osKey = override && override.os_key !== undefined && override.os_key !== null
        ? String(override.os_key).trim() : '';
      return { iso_sha256: isoSha, iso_sha12: isoSha12, os_key: osKey };
    }
    if (kind === 'ipxe') {
      /* 老式生成 / 预览已下线：正文取「iPXE 脚本与启动菜单」模板管理里的编辑框；
         内置菜单预览弹层的「存为模板」通过 override.__raw__ 直接给正文，不要求先填编辑框。
         body 升级为 JSON 信封：target_os 取主表单字段，为空即不限定。 */
      var bodyText = '';
      if (override && typeof override.__raw__ === 'string') {
        bodyText = override.__raw__;
      } else {
        var bodyEl = document.querySelector('[data-wb-template-form][data-wb-template-kind="ipxe"]:not([data-wb-quick-form]) [data-wb-body-field="__raw__"]');
        bodyText = bodyEl ? String(bodyEl.value || '') : '';
      }
      if (!String(bodyText).trim()) { pushToast('请先从「查看内置菜单」弹层里选一份菜单正文再存为模板', 'error'); return null; }
      var ipxeOs = '';
      if (override && typeof override.target_os === 'string') {
        ipxeOs = override.target_os;
      } else {
        var ipxeOsEl = document.querySelector('[data-wb-template-form][data-wb-template-kind="ipxe"]:not([data-wb-quick-form]) [data-wb-body-field="target_os"]');
        ipxeOs = ipxeOsEl ? String(ipxeOsEl.value || '').trim() : '';
      }
      if (!ipxeOs) { ipxeOs = ''; }
      return { target_os: ipxeOs, __raw__: bodyText };
    }
    pushToast('未知模板类型', 'error');
    return null;
  }

  /* 加载内置应答骨架：只把模板原文（保留 @@占位符@@ 与注释）填进纯文本应答表单并同步格式，
     不自动保存——用户改完再点「保存纯文本应答」才会落库，避免误把骨架当成自定义模板。 */
  function loadAnswerSkeleton(name) {
    name = String(name || '').trim();
    if (name !== 'kickstart' && name !== 'preseed') {
      pushToast('只支持加载 kickstart / preseed 骨架', 'warning');
      return;
    }
    var form = document.querySelector('[data-wb-template-form][data-wb-template-kind="answer"]:not([data-wb-quick-form]):not([data-wb-profile-form])');
    if (!form) { pushToast('未找到纯文本应答表单', 'error'); return; }
    var ownerDetails = form.closest ? form.closest('details') : null;
    if (ownerDetails && typeof ownerDetails.open !== 'undefined') { ownerDetails.open = true; }
    getJSON('/pxe/templates/' + encodeURIComponent(name) + '/raw', function (err, data) {
      if (err || !data || typeof data.body !== 'string') {
        pushToast('加载内置骨架失败，请稍后重试', 'error');
        return;
      }
      var ta = form.querySelector('[data-wb-body-field="__raw__"]');
      if (ta) { ta.value = data.body; }
      var fe = form.querySelector('[data-wb-answer-format]');
      if (fe) { fe.value = name; }
      var nameEl = form.querySelector('input[name="name"]');
      if (nameEl && !String(nameEl.value || '').trim()) { nameEl.value = name + '-custom'; }
      pushToast('已加载 ' + name + ' 骨架，改完再点「保存纯文本应答」', 'success');
    });
  }

  function quickSaveTemplate(kind, override) {
    var form = document.querySelector('[data-wb-quick-form][data-wb-template-kind="' + kind + '"]');
    if (!form) { pushToast('缺少快速存模板表单', 'error'); return; }
    var body = collectCurrentForQuickSave(kind, override);
    if (!body) { return; }
    /* QA P2-10：不再静默用时间戳命名（会忽略用户输入并连点产生重复模板）。
       改为弹框让用户确认名称；保存期间置位 inFlight，避免重复提交。 */
    if (quickSaveInFlight) { pushToast('上一次保存仍在进行中，请稍候', 'warning'); return; }
    wbPrompt('为当前模板（' + (QUICK_TEMPLATE_LABELS[kind] || kind) + '）输入名称',
      quickTemplateName(kind), function (name) {
        var fields = form.querySelectorAll('[data-wb-body-field]');
        for (var i = 0; i < fields.length; i++) {
          var key = fields[i].getAttribute('data-wb-body-field');
          var v = body[key];
          fields[i].value = (v === undefined || v === null) ? '' : String(v);
        }
        var nameEl = form.querySelector('[name="name"]');
        if (nameEl) { nameEl.value = name; }
        /* 描述默认留空（用户口径：另存为模板不要自动塞描述），需要时再手工补 */
        var descEl = form.querySelector('[name="description"]');
        if (descEl) { descEl.value = ''; }
        resetTemplateForm(form);
        quickSaveInFlight = true;
        if (form.requestSubmit) { form.requestSubmit(); }
        else { form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true })); }
      });
  }

  function renderPreflight(out, data) {
    out.textContent = '';
    var rows = [
      ['GPL 引导镜像', data.gpl],
      ['next_server 可达', data.next_server],
      ['DHCP 自检', data.dhcp_self_test]
    ];
    for (var i = 0; i < rows.length; i++) {
      var row = document.createElement('div');
      row.className = 'wb-preflight-row';
      var label = document.createElement('span');
      label.className = 'wb-preflight-row__label';
      label.textContent = rows[i][0];
      var val = document.createElement('span');
      var ok = rows[i][1] === true;
      val.className = 'wb-badge ' + (ok ? 'wb-badge--success' : 'wb-badge--danger');
      val.textContent = ok ? '就绪' : '缺失';
      row.appendChild(label);
      row.appendChild(val);
      out.appendChild(row);
    }
    var mode = document.createElement('div');
    mode.className = 'wb-preflight-row';
    var ml = document.createElement('span');
    ml.className = 'wb-preflight-row__label';
    ml.textContent = 'DHCP 模式';
    var mv = document.createElement('span');
    mv.className = 'wb-mono';
    mv.textContent = data.dhcp_mode || 'off';
    mode.appendChild(ml);
    mode.appendChild(mv);
    out.appendChild(mode);
    if (data.messages && data.messages.length) {
      var ul = document.createElement('ul');
      ul.className = 'wb-preflight-msg';
      for (var j = 0; j < data.messages.length; j++) {
        var li = document.createElement('li');
        li.textContent = data.messages[j];
        ul.appendChild(li);
      }
      out.appendChild(ul);
    }
  }

  /* 内置 iPXE 菜单正文只读预览：正文由 Go 模板从 .MenuTexts 注入到
     [data-wb-ipxe-menu="<key>"] 节点，真源在 backend/internal/pxe/templates/*.txt。
     app.js 绝不硬编码正文，避免 sync_static.sh 不同步模板时双维护失配。
     节点由本页 <pre hidden> 提供；读取统一走 textContent。 */
  function ipxeMenuSource(key) {
    var el = document.querySelector('[data-wb-ipxe-menu="' + key + '"]');
    if (!el) { return null; }
    /* 若出现 script 型节点：script 是 raw-text 元素不反转义 Go 的转义串，跳过 */
    if (String(el.tagName || '').toLowerCase() === 'script') { return null; }
    return el;
  }

  function syncIpxeMenuPreview() {
    var sel = document.querySelector('[data-wb-ipxe-preview-select]');
    var pre = document.querySelector('[data-wb-ipxe-preview-body]');
    if (!sel || !pre) { return; }
    var key = String(sel.value || 'install_menu.txt');
    var src = ipxeMenuSource(key);
    var text = src ? String(src.textContent || '') : '';
    /* .MenuTexts 缺 key 时 Go 模板 {{index}} 产出空串：给明确提示，避免误以为菜单正文是空的 */
    pre.textContent = text.trim() ? text : '（内置菜单正文未加载：' + key + '）';
  }

  /* 模板列表 / 下拉 / 预检：页面经 htmx 换入 #main 时按当前 DOM 初始化 */
  /* 筛选后地址栏回到页面级 URL（QA P2-16）：原来 hx-push-url="true" 会把
     地址栏写成 /ui/assets/table?...（片段地址），刷新只剩裸表格。
     这里在请求完成后把历史记录改写为 /assets?<当前筛选参数>，
     服务端 GET /assets 会解析同一套 query，刷新即可还原筛选态。 */
  document.body.addEventListener('htmx:afterRequest', function (evt) {
    var elt = evt.detail && evt.detail.elt;
    if (!elt || elt.id !== 'asset-filter') { return; }
    var xhr = evt.detail && evt.detail.xhr;
    if (xhr && (xhr.status < 200 || xhr.status >= 300)) { return; }
    var params = [];
    var nodes = elt.querySelectorAll('input[name],select[name]');
    for (var i = 0; i < nodes.length; i++) {
      var n = nodes[i];
      if (n.value === '' || n.value === null) { continue; }
      params.push(encodeURIComponent(n.name) + '=' + encodeURIComponent(n.value));
    }
    history.replaceState(null, '', '/assets' + (params.length ? '?' + params.join('&') : ''));
  });

  /* 翻页 / 页码跳转同样把地址栏拉回 /assets?<筛选参数>&page=N：
     hx-push-url="true" 的默认行为会写成 /ui/assets/table?...，刷新后只剩一个裸片段。 */
  document.body.addEventListener('htmx:afterRequest', function (evt) {
    var info = evt.detail && evt.detail.pathInfo;
    var path = (info && (info.requestPath || info.finalRequestPath)) || '';
    if (path.indexOf('/ui/assets/table') !== 0) { return; }
    var xhr = evt.detail && evt.detail.xhr;
    if (xhr && (xhr.status < 200 || xhr.status >= 300)) { return; }
    var f = document.getElementById('asset-filter');
    var params = [];
    if (f) {
      var nodes = f.querySelectorAll('input[name],select[name]');
      for (var i = 0; i < nodes.length; i++) {
        var n = nodes[i];
        if (n.value === '' || n.value === null) { continue; }
        params.push(encodeURIComponent(n.name) + '=' + encodeURIComponent(n.value));
      }
    }
    var cur = document.querySelector('.wb-pagination__current');
    var page = cur ? parseInt(String(cur.textContent).split('/')[0], 10) : 1;
    params.push('page=' + (page > 0 ? page : 1));
    history.replaceState(null, '', '/assets?' + params.join('&'));
  });

  /* 表格时间本地化（QA P2-21）：服务端按 UTC 输出 ISO，前端统一转本地时区显示。
     约定：元素带 data-wb-local-time，datetime 属性为 ISO 时间字符串。 */
  function pad2(n) { return n < 10 ? '0' + n : String(n); }

  function localizeTimes(root) {
    var scope = root && root.querySelectorAll ? root : document;
    var nodes = scope.querySelectorAll('[data-wb-local-time]');
    for (var i = 0; i < nodes.length; i++) {
      var raw = nodes[i].getAttribute('datetime') || nodes[i].textContent || '';
      var d = new Date(String(raw).trim());
      if (isNaN(d.getTime())) { continue; }
      nodes[i].textContent = d.getFullYear() + '-' + pad2(d.getMonth() + 1) + '-' + pad2(d.getDate()) +
        ' ' + pad2(d.getHours()) + ':' + pad2(d.getMinutes()) + ':' + pad2(d.getSeconds());
    }
  }

  /* /pxe-config 顶部 Tab：一个 Tab 对应一个面板，同一时刻只显示那一块
     （其余 <details> 置 hidden），不再把五块同时挂在页面上。
     面板的 <summary> 只作区块标题（含条数角标），点它不折叠，避免切走再切回状态不一致。
     纯前端切换，不新增端点、不改变表单结构与提交参数。 */
  function initConfigTabs(scope) {
    var nav = scope && scope.querySelector ? scope.querySelector('[data-wb-config-tabs]') : null;
    if (!nav || nav.getAttribute('data-wb-tabs-ready') === '1') { return; }
    nav.setAttribute('data-wb-tabs-ready', '1');
    var page = (nav.closest && nav.closest('#page-pxe-config')) || document;

    function applyPane(idx) {
      var panes = page.querySelectorAll('[data-wb-config-pane]');
      for (var p = 0; p < panes.length; p++) {
        var on = panes[p].getAttribute('data-wb-config-pane') === idx;
        if (on) {
          panes[p].removeAttribute('hidden');
          panes[p].open = true;
        } else {
          panes[p].setAttribute('hidden', 'hidden');
          panes[p].open = false;
        }
      }
    }

    /* summary 不再承担折叠：点击一律拦掉，面板恒为展开的「区块标题 + 内容」。 */
    var groups = page.querySelectorAll('[data-wb-config-pane]');
    for (var g = 0; g < groups.length; g++) {
      var sum = groups[g].querySelector('summary');
      if (sum) { sum.addEventListener('click', function (ev) { ev.preventDefault(); }); }
    }

    var btns = nav.querySelectorAll('[data-wb-config-tab]');
    for (var i = 0; i < btns.length; i++) {
      btns[i].addEventListener('click', function () {
        var idx = this.getAttribute('data-wb-config-tab');
        applyPane(idx);
        var pane = page.querySelector('[data-wb-config-pane="' + idx + '"]');
        if (pane && pane.scrollIntoView) {
          pane.scrollIntoView({ behavior: 'smooth', block: 'start' });
        }
        var all = nav.querySelectorAll('[data-wb-config-tab]');
        for (var a = 0; a < all.length; a++) {
          /* 选中态用独立类 wb-tab--active：不参与 .wb-btn 的背景过渡，
             避免类切换瞬间出现「白底白字」的空按钮（原 wb-btn--primary 的 120ms 背景过渡导致）。 */
          all[a].className = all[a] === this ? 'wb-btn wb-btn--sm wb-tab--active' : 'wb-btn wb-btn--sm';
        }
      });
    }

    /* 首屏按当前选中按钮对齐一次（模板已把第 1 块渲染为可见，这里只兜住片段重放的情况）。 */
    var act = nav.querySelector('.wb-tab--active') || btns[0];
    if (act) { applyPane(act.getAttribute('data-wb-config-tab')); }
  }

  /* 表格行筛选：<select data-wb-row-filter="列序号"> 按单元格文本隐藏不匹配行（/batch 状态筛选） */
  function initRowFilter(scope) {
    var sels = scope.querySelectorAll ? scope.querySelectorAll('[data-wb-row-filter]') : [];
    for (var s = 0; s < sels.length; s++) {
      if (sels[s].getAttribute('data-wb-filter-ready') === '1') { continue; }
      sels[s].setAttribute('data-wb-filter-ready', '1');
      sels[s].addEventListener('change', function () {
        var table = document.querySelector(this.getAttribute('data-wb-row-filter-table') || '');
        if (!table) { return; }
        var col = parseInt(this.getAttribute('data-wb-row-filter'), 10) || 0;
        var want = this.value || '';
        var rows = table.querySelectorAll('tbody tr');
        for (var r = 0; r < rows.length; r++) {
          var cells = rows[r].querySelectorAll('td');
          var hit = !want || (cells[col] && cells[col].textContent.trim().indexOf(want) >= 0);
          rows[r].hidden = !hit;
        }
      });
    }
  }

  /* 厂商驱动资料库：本地即时搜索（厂商/类别/产品/适用系统/版本/备注，排除操作列）。 */
  function applyDriverFilter() {
    var input = document.querySelector('[data-wb-driver-search]');
    var q = input ? String(input.value || '').trim().toLowerCase() : '';
    var tables = document.querySelectorAll('[data-wb-driver-table]');
    for (var t = 0; t < tables.length; t++) {
      var rows = tables[t].querySelectorAll('tr[data-driver-row]');
      var shown = 0;
      for (var r = 0; r < rows.length; r++) {
        var cells = rows[r].querySelectorAll('td');
        var text = '';
        for (var c = 0; c + 1 < cells.length; c++) { text += ' ' + cells[c].textContent; }
        var hit = !q || text.toLowerCase().indexOf(q) >= 0;
        rows[r].hidden = !hit;
        if (hit) { shown++; }
      }
      var empty = tables[t].querySelector('[data-driver-empty]');
      if (empty) { empty.hidden = shown !== 0; }
      var match = document.querySelector('[data-driver-match]');
      if (match) {
        match.hidden = !q;
        match.textContent = q ? ('匹配 ' + shown + ' 条') : '';
      }
    }
  }
  function initDriverSearch(scope) {
    var inputs = document.querySelectorAll('[data-wb-driver-search]');
    for (var i = 0; i < inputs.length; i++) {
      if (inputs[i].getAttribute('data-wb-driver-search-ready') === '1') { continue; }
      inputs[i].setAttribute('data-wb-driver-search-ready', '1');
      inputs[i].addEventListener('input', applyDriverFilter);
      inputs[i].addEventListener('search', applyDriverFilter);
    }
    if (inputs.length) { applyDriverFilter(); }
  }

  /* /pxe 一键装机：必填项未齐时提交按钮置灰并提示缺项。
     必填字段清单以表单内 [required] 标记为准（模板与 Go 测试共同锁定）；
     提示文案的字段名从各必填控件的 label 派生，不在 JS 手写第二份清单。 */
  function requiredLabel(el) {
    var field = el.closest('.wb-form__field') || el.parentNode;
    var lab = field && field.querySelector ? field.querySelector('.wb-field__label') : null;
    var text = lab ? lab.textContent : (el.getAttribute('name') || '');
    text = String(text).replace(/[*＊]/g, '').replace(/（[^）]*）/g, '').trim();
    return text || el.getAttribute('name') || '';
  }
  function initOneclickGate(scope) {
    var form = scope.querySelector ? scope.querySelector('#pxe-oneclick-form') : null;
    if (!form || form.getAttribute('data-wb-gate-ready') === '1') { return; }
    form.setAttribute('data-wb-gate-ready', '1');
    var btn = form.querySelector('[data-wb-submit]') || form.querySelector('button[type="submit"]');
    var hint = document.getElementById('oneclick-gate-hint');
    function refresh() {
      var req = form.querySelectorAll('[required]');
      var missing = 0;
      var labels = [];
      for (var i = 0; i < req.length; i++) {
        labels.push(requiredLabel(req[i]));
        if (!String(req[i].value || '').trim()) { missing++; }
      }
      var ok = missing === 0;
      if (btn) { btn.disabled = !ok; }
      if (hint) {
        hint.hidden = ok;
        hint.textContent = ok ? '' : '请先补齐必填项（' + labels.join(' / ') + '），缺项目前后端会拒绝下发。';
      }
    }
    form.addEventListener('input', refresh);
    form.addEventListener('change', refresh);
    refresh();
  }

  function wave1OnLoad(root) {
    var scope = root && root.querySelectorAll ? root : document;
    localizeTimes(scope);
    initConfigTabs(scope);
    initRowFilter(scope);
    initDriverSearch(scope);
    initOneclickGate(scope);
    var lists = scope.querySelectorAll('[data-wb-template-list]');
    for (var i = 0; i < lists.length; i++) {
      loadTemplateList(lists[i].getAttribute('data-wb-template-list'), lists[i]);
    }
    var selects = scope.querySelectorAll('[data-wb-template-select]');
    for (var j = 0; j < selects.length; j++) { populateTemplateSelect(selects[j]); }
    syncAllProfileForms(scope);
    syncIpxeMenuPreview();
    initNicLink(scope);
  }

  /* 装机服务配置：选网卡 → 自动带出掩码 / 网关候选 / 地址池（只填空字段，不覆盖手填值）。
     数据来自 <option data-*>（服务端由 GET /ui/pxe/nics 同源枚举注入），无内联 fetch。 */
  function initNicLink(root) {
    var scope = (root && root.querySelectorAll) ? root : document;
    var forms = scope.querySelectorAll('[data-wb-nic-link]');
    for (var i = 0; i < forms.length; i++) {
      var form = forms[i];
      if (form.getAttribute('data-wb-nic-bound') === '1') { continue; }
      form.setAttribute('data-wb-nic-bound', '1');
      var sel = form.querySelector('[data-wb-nic-select]');
      if (!sel) { continue; }
      var apply = function (force) {
        var opt = sel.options[sel.selectedIndex];
        if (!opt) { return; }
        var fill = function (selector, val) {
          if (!val) { return; }
          var el = form.querySelector(selector);
          if (el && (force || !el.value)) { el.value = val; }
        };
        fill('[data-wb-pool-from]', opt.getAttribute('data-pool-from'));
        fill('[data-wb-pool-to]', opt.getAttribute('data-pool-to'));
        fill('[name="gateway"]', opt.getAttribute('data-gw'));
        fill('[name="next_server"]', opt.value);
      };
      // 切换网卡是明确意图，覆盖旧值；首屏只补空字段，不打断已保存的配置。
      sel.addEventListener('change', function () { apply(true); });
      if (sel.value) { apply(false); }
    }
  }

  document.body.addEventListener('htmx:load', function (evt) {
    wave1OnLoad((evt && evt.detail && evt.detail.elt) || document);
  });

  /* 审计筛选 datetime-local → ISO（契约：字段名 since/until/op/target_kind/target_id/request_id 不变；until 追加 59 秒）
     另：起始不得晚于截止 —— 命中即拦下不发请求（服务端仍有同样的兜底校验）。 */
  document.body.addEventListener('htmx:configRequest', function (evt) {
    var elt = evt.detail && evt.detail.elt;
    if (!elt || !elt.closest) { return; }
    var form = elt.closest('form');
    if (!form || !form.hasAttribute('data-wb-audit-convert')) { return; }
    var p = evt.detail.parameters;
    if (p.since) {
      var s = new Date(p.since);
      if (!isNaN(s.getTime())) { p.since = s.toISOString(); }
    }
    if (p.until) {
      var u = new Date(p.until);
      if (!isNaN(u.getTime())) { u = new Date(u.getTime() + 59000); p.until = u.toISOString(); }
    }
    if (p.since && p.until && p.since > p.until) {
      // 两个都是同格式 RFC3339 UTC，字符串比较即时间比较。
      pushToast('起始时间不能晚于截止时间，请调整后再筛选。', 'warning');
      evt.preventDefault();
    }
  });

  /* /pxe 一键装机：折叠未展开的覆盖项、OS 不匹配侧控件不参与提交（1.4）。
     - 折叠 <details> 内控件剔除；
     - data-wb-os-only 侧别与当前 target_os 不匹配的控件剔除（保留既有 C3 判据，
       不改成依赖 disabled 单一路径）；disabled 控件作为兜底一并剔除。
     最终参数集写入 window.__wbLastOneclickParams、剔除清单写入 __wbLastOneclickRemoved，
     供验证方读取实际提交体。 */
  document.body.addEventListener('htmx:configRequest', function (evt) {
    var elt = evt.detail && evt.detail.elt;
    if (!elt || !elt.closest) { return; }
    var form = elt.closest('#pxe-oneclick-form');
    if (!form) { return; }
    var p = evt.detail.parameters || {};
    var os = profileFieldValue(form, 'target_os') || 'kylin';
    var curWin = os === 'windows';
    var removed = [];
    var controls = form.querySelectorAll('input, select, textarea');
    for (var i = 0; i < controls.length; i++) {
      var el = controls[i];
      var name = el.getAttribute('name');
      if (!name) { continue; }
      var reason = '';
      if (el.disabled) { reason = 'disabled'; }
      else if (el.closest && el.closest('details:not([open])')) { reason = 'collapsed'; }
      else {
        var side = profileFieldOsSide(el);
        if (side) {
          var sideWin = side === 'windows';
          if (sideWin !== curWin) { reason = 'os-mismatch'; }
        }
      }
      if (reason && Object.prototype.hasOwnProperty.call(p, name)) {
        delete p[name];
        removed.push({ name: name, reason: reason });
      }
    }
    window.__wbLastOneclickParams = {};
    for (var k in p) {
      if (Object.prototype.hasOwnProperty.call(p, k)) { window.__wbLastOneclickParams[k] = p[k]; }
    }
    window.__wbLastOneclickRemoved = removed;
  });

  /* 模板创建/更新：将 data-wb-body-field 控件序列化为 JSON 后放入请求参数 body。
     htmx 1.9.x 在 process 阶段缓存 hx-post 路径，事后 setAttribute 改属性不会改变实际请求；
     因此必须在 configRequest 阶段按编辑态重写 detail.path（该字段会被 htmx 立即采用）。*/
  document.body.addEventListener('htmx:configRequest', function (evt) {
    var elt = evt.detail && evt.detail.elt;
    if (!elt || !elt.closest) { return; }
    var form = elt.closest('form');
    if (!form || !form.hasAttribute('data-wb-template-form')) { return; }
    var editId = form.getAttribute('data-wb-template-edit-id');
    if (editId && !form.hasAttribute('data-wb-quick-form')) {
      evt.detail.path = '/templates/' + encodeURIComponent(editId) + '/update';
    }
    var p = evt.detail.parameters;
    var rawEl = form.querySelector('[data-wb-body-field="__raw__"]');
    /* 自定义 ipxe 模板：body 由纯文本升级为 JSON 信封 {target_os,__raw__}，
       后端按 target_os 做绑定校验（老纯文本模板后端仍兼容）。仅 kind=ipxe 走此分支，
       其它 kind 的 __raw__ 特判逐字保持原逻辑。 */
    if (rawEl && form.getAttribute('data-wb-template-kind') === 'ipxe') {
      var tosEl = form.querySelector('[data-wb-body-field="target_os"]');
      p.body = JSON.stringify({
        target_os: tosEl ? String(tosEl.value || '') : '',
        __raw__: rawEl.value
      });
      return;
    }
    if (rawEl && form.getAttribute('data-wb-template-kind') === 'answer') {
      /* 纯文本应答模板的 body 信封：格式随模板走，与目标系统无关（同一模板可被多个 OS 的方案引用），
         兼容性由后端在方案合成引导链时按显式格式校验；未选格式时按历史口径 kickstart。 */
      var fmtEl = form.querySelector('[data-wb-answer-format]');
      p.body = JSON.stringify({
        __fmt: 'raw',
        answer_format: fmtEl ? String(fmtEl.value || 'kickstart') : 'kickstart',
        text: rawEl.value
      });
      return;
    }
    if (rawEl) { p.body = rawEl.value; return; }
    /* 结构化安装配置：data-wb-profile-field → 对象；强制注入 __fmt；口令留空且处于编辑态时
       用内存中的原值透传（不把口令写进 DOM），其余字段集合与后端契约严格一致。 */
    if (form.hasAttribute('data-wb-profile-form')) {
      /* 字段级预校验：失败即阻断请求，浏览器原生气泡直接指向出错字段（T-79） */
      if (!validateProfileForm(form)) {
        evt.preventDefault();
        return;
      }
      var profileBody = {};
      var currentOs = profileFieldValue(form, 'target_os') || 'kylin';
      var curWin = currentOs === 'windows';
      var pfields = form.querySelectorAll('[data-wb-profile-field]');
      for (var pf = 0; pf < pfields.length; pf++) {
        /* C3 序列化判据：控件位于 data-wb-os-only 片段容器内且与当前 target_os
           不匹配（linux 容器在 Windows 下 / windows 容器在 Linux 下）即不参与序列化，
           避免隐藏控件残留值被写进 body；disabled 跳过作为 F-08 视觉置灰的兜底保留。 */
        var osSide = profileFieldOsSide(pfields[pf]);
        var sideWin = osSide === 'windows';
        if (pfields[pf].disabled || (osSide && sideWin !== curWin)) { continue; }
        var pfKey = pfields[pf].getAttribute('data-wb-profile-field');
        /* lvm 标记 data-wb-profile-checkbox：后端 LVM 是 JSON boolean，
           必须序列化成 true/false，而不是 checkbox 的 "on"/"true" 字符串。 */
        if (pfields[pf].hasAttribute('data-wb-profile-checkbox') || pfields[pf].type === 'checkbox') {
          profileBody[pfKey] = pfields[pf].checked;
        } else {
          var pvalue = pfields[pf].value;
          /* select 万一处于「无选中项」状态（value 为空）时不写入空串，
             交给后端按字段默认值归一，避免保存出 target_os="" 的脏 body。 */
          if (pfields[pf].tagName === 'SELECT' && pvalue === '') { continue; }
          /* disk_size_gb 后端是整数：空串不写入（保持未声明），有值转数字，避免 "32" 触发 T-79 */
          if (pfKey === 'disk_size_gb') {
            var dsn = String(pvalue || '').trim();
            if (dsn === '') { continue; }
            profileBody[pfKey] = Number(dsn);
            continue;
          }
          profileBody[pfKey] = pvalue;
        }
      }
      if (!profileBody.root_password && editId && profilePasswordKeep[editId]) {
        profileBody.root_password = profilePasswordKeep[editId];
      }
      profileBody.__fmt = 'profile';
      /* 四模式互斥：按 partition_mode 丢弃不属于该模式的字段，避免隐藏控件残留值
         让后端 V2/V3 直接拒绝保存（后端仍是最终闸门，这里只做同口径裁剪）。
         - auto_plain / auto_lvm：不要尺寸、不要 lvm 标记、不要手写片段；
         - custom_plain：保留尺寸 + lvm 子开关，丢弃手写片段；
         - advanced：只保留手写片段，丢弃尺寸与 lvm 标记。 */
      var pMode = String(profileBody.partition_mode || 'auto_plain');
      if (pMode !== 'custom_plain') {
        delete profileBody.root_size;
        delete profileBody.boot_size;
        delete profileBody.swap_size;
        delete profileBody.home_size;
      }
      if (pMode !== 'custom_plain') { delete profileBody.lvm; }
      if (pMode !== 'advanced') { delete profileBody.custom_part; }
      if (pMode === 'advanced') {
        delete profileBody.root_size;
        delete profileBody.boot_size;
        delete profileBody.swap_size;
        delete profileBody.home_size;
        delete profileBody.lvm;
      }
      /* Windows 自定义分区：custom 模式才提交 win_partitions 数组。
         行字段走独立属性 data-wb-partition-field，逐行逐字段收集，绝不复用标量循环。 */
      if (profileBody.win_partition_mode === 'custom') {
        var wRows = form.querySelectorAll('[data-wb-partition-row]');
        var arr = [];
        for (var wr = 0; wr < wRows.length; wr++) {
          var obj = {};
          var wCells = wRows[wr].querySelectorAll('[data-wb-partition-field]');
          for (var wc = 0; wc < wCells.length; wc++) {
            obj[wCells[wc].getAttribute('data-wb-partition-field')] = wCells[wc].value;
          }
          arr.push(obj);
        }
        profileBody.win_partitions = arr;
      }
      p.body = JSON.stringify(profileBody);
      return;
    }
    var body = {};
    var fields = form.querySelectorAll('[data-wb-body-field]');
    for (var i = 0; i < fields.length; i++) {
      var k = fields[i].getAttribute('data-wb-body-field');
      var v = fields[i].value;
      if (fields[i].type === 'number') { v = (v === '' || v === null) ? null : Number(v); }
      body[k] = v;
    }
    /* 方案级 Windows 驱动注入（一键装机方案 kind=batch，2026-11-29 三态口径）：
       未启用 → win_drivers_mode=off，且不带 win_drivers（哪怕老数据里有残留）；
       启用+全部注入 → win_drivers_mode=all；
       启用+自定义 → win_drivers_mode=custom + win_drivers 选中列表（可为空数组 = 明确不带）。 */
    var drvEnable = form.querySelector('[data-wb-driver-enable]');
    if (drvEnable) {
      if (!drvEnable.checked) {
        body.win_drivers_mode = 'off';
      } else if (wbDriverMode(form) === 'custom') {
        body.win_drivers_mode = 'custom';
        body.win_drivers = wbDriverSelected(form);
      } else {
        body.win_drivers_mode = 'all';
      }
    }
    p.body = JSON.stringify(body);
  });

  /* ---------- ISO 模板弹层 ----------
     模板管理置顶成卡片后，新增与编辑/重命名都在弹层里完成（页面不再常驻创建表单）。
     弹层里的表单仍是 data-wb-template-form + data-wb-body-field：body 序列化、CSRF 头、
     ASCII Toast、成功自动关弹层（dialogSubmitInFlight）、列表刷新全部复用既有链路。 */
  var TEMPLATE_OS_OPTIONS = [
    ['kylin', '麒麟 Kylin'], ['ubuntu', 'Ubuntu'], ['centos-rhel', 'CentOS / RHEL'],
    ['openeuler', 'openEuler'], ['uos', '统信 UOS'], ['debian', 'Debian'],
    ['suse', 'SUSE'], ['windows', 'Windows']
  ];

  function findTemplateItem(kind, id) {
    var items = templateCache[kind] || [];
    for (var i = 0; i < items.length; i++) {
      if (String(items[i].id) === String(id)) { return items[i]; }
    }
    return null;
  }

  function openIsoTemplateDialog(item) {
    var slot = document.getElementById('dialog-slot');
    if (!slot) { pushToast('当前页面缺少弹层容器，无法打开 ISO 模板编辑', 'error'); return; }
    var body = {};
    if (item && item.body) {
      try { body = typeof item.body === 'string' ? JSON.parse(item.body) : item.body; } catch (e) { body = {}; }
    }
    if (!body || typeof body !== 'object') { body = {}; }
    var editId = item ? String(item.id) : '';

    function newNode(tag, cls, text) {
      var n = document.createElement(tag);
      if (cls) { n.className = cls; }
      if (text !== undefined) { n.textContent = text; }
      return n;
    }
    function field(labelText, control) {
      var wrap = newNode('div', 'wb-form__field');
      wrap.appendChild(newNode('label', 'wb-field__label', labelText));
      wrap.appendChild(control);
      return wrap;
    }
    function textInput(name, value, placeholder, bodyField, required) {
      var el = newNode('input', 'wb-input');
      el.type = 'text';
      el.name = name;
      el.value = value || '';
      if (placeholder) { el.placeholder = placeholder; }
      if (bodyField) { el.setAttribute('data-wb-body-field', bodyField); }
      if (required) { el.required = true; }
      return el;
    }

    slot.innerHTML = '';
    var overlay = newNode('div', 'wb-dialog-overlay');
    overlay.setAttribute('data-wb-dialog-close', '');
    var dlg = newNode('div', 'wb-dialog');
    dlg.setAttribute('role', 'dialog');
    dlg.setAttribute('aria-modal', 'true');
    dlg.setAttribute('aria-labelledby', 'wb-iso-tpl-title');
    var title = newNode('h2', 'wb-dialog__title', editId ? '编辑 ISO 模板' : '新增 ISO 模板');
    title.id = 'wb-iso-tpl-title';

    var form = newNode('form', 'wb-form');
    form.setAttribute('data-wb-template-form', '');
    form.setAttribute('data-wb-template-kind', 'iso');
    form.setAttribute('hx-post', editId ? '/templates/' + encodeURIComponent(editId) + '/update' : '/templates');
    form.setAttribute('hx-target', '#page-pxe-config');
    form.setAttribute('hx-swap', 'none');
    if (editId) { form.setAttribute('data-wb-template-edit-id', editId); }

    var meta = document.querySelector('meta[name="csrf-token"]');
    var csrfIn = newNode('input');
    csrfIn.type = 'hidden'; csrfIn.name = 'csrf_token';
    csrfIn.value = meta ? meta.getAttribute('content') : '';
    form.appendChild(csrfIn);
    var kindIn = newNode('input');
    kindIn.type = 'hidden'; kindIn.name = 'kind'; kindIn.value = 'iso';
    form.appendChild(kindIn);

    var grid = newNode('div', 'wb-form__grid');
    var nameEl = textInput('name', item ? item.name : '', '如 ISO-kylin', '', true);
    grid.appendChild(field('名称', nameEl));
    grid.appendChild(field('描述', textInput('description', item ? item.description : '', '可选')));
    grid.appendChild(field('iso_sha256', textInput('iso_sha256', body.iso_sha256, 'ISO 文件 sha256', 'iso_sha256')));
    grid.appendChild(field('iso_sha12', textInput('iso_sha12', body.iso_sha12, '如 6f0d388af9f8；留空时后端按 sha256 推导', 'iso_sha12')));

    var osWrap = newNode('div', 'wb-form__field');
    osWrap.appendChild(newNode('label', 'wb-field__label', 'os_key（决定一键装机的 os_type）'));
    var sel = newNode('select', 'wb-input');
    sel.name = 'os_key';
    sel.setAttribute('data-wb-body-field', 'os_key');
    for (var oi = 0; oi < TEMPLATE_OS_OPTIONS.length; oi++) {
      var opt = newNode('option', '', TEMPLATE_OS_OPTIONS[oi][1]);
      opt.value = TEMPLATE_OS_OPTIONS[oi][0];
      sel.appendChild(opt);
    }
    sel.value = body.os_key || 'kylin';
    osWrap.appendChild(sel);
    grid.appendChild(osWrap);
    form.appendChild(grid);

    var actions = newNode('div', 'wb-dialog__actions');
    var cancelBtn = newNode('button', 'wb-btn', '取消');
    cancelBtn.type = 'button';
    cancelBtn.setAttribute('data-wb-dialog-close', '');
    var saveBtn = newNode('button', 'wb-btn wb-btn--primary', '保存');
    saveBtn.type = 'submit';
    actions.appendChild(cancelBtn);
    actions.appendChild(saveBtn);
    form.appendChild(actions);

    dlg.appendChild(title);
    dlg.appendChild(form);
    overlay.appendChild(dlg);
    slot.appendChild(overlay);
    /* 动态插入的表单必须交给 htmx.process 才具备 hx-post 行为 */
    if (window.htmx && window.htmx.process) { window.htmx.process(form); }
    try {
      nameEl.focus();
      if (editId && nameEl.select) { nameEl.select(); }
    } catch (e) { /* 忽略聚焦失败 */ }
  }

  /* 模板写操作成功后刷新列表（POST /templates*） */
  document.body.addEventListener('htmx:afterRequest', function (evt) {
    var ri = evt.detail && evt.detail.pathInfo;
    var path = ri && ri.requestPath ? ri.requestPath : '';
    if (path.indexOf('/templates') >= 0) {
      quickSaveInFlight = false; // 模板写请求结束（成功或失败）都解锁另存为按钮
      refreshTemplateLists(); refreshTemplateSelects();
    }
    /* 更新成功后回到新建态，避免残留 edit-id 让下一次「保存」变成更新旧记录 */
    if (/\/templates\/[^/?#]+\/update(?:[?#]|$)/.test(path)) {
      var xhr = evt.detail && evt.detail.xhr;
      if (xhr && xhr.status >= 200 && xhr.status < 300) {
        var ef = evt.detail.elt && evt.detail.elt.closest
          ? evt.detail.elt.closest('[data-wb-template-form]:not([data-wb-quick-form])') : null;
        if (!ef) { ef = document.querySelector('[data-wb-template-form]:not([data-wb-quick-form])[data-wb-template-edit-id]'); }
        if (ef) { resetTemplateFormForCreate(ef); }
      }
    }
  });

  /* ---------- 「查看提取物」弹层 ----------
     提取物与 ISO 同目录（iso/<sha12>/…），条目由 pxe_iso.html 的隐藏源渲染；
     这里按目录前缀筛出来只读展示。不新增端点，页面上也不再铺开提取物长表。 */
  function isoDirOf(relName) {
    var parts = String(relName || '').split('/');
    parts.pop();
    return parts.join('/');
  }

  function openIsoExtractDialog(isoRelName) {
    var slot = document.getElementById('dialog-slot');
    if (!slot) { pushToast('当前页面缺少弹层容器', 'error'); return; }
    var dir = isoDirOf(isoRelName);
    var src = document.querySelector('[data-wb-iso-extract-source]');
    var rows = [];
    if (src) {
      var nodes = src.querySelectorAll('[data-iso-relname]');
      for (var i = 0; i < nodes.length; i++) {
        var rn = nodes[i].getAttribute('data-iso-relname') || '';
        /* 提取物可能就在 ISO 目录下，也可能在子目录里（如 images/install.img）→ 按前缀归属 */
        if (rn.indexOf(dir + '/') === 0) { rows.push(nodes[i]); }
      }
    }

    function newNode(tag, cls, text) {
      var n = document.createElement(tag);
      if (cls) { n.className = cls; }
      if (text !== undefined) { n.textContent = text; }
      return n;
    }
    function cell(tag, cls, text, title) {
      var c = newNode(tag, cls, text);
      if (title) { c.setAttribute('title', title); }
      return c;
    }

    slot.innerHTML = '';
    var overlay = newNode('div', 'wb-dialog-overlay');
    overlay.setAttribute('data-wb-dialog-close', '');
    var dlg = newNode('div', 'wb-dialog wb-dialog--wide');
    dlg.setAttribute('role', 'dialog');
    dlg.setAttribute('aria-modal', 'true');
    dlg.setAttribute('aria-labelledby', 'wb-iso-extract-title');
    var title = newNode('h2', 'wb-dialog__title', '提取物（' + rows.length + ' 项）');
    title.id = 'wb-iso-extract-title';
    var body = newNode('div', 'wb-dialog__body');
    body.appendChild(newNode('p', 'wb-pxe-hint',
      '提取物属于这份 ISO（同处 iso/<sha12>/ 目录），随 ISO 一起维护：删除或重新导入该 ISO 时一并重建，通常无需逐项操作。'));

    if (rows.length) {
      var wrap = newNode('div', 'wb-table-wrap');
      var table = newNode('table', 'wb-table');
      var thead = newNode('thead');
      var hr = newNode('tr');
      var heads = ['产物名', '类型', '大小', 'SHA256'];
      for (var h = 0; h < heads.length; h++) { hr.appendChild(newNode('th', '', heads[h])); }
      thead.appendChild(hr);
      table.appendChild(thead);
      var tbody = newNode('tbody');
      for (var r = 0; r < rows.length; r++) {
        var tr = newNode('tr');
        tr.appendChild(cell('td', '', rows[r].getAttribute('data-iso-name'), rows[r].getAttribute('data-iso-name')));
        tr.appendChild(cell('td', '', rows[r].getAttribute('data-iso-kind')));
        tr.appendChild(cell('td', '', rows[r].getAttribute('data-iso-size')));
        tr.appendChild(cell('td', 'wb-mono wb-ellipsis', rows[r].getAttribute('data-iso-sha'), rows[r].getAttribute('data-iso-sha')));
        tbody.appendChild(tr);
      }
      table.appendChild(tbody);
      wrap.appendChild(table);
      body.appendChild(wrap);
    } else {
      body.appendChild(newNode('p', 'wb-empty', '这份 ISO 暂时没有提取物（应为整盘 ISO 尚未完成提取）。'));
    }

    var actions = newNode('div', 'wb-dialog__actions');
    var closeBtn = newNode('button', 'wb-btn', '关闭');
    closeBtn.type = 'button';
    closeBtn.setAttribute('data-wb-dialog-close', '');
    actions.appendChild(closeBtn);

    dlg.appendChild(title);
    dlg.appendChild(body);
    dlg.appendChild(actions);
    overlay.appendChild(dlg);
    slot.appendChild(overlay);
    try { closeBtn.focus(); } catch (e) { /* 忽略聚焦失败 */ }
  }

  /* ---------- 内置菜单预览弹层 ----------
     正文来自页面里 hidden 的 [data-wb-ipxe-menu="<key>"]（Go 模板从 .MenuTexts 注入，真源
     backend/internal/pxe/templates/*.txt），只读展示；弹层里可以把这段正文
     存为模板（走 quickSaveTemplate('ipxe')）或填进下方的模板编辑框。 */
  function ipxeMenuText(key) {
    var src = ipxeMenuSource(key);
    return src ? String(src.textContent || '') : '';
  }

  function openIpxeMenuDialog(key) {
    var slot = document.getElementById('dialog-slot');
    if (!slot) { pushToast('当前页面缺少弹层容器', 'error'); return; }
    var sel = document.querySelector('[data-wb-ipxe-preview-select]');
    var label = '';
    if (sel) {
      for (var i = 0; i < sel.options.length; i++) {
        if (sel.options[i].value === key) { label = String(sel.options[i].textContent || '').trim(); }
      }
    }
    var text = ipxeMenuText(key);
    if (!String(text).trim()) { pushToast('内置菜单正文未加载：' + key, 'error'); return; }

    function newNode(tag, cls, content) {
      var n = document.createElement(tag);
      if (cls) { n.className = cls; }
      if (content !== undefined) { n.textContent = content; }
      return n;
    }

    slot.innerHTML = '';
    var overlay = newNode('div', 'wb-dialog-overlay');
    overlay.setAttribute('data-wb-dialog-close', '');
    var dlg = newNode('div', 'wb-dialog wb-dialog--wide');
    dlg.setAttribute('role', 'dialog');
    dlg.setAttribute('aria-modal', 'true');
    var title = newNode('h2', 'wb-dialog__title', '内置菜单预览' + (label ? ' · ' + label : '') + '（' + key + '）');
    var body = newNode('div', 'wb-dialog__body');
    body.appendChild(newNode('p', 'wb-pxe-hint',
      '这是随包内置的只读菜单正文。要定制就「改完再存」打开模板弹层改正文，或直接「存为模板」再在方案里引用；模板与目标 OS 的兼容性在方案合成时校验。'));
    var pre = newNode('pre', 'wb-pxe-pre');
    pre.setAttribute('data-wb-ipxe-preview-body', '');
    pre.textContent = text;
    body.appendChild(pre);

    var actions = newNode('div', 'wb-dialog__actions');
    var saveBtn = newNode('button', 'wb-btn wb-btn--primary', '存为模板');
    saveBtn.type = 'button';
    saveBtn.setAttribute('data-wb-ipxe-menu-save', key);
    var fillBtn = newNode('button', 'wb-btn', '改完再存');
    fillBtn.type = 'button';
    fillBtn.setAttribute('data-wb-ipxe-preview-fill', '');
    var closeBtn = newNode('button', 'wb-btn', '关闭');
    closeBtn.type = 'button';
    closeBtn.setAttribute('data-wb-dialog-close', '');
    actions.appendChild(closeBtn);
    actions.appendChild(fillBtn);
    actions.appendChild(saveBtn);

    dlg.appendChild(title);
    dlg.appendChild(body);
    dlg.appendChild(actions);
    overlay.appendChild(dlg);
    slot.appendChild(overlay);
    try { saveBtn.focus(); } catch (e) { /* 忽略聚焦失败 */ }
  }

  /* ---------- iPXE / 启动菜单模板弹层 ----------
     页面上不再常驻一整块「名称 / 描述 / body / target_os」表单：行内「编辑 / 重命名」、
     卡片头「新建模板」、内置预览弹层的「填入编辑框」都开这个弹层。body 走原来的
     data-wb-body-field 信封序列化（__raw__ + target_os → JSON body），保存链路不变。 */
  var IPXE_OS_OPTIONS = [
    ['', '不限定（高级）'],
    ['kylin', '麒麟 Kylin'],
    ['ubuntu', 'Ubuntu'],
    ['centos-rhel', 'CentOS / RHEL'],
    ['openeuler', 'openEuler'],
    ['uos', '统信 UOS'],
    ['debian', 'Debian'],
    ['suse', 'SUSE'],
    ['windows', 'Windows']
  ];

  /* 「存为模板」弹层：ISO 表格每行点按钮后打开，字段＝名称 / 系统类型 / 描述。
     系统类型预填该行解析出的 os_key（未归类则留空并提示），提交仍走隐藏的
     data-wb-quick-form 载体（POST /templates，iso_sha256 + iso_sha12 锁定介质目录）。
     注意与上面 openIsoTemplateDialog（模板编辑弹层）区分：这个是新建入口。 */
  function openIsoSaveTemplateDialog(btn) {
    var slot = document.getElementById('dialog-slot');
    if (!slot) { pushToast('当前页面缺少弹层容器，无法打开存模板弹层', 'error'); return; }
    var isoSha = String(btn.getAttribute('data-iso-sha256') || '').trim();
    var parsedOS = String(btn.getAttribute('data-iso-oskey') || '').trim();
    var isoName = String(btn.getAttribute('data-iso-name') || '').trim();
    var defaultName = isoName.replace(/\.iso$/i, '') || 'iso-template';

    function newNode(tag, cls, text) {
      var n = document.createElement(tag);
      if (cls) { n.className = cls; }
      if (text !== undefined) { n.textContent = text; }
      return n;
    }
    function field(labelText, control, hint) {
      var wrap = newNode('div', 'wb-form__field');
      wrap.appendChild(newNode('label', 'wb-field__label', labelText));
      wrap.appendChild(control);
      if (hint) { wrap.appendChild(newNode('p', 'wb-pxe-hint', hint)); }
      return wrap;
    }

    slot.innerHTML = '';
    var overlay = newNode('div', 'wb-dialog-overlay');
    overlay.setAttribute('data-wb-dialog-close', '');
    var dlg = newNode('div', 'wb-dialog');
    dlg.setAttribute('role', 'dialog');
    dlg.setAttribute('aria-modal', 'true');
    dlg.appendChild(newNode('h2', 'wb-dialog__title', '存为装机模板'));

    var form = newNode('form', 'wb-form');
    form.setAttribute('data-wb-iso-template-dialog', '');

    var nameEl = newNode('input', 'wb-input');
    nameEl.type = 'text'; nameEl.name = 'name'; nameEl.required = true;
    nameEl.value = defaultName;
    nameEl.placeholder = '模板名称';
    form.appendChild(field('模板名称', nameEl));

    var osSel = newNode('select', 'wb-input');
    osSel.name = 'os_key';
    for (var oi = 0; oi < IPXE_OS_OPTIONS.length; oi++) {
      var opt = newNode('option', '', IPXE_OS_OPTIONS[oi][1]);
      opt.value = IPXE_OS_OPTIONS[oi][0];
      osSel.appendChild(opt);
    }
    osSel.value = parsedOS;
    var osHint = parsedOS
      ? '已按 ISO 内容自动识别为「' + parsedOS + '」，可在此改正；它决定一键装机的 os_type，并与介质锁定校验（T-101）比对。'
      : '解析未归类：这里留空则模板不写 os_key，装机时必须由方案显式指定目标系统；也可直接在此手动指定。';
    form.appendChild(field('系统类型 os_key', osSel, osHint));

    var descEl = newNode('input', 'wb-input');
    descEl.type = 'text'; descEl.name = 'description';
    descEl.placeholder = '可选（默认留空）';
    form.appendChild(field('描述', descEl));

    var actions = newNode('div', 'wb-dialog__actions');
    var cancelBtn = newNode('button', 'wb-btn', '取消');
    cancelBtn.type = 'button';
    cancelBtn.setAttribute('data-wb-dialog-close', '');
    var saveBtn = newNode('button', 'wb-btn wb-btn--primary', '保存');
    saveBtn.type = 'submit';
    actions.appendChild(cancelBtn);
    actions.appendChild(saveBtn);
    form.appendChild(actions);

    form.addEventListener('submit', function (ev) {
      ev.preventDefault();
      if (quickSaveInFlight) { pushToast('上一次保存仍在进行中，请稍候', 'warning'); return; }
      var name = String(nameEl.value || '').trim();
      if (!name) { pushToast('请填写模板名称', 'error'); return; }
      var body = collectCurrentForQuickSave('iso', { sha256: isoSha, os_key: String(osSel.value || '').trim() });
      if (!body) { return; }
      var quick = document.querySelector('[data-wb-quick-form][data-wb-template-kind="iso"]');
      if (!quick) { pushToast('缺少快速存模板表单', 'error'); return; }
      var fields = quick.querySelectorAll('[data-wb-body-field]');
      for (var i = 0; i < fields.length; i++) {
        var key = fields[i].getAttribute('data-wb-body-field');
        var v = body[key];
        fields[i].value = (v === undefined || v === null) ? '' : String(v);
      }
      var qName = quick.querySelector('[name="name"]');
      if (qName) { qName.value = name; }
      var qDesc = quick.querySelector('[name="description"]');
      if (qDesc) { qDesc.value = String(descEl.value || '').trim(); }
      resetTemplateForm(quick);
      closeDialog();
      quickSaveInFlight = true;
      if (quick.requestSubmit) { quick.requestSubmit(); }
      else { quick.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true })); }
    });

    dlg.appendChild(form);
    overlay.appendChild(dlg);
    slot.appendChild(overlay);
    try { nameEl.focus(); if (nameEl.select) { nameEl.select(); } } catch (e) { /* 忽略聚焦失败 */ }
  }

  /* 「补版本 / 改版本」弹层：系统版本只从介质取，检测不到版本的行必须在此写明。
     Windows 只填 build（展示名由后端按 build 映射，避免名字/build 两套口径）；
     Linux 填版本记号（不含空格，如 6.10 / V10 / 24.04.5）。提交 POST /pxe/iso/version。 */
  function openIsoVersionDialog(btn) {
    var slot = document.getElementById('dialog-slot');
    if (!slot) { pushToast('当前页面缺少弹层容器，无法打开补版本弹层', 'error'); return; }
    var sha12 = String(btn.getAttribute('data-iso-sha12') || '').trim();
    var osKey = String(btn.getAttribute('data-iso-oskey') || '').trim();
    var isoName = String(btn.getAttribute('data-iso-name') || '').trim();
    var curVer = String(btn.getAttribute('data-iso-version') || '').trim();
    var display = String(btn.getAttribute('data-iso-display') || '').trim();
    var isWin = osKey === 'windows';

    function newNode(tag, cls, text) {
      var n = document.createElement(tag);
      if (cls) { n.className = cls; }
      if (text !== undefined) { n.textContent = text; }
      return n;
    }
    function field(labelText, control, hint) {
      var wrap = newNode('div', 'wb-form__field');
      wrap.appendChild(newNode('label', 'wb-field__label', labelText));
      wrap.appendChild(control);
      if (hint) { wrap.appendChild(newNode('p', 'wb-pxe-hint', hint)); }
      return wrap;
    }

    slot.innerHTML = '';
    var overlay = newNode('div', 'wb-dialog-overlay');
    overlay.setAttribute('data-wb-dialog-close', '');
    var dlg = newNode('div', 'wb-dialog');
    dlg.setAttribute('role', 'dialog');
    dlg.setAttribute('aria-modal', 'true');
    dlg.appendChild(newNode('h2', 'wb-dialog__title', isWin ? '补写 Windows 介质 build' : '补写介质版本'));

    var form = newNode('form', 'wb-form');
    form.setAttribute('hx-post', '/pxe/iso/version');
    form.setAttribute('hx-target', '#pxe-iso');
    form.setAttribute('hx-swap', 'none');
    form.setAttribute('data-wb-iso-version-form', '');

    var meta = document.querySelector('meta[name="csrf-token"]');
    var csrfIn = newNode('input');
    csrfIn.type = 'hidden'; csrfIn.name = 'csrf_token';
    csrfIn.value = meta ? meta.getAttribute('content') : '';
    form.appendChild(csrfIn);
    var shaIn = newNode('input');
    shaIn.type = 'hidden'; shaIn.name = 'sha12'; shaIn.value = sha12;
    form.appendChild(shaIn);

    if (isoName) {
      form.appendChild(field('介质', newNode('p', 'wb-pxe-hint', isoName + (display ? '（' + display + '）' : ''))));
    }

    var inputEl = newNode('input', 'wb-input');
    inputEl.type = 'text';
    inputEl.required = true;
    if (isWin) {
      inputEl.name = 'build';
      inputEl.value = curVer || '';
      inputEl.placeholder = '如 17763 或 10.0.17763';
      form.appendChild(field('build 号', inputEl,
        '驱动适用性依赖 build（如 2019 = 17763、2022 = 20348）：这里只填 build，展示名由后端映射，避免名字与 build 两套口径。'));
    } else {
      inputEl.name = 'version';
      inputEl.value = curVer || '';
      inputEl.placeholder = '如 6.10 / V10 / 24.04.5';
      form.appendChild(field('版本记号', inputEl,
        '直接进启动菜单与应答分支：只允许字母、数字、点、下划线与连字符，不能含空格（V10 SP3 请写 V10-SP3）。'));
    }

    var actions = newNode('div', 'wb-dialog__actions');
    var cancelBtn = newNode('button', 'wb-btn', '取消');
    cancelBtn.type = 'button';
    cancelBtn.setAttribute('data-wb-dialog-close', '');
    var saveBtn = newNode('button', 'wb-btn wb-btn--primary', '保存');
    saveBtn.type = 'submit';
    actions.appendChild(cancelBtn);
    actions.appendChild(saveBtn);
    form.appendChild(actions);

    dlg.appendChild(form);
    overlay.appendChild(dlg);
    slot.appendChild(overlay);
    if (window.htmx && window.htmx.process) { window.htmx.process(form); }
    try { inputEl.focus(); } catch (e) { /* 忽略聚焦失败 */ }
  }

  /* 「替换 netboot 引导件」弹层（仅 Debian 介质行）：
     d-i 在 Load installer components 报 No kernel modules were found 时，用 Debian netboot
     的 linux + initrd.gz 换掉这份介质里的引导件。两个文件都必填；内核版本可留空由后端从
     linux 里读，填了就必须与安装树驱动模块一致，否则后端按 T-129 拒绝（不写半成品）。 */
  function openIsoBootDialog(btn) {
    var slot = document.getElementById('dialog-slot');
    if (!slot) { pushToast('当前页面缺少弹层容器，无法打开替换引导件弹层', 'error'); return; }
    var sha12 = String(btn.getAttribute('data-iso-sha12') || '').trim();
    var isoName = String(btn.getAttribute('data-iso-name') || '').trim();

    function newNode(tag, cls, text) {
      var n = document.createElement(tag);
      if (cls) { n.className = cls; }
      if (text !== undefined) { n.textContent = text; }
      return n;
    }
    function field(labelText, control, hint) {
      var wrap = newNode('div', 'wb-form__field');
      wrap.appendChild(newNode('label', 'wb-field__label', labelText));
      wrap.appendChild(control);
      if (hint) { wrap.appendChild(newNode('p', 'wb-pxe-hint', hint)); }
      return wrap;
    }

    slot.innerHTML = '';
    var overlay = newNode('div', 'wb-dialog-overlay');
    overlay.setAttribute('data-wb-dialog-close', '');
    var dlg = newNode('div', 'wb-dialog');
    dlg.setAttribute('role', 'dialog');
    dlg.setAttribute('aria-modal', 'true');
    dlg.appendChild(newNode('h2', 'wb-dialog__title', '替换 Debian netboot 引导件'));

    var form = newNode('form', 'wb-form');
    form.id = 'wb-iso-boot-form';

    var meta = document.querySelector('meta[name="csrf-token"]');
    var csrfIn = newNode('input');
    csrfIn.type = 'hidden'; csrfIn.name = 'csrf_token';
    csrfIn.value = meta ? meta.getAttribute('content') : '';
    form.appendChild(csrfIn);
    var shaIn = newNode('input');
    shaIn.type = 'hidden'; shaIn.name = 'iso_sha12'; shaIn.value = sha12;
    form.appendChild(shaIn);

    if (isoName) {
      form.appendChild(field('介质', newNode('p', 'wb-pxe-hint', isoName)));
    }

    var kernelEl = newNode('input', 'wb-input');
    kernelEl.type = 'file';
    kernelEl.name = 'kernel_file';
    form.appendChild(field('netboot 内核（linux）', kernelEl,
      '从 Debian 的 netboot 镜像目录取，文件名通常是 linux（无扩展名），上限 64 MB。'));

    var initrdEl = newNode('input', 'wb-input');
    initrdEl.type = 'file';
    initrdEl.name = 'initrd_file';
    form.appendChild(field('netboot 内存盘（initrd.gz）', initrdEl,
      '与上面 linux 取自同一目录的 initrd.gz，上限 512 MB。'));

    var verEl = newNode('input', 'wb-input');
    verEl.type = 'text';
    verEl.name = 'kernel_version';
    verEl.placeholder = '可留空（由后端从内核文件读出）';
    form.appendChild(field('内核版本（可选）', verEl,
      '安装树里要有同版本的驱动模块（pool 下的 *-modules-<版本>-di）。留空由后端读；填错会和安装树对不上而拒绝。'));

    var progress = newNode('p', 'wb-pxe-hint htmx-indicator', '正在上传并校验版本配对，请稍候…');
    progress.id = 'wb-iso-boot-progress';
    form.appendChild(progress);

    var actions = newNode('div', 'wb-dialog__actions');
    var cancelBtn = newNode('button', 'wb-btn', '取消');
    cancelBtn.type = 'button';
    cancelBtn.setAttribute('data-wb-dialog-close', '');
    var submitBtn = newNode('button', 'wb-btn wb-btn--primary', '上传并替换');
    submitBtn.type = 'button';
    submitBtn.setAttribute('hx-post', '/pxe/iso/boot');
    submitBtn.setAttribute('hx-target', '#pxe-iso');
    submitBtn.setAttribute('hx-swap', 'none');
    submitBtn.setAttribute('hx-encoding', 'multipart/form-data');
    submitBtn.setAttribute('hx-include', '#wb-iso-boot-form');
    submitBtn.setAttribute('hx-indicator', '#wb-iso-boot-progress');
    submitBtn.setAttribute('data-wb-submit', '');
    actions.appendChild(cancelBtn);
    actions.appendChild(submitBtn);
    form.appendChild(actions);

    dlg.appendChild(form);
    overlay.appendChild(dlg);
    slot.appendChild(overlay);
    if (window.htmx && window.htmx.process) { window.htmx.process(form); }
    try { kernelEl.focus(); } catch (e) { /* 忽略聚焦失败 */ }
  }

  /* 补版本 / 替换引导件成功后关闭弹层（片段与 Toast 由后端返回，弹层自身没有 OOB 清除）；
     失败时保留弹层，方便直接改选文件重试。 */
  document.body.addEventListener('htmx:afterRequest', function (evt) {
    var ri = evt.detail && evt.detail.pathInfo;
    var path = ri && ri.requestPath ? ri.requestPath : '';
    if (!evt.detail || !evt.detail.successful) { return; }
    if (path.indexOf('/pxe/iso/version') >= 0 || path.indexOf('/pxe/iso/boot') >= 0) {
      var slot = document.getElementById('dialog-slot');
      if (slot) { slot.innerHTML = ''; }
    }
  });

  /* iPXE / 启动菜单模板编辑弹层（新建与编辑共用；body 的 __raw__ 即脚本文本）。 */
  function openIpxeTemplateDialog(item) {
    var slot = document.getElementById('dialog-slot');
    if (!slot) { pushToast('当前页面缺少弹层容器，无法打开 iPXE 模板编辑', 'error'); return; }
    var body = {};
    if (item && item.body) {
      try { body = typeof item.body === 'string' ? JSON.parse(item.body) : item.body; } catch (e) { body = {}; }
    }
    if (!body || typeof body !== 'object') { body = {}; }
    var editId = item && item.id ? String(item.id) : '';
    var rawText = body.__raw__ !== undefined && body.__raw__ !== null ? String(body.__raw__) : '';

    function newNode(tag, cls, text) {
      var n = document.createElement(tag);
      if (cls) { n.className = cls; }
      if (text !== undefined) { n.textContent = text; }
      return n;
    }
    function field(labelText, control, hint) {
      var wrap = newNode('div', 'wb-form__field');
      wrap.appendChild(newNode('label', 'wb-field__label', labelText));
      wrap.appendChild(control);
      if (hint) { wrap.appendChild(newNode('p', 'wb-pxe-hint', hint)); }
      return wrap;
    }

    slot.innerHTML = '';
    var overlay = newNode('div', 'wb-dialog-overlay');
    overlay.setAttribute('data-wb-dialog-close', '');
    var dlg = newNode('div', 'wb-dialog wb-dialog--wide');
    dlg.setAttribute('role', 'dialog');
    dlg.setAttribute('aria-modal', 'true');
    var title = newNode('h2', 'wb-dialog__title', editId ? '编辑 iPXE / 启动菜单模板' : '新建 iPXE / 启动菜单模板');

    var form = newNode('form', 'wb-form');
    form.setAttribute('data-wb-template-form', '');
    form.setAttribute('data-wb-template-kind', 'ipxe');
    form.setAttribute('hx-post', editId ? '/templates/' + encodeURIComponent(editId) + '/update' : '/templates');
    form.setAttribute('hx-target', '#page-pxe-config');
    form.setAttribute('hx-swap', 'none');
    if (editId) { form.setAttribute('data-wb-template-edit-id', editId); }

    var meta = document.querySelector('meta[name="csrf-token"]');
    var csrfIn = newNode('input');
    csrfIn.type = 'hidden'; csrfIn.name = 'csrf_token';
    csrfIn.value = meta ? meta.getAttribute('content') : '';
    form.appendChild(csrfIn);
    var kindIn = newNode('input');
    kindIn.type = 'hidden'; kindIn.name = 'kind'; kindIn.value = 'ipxe';
    form.appendChild(kindIn);

    var nameEl = newNode('input', 'wb-input');
    nameEl.type = 'text'; nameEl.name = 'name'; nameEl.required = true;
    nameEl.value = item ? String(item.name || '') : '';
    nameEl.placeholder = '如 menu-kylin-custom';
    form.appendChild(field('名称', nameEl));

    var descEl = newNode('input', 'wb-input');
    descEl.type = 'text'; descEl.name = 'description';
    descEl.value = item ? String(item.description || '') : '';
    descEl.placeholder = '可选';
    form.appendChild(field('描述', descEl));

    var bodyEl = newNode('textarea', 'wb-input');
    bodyEl.rows = 10;
    bodyEl.setAttribute('data-wb-body-field', '__raw__');
    bodyEl.placeholder = '粘贴 iPXE 脚本或启动菜单正文';
    bodyEl.value = rawText;
    form.appendChild(field('body（iPXE 脚本 / 菜单文本）', bodyEl));

    var osSel = newNode('select', 'wb-input');
    osSel.name = 'target_os';
    osSel.setAttribute('data-wb-body-field', 'target_os');
    for (var oi = 0; oi < IPXE_OS_OPTIONS.length; oi++) {
      var opt = newNode('option', '', IPXE_OS_OPTIONS[oi][1]);
      opt.value = IPXE_OS_OPTIONS[oi][0];
      osSel.appendChild(opt);
    }
    osSel.value = body.target_os !== undefined && body.target_os !== null ? String(body.target_os) : '';
    form.appendChild(field('目标系统 target_os（自定义菜单与目标 OS 绑定校验）', osSel,
      '指定后，仅当装机方案目标系统匹配时才使用该自定义菜单；留空表示不限定（高级）。'));

    var actions = newNode('div', 'wb-dialog__actions');
    var cancelBtn = newNode('button', 'wb-btn', '取消');
    cancelBtn.type = 'button';
    cancelBtn.setAttribute('data-wb-dialog-close', '');
    var saveBtn = newNode('button', 'wb-btn wb-btn--primary', '保存');
    saveBtn.type = 'submit';
    actions.appendChild(cancelBtn);
    actions.appendChild(saveBtn);
    form.appendChild(actions);

    dlg.appendChild(title);
    dlg.appendChild(form);
    overlay.appendChild(dlg);
    slot.appendChild(overlay);
    if (window.htmx && window.htmx.process) { window.htmx.process(form); }
    try { nameEl.focus(); if (editId && nameEl.select) { nameEl.select(); } } catch (e) { /* 忽略聚焦失败 */ }
  }

  /* 模板删除 / 编辑 / 取消编辑 / 预检（事件委托，避免逐条绑定） */
  document.addEventListener('click', function (evt) {
    var q = evt.target && evt.target.closest ? evt.target.closest('[data-wb-save-current]') : null;
    if (q) {
      evt.preventDefault();
      quickSaveTemplate(q.getAttribute('data-wb-save-current'));
      return;
    }
    /* ISO 表格每行「存为模板」：显式锁定该行 ISO 的 sha256（→ sha12），
       名称与 os_key 在弹层里确认（os_key 预填该行解析结果，可改或留空不指定）。
       全局 data-wb-save-current="iso" 按钮保留作兜底。 */
    var isoBtn = evt.target && evt.target.closest ? evt.target.closest('[data-wb-iso-save-template]') : null;
    if (isoBtn) {
      evt.preventDefault();
      openIsoSaveTemplateDialog(isoBtn);
      return;
    }
    /* ISO 表格每行「补版本 / 改版本」：检测不到版本时必填，Windows 填 build，Linux 填版本记号。 */
    var isoVerBtn = evt.target && evt.target.closest ? evt.target.closest('[data-wb-iso-version-open]') : null;
    if (isoVerBtn) {
      evt.preventDefault();
      openIsoVersionDialog(isoVerBtn);
      return;
    }
    /* Debian 介质行「替换 netboot 引导件」：上传 linux + initrd.gz，版本配对由后端把关。 */
    var isoBootBtn = evt.target && evt.target.closest ? evt.target.closest('[data-wb-iso-boot-open]') : null;
    if (isoBootBtn) {
      evt.preventDefault();
      openIsoBootDialog(isoBootBtn);
      return;
    }
    /* 内置菜单预览弹层：打开 / 把弹层里的正文存为模板 */
    var menuOpen = evt.target && evt.target.closest ? evt.target.closest('[data-wb-ipxe-preview-open]') : null;
    if (menuOpen) {
      evt.preventDefault();
      var msel = document.querySelector('[data-wb-ipxe-preview-select]');
      openIpxeMenuDialog(msel ? String(msel.value || 'install_menu.txt') : 'install_menu.txt');
      return;
    }
    var menuSave = evt.target && evt.target.closest ? evt.target.closest('[data-wb-ipxe-menu-save]') : null;
    if (menuSave) {
      evt.preventDefault();
      var mkey = menuSave.getAttribute('data-wb-ipxe-menu-save') || 'install_menu.txt';
      var mtext = ipxeMenuText(mkey);
      if (!String(mtext).trim()) { pushToast('内置菜单正文未加载：' + mkey, 'error'); return; }
      /* 存的是内置正文本身；target_os 不限定（高级用法由编辑表单里另填） */
      quickSaveTemplate('ipxe', { __raw__: mtext, target_os: '' });
      return;
    }
    /* 「填入编辑框」→ 页面上已无常驻编辑表单，改成开「新建 iPXE 模板」弹层并把这段正文预填进去 */
    var fillBtn = evt.target && evt.target.closest ? evt.target.closest('[data-wb-ipxe-preview-fill]') : null;
    if (fillBtn) {
      evt.preventDefault();
      var srcPre = document.querySelector('[data-wb-ipxe-preview-body]');
      if (!srcPre) { pushToast('未找到预览正文', 'error'); return; }
      var menuBody = String(srcPre.textContent || '');
      if (!menuBody.trim()) { pushToast('内置菜单正文未加载', 'error'); return; }
      closeDialog();
      openIpxeTemplateDialog({ body: JSON.stringify({ __raw__: menuBody, target_os: '' }) });
      return;
    }
    /* 「加载 kickstart / preseed 骨架」：拉内置模板的未渲染原文（GET /pxe/templates/:name/raw），
       填入纯文本应答表单并同步格式下拉，供用户改写后另存为新模板。 */
    var skelBtn = evt.target && evt.target.closest ? evt.target.closest('[data-wb-load-skeleton]') : null;
    if (skelBtn) {
      evt.preventDefault();
      loadAnswerSkeleton(skelBtn.getAttribute('data-wb-load-skeleton'));
      return;
    }
    /* 「查看提取物」：只读弹层，按 ISO 目录筛提取物（页面上不再铺开长表） */
    var ev = evt.target && evt.target.closest ? evt.target.closest('[data-wb-iso-extracts-view]') : null;
    if (ev) {
      evt.preventDefault();
      openIsoExtractDialog(ev.getAttribute('data-wb-iso-extracts-view'));
      return;
    }
    var t = evt.target && evt.target.closest ? evt.target.closest('[data-wb-template-delete]') : null;
    if (t) {
      evt.preventDefault();
      var id = t.getAttribute('data-wb-template-delete');
      var kind = t.getAttribute('data-wb-template-kind');
      wbConfirm('确认删除该模板？此操作不可恢复。', function () {
        postForm('/templates/' + id + '/delete', {}, function (err) {
          if (err) { pushToast('删除失败', 'error'); return; }
          pushToast('已删除', 'success');
          refreshTemplateLists();
          refreshTemplateSelects();
        });
      });
      return;
    }
    var e = evt.target && evt.target.closest ? evt.target.closest('[data-wb-template-edit]') : null;
    if (e) {
      evt.preventDefault();
      var ek = e.getAttribute('data-wb-template-kind');
      var eid = e.getAttribute('data-wb-template-edit');
      if (ek === 'iso') { openIsoTemplateDialog(findTemplateItem('iso', eid)); return; }
      loadTemplateIntoForm(ek, eid);
      return;
    }
    var c = evt.target && evt.target.closest ? evt.target.closest('[data-wb-template-cancel]') : null;
    if (c) {
      var f = c.closest('[data-wb-template-form]');
      if (f) { resetTemplateForm(f); }
      return;
    }
    /* 高级手写分区：按当前 OS / 版本 / 应答格式拉取该族默认模板回填。
       只读端点 text/plain；失败仅提示，不覆盖用户已写内容。 */
    var at = evt.target && evt.target.closest ? evt.target.closest('[data-wb-advanced-template]') : null;
    if (at) {
      evt.preventDefault();
      var atf = at.closest('[data-wb-profile-form]') || at.closest('form');
      if (!atf) { return; }
      var atTa = atf.querySelector('[data-wb-advanced-part]');
      var atHint = atf.querySelector('[data-wb-advanced-template-hint]');
      var atOs = profileFieldValue(atf, 'target_os') || 'kylin';
      var atVer = profileFieldValue(atf, 'os_version') || '';
      var atFmt = profileFieldValue(atf, 'answer_format') || '';
      var atUrl = '/ui/pxe/advanced-template?target_os=' + encodeURIComponent(atOs) +
        '&os_version=' + encodeURIComponent(atVer) +
        '&answer_format=' + encodeURIComponent(atFmt);
      if (atHint) { atHint.textContent = '载入中…'; }
      fetch(atUrl, { headers: { 'Accept': 'text/plain' } })
        .then(function (resp) {
          if (!resp.ok) { throw new Error('HTTP ' + resp.status); }
          return resp.text();
        })
        .then(function (text) {
          if (atTa) {
            /* 已有内容时先确认，避免一键覆盖用户手写指令 */
            if (String(atTa.value || '').trim() !== '' &&
                !window.confirm('将覆盖当前手写分区内容，继续？')) {
              if (atHint) { atHint.textContent = '已取消载入'; }
              return;
            }
            atTa.value = text;
          }
          if (atHint) { atHint.textContent = '已载入 ' + atOs + ' 默认模板'; }
        })
        .catch(function () {
          if (atHint) { atHint.textContent = '模板载入失败，请检查服务是否可用'; }
        });
      return;
    }
    /* Windows 自定义分区：增删行（数组字段走 data-wb-partition-field，克隆初始行结构） */
    var pa = evt.target && evt.target.closest ? evt.target.closest('[data-wb-partition-add]') : null;
    if (pa) {
      evt.preventDefault();
      var paf = pa.closest('[data-wb-profile-form]');
      var pab = partitionRowsBox(paf);
      if (!pab) { return; }
      var newRow = makePartitionRow(paf, null, nextPartitionLetter(paf));
      if (newRow) { pab.appendChild(newRow); }
      return;
    }
    var pm = evt.target && evt.target.closest ? evt.target.closest('[data-wb-partition-remove]') : null;
    if (pm) {
      evt.preventDefault();
      var pmRow = pm.closest('[data-wb-partition-row]');
      var pmBox = pmRow ? pmRow.parentNode : null;
      if (pmRow && pmBox) {
        var remain = pmBox.querySelectorAll('[data-wb-partition-row]');
        if (remain.length <= 1) { pushToast('至少保留一个分区', 'error'); return; }
        pmBox.removeChild(pmRow);
      }
      return;
    }
    var pf = evt.target && evt.target.closest ? evt.target.closest('[data-wb-preflight]') : null;
    if (pf) {
      evt.preventDefault();
      var out = document.getElementById(pf.getAttribute('data-wb-preflight'));
      if (out) { out.textContent = '检测中…'; }
      getJSON('/ui/pxe/preflight', function (err, data) {
        if (err || !out) { if (out) { out.textContent = '预检失败'; } return; }
        renderPreflight(out, data || {});
      });
    }
  });

  /* Windows 自定义分区：类型切换时同步盘符。新增行默认带下一个未用盘符，
     改成 recovery 时必须清空（后端显式拒绝带盘符的 recovery）；切回 primary
     时若盘符为空则自动补一个未用字母，避免用户漏填被 T-79 拒绝。 */
  document.addEventListener('change', function (evt) {
    var target = evt.target;
    if (!target || !target.getAttribute || target.getAttribute('data-wb-partition-field') !== 'type') { return; }
    if (!target.closest) { return; }
    var row = target.closest('[data-wb-partition-row]');
    var form = target.closest('[data-wb-profile-form]');
    if (!row || !form) { return; }
    var letterEl = row.querySelector('[data-wb-partition-field="letter"]');
    if (!letterEl) { return; }
    if (target.value === 'recovery') {
      letterEl.value = '';
    } else if (target.value === 'primary' && !String(letterEl.value || '').trim()) {
      letterEl.value = nextPartitionLetter(form);
    }
  });

  var quickSaveInFlight = false;

  /* 通用输入弹层：用于「另存为模板」这类需要用户输入名称的轻量场景。
     不使用 window.prompt（会阻塞整页脚本且样式不一致）。 */
  function wbPrompt(label, defaultValue, onOk) {
    var slot = document.getElementById('dialog-slot');
    if (!slot) {
      var fallback = window.prompt(label, defaultValue || '');
      if (fallback !== null) { onOk(fallback); }
      return;
    }
    slot.innerHTML =
      '<div class="wb-dialog-overlay" data-wb-dialog-close>' +
        '<div class="wb-dialog" role="dialog" aria-modal="true" aria-labelledby="wb-prompt-title">' +
          '<h2 class="wb-dialog__title" id="wb-prompt-title" style="color:inherit">输入名称</h2>' +
          '<div class="wb-dialog__body">' +
            '<label class="wb-field__label" data-wb-prompt-label></label>' +
            '<input class="wb-input" type="text" maxlength="128" data-wb-prompt-input>' +
          '</div>' +
          '<div class="wb-dialog__actions">' +
            '<button type="button" class="wb-btn" data-wb-dialog-close>取消</button>' +
            '<button type="button" class="wb-btn wb-btn--primary" data-wb-prompt-ok>确定</button>' +
          '</div>' +
        '</div>' +
      '</div>';
    var labelNode = slot.querySelector('[data-wb-prompt-label]');
    if (labelNode) { labelNode.textContent = label; }
    var input = slot.querySelector('[data-wb-prompt-input]');
    if (input) { input.value = defaultValue || ''; }
    function submit() {
      var v = String((input && input.value) || '').trim();
      if (!v) {
        if (input) { input.setCustomValidity('名称不能为空'); input.reportValidity(); }
        return;
      }
      slot.innerHTML = '';
      onOk(v);
    }
    var okBtn = slot.querySelector('[data-wb-prompt-ok]');
    if (okBtn) { okBtn.addEventListener('click', submit); }
    if (input) {
      input.addEventListener('input', function () { input.setCustomValidity(''); });
      input.addEventListener('keydown', function (e) { if (e.key === 'Enter') { e.preventDefault(); submit(); } });
      try { input.focus(); input.select(); } catch (e) { /* 忽略聚焦失败 */ }
    }
  }

  /* =========================================================================
   * 统一确认弹层（QA P2-18 / P2-19）：替代 window.confirm 与原生 hx-confirm。
   * 背景：浏览器原生 confirm 会阻塞整页脚本，且样式与其他确认框不一致。
   * 三个入口：wbConfirm 直接调用、hx-confirm 属性拦截、data-wb-confirm 点击拦截。
   * ========================================================================= */
  function wbConfirm(message, onOk) {
    var slot = document.getElementById('dialog-slot');
    if (!slot) {
      /* 极端降级：没有 dialog-slot 时仍返回原生确认，绝不放行破坏性操作。 */
      if (window.confirm(message)) { onOk(); }
      return;
    }
    slot.innerHTML =
      '<div class="wb-dialog-overlay" data-wb-dialog-close>' +
        '<div class="wb-dialog" role="dialog" aria-modal="true" aria-labelledby="wb-confirm-title">' +
          '<h2 class="wb-dialog__title" id="wb-confirm-title">请确认</h2>' +
          '<div class="wb-dialog__body"><p data-wb-confirm-text></p></div>' +
          '<div class="wb-dialog__actions">' +
            '<button type="button" class="wb-btn" data-wb-dialog-close data-wb-autofocus>取消</button>' +
            '<button type="button" class="wb-btn wb-btn--danger" data-wb-confirm-ok>确认</button>' +
          '</div>' +
        '</div>' +
      '</div>';
    var textNode = slot.querySelector('[data-wb-confirm-text]');
    if (textNode) { textNode.textContent = message; }
    var okBtn = slot.querySelector('[data-wb-confirm-ok]');
    if (okBtn) {
      okBtn.addEventListener('click', function () {
        slot.innerHTML = '';
        onOk();
      });
      try { okBtn.focus(); } catch (e) { /* 忽略聚焦失败 */ }
    }
  }

  /* hx-confirm → 自研弹层：阻止 htmx 自带原生 confirm，确认后再发请求。 */
  document.body.addEventListener('htmx:confirm', function (evt) {
    var elt = evt.detail && evt.detail.elt;
    if (!elt || !elt.getAttribute) { return; }
    var message = elt.getAttribute('hx-confirm');
    if (!message) { return; }
    evt.preventDefault();
    wbConfirm(message, function () { evt.detail.issueRequest(true); });
  });

  /* data-wb-confirm：用于纯前端动作（如危险电源操作）的点击二次确认。 */
  document.addEventListener('click', function (evt) {
    var t = evt.target && evt.target.closest ? evt.target.closest('[data-wb-confirm]') : null;
    if (!t) { return; }
    if (t.getAttribute('data-wb-confirmed') === '1') { return; }
    evt.preventDefault();
    evt.stopPropagation();
    wbConfirm(t.getAttribute('data-wb-confirm'), function () {
      t.setAttribute('data-wb-confirmed', '1');
      t.click();
      t.removeAttribute('data-wb-confirmed');
    });
  }, true);

  /* ---------- 日期时间选择器（自绘） ----------
     浏览器原生 datetime-local 的日历弹层在部分环境里只有「清除 / 今天」，没有「确定」，
     点日期后无法确认。这里把这类字段改成「只读文本 + 自绘面板」：年/月切换、日格、
     时:分、清除 / 今天 / 确定。落库值仍是 local wall time（YYYY-MM-DDTHH:MM），
     表单序列化与 htmx:configRequest 的 ISO 转换口径不变。 */
  (function () {
    var WEEK = ['一', '二', '三', '四', '五', '六', '日'];
    var panel = null;
    var curInput = null;
    var viewY = 0, viewM = 0;
    var sel = null, hour = 0, minute = 0;

    function pad2(n) { return (n < 10 ? '0' : '') + n; }
    function todayMid() { var d = new Date(); d.setHours(0, 0, 0, 0); return d; }
    function parseLocal(v) {
      // 只认「本地墙钟」写法 YYYY-MM-DDTHH:MM（可带 :SS）：带 Z / 偏移的值必须走 Date 解析，
      // 否则会把 UTC 时分当成当地时间显示。
      var m = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})(?::\d{2})?$/.exec(v || '');
      if (!m) { return null; }
      return new Date(+m[1], +m[2] - 1, +m[3], +m[4], +m[5], 0, 0);
    }
    function fmtDate(d) { return d.getFullYear() + '-' + pad2(d.getMonth() + 1) + '-' + pad2(d.getDate()); }
    function fmtDisplay(d) { return fmtDate(d) + ' ' + pad2(hour) + ':' + pad2(minute); }
    function fmtValue(d) { return fmtDate(d) + 'T' + pad2(hour) + ':' + pad2(minute); }
    function sameDay(a, b) {
      return !!a && !!b && a.getFullYear() === b.getFullYear() && a.getMonth() === b.getMonth() && a.getDate() === b.getDate();
    }

    function hiddenOf(el) {
      var wrap = el.parentNode;
      return wrap && wrap.querySelector ? wrap.querySelector('input[type="hidden"]') : null;
    }
    // 服务端回填值可能是 RFC3339（带 Z / 偏移），显示成本地墙钟时间。
    function displayOf(raw) {
      if (!raw) { return ''; }
      var local = parseLocal(raw);
      if (local) { return raw.replace('T', ' ').slice(0, 16); }
      var d = new Date(raw);
      if (isNaN(d.getTime())) { return ''; }
      return d.getFullYear() + '-' + pad2(d.getMonth() + 1) + '-' + pad2(d.getDate()) + ' ' + pad2(d.getHours()) + ':' + pad2(d.getMinutes());
    }
    function syncDisplay(el) {
      var hid = hiddenOf(el);
      if (!hid) { return; }
      el.value = displayOf(hid.value);
    }
    function syncAll(root) {
      if (!root || !root.querySelectorAll) { return; }
      var list = root.querySelectorAll('[data-wb-dtp]');
      for (var i = 0; i < list.length; i++) { syncDisplay(list[i]); }
    }

    function build() {
      panel = document.createElement('div');
      panel.className = 'wb-dtp';
      panel.setAttribute('role', 'dialog');
      panel.setAttribute('aria-label', '选择日期时间');
      panel.innerHTML =
        '<div class="wb-dtp__head">' +
          '<button type="button" class="wb-dtp__nav" data-dtp-prev aria-label="上个月">&#8249;</button>' +
          '<span class="wb-dtp__title"></span>' +
          '<button type="button" class="wb-dtp__nav" data-dtp-next aria-label="下个月">&#8250;</button>' +
        '</div>' +
        '<div class="wb-dtp__week">' + WEEK.map(function (w) { return '<span>' + w + '</span>'; }).join('') + '</div>' +
        '<div class="wb-dtp__grid"></div>' +
        '<div class="wb-dtp__time">' +
          '<span class="wb-dtp__time-label">时间</span>' +
          '<input class="wb-input wb-dtp__num" type="number" min="0" max="23" step="1" data-dtp-hour aria-label="小时">' +
          '<span class="wb-dtp__colon">:</span>' +
          '<input class="wb-input wb-dtp__num" type="number" min="0" max="59" step="1" data-dtp-min aria-label="分钟">' +
        '</div>' +
        '<div class="wb-dtp__foot">' +
          '<button type="button" class="wb-btn wb-btn--link" data-dtp-clear>清除</button>' +
          '<button type="button" class="wb-btn wb-btn--link" data-dtp-today>今天</button>' +
          '<button type="button" class="wb-btn wb-btn--primary" data-dtp-ok>确定</button>' +
        '</div>';
      document.body.appendChild(panel);
      panel.addEventListener('mousedown', function (e) { e.stopPropagation(); });
      panel.addEventListener('click', onClick);
      panel.addEventListener('input', onInput);
      panel.addEventListener('keydown', function (e) {
        if (e.key === 'Escape') { e.stopPropagation(); close(); }
        if (e.key === 'Enter' && e.target && e.target.classList.contains('wb-dtp__num')) {
          e.preventDefault();
          commit();
        }
      });
    }

    function render() {
      panel.querySelector('.wb-dtp__title').textContent = viewY + '年' + (viewM + 1) + '月';
      var grid = panel.querySelector('.wb-dtp__grid');
      var startIdx = (new Date(viewY, viewM, 1).getDay() + 6) % 7;
      var daysInMonth = new Date(viewY, viewM + 1, 0).getDate();
      var cells = Math.ceil((startIdx + daysInMonth) / 7) * 7; // 只画需要的行，别留空行把面板撑高
      var today = todayMid();
      var html = '';
      for (var i = 0; i < cells; i++) {
        var d = new Date(viewY, viewM, i - startIdx + 1);
        var cls = 'wb-dtp__day';
        if (d.getMonth() !== viewM) { cls += ' wb-dtp__day--out'; }
        if (sameDay(d, sel)) { cls += ' wb-dtp__day--sel'; }
        if (sameDay(d, today)) { cls += ' wb-dtp__day--today'; }
        html += '<button type="button" class="' + cls + '" data-dtp-date="' + fmtDate(d) + '">' + d.getDate() + '</button>';
      }
      grid.innerHTML = html;

      var hEl = panel.querySelector('[data-dtp-hour]');
      var mEl = panel.querySelector('[data-dtp-min]');
      if (document.activeElement !== hEl) { hEl.value = pad2(hour); }
      if (document.activeElement !== mEl) { mEl.value = pad2(minute); }
      panel.querySelector('[data-dtp-ok]').disabled = !sel;
    }

    function onInput(e) {
      var t = e.target;
      if (!t) { return; }
      if (t.hasAttribute('data-dtp-hour')) {
        var hv = parseInt(t.value, 10);
        hour = isNaN(hv) ? 0 : Math.min(23, Math.max(0, hv));
      } else if (t.hasAttribute('data-dtp-min')) {
        var mv = parseInt(t.value, 10);
        minute = isNaN(mv) ? 0 : Math.min(59, Math.max(0, mv));
      }
    }

    function onClick(e) {
      var t = e.target.closest ? e.target.closest('button') : null;
      if (!t || !panel.contains(t)) { return; }
      if (t.hasAttribute('data-dtp-prev')) {
        viewM--; if (viewM < 0) { viewM = 11; viewY--; }
        render();
      } else if (t.hasAttribute('data-dtp-next')) {
        viewM++; if (viewM > 11) { viewM = 0; viewY++; }
        render();
      } else if (t.hasAttribute('data-dtp-date')) {
        var parts = t.getAttribute('data-dtp-date').split('-');
        sel = new Date(+parts[0], +parts[1] - 1, +parts[2]);
        viewY = sel.getFullYear();
        viewM = sel.getMonth();
        render();
      } else if (t.hasAttribute('data-dtp-today')) {
        sel = todayMid();
        viewY = sel.getFullYear();
        viewM = sel.getMonth();
        render();
      } else if (t.hasAttribute('data-dtp-clear')) {
        var hid0 = curInput ? hiddenOf(curInput) : null;
        if (hid0) { hid0.value = ''; }
        if (curInput) { curInput.value = ''; }
        close();
      } else if (t.hasAttribute('data-dtp-ok')) {
        commit();
      }
    }

    function commit() {
      if (!curInput || !sel) { return; }
      var hid = hiddenOf(curInput);
      if (hid) { hid.value = fmtValue(sel); }
      curInput.value = fmtDisplay(sel);
      curInput.dispatchEvent(new Event('change', { bubbles: true }));
      close();
    }

    function place() {
      // 视口坐标 + position:fixed：避免绝对定位在滚动容器里飘；放不下就翻到上方，
      // 上下都放不下时贴底并在面板内部滚动，绝不让面板顶端被视口裁掉。
      var r = curInput.getBoundingClientRect();
      var w = panel.offsetWidth || 300;
      var h = panel.offsetHeight || 320;
      var gap = 4, pad = 8;
      var vw = window.innerWidth, vh = window.innerHeight;

      var left = r.left;
      if (left + w > vw - pad) { left = vw - w - pad; }
      if (left < pad) { left = pad; }

      var top = r.bottom + gap;
      if (top + h > vh - pad) {
        top = r.top - h - gap;            // 优先翻到上方
        if (top < pad) { top = Math.max(pad, vh - h - pad); }  // 上方也放不下 → 贴底
      }
      panel.style.left = left + 'px';
      panel.style.top = top + 'px';
    }

    function open(el) {
      close();
      curInput = el;
      var raw = (hiddenOf(el) || {}).value || '';
      var d = parseLocal(raw) || (raw ? new Date(raw) : null);
      if (d && !isNaN(d.getTime())) {
        sel = new Date(d.getFullYear(), d.getMonth(), d.getDate());
        hour = d.getHours();
        minute = d.getMinutes();
      } else {
        var now = new Date();
        sel = null;
        hour = now.getHours();
        minute = now.getMinutes();
      }
      var base = sel || new Date();
      viewY = base.getFullYear();
      viewM = base.getMonth();
      build();
      render();
      place();
      var ok = panel.querySelector('[data-dtp-ok]');
      if (ok && !ok.disabled) { ok.focus(); }
    }

    function close() {
      if (panel && panel.parentNode) { panel.parentNode.removeChild(panel); }
      panel = null;
      curInput = null;
    }

    document.addEventListener('click', function (evt) {
      var t = evt.target;
      if (!t || !t.closest) { return; }
      var el = t.closest('[data-wb-dtp]');
      if (el) { evt.preventDefault(); open(el); return; }
      if (panel && !panel.contains(t)) { close(); }
    }, true);
    document.addEventListener('mousedown', function (evt) {
      if (panel && evt.target && !panel.contains(evt.target) && evt.target !== curInput) { close(); }
    }, true);
    document.addEventListener('keydown', function (evt) {
      if (evt.key === 'Escape' && panel) { close(); }
    });
    window.addEventListener('scroll', function () { if (panel) { close(); } }, true);
    window.addEventListener('resize', function () { if (panel) { close(); } });
    document.body.addEventListener('htmx:afterSwap', function () { if (panel) { close(); } });

    document.body.addEventListener('htmx:load', function (evt) {
      syncAll((evt && evt.detail && evt.detail.elt) || document);
    });
    if (document.readyState === 'loading') {
      document.addEventListener('DOMContentLoaded', function () { syncAll(document); });
    } else {
      syncAll(document);
    }
  })();

  /* 首屏：若直接打开装机配置 / 装机服务 / 批量编排页，补一次初始化 */
  document.addEventListener('DOMContentLoaded', function () {
    wave1OnLoad(document);
  });

  /* 首屏：AppShell 由服务端一次渲染，htmx:load 不一定对静态 DOM 触发，故补一次 */
  applyTexts(document);
  scheduleToasts();
  reconcileSol();
  syncNavActive(location.pathname);
})();
