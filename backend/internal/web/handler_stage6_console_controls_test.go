package web

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"oob-m1/internal/pxe"
)

// handler_stage6_console_controls_test.go —— 阶段 6：一键装机页按线框图全量补齐控件。
//
// 只断言「页面上有这个控件 / 这个端点」，不断言样式；写操作的具体行为由
// handler_pxe_admission_test.go / handler_pxe_plan_edit_test.go 覆盖。

func TestStage6_ConsoleHasWireframeControls(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodGet, "/pxe", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /pxe 应 200，得到 %d", w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{
		// 顶部状态行 + 去装机服务
		`状态：`, `总闸：`, `DHCP 模式：`, `监听：`, `href="/pxe-service"`,
		// ① 观测：勾选列 / 全选未登记 / 导入 / 刷新
		`① 观测 · 监听到的 DHCP 请求`,
		`id="pxe-observed-select-all"`, `id="pxe-observed-import"`, `id="pxe-observed-refresh"`,
		`<th>选</th>`,
		// ② 准入：五个工具栏按钮 + 搜索 + 计划列
		`data-wb-adj-add`, `data-wb-adj-bulk`, `data-wb-adj-join`, `data-wb-adjbulk`,
		`id="pxe-adm-search"`, `<th>计划</th>`,
		// ③ 计划：移除选中 / 清空计划 / 预检所选 / 开始装机（仅服务端备料）
		`data-wb-unplan`, `data-wb-unplan-all`, `id="pxe-plan-preflight"`,
		`开始装机（仅服务端备料）`, `<th>预检</th>`,
		// ④ 启动：默认方式 / 全部改手动 / 三动作 / 标记手动 / 新列
		`id="pxe-boot-mode"`, `id="pxe-boot-all-manual"`, `data-wb-bootop-kind="boot-item"`,
		`data-wb-bootop-kind="on"`, `data-wb-bootop-kind="cycle"`,
		`id="pxe-boot-mark-manual"`, `<th>BMC</th>`, `<th>启动项</th>`, `<th>上电</th>`, `<th>响应状态</th>`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("一键装机页缺少控件锚点 %q", want)
		}
	}

	// 行级控件（修改 / 方案下拉 / 勾选列）只在有数据时才出现在 HTML 里，
	// 这里改为断言脚本确实绑定了这些选择器，避免空库环境下断言失效。
	js := req(t, e.router, http.MethodGet, "/static/pxe_admission.js", testHost, nil, nil, "").Body.String()
	for _, want := range []string{
		"data-wb-adj-edit", "data-wb-adjplan", "data-wb-adjpick", "data-wb-planpick",
		"data-wb-bootpick", "data-wb-bulk-preview", "/pxe/admission/paste", "/pxe/admission/power",
	} {
		if !strings.Contains(js, want) {
			t.Fatalf("pxe_admission.js 缺少绑定 %q", want)
		}
	}
}

// 本页仍然不含服务开关：阶段 5 的口径在阶段 6 不得回退。
func TestStage6_ConsoleStillHasNoServiceSwitches(t *testing.T) {
	e := newTestEnv(t)
	body := req(t, e.router, http.MethodGet, "/pxe", testHost, nil, nil, "").Body.String()
	for _, bad := range []string{`/pxe/service/enable`, `/pxe/service/disable`, `/pxe/service/optin`} {
		if strings.Contains(body, bad) {
			t.Fatalf("一键装机页不得出现服务开关端点 %s", bad)
		}
	}
}

// 新增端点在路由表里齐全（粘贴预览/提交、移出计划、分步启动、标记手动）。
func TestStage6_NewPxeRoutesRegistered(t *testing.T) {
	e := newTestEnv(t)
	for _, path := range []string{
		"/pxe/admission/preview", "/pxe/admission/paste", "/pxe/admission/unplan",
		"/pxe/admission/power", "/pxe/admission/mark-manual",
	} {
		if !routeRegistered(t, e, path) {
			t.Fatalf("路由未注册：%s", path)
		}
	}
}

func routeRegistered(t *testing.T, e *testEnv, path string) bool {
	t.Helper()
	for _, r := range engineOf(t, e).Routes() {
		if r.Path == path {
			return true
		}
	}
	return false
}

// planStubPXE 让 ② 有多台准入、但只有部分进了装机计划，用来验证 ④ 的入选口径。
type planStubPXE struct {
	stubPXE
	targets []pxe.BootTarget
}

func (p planStubPXE) ListBootTargets() []pxe.BootTarget { return p.targets }
func (p planStubPXE) AdmissionLocked(mac string) bool {
	for _, t := range p.targets {
		if macHexOf(t.MAC) == macHexOf(mac) {
			return t.Consumed
		}
	}
	return false
}

// ④ 只列已加入计划（plan_id>0）的机器：所以 ③ 移除选中 / 清空计划后，④ 的对应行也会消失。
func TestStage6_BootSectionOnlyShowsPlanned(t *testing.T) {
	e := newTestEnv(t)
	e.app.SetPXE(planStubPXE{targets: []pxe.BootTarget{
		{MAC: "000c2985df35", IP: "192.168.17.101", Hostname: "node1", PlanID: 5},
		{MAC: "000c297e9bc8", IP: "192.168.17.102", Hostname: "node2", PlanID: 0},
	}})
	body := req(t, e.router, http.MethodGet, "/pxe", testHost, nil, nil, "").Body.String()
	sec := sectionBetween(body, "④ 启动目标机", "⑤ 任务与进度")
	if !strings.Contains(sec, "000c2985df35") {
		t.Fatal("④ 应列出已加入计划的机器")
	}
	if strings.Contains(sec, "000c297e9bc8") {
		t.Fatal("④ 不应列出未加入计划（plan_id=0）的机器")
	}
	// ③ 同样只列已加入计划的机器：所以「移除选中 / 清空计划」是按行消失，不是变成「未选方案」。
	plan := sectionBetween(body, "③ 装机计划", "④ 启动目标机")
	if strings.Contains(plan, "000c297e9bc8") {
		t.Fatal("③ 不应列出未加入计划（plan_id=0）的机器")
	}
	if !strings.Contains(plan, "000c2985df35") {
		t.Fatal("③ 应列出已加入计划的机器")
	}
}

// ④「刷新真实状态」：只读端点必须存在，且返回读回/读不回计数。
func TestStage6_ProbeEndpoint(t *testing.T) {
	e := newTestEnv(t)
	e.app.SetPXE(planStubPXE{targets: []pxe.BootTarget{
		{MAC: "000c2985df35", IP: "192.168.17.101", AssetID: 1, PlanID: 5},
	}})
	w := req(t, e.router, http.MethodPost, "/pxe/admission/probe", testHost,
		csrfHeader(e), formBody(makeV("mac", "000c2985df35")), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK {
		t.Fatalf("probe 应 200，得到 %d", w.Code)
	}
	var body struct {
		OK    bool `json:"ok"`
		Read  int  `json:"read"`
		Unrd  int  `json:"unread"`
		Items []struct {
			Mac    string `json:"mac"`
			Power  string `json:"power"`
			Boot   string `json:"boot"`
			Detail string `json:"detail"`
		} `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || !body.OK {
		t.Fatalf("probe 应回 ok: %v body=%s", err, w.Body.String())
	}
	// 该台无 BMC 凭据（测试环境 svc 为空/无资产）→ 只能如实「未读取」，不得谎报真实值。
	for _, it := range body.Items {
		if it.Power == "开(On)" {
			t.Fatalf("无凭据的资产不得回真实电源状态: %+v", it)
		}
	}
}

func sectionBetween(s, start, end string) string {
	i := strings.Index(s, start)
	if i < 0 {
		return ""
	}
	j := strings.Index(s[i:], end)
	if j < 0 {
		return s[i:]
	}
	return s[i : i+j]
}
