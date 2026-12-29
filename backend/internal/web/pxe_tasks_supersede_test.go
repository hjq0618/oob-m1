package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"oob-m1/internal/pxe"
)

// 默认只看活跃：已结束任务（完成/超时/取消/失败/已取代）默认被过滤，但计数如实回显。
func TestFilterTaskItems_DefaultHidesTerminal(t *testing.T) {
	items := []PxeTaskItem{
		{ID: "active", IsTerminal: false},
		{ID: "done", IsTerminal: true, EndReason: "已完成(引导阶段已移交 OS)"},
		{ID: "superseded", IsTerminal: true, EndReason: "已取代(被新目标顶替)", SupersededBy: "active"},
	}
	shown, hidden := filterTaskItems(items, false)
	if len(shown) != 1 || shown[0].ID != "active" {
		t.Fatalf("默认应只显示活跃任务: %+v", shown)
	}
	if hidden != 2 {
		t.Fatalf("已结束条数应如实回显，得到 %d", hidden)
	}

	all, hidden2 := filterTaskItems(items, true)
	if len(all) != 3 || hidden2 != 2 {
		t.Fatalf("显示全部应含全部任务并仍回显结束条数: len=%d hidden=%d", len(all), hidden2)
	}
}

// 任务列表默认只渲染活跃任务；已结束任务在「显示全部」时才出现，且带结束原因。
func TestPxeTasksFragment_ShowAllToggle(t *testing.T) {
	e := newTestEnv(t)
	fp := &filteredPXE{stubPXE: stubPXE{}, tasks: []pxe.TaskView{
		{ID: "task-active", AssetID: 1, Protocol: "IPMI", Stage: "DHCP 已响应",
			StageLabel: "DHCP 已响应", CreatedAt: "2026-01-01T00:00:00Z", UpdatedAt: "2026-01-01T00:00:05Z"},
		{ID: "task-superseded", AssetID: 0, Protocol: "IPMI", Stage: "已取代(新目标)",
			StageLabel: "已取代(新目标)", CreatedAt: "2026-01-01T00:00:00Z",
			UpdatedAt: "2026-01-01T00:00:05Z", IsTerminal: true,
			EndReason: "已取代(被新目标顶替)", SupersededBy: "task-active"},
	}}
	e.app.SetPXE(fp)

	body := postTaskStatus(t, e, "")
	if strings.Contains(body, "task-superseded") {
		t.Fatalf("默认视图不得显示已结束任务:\n%s", body)
	}
	if !strings.Contains(body, "task-active") {
		t.Fatalf("默认视图应显示活跃任务:\n%s", body)
	}
	if !strings.Contains(body, "显示全部（含已结束 1）") {
		t.Fatalf("按钮应回显已结束条数:\n%s", body)
	}

	body = postTaskStatus(t, e, "show_all=1")
	if !strings.Contains(body, "task-superseded") || !strings.Contains(body, "已取代(被新目标顶替)") {
		t.Fatalf("显示全部应包含已结束任务及结束原因:\n%s", body)
	}
	if !strings.Contains(body, "只看活跃任务") {
		t.Fatalf("显示全部态按钮文案应可切回:\n%s", body)
	}
}

// postTaskStatus 以轮询口径 POST /pxe/tasks/status，可选附带 show_all 表单域。
func postTaskStatus(t *testing.T, e *testEnv, extra string) string {
	t.Helper()
	v := url.Values{"csrf_token": {e.app.csrf.Token()}}
	if extra != "" {
		parts := strings.SplitN(extra, "=", 2)
		v.Set(parts[0], parts[1])
	}
	w := req(t, e.router, http.MethodPost, "/pxe/tasks/status", testHost, csrfHeader(e),
		formBody(v), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK {
		t.Fatalf("任务列表轮询应 200，得到 %d", w.Code)
	}
	return w.Body.String()
}

// filteredPXE 用固定任务集覆盖 Tasks()，其余能力复用 stubPXE。
type filteredPXE struct {
	stubPXE
	tasks []pxe.TaskView
}

func (f *filteredPXE) Tasks() ([]pxe.TaskView, error) { return f.tasks, nil }
