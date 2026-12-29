/* pxe_admission.js —— /pxe 一键装机页 ②③④ 的写操作与弹层。
 *
 * 口径：
 *   - 所有写端点成功都回 JSON {ok,text,...}；失败回固定文案 JSON 或 Toast HTML。
 *   - 写成功后整页刷新（清单 / 计划 / 启动状态都由服务端渲染，不做局部 diff）。
 *   - 高危动作（删除、批量删除、清空计划、重新下发）先在 #dialog-slot 出确认面板；
 *     服务端同样兜底拒绝不带 confirm=1 的请求。
 *   - 「加入装机计划」只写 plan_id（= 已加入），不备料、不碰 BMC。
 *   - ④ 的三个动作分开：写启动项（boot-item）/ 只上电（on）/ 写启动项并重启（cycle），
 *     都由 /pxe/admission/power 承载；无 BMC 的行服务端只回「手动」，不放电。
 *   - ① 观测区勾选后派发 wbAdmissionPasteSeed 事件：只预填粘贴区，不写库。
 */
(function () {
  'use strict';

  function appendToast(html) {
    var stack = document.querySelector('#toast-stack');
    if (!stack || !html) {
      return;
    }
    stack.insertAdjacentHTML('beforeend', html);
  }

  function toast(level, text) {
    var cls = 'wb-toast wb-toast--' + (level || 'ok');
    appendToast('<div class="' + cls + '" role="status">' + escapeHTML(text || '') + '</div>');
  }

  function escapeHTML(s) {
    return String(s == null ? '' : s)
      .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;');
  }

  window.addEventListener('wbToast', function (ev) {
    var d = ev.detail || {};
    toast(d.level || 'ok', d.text || '');
  });

  function isJSON(resp) {
    var ct = resp.headers.get('content-type') || '';
    return ct.indexOf('application/json') !== -1;
  }

  function csrfToken() {
    var el = document.querySelector('#pxe-admission input[name=csrf_token]') ||
      document.querySelector('input[name=csrf_token]');
    return el ? el.value : '';
  }

  function consoleData() {
    var el = document.getElementById('pxe-console-data');
    if (!el) return {};
    try { return JSON.parse(el.textContent || '{}') || {}; } catch (e) { return {}; }
  }

  function postForm(url, params) {
    return fetch(url, {
      method: 'POST',
      credentials: 'same-origin',
      headers: {
        'Content-Type': 'application/x-www-form-urlencoded',
        'HX-Request': 'true'
      },
      body: params.toString()
    });
  }

  function pickedValues(selector) {
    return Array.prototype.slice.call(document.querySelectorAll(selector + ':checked'))
      .map(function (el) { return el.value; })
      .filter(function (v) { return !!v; });
  }

  function closeSlot() {
    var slot = document.querySelector('#dialog-slot');
    if (slot) slot.innerHTML = '';
  }

  function slotHTML(inner) {
    var slot = document.querySelector('#dialog-slot');
    if (!slot) return null;
    slot.innerHTML =
      '<div class="wb-dialog-overlay" data-wb-dialog-close>' +
      '  <div class="wb-dialog" role="dialog" aria-modal="true">' + inner + '</div>' +
      '</div>';
    return slot;
  }

  function reloadSoon(ms) {
    window.setTimeout(function () { window.location.reload(); }, ms || 1200);
  }

  // ---------- 通用 JSON 提交（写成功后刷新）----------
  // handlers 可选：{ ok(payload), fail(payload) }，用于让调用方在失败时保留弹层与输入。
  function submitJSON(url, params, okReload, handlers) {
    var h = handlers || {};
    postForm(url, params).then(function (resp) {
      if (isJSON(resp)) {
        return resp.json().then(function (payload) {
          if (payload && payload.ok) {
            if (okReload !== false) { reloadSoon(); } else { toast('ok', payload.text || '已提交'); }
            if (h.ok) { h.ok(payload); }
            return;
          }
          toast('error', (payload && payload.text) || '操作未完成，请重试');
          if (h.fail) { h.fail(payload); }
        });
      }
      return resp.text().then(function (html) {
        appendToast(html);
        if (h.fail) { h.fail(null); }
      });
    }).catch(function () {
      toast('error', '网络异常，操作未提交，请重试。');
      if (h.fail) { h.fail(null); }
    });
  }

  // ---------- ② 新增 / 修改弹层 ----------
  function openAdmissionDialog(row) {
    var isEdit = !!row;
    var v = row || {};
    var slot = slotHTML(
      '    <h2 class="wb-dialog__title">' + (isEdit ? '修改准入条目' : '新增一台目标机') + '</h2>' +
      '    <form class="wb-dialog__body" data-wb-adjentry>' +
      '      <label class="wb-field"><span class="wb-field__label">MAC（必填，12 位十六进制）</span>' +
      '        <input class="wb-input" name="mac" value="' + escapeHTML(v.mac || '') + '" placeholder="00:0c:29:85:df:35"' +
      (isEdit ? ' readonly' : '') + '></label>' +
      '      <label class="wb-field"><span class="wb-field__label">目标机 IP（可空，standalone 留空即从池分配）</span>' +
      '        <input class="wb-input" name="ip" value="' + escapeHTML(v.ip || '') + '" placeholder="192.168.17.101"></label>' +
      '      <label class="wb-field"><span class="wb-field__label">主机名</span>' +
      '        <input class="wb-input" name="hostname" value="' + escapeHTML(v.hostname || '') + '" placeholder="node1"></label>' +
      '      <label class="wb-field"><span class="wb-field__label">资产 ID（可空，用来关联 BMC 凭据）</span>' +
      '        <input class="wb-input" name="asset_id" value="' + escapeHTML(v.asset || '') + '" placeholder="1"></label>' +
      '      <input type="hidden" name="csrf_token" value="' + escapeHTML(csrfToken()) + '">' +
      '      <div class="wb-dialog__actions">' +
      '        <button type="button" class="wb-btn" data-wb-dialog-close data-wb-autofocus>取消</button>' +
      '        <button type="submit" class="wb-btn wb-btn--primary" data-wb-submit><span data-wb-label>' +
      (isEdit ? '保存修改' : '登记这台') + '</span></button>' +
      '      </div>' +
      '    </form>');
    if (!slot) return;
    var form = slot.querySelector('[data-wb-adjentry]');
    form.addEventListener('submit', function (ev) {
      ev.preventDefault();
      var body = new URLSearchParams(new FormData(form));
      if (!body.get('csrf_token')) body.set('csrf_token', csrfToken());
      // 成功才整页刷新（弹层随刷新消失）；失败保留弹层与已填内容，只解锁按钮并提示原因，
      // 避免「弹层先关、错误只是一闪而过的 toast」被当成「点了没反应」。
      var submitBtn = form.querySelector('[data-wb-submit]');
      var label = submitBtn ? submitBtn.querySelector('[data-wb-label]') : null;
      var prevLabel = label ? label.textContent : '';
      var unlock = function () {
        if (!submitBtn) { return; }
        submitBtn.disabled = false;
        submitBtn.removeAttribute('data-inflight');
        if (label) { label.textContent = prevLabel; }
      };
      if (submitBtn) {
        submitBtn.disabled = true;
        submitBtn.setAttribute('data-inflight', '1');
      }
      submitJSON(isEdit ? '/pxe/admission/update' : '/pxe/admission/upsert', body, true, {
        fail: unlock
      });
    });
    var macEl = form.querySelector('[name=mac]');
    if (macEl && !isEdit) macEl.focus();
  }

  // ---------- ② 批量登记弹层（粘贴 / 导入表格两个方式）----------
  function openBulkDialog(seedMacs, startOnFileTab) {
    var slot = slotHTML(
      '    <h2 class="wb-dialog__title">批量登记 / 导入表格</h2>' +
      '    <div class="wb-dialog__body">' +
      '      <div class="wb-tabs" data-wb-bulk-tabs>' +
      '        <button type="button" class="wb-tab" data-wb-bulk-tab="paste">粘贴</button>' +
      '        <button type="button" class="wb-tab" data-wb-bulk-tab="file">导入表格 xlsx/csv</button>' +
      '      </div>' +
      '      <p class="wb-pxe-hint">列序：A=MAC（必填）B=目标机IP（可空）C=主机名 D=资产ID；' +
      '直接粘贴 CSV / 从 Excel 复制即可，空行忽略。</div>' +
      '      <div data-wb-bulk-pane="paste">' +
      '        <textarea class="wb-input wb-textarea" name="text" rows="7" data-wb-bulk-text ' +
      '          placeholder="00:0c:29:85:df:35,192.168.17.101,node1,1"></textarea>' +
      '        <p class="wb-pxe-hint" data-wb-bulk-preview>先点「校验预览」，确认可登记台数与容量后再提交。</p>' +
      '      </div>' +
      '      <div data-wb-bulk-pane="file" hidden>' +
      '        <form class="wb-field" data-wb-adjimport>' +
      '          <input type="hidden" name="csrf_token" value="' + escapeHTML(csrfToken()) + '">' +
      '          <input class="wb-input" type="file" name="file" accept=".csv,.xlsx,.xls">' +
      '          <p class="wb-pxe-hint">表格导入整份提交，服务端逐行校验并回填结果；失败行会列出第几行与原因。</p>' +
      '          <button type="submit" class="wb-btn" data-wb-submit><span data-wb-label>上传并登记</span></button>' +
      '        </form>' +
      '      </div>' +
      '      <input type="hidden" name="csrf_token" value="' + escapeHTML(csrfToken()) + '">' +
      '      <div class="wb-dialog__actions">' +
      '        <button type="button" class="wb-btn" data-wb-dialog-close data-wb-autofocus>取消</button>' +
      '        <button type="button" class="wb-btn" data-wb-bulk-preview-btn>校验预览</button>' +
      '        <button type="button" class="wb-btn wb-btn--primary" data-wb-bulk-confirm disabled>确认登记</button>' +
      '      </div>' +
      '    </div>');
    if (!slot) return;

    var textEl = slot.querySelector('[data-wb-bulk-text]');
    var previewEl = slot.querySelector('[data-wb-bulk-preview]');
    var confirmBtn = slot.querySelector('[data-wb-bulk-confirm]');
    var previewBtn = slot.querySelector('[data-wb-bulk-preview-btn]');
    var text = (seedMacs || []).join('\n');
    if (textEl) textEl.value = text;

    function showTab(name) {
      Array.prototype.forEach.call(slot.querySelectorAll('[data-wb-bulk-tab]'), function (b) {
        b.classList.toggle('wb-tab--active', b.getAttribute('data-wb-bulk-tab') === name);
      });
      Array.prototype.forEach.call(slot.querySelectorAll('[data-wb-bulk-pane]'), function (p) {
        p.hidden = p.getAttribute('data-wb-bulk-pane') !== name;
      });
    }
    Array.prototype.forEach.call(slot.querySelectorAll('[data-wb-bulk-tab]'), function (b) {
      b.addEventListener('click', function () { showTab(b.getAttribute('data-wb-bulk-tab')); });
    });
    showTab(startOnFileTab ? 'file' : 'paste');

    function preview() {
      var body = new URLSearchParams();
      body.set('text', textEl ? textEl.value : '');
      body.set('csrf_token', csrfToken());
      confirmBtn.disabled = true;
      postForm('/pxe/admission/preview', body).then(function (resp) {
        return resp.json();
      }).then(function (p) {
        if (!p || !p.ok || !p.counts) {
          previewEl.textContent = (p && p.text) || '校验失败，请检查粘贴内容。';
          return;
        }
        var c = p.counts;
        previewEl.textContent = '校验：✅ ' + c.ok + ' 可登记 · ⚠ ' + (c.dup + c.locked) + ' 重复/锁定 · ❌ ' +
          c.bad + ' 错误 · 容量 ' + (c.capacity - c.free) + '+' + c.ok + ' ≤ ' + c.capacity +
          (c.fit ? '' : '（超容量，请先释放地址）');
        confirmBtn.disabled = c.ok === 0 || !c.fit;
        confirmBtn.textContent = '确认登记（' + c.ok + ' 台）';
        (p.issues || []).slice(0, 5).forEach(function (it) {
          previewEl.textContent += ' ｜ 第 ' + it.line + ' 行：' + it.text;
        });
      }).catch(function () {
        previewEl.textContent = '校验失败（网络错误）。';
      });
    }
    if (previewBtn) previewBtn.addEventListener('click', preview);
    if (text && textEl) preview();

    confirmBtn.addEventListener('click', function () {
      var body = new URLSearchParams();
      body.set('text', textEl ? textEl.value : '');
      body.set('csrf_token', csrfToken());
      body.set('confirm', '1');
      closeSlot();
      submitJSON('/pxe/admission/paste', body);
    });
  }

  // ---------- ② 加入装机计划弹层 ----------
  function openJoinDialog(macs) {
    var plans = (consoleData().plans) || [];
    var options = plans.map(function (p) {
      return '<option value="' + escapeHTML(p.id) + '">' + escapeHTML(p.name) + '</option>';
    }).join('');
    var slot = slotHTML(
      '    <h2 class="wb-dialog__title">加入装机计划</h2>' +
      '    <div class="wb-dialog__body">' +
      '      <div class="wb-dialog__target">共选中 <span class="wb-mono">' + macs.length + '</span> 台：' +
      '        <span class="wb-mono">' + escapeHTML(macs.join('、')) + '</span></div>' +
      '      <label class="wb-field"><span class="wb-field__label">装机方案（一键装机方案）</span>' +
      '        <select class="wb-input" data-wb-join-plan>' + options + '</select></label>' +
      (options ? '' : '<p class="wb-pxe-hint">还没有一键装机方案，请先到「装机模板」创建。</p>') +
      '      <div class="wb-dialog__warn">只记方案，不备料、不碰 BMC；备料与下发在 ③、④。</div>' +
      '      <div class="wb-dialog__actions">' +
      '        <button type="button" class="wb-btn" data-wb-dialog-close data-wb-autofocus>取消</button>' +
      '        <button type="button" class="wb-btn wb-btn--primary" data-wb-join-go' + (options ? '' : ' disabled') + '>加入计划</button>' +
      '      </div>' +
      '    </div>');
    if (!slot) return;
    var go = slot.querySelector('[data-wb-join-go]');
    if (go) {
      go.addEventListener('click', function () {
        var sel = slot.querySelector('[data-wb-join-plan]');
        if (!sel || !sel.value) return;
        var body = new URLSearchParams();
        body.set('csrf_token', csrfToken());
        body.set('plan_id', sel.value);
        macs.forEach(function (m) { body.append('mac', m); });
        closeSlot();
        submitJSON('/pxe/admission/plan', body);
      });
    }
  }

  // ---------- ③ 移除选中 / 清空计划 ----------
  function submitUnplan(form) {
    var all = form.getAttribute('data-wb-unplan-all') === '1';
    var picked = pickedValues('[data-wb-planpick]');
    if (!all && picked.length === 0) {
      toast('warn', '请先勾选 ③ 装机计划里要移出的机器（行首勾选框），再点「移除选中」。');
      return;
    }
    var body = new URLSearchParams();
    body.set('csrf_token', csrfToken());
    if (all) {
      body.set('all', '1');
    } else {
      picked.forEach(function (m) { body.append('mac', m); });
    }
    if (all) {
      openClearPlanDialog(body);
      return;
    }
    submitJSON('/pxe/admission/unplan', body);
  }

  // 清空计划影响面是「③ 与 ④ 一起清空」，先确认再动。
  function openClearPlanDialog(body) {
    var rows = document.querySelectorAll('[data-plan-row]').length;
    var slot = slotHTML(
      '    <h2 class="wb-dialog__title"><span aria-hidden="true">&#9888;</span> 确认清空装机计划</h2>' +
      '    <div class="wb-dialog__body">' +
      '      <div class="wb-dialog__target"><div>当前计划 <span class="wb-mono">' + rows + '</span> 台</div>' +
      '        <div class="wb-pxe-confirm__summary">将把这些机器的方案选择清掉（plan_id 归零）：' +
      '        ③ 装机计划与 ④ 启动目标机都会清空，已锁定（正在装机）的机器跳过。' +
      '        ② 准入条目、地址与产物都不动。</div></div>' +
      '      <div class="wb-dialog__actions">' +
      '        <button type="button" class="wb-btn" data-wb-dialog-close data-wb-autofocus>取消</button>' +
      '        <button type="button" class="wb-btn wb-btn--danger" data-wb-unplan-go>确认清空</button>' +
      '      </div>' +
      '    </div>');
    if (!slot) return;
    var go = slot.querySelector('[data-wb-unplan-go]');
    if (go) {
      go.addEventListener('click', function () {
        closeSlot();
        submitJSON('/pxe/admission/unplan', body);
      });
    }
  }

  // ---------- ③ 预检所选（结果已在行内由服务端渲染，这里只做汇总提示）----------
  function preflightPicked() {
    var picked = pickedValues('[data-wb-planpick]');
    var rows = Array.prototype.slice.call(document.querySelectorAll('[data-plan-row]'));
    var targets = picked.length
      ? rows.filter(function (tr) {
        var cb = tr.querySelector('[data-wb-planpick]');
        return cb && picked.indexOf(cb.value) !== -1;
      })
      : rows;
    if (!targets.length) {
      toast('warn', '计划里还没有机器。');
      return;
    }
    var lines = targets.map(function (tr, i) {
      var mac = tr.querySelector('[data-wb-planpick]');
      var pf = tr.querySelector('[data-plan-preflight]');
      return (mac ? mac.value : '第' + (i + 1) + '台') + '：' + (pf ? pf.textContent.trim() : '—');
    });
    toast('ok', '预检结果（' + targets.length + ' 台）：' + lines.join('；'));
  }

  // ---------- ④ 启动动作（boot-item / on / cycle）----------
  function submitBootOp(form) {
    var kind = form.getAttribute('data-wb-bootop-kind') || 'cycle';
    var picked = pickedValues('[data-wb-bootpick]');
    if (picked.length === 0) {
      toast('warn', '请先勾选要下发的目标机。');
      return;
    }
    var body = new URLSearchParams();
    body.set('csrf_token', csrfToken());
    body.set('op', kind);
    picked.forEach(function (m) { body.append('mac', m); });
    postForm('/pxe/admission/power', body).then(function (resp) {
      return resp.json();
    }).then(function (p) {
      if (!p) return;
      var lines = [p.text || '下发未完成'];
      (p.failures || []).slice(0, 3).forEach(function (f) { lines.push(f.mac + '：' + (f.text || f.code)); });
      toast(p.ok ? 'ok' : 'error', lines.join(' '));
      if (p.ok) reloadSoon(1400);
    }).catch(function () {
      toast('error', '网络异常，下发未提交。');
    });
  }

  // ---------- ④ 刷新真实状态（只读 BMC，不改任何设置）----------
  function probeBootState() {
    var picked = pickedValues('[data-wb-bootpick]');
    var body = new URLSearchParams();
    body.set('csrf_token', csrfToken());
    picked.forEach(function (m) { body.append('mac', m); });
    var btn = document.getElementById('pxe-boot-probe');
    if (btn) { btn.disabled = true; btn.textContent = '读取中…'; }
    postForm('/pxe/admission/probe', body).then(function (resp) {
      return resp.json();
    }).then(function (p) {
      if (!p) return;
      var lines = [p.text || '真实状态读取完成'];
      (p.items || []).slice(0, 3).forEach(function (it) {
        if (it.detail) lines.push(it.mac + '：' + it.detail);
      });
      toast(p.ok ? 'ok' : 'error', lines.join(' '));
      reloadSoon(1200);
    }).catch(function () {
      toast('error', '网络异常，真实状态未读取。');
      if (btn) { btn.disabled = false; btn.textContent = '刷新真实状态'; }
    });
  }

  // ---------- ④ 标记为已手动开机 / 全部改手动 ----------
  function markManual(macs) {
    if (macs.length === 0) {
      toast('warn', '没有可标记的机器。');
      return;
    }
    var body = new URLSearchParams();
    body.set('csrf_token', csrfToken());
    var chain = Promise.resolve();
    macs.forEach(function (m) {
      chain = chain.then(function () {
        var one = new URLSearchParams(body);
        one.set('mac', m);
        return postForm('/pxe/admission/mark-manual', one);
      });
    });
    chain.then(function () {
      toast('ok', '已标记 ' + macs.length + ' 台为手动开机。');
      reloadSoon(1200);
    }).catch(function () {
      toast('error', '标记未完成，请重试。');
    });
  }

  // ---------- 事件绑定 ----------
  document.addEventListener('click', function (ev) {
    var t = ev.target;
    if (!t || !t.hasAttribute) return;
    var addBtn = t.closest ? t.closest('[data-wb-adj-add]') : null;
    if (addBtn) { ev.preventDefault(); openAdmissionDialog(null); return; }
    var bulkBtn = t.closest ? t.closest('[data-wb-adj-bulk]') : null;
    if (bulkBtn) {
      ev.preventDefault();
      openBulkDialog(null, bulkBtn.hasAttribute('data-wb-adj-bulk-file'));
      return;
    }
    var joinBtn = t.closest ? t.closest('[data-wb-adj-join]') : null;
    if (joinBtn) {
      ev.preventDefault();
      var picked = pickedValues('[data-wb-adjpick]');
      if (picked.length === 0) { toast('warn', '请先勾选要加入计划的机器。'); return; }
      openJoinDialog(picked);
      return;
    }
    var editBtn = t.closest ? t.closest('[data-wb-adj-edit]') : null;
    if (editBtn) {
      ev.preventDefault();
      openAdmissionDialog({
        mac: editBtn.getAttribute('data-mac') || '',
        ip: editBtn.getAttribute('data-ip') || '',
        hostname: editBtn.getAttribute('data-hostname') || '',
        asset: editBtn.getAttribute('data-asset') || ''
      });
      return;
    }
  });

  document.addEventListener('submit', function (ev) {
    var form = ev.target;
    if (!form || !form.hasAttribute) return;
    // 批量表格导入：multipart 直接提交。
    if (form.hasAttribute('data-wb-adjimport')) {
      ev.preventDefault();
      submitImport(form);
      return;
    }
    // 批量删除：收集勾选（锁定行不可选）。
    if (form.hasAttribute('data-wb-adjbulk')) {
      ev.preventDefault();
      var picked = pickedValues('[data-wb-adjpick]');
      if (picked.length === 0) { toast('warn', '请先勾选要删除的目标机。'); return; }
      openBulkDeleteDialog(form, picked);
      return;
    }
    // ⑤ 重新下发启动项 + 重启：先确认。
    if (form.hasAttribute('data-wb-taskreissue')) {
      ev.preventDefault();
      openReissueDialog(form);
      return;
    }
    // ③ 移除选中 / 清空计划。
    if (form.hasAttribute('data-wb-unplan')) {
      ev.preventDefault();
      submitUnplan(form);
      return;
    }
    // ④ 启动项 / 上电 / 重启。
    if (form.hasAttribute('data-wb-bootop')) {
      ev.preventDefault();
      submitBootOp(form);
      return;
    }
    // ④ 兼容旧入口（data-wb-adjboot）：等同 cycle。
    if (form.hasAttribute('data-wb-adjboot')) {
      ev.preventDefault();
      submitBoot(form);
      return;
    }
    // ③ 备料：单台或全部备料。
    if (form.hasAttribute('data-wb-adjprepare')) {
      ev.preventDefault();
      submitPrepare(form);
      return;
    }
    if (!form.hasAttribute('data-wb-adjform')) return;
    ev.preventDefault();
    if (form.getAttribute('data-wb-adjaction').indexOf('/delete') !== -1 &&
        form.getAttribute('data-wb-adjconfirm') !== '1') {
      openDeleteDialog(form);
      return;
    }
    submitForm(form);
  });

  // ④ 底部两颗独立按钮 + ③ 预检 + ② 搜索
  document.addEventListener('click', function (ev) {
    var t = ev.target;
    if (!t || !t.id) return;
    if (t.id === 'pxe-boot-mark-manual') {
      var picked = pickedValues('[data-wb-bootpick]');
      var all = picked.length ? picked : Array.prototype.slice.call(document.querySelectorAll('[data-wb-bootpick]'))
        .map(function (el) { return el.value; });
      markManual(all);
      return;
    }
    if (t.id === 'pxe-boot-all-manual') {
      var allBoot = Array.prototype.slice.call(document.querySelectorAll('[data-wb-bootpick]'))
        .map(function (el) { return el.value; });
      markManual(allBoot);
      return;
    }
    if (t.id === 'pxe-plan-preflight') { preflightPicked(); return; }
    if (t.id === 'pxe-boot-refresh') { window.location.reload(); return; }
    if (t.id === 'pxe-boot-probe') { probeBootState(); return; }
  });

  document.addEventListener('input', function (ev) {
    var el = ev.target;
    if (!el || el.id !== 'pxe-adm-search') return;
    var q = String(el.value || '').trim().toLowerCase();
    Array.prototype.forEach.call(document.querySelectorAll('[data-adm-row]'), function (tr) {
      if (!q) { tr.hidden = false; return; }
      tr.hidden = String(tr.getAttribute('data-search') || '').toLowerCase().indexOf(q) === -1;
    });
  });

  // ② 全选（历史入口 data-wb-adjall）
  document.addEventListener('change', function (ev) {
    var all = ev.target;
    if (!all || !all.hasAttribute || !all.hasAttribute('data-wb-adjall')) return;
    Array.prototype.forEach.call(document.querySelectorAll('[data-wb-adjpick]'), function (el) {
      if (!el.disabled) el.checked = all.checked;
    });
  });

  // ③ 方案下拉：选中即写回 plan_id；清空则移出计划（只清 plan_id）。
  document.addEventListener('change', function (ev) {
    var sel = ev.target;
    if (!sel || !sel.hasAttribute || !sel.hasAttribute('data-wb-adjplan')) return;
    var mac = sel.getAttribute('data-wb-mac');
    var body = new URLSearchParams();
    body.set('csrf_token', csrfToken());
    body.append('mac', mac);
    if (!sel.value) {
      submitJSON('/pxe/admission/unplan', body);
      return;
    }
    body.set('plan_id', sel.value);
    submitJSON('/pxe/admission/plan', body);
  });

  // ① 观测区「导入到准入清单」：只预填粘贴区并打开弹层。
  window.addEventListener('wbAdmissionPasteSeed', function (ev) {
    var d = ev.detail || {};
    openBulkDialog(d.macs || [], false);
  });

  // ---------- 以下为原有提交实现（保持行为不变）----------
  function submitBoot(form) {
    var body = new URLSearchParams(new FormData(form));
    fetch('/pxe/admission/boot', {
      method: 'POST',
      credentials: 'same-origin',
      headers: {
        'Content-Type': 'application/x-www-form-urlencoded',
        'HX-Request': 'true'
      },
      body: body.toString()
    }).then(function (resp) { return resp.json(); }).then(function (payload) {
      if (!payload) return;
      var lines = [payload.text || '启动项未下发'];
      (payload.failures || []).slice(0, 3).forEach(function (f) {
        lines.push(f.mac + '：' + (f.text || f.code));
      });
      toast(payload.ok ? 'ok' : 'error', lines.join(' '));
      reloadSoon(1200);
    }).catch(function () {
      toast('error', '网络异常，启动项未下发。');
    });
  }

  function submitPrepare(form) {
    var body = new URLSearchParams();
    var tk = form.querySelector('input[name=csrf_token]');
    if (tk) body.set('csrf_token', tk.value);
    if (form.hasAttribute('data-wb-adjmac-all')) {
      var all = pickedValues('[data-wb-planpick]');
      if (all.length === 0) {
        Array.prototype.forEach.call(
          document.querySelectorAll('[data-wb-adjprepare] [name=mac]'),
          function (el) { all.push(el.value); });
      }
      if (all.length === 0) {
        toast('warn', '当前没有可备料的机器。');
        return;
      }
      all.forEach(function (m) { body.append('mac', m); });
    } else {
      var mac = form.querySelector('[name=mac]');
      if (!mac || !mac.value) return;
      body.append('mac', mac.value);
    }
    postForm('/pxe/admission/prepare', body).then(function (resp) {
      return resp.json();
    }).then(function (payload) {
      if (!payload) return;
      var lines = [payload.text || '备料未完成'];
      (payload.failures || []).slice(0, 3).forEach(function (f) {
        lines.push(f.mac + '：' + (f.text || f.code));
      });
      toast(payload.ok ? 'ok' : 'error', lines.join(' '));
      reloadSoon(1200);
    }).catch(function () {
      toast('error', '网络异常，备料未提交。');
    });
  }

  function openDeleteDialog(form) {
    var mac = form.querySelector('input[name=mac]');
    var macText = mac ? mac.value : '';
    var slot = slotHTML(
      '    <h2 class="wb-dialog__title"><span aria-hidden="true">&#9888;</span> 确认从准入清单删除</h2>' +
      '    <div class="wb-dialog__body">' +
      '      <div class="wb-dialog__target"><div>目标机 MAC：<span class="wb-mono">' + escapeHTML(macText) + '</span></div>' +
      '        <div class="wb-pxe-confirm__summary">将撤销这台目标机的准入、删除它本次的产物并归还地址；' +
      '        如果它正在装机，在跑任务会被终止。删除后它下次上电不会再被引导安装。</div></div>' +
      '      <div class="wb-dialog__warn">准入清单条目删除后需重新登记才能再装机，请确认这是预期动作。</div>' +
      '      <div class="wb-dialog__actions">' +
      '        <button type="button" class="wb-btn" data-wb-dialog-close data-wb-autofocus>取消</button>' +
      '        <button type="button" class="wb-btn wb-btn--danger" data-wb-adjconfirm-delete>确认删除</button>' +
      '      </div>' +
      '    </div>');
    if (!slot) return;
    var confirmBtn = slot.querySelector('[data-wb-adjconfirm-delete]');
    if (confirmBtn) {
      confirmBtn.addEventListener('click', function () {
        form.setAttribute('data-wb-adjconfirm', '1');
        closeSlot();
        submitForm(form);
      });
    }
  }

  function openReissueDialog(form) {
    var tid = form.querySelector('input[name=task_id]');
    var tidText = tid ? tid.value : '';
    var slot = slotHTML(
      '    <h2 class="wb-dialog__title"><span aria-hidden="true">&#9888;</span> 确认重新下发启动项并重启</h2>' +
      '    <div class="wb-dialog__body">' +
      '      <div class="wb-dialog__target"><div>任务 ID：<span class="wb-mono">' + escapeHTML(tidText) + '</span></div>' +
      '        <div class="wb-pxe-confirm__summary">将按这台机器当前的装机方案重新备料（重建引导链、菜单、应答文件）并新建一条任务，' +
      '        然后下发「下次 PXE 启动」并重启目标机。准入清单不受影响。</div></div>' +
      '      <div class="wb-dialog__warn">目标机若正在被使用会立即重启。没有 BMC 或凭据不可用时工具不会放电，只提示手动启动。</div>' +
      '      <div class="wb-dialog__actions">' +
      '        <button type="button" class="wb-btn" data-wb-dialog-close data-wb-autofocus>取消</button>' +
      '        <button type="button" class="wb-btn wb-btn--danger" data-wb-reissue-go>确认下发并重启</button>' +
      '      </div>' +
      '    </div>');
    if (!slot) return;
    var go = slot.querySelector('[data-wb-reissue-go]');
    if (go) {
      go.addEventListener('click', function () {
        var body = new URLSearchParams(new FormData(form));
        closeSlot();
        postForm('/pxe/tasks/reissue', body).then(function (resp) {
          return resp.json();
        }).then(function (payload) {
          var ok = payload && payload.ok;
          toast(ok ? 'ok' : 'error', (payload && payload.text) || '重新下发未完成');
          if (ok) reloadSoon(1400);
        }).catch(function () {
          toast('error', '网络异常，重新下发未提交。');
        });
      });
    }
  }

  function submitForm(form) {
    var action = form.getAttribute('data-wb-adjaction');
    var body = new URLSearchParams(new FormData(form));
    if (form.getAttribute('data-wb-adjconfirm') === '1') body.set('confirm', '1');
    submitJSON(action, body);
  }

  function submitImport(form) {
    var body = new FormData(form);
    fetch('/pxe/admission/import', {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'HX-Request': 'true' },
      body: body
    }).then(function (resp) { return resp.json(); }).then(function (payload) {
      if (!payload) return;
      var lines = [payload.text || '导入未完成'];
      (payload.issues || []).slice(0, 3).forEach(function (it) {
        lines.push('第 ' + it.line + ' 行：' + (it.text || it.code));
      });
      toast(payload.ok ? 'ok' : 'error', lines.join(' '));
      if (payload.ok) reloadSoon(1200);
    }).catch(function () {
      toast('error', '网络异常，导入未提交。');
    });
  }

  function openBulkDeleteDialog(form, macs) {
    var slot = slotHTML(
      '    <h2 class="wb-dialog__title"><span aria-hidden="true">&#9888;</span> 确认批量删除准入</h2>' +
      '    <div class="wb-dialog__body">' +
      '      <div class="wb-dialog__target"><div>共选中 <span class="wb-mono">' + macs.length + '</span> 台</div>' +
      '        <div class="wb-pxe-confirm__summary">将逐台撤销准入、删除各自本次的产物并归还地址；' +
      '        已下发装机计划（已锁定）的机器会被跳过，不会被删。</div></div>' +
      '      <div class="wb-dialog__warn">批量删除不可撤销，需要重新登记才能再装机。</div>' +
      '      <div class="wb-dialog__actions">' +
      '        <button type="button" class="wb-btn" data-wb-dialog-close data-wb-autofocus>取消</button>' +
      '        <button type="button" class="wb-btn wb-btn--danger" data-wb-adjconfirm-bulk>确认删除</button>' +
      '      </div>' +
      '    </div>');
    if (!slot) return;
    var btn = slot.querySelector('[data-wb-adjconfirm-bulk]');
    if (btn) {
      btn.addEventListener('click', function () {
        var body = new URLSearchParams(new FormData(form));
        macs.forEach(function (m) { body.append('mac', m); });
        body.set('confirm', '1');
        closeSlot();
        submitJSON('/pxe/admission/bulk-delete', body);
      });
    }
  }
})();
