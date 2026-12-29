/* pxe_console.js —— /pxe 一键装机页 ① 观测区的前端能力。
 *
 * 口径（与页面 ① 的说明一致）：
 *   - 这一区只做观测：不写库、不占地址、不下发；
 *   - 只分两态：已在 ② 准入清单里登记（只读、不可勾）/ 未登记（可勾选）；
 *   - 勾选后「↓ 导入到准入清单」只把 MAC 预填进 ② 的「批量登记」弹层粘贴区，
 *     弹层仍要人看校验预览、再点「确认登记（N 台）」才真正写库。
 * 「运行预检」属于数据面诊断，已随服务开关搬去 /pxe-service（pxe_service.js）。
 * 数据来自整页下发的 #pxe-console-data JSON（只读投影 observedRequests）。
 */
(function () {
  'use strict';

  var dataEl = document.getElementById('pxe-console-data');
  if (!dataEl) return;

  var payload = { observedRequests: [] };
  try {
    var parsed = JSON.parse(dataEl.textContent || '{}');
    if (parsed && Array.isArray(parsed.observedRequests)) payload.observedRequests = parsed.observedRequests;
  } catch (e) {
    payload.observedRequests = [];
  }

  // 字段级错误高亮：HX-Trigger 的 wbError{code,field} 由 htmx 派发为同名事件。
  document.addEventListener('wbError', function (ev) {
    var detail = ev.detail || {};
    var field = detail.field;
    if (!field) return;
    var el = document.querySelector('[name="' + field + '"]');
    if (!el) return;
    el.classList.add('wb-field--invalid');
    el.addEventListener('input', function once() {
      el.classList.remove('wb-field--invalid');
      el.removeEventListener('input', once);
    });
  });

  var observedBody = document.getElementById('pxe-observed-body');
  var observedEmpty = document.getElementById('pxe-observed-empty');
  var importBtn = document.getElementById('pxe-observed-import');
  var selectAllBtn = document.getElementById('pxe-observed-select-all');
  var observedEmptyDefault = '本次尚未监听到 DHCP 请求。监听模式下请先上电一台目标机。';

  // 只按 MAC 十六进制比较（忽略大小写与分隔符）。
  function macKey(mac) { return String(mac || '').replace(/[^0-9A-Fa-f]/g, '').toLowerCase(); }

  // 已登记集合：② 表格里每行的勾选框 value 就是 12 位 hex MAC（锁定的行也带 value）。
  function registeredMACs() {
    var set = {};
    Array.prototype.forEach.call(
      document.querySelectorAll('[data-wb-adjpick]'),
      function (el) {
        var k = macKey(el.value);
        if (k) { set[k] = true; }
      });
    return set;
  }

  function pickedObserved() {
    var out = [];
    Array.prototype.forEach.call(
      document.querySelectorAll('[data-obs-pick]:checked'),
      function (el) { if (el.value) out.push(el.value); });
    return out;
  }

  function syncImportBtn() {
    if (!importBtn) return;
    var n = pickedObserved().length;
    importBtn.disabled = n === 0;
    importBtn.textContent = n === 0 ? '↓ 导入到准入清单' : '↓ 导入到准入清单（' + n + '）';
  }

  function renderObserved() {
    if (!observedBody) return;
    observedBody.innerHTML = '';
    var rows = payload.observedRequests || [];
    if (!rows.length) {
      if (observedEmpty) {
        observedEmpty.textContent = observedEmptyDefault;
        observedEmpty.hidden = false;
      }
      syncImportBtn();
      return;
    }
    if (observedEmpty) observedEmpty.hidden = true;
    var registered = registeredMACs();
    rows.forEach(function (r) {
      var mac = r.mac || '';
      var key = macKey(mac);
      var known = !!registered[key];
      var tr = document.createElement('tr');
      tr.setAttribute('data-mac', mac);

      // 第一列：勾选框。已登记的行不可勾（它是只读观测，动它要回 ② 改）。
      var td0 = document.createElement('td');
      var cb = document.createElement('input');
      cb.type = 'checkbox';
      if (known) {
        cb.disabled = true;
        cb.title = '已在 ② 准入清单登记';
      } else {
        cb.setAttribute('data-obs-pick', '1');
        cb.value = mac;
        cb.addEventListener('change', syncImportBtn);
      }
      td0.appendChild(cb);
      tr.appendChild(td0);

      function cell(text, mono) {
        var td = document.createElement('td');
        if (mono) td.className = 'wb-mono';
        td.textContent = text || '—';
        tr.appendChild(td);
      }
      cell(mac, true);
      cell(r.first_at || '');
      cell(r.last_at || '');
      cell(String(r.count == null ? 0 : r.count), true);
      cell(r.bootfile || '');

      // 两态徽标：已登记（在 ② 里）/ 未登记（先去 ② 登记才会被引导）。
      var st = document.createElement('td');
      var badge = document.createElement('span');
      badge.className = 'wb-badge ' + (known ? 'wb-badge--success' : 'wb-badge--neutral');
      badge.textContent = known ? '已登记' : '未登记';
      st.appendChild(badge);
      tr.appendChild(st);
      if (known) { tr.classList.add('wb-pxe-row--registered'); }

      observedBody.appendChild(tr);
    });
    syncImportBtn();
  }

  function showObservedError(msg) {
    if (!observedEmpty) return;
    observedEmpty.textContent = msg;
    observedEmpty.hidden = false;
    if (observedBody) observedBody.innerHTML = '';
  }

  // 刷新：拉服务端观测缓冲（GET /ui/pxe/observed，同源只读 XHR）。
  function fetchObserved() {
    var xhr = new XMLHttpRequest();
    xhr.open('GET', '/ui/pxe/observed', true);
    xhr.setRequestHeader('Accept', 'application/json');
    xhr.onload = function () {
      if (xhr.status >= 200 && xhr.status < 300) {
        var data = null;
        try { data = JSON.parse(xhr.responseText); } catch (e) { data = null; }
        if (data && Array.isArray(data.observedRequests)) {
          payload.observedRequests = data.observedRequests;
        }
        renderObserved();
      } else {
        showObservedError('监听记录刷新失败（HTTP ' + xhr.status + '），可整页刷新重试。');
      }
    };
    xhr.onerror = function () {
      showObservedError('监听记录刷新失败（网络错误），可整页刷新重试。');
    };
    xhr.send();
  }

  renderObserved();

  var observedRefresh = document.getElementById('pxe-observed-refresh');
  if (observedRefresh) {
    observedRefresh.addEventListener('click', fetchObserved);
  }

  // 全选未登记：再点一次取消全选（未登记行才可勾）。
  if (selectAllBtn) {
    selectAllBtn.addEventListener('click', function () {
      var boxes = Array.prototype.slice.call(document.querySelectorAll('[data-obs-pick]'));
      var allOn = boxes.every(function (el) { return el.checked; });
      boxes.forEach(function (el) { el.checked = !allOn; });
      syncImportBtn();
    });
  }

  // 导入：只预填 ② 批量登记弹层的粘贴区并打开弹层；写库仍由人点「确认登记」。
  if (importBtn) {
    importBtn.addEventListener('click', function () {
      var macs = pickedObserved();
      if (!macs.length) {
        window.dispatchEvent(new CustomEvent('wbToast', {
          detail: { level: 'warn', text: '请先勾选未登记的目标机。' }
        }));
        return;
      }
      window.dispatchEvent(new CustomEvent('wbAdmissionPasteSeed', {
        detail: { macs: macs.map(function (m) { return m.toUpperCase(); }) }
      }));
    });
  }
})();
