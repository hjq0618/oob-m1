package web

// handler_pxe_reissue_test.go —— 阶段 3 ⑤ 的「重新下发启动项 + 重启」与 ⑤ 区渲染。
//
// 关注点：
//   - 活跃任务不许重发（同一台机器不能叠两条引导链）；
//   - 终态 + 有方案 + 未锁 → 重新备料、新建任务，再走 ④ 下发（无 BMC 只记「手动」）；
//   - 终态 + 未选方案 → 拒绝且不落产物、不建任务；
//   - 页面 ⑤ 区渲染出「终止任务」与「重新下发启动项 + 重启」两个入口。

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"oob-m1/internal/pxe"
)

// reissuePXE 在 planPXE 之上再加一份任务视图（用于 Tasks()）。
type reissuePXE struct {
	planPXE
	views []pxe.TaskView
}

func (r *reissuePXE) Tasks() ([]pxe.TaskView, error) { return r.views, nil }

func reissuePost(t *testing.T, e *testEnv, v url.Values) map[string]interface{} {
	t.Helper()
	w := req(t, e.router, http.MethodPost, "/pxe/tasks/reissue", testHost,
		csrfHeader(e), formBody(v), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK {
		t.Fatalf("reissue 应 200，得到 %d", w.Code)
	}
	var body map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应应为 JSON: %v body=%s", err, w.Body.String())
	}
	return body
}

func TestPxe_TaskReissue_RefusesActiveTask(t *testing.T) {
	e, _ := newTemplateTestEnv(t)
	st := &reissuePXE{views: []pxe.TaskView{{
		ID: "t-1", ActualMAC: "000c2985df35", IsTerminal: false,
	}}}
	st.targets = []pxe.BootTarget{{
		MAC: "00:0c:29:85:df:35", IP: "192.168.17.98", PlanID: 5,
	}}
	e.app.SetPXE(st)

	body := reissuePost(t, e, url.Values{"task_id": {"t-1"}})
	if body["ok"] != false || !strings.Contains(body["text"].(string), "还在跑") {
		t.Fatalf("活跃任务应被拒: %+v", body)
	}
	if st.tasks != 0 || len(st.prepares) != 0 {
		t.Fatalf("被拒时不得备料/建任务: tasks=%d prepares=%d", st.tasks, len(st.prepares))
	}
}

func TestPxe_TaskReissue_RequiresPlan(t *testing.T) {
	e, _ := newTemplateTestEnv(t)
	st := &reissuePXE{views: []pxe.TaskView{{
		ID: "t-1", ActualMAC: "000c2985df35", IsTerminal: true,
	}}}
	st.targets = []pxe.BootTarget{{MAC: "00:0c:29:85:df:35", IP: "192.168.17.98"}}
	e.app.SetPXE(st)

	body := reissuePost(t, e, url.Values{"task_id": {"t-1"}})
	if body["ok"] != false || !strings.Contains(body["text"].(string), "还没选装机方案") {
		t.Fatalf("未选方案应被拒: %+v", body)
	}
	if st.tasks != 0 {
		t.Fatal("未选方案不得建任务")
	}
}

func TestPxe_TaskReissue_RepreparesAndBoots(t *testing.T) {
	e, repo := newTemplateTestEnv(t)
	planID, err := repo.Create("batch", "批量方案", `{"target_os":"kylin"}`, "")
	if err != nil {
		t.Fatalf("建批量方案失败: %v", err)
	}
	st := &reissuePXE{views: []pxe.TaskView{{
		ID: "t-1", ActualMAC: "000c2985df35", IsTerminal: true,
	}}}
	st.targets = []pxe.BootTarget{{
		MAC: "00:0c:29:85:df:35", IP: "192.168.17.98", PlanID: planID, AssetID: 0,
	}}
	e.app.SetPXE(st)

	body := reissuePost(t, e, url.Values{"task_id": {"t-1"}})
	if st.tasks != 1 {
		t.Fatalf("应重新建一条任务，tasks=%d", st.tasks)
	}
	if len(st.prepares) != 1 {
		t.Fatalf("应重新备料一次，prepares=%d", len(st.prepares))
	}
	// 无 BMC（AssetID=0）必须落「手动」，不得宣称已响应。
	if body["status"] != "手动" || body["ok"] != true {
		t.Fatalf("无 BMC 应记手动: %+v", body)
	}
	if body["task_id"] != "task-000c2985df35" {
		t.Fatalf("应回新任务 ID: %+v", body)
	}
}

func TestPxe_Console_FifthSectionButtons(t *testing.T) {
	e, _ := newTemplateTestEnv(t)
	st := &reissuePXE{views: []pxe.TaskView{
		{ID: "t-1", ActualMAC: "000c2985df35", Stage: "boot_file", StageLabel: "已分发引导文件"},
		{ID: "t-2", ActualMAC: "000c297e9bc8", IsTerminal: true, EndReason: "已取消"},
	}}
	e.app.SetPXE(st)

	// 首屏默认只看活跃任务：⑤ 区应出现「终止任务」，且旧的两个按钮文案彻底消失。
	html := req(t, e.router, http.MethodGet, "/pxe", testHost, nil, nil, "").Body.String()
	for _, want := range []string{"⑤ 任务与进度", "终止任务", "id=\"pxe-tasks\""} {
		if !strings.Contains(html, want) {
			t.Fatalf("⑤ 区缺 %q", want)
		}
	}
	if strings.Contains(html, "取消并释放") || strings.Contains(html, "仅停止跟踪") {
		t.Fatal("旧的两个按钮文案不应再出现")
	}

	// 切到「显示全部」后，已结束任务那行应给出「重新下发启动项 + 重启」入口。
	frag := req(t, e.router, http.MethodPost, "/pxe/tasks", testHost, csrfHeader(e),
		formBody(url.Values{"show_all": {"1"}}), "application/x-www-form-urlencoded").Body.String()
	for _, want := range []string{"重新下发启动项 + 重启", "data-wb-taskreissue"} {
		if !strings.Contains(frag, want) {
			t.Fatalf("已结束任务行缺 %q", want)
		}
	}
}
