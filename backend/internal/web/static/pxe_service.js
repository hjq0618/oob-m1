/* pxe_service.js —— /pxe-service 装机服务页的「运行预检」：
 *   把 GET /ui/pxe/preflight 的 JSON 渲染成可见区块（GPL 引导器 / next_server / DHCP 模式 /
 *   离线 DHCP 自检 + 服务端 messages）。
 * 为什么在本页：预检查的是数据面（监听地址、next_server、GPL 资产）就绪度，与配置同页；
 * 一键装机页只保留 ①观测→⑤任务 的流程，不再放任何服务开关或诊断按钮。
 */
(function () {
  'use strict';

  var btn = document.getElementById('pxe-preflight-btn');
  var box = document.getElementById('pxe-preflight-result');
  if (!btn || !box) return;

  btn.addEventListener('click', function () {
    box.textContent = '预检中…';
    fetch('/ui/pxe/preflight', { headers: { 'Accept': 'application/json' } })
      .then(function (r) { return r.json(); })
      .then(function (pf) {
        box.innerHTML = '';
        var list = document.createElement('ul');
        list.className = 'wb-pxe-preflight-list';
        function addItem(label, ok) {
          var li = document.createElement('li');
          li.className = ok ? 'wb-pxe-preflight--ok' : 'wb-pxe-preflight--bad';
          li.textContent = label + '：' + (ok ? '通过' : '未通过');
          list.appendChild(li);
        }
        if (typeof pf.gpl === 'boolean') addItem('GPL 引导器', pf.gpl);
        if (typeof pf.next_server === 'boolean') addItem('next_server 可用', pf.next_server);
        if (pf.dhcp_mode) {
          var modeLi = document.createElement('li');
          modeLi.textContent = 'DHCP 模式：' + pf.dhcp_mode;
          list.appendChild(modeLi);
        }
        if (typeof pf.dhcp_self_test === 'boolean') addItem('离线 DHCP 自检', pf.dhcp_self_test);
        (pf.messages || []).forEach(function (m) {
          var li = document.createElement('li');
          li.textContent = m;
          list.appendChild(li);
        });
        box.appendChild(list);
      })
      .catch(function () {
        box.textContent = '预检请求失败，请稍后重试';
      });
  });
})();
