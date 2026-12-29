package web

// handler_pxe_plan_win_drivers_test.go —— 第 4/5 项：方案级驱动注入（2026-11-29 三态）。
//
// 关注点：
//   - batch body 的 win_drivers_mode 优先（off / all / custom），老 body 仍按
//     「数组空=全量、非空=自定义」兼容，脏包名丢弃；
//   - 模式与选中列表原样进 PrepareInstall（不归一、不猜）。

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"oob-m1/internal/pxe"
)

func TestBatchWinDrivers_Parse(t *testing.T) {
	refs := map[string]json.RawMessage{
		"win_drivers": json.RawMessage(`["intel-i40e","../evil","INTEL","",".trash","a b","intel-i40e"]`),
	}
	got := batchWinDrivers(refs)
	if got.Mode != "custom" || len(got.Names) != 1 || got.Names[0] != "intel-i40e" {
		// ../evil、INTEL、空串、.trash、"a b" 全部被丢；重复值去重。
		t.Fatalf("解析结果不符：%+v", got)
	}
	if got := batchWinDrivers(map[string]json.RawMessage{}); got.Mode != "all" || len(got.Names) != 0 {
		t.Fatalf("字段缺失应视为全量，实得 %+v", got)
	}
	if got := batchWinDrivers(map[string]json.RawMessage{"win_drivers": json.RawMessage(`[]`)}); got.Mode != "all" {
		t.Fatalf("老 body 空数组应视为全量，实得 %+v", got)
	}
	if got := batchWinDrivers(map[string]json.RawMessage{"win_drivers": json.RawMessage(`"notarray"`)}); got.Mode != "all" {
		t.Fatalf("非数组应忽略并回退全量，实得 %+v", got)
	}

	// 三态：显式 off 无论带不带列表都不注入；custom 空列表 = 明确一个都不带。
	if got := batchWinDrivers(map[string]json.RawMessage{
		"win_drivers_mode": json.RawMessage(`"off"`),
		"win_drivers":      json.RawMessage(`["intel-i40e"]`),
	}); got.Mode != "off" {
		t.Fatalf("off 应优先于列表，实得 %+v", got)
	}
	if got := batchWinDrivers(map[string]json.RawMessage{
		"win_drivers_mode": json.RawMessage(`"all"`),
	}); got.Mode != "all" {
		t.Fatalf("all 解析错：%+v", got)
	}
	if got := batchWinDrivers(map[string]json.RawMessage{
		"win_drivers_mode": json.RawMessage(`"custom"`),
		"win_drivers":      json.RawMessage(`[]`),
	}); got.Mode != "custom" || len(got.Names) != 0 {
		t.Fatalf("custom 空列表应保留 custom，实得 %+v", got)
	}
	if got := batchWinDrivers(map[string]json.RawMessage{
		"win_drivers_mode": json.RawMessage(`"CUSTOM"`),
		"win_drivers":      json.RawMessage(`["intel-i40e"]`),
	}); got.Mode != "custom" || len(got.Names) != 1 {
		t.Fatalf("大小写应归一，实得 %+v", got)
	}
}

func TestPxe_PlanPrepare_PassesWinDrivers(t *testing.T) {
	e, repo := newTemplateTestEnv(t)
	planID, err := repo.Create("batch", "Windows 方案",
		`{"target_os":"windows","win_drivers_mode":"custom","win_drivers":["intel-i40e","bogus/../x"]}`, "")
	if err != nil {
		t.Fatal(err)
	}
	st := &planPXE{targets: []pxe.BootTarget{{
		MAC: "00:0c:29:12:17:88", IP: "192.168.17.228", Hostname: "win-a", PlanID: planID,
	}}}
	e.app.SetPXE(st)

	w := req(t, e.router, http.MethodPost, "/pxe/admission/prepare", testHost,
		csrfHeader(e), formBody(url.Values{"mac": {"000c29121788"}}),
		"application/x-www-form-urlencoded")
	var body struct {
		OK       bool `json:"ok"`
		Prepared int  `json:"prepared"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || !body.OK {
		t.Fatalf("应备料成功: %v body=%s", err, w.Body.String())
	}
	if len(st.prepares) != 1 {
		t.Fatalf("应备料 1 次，实得 %d", len(st.prepares))
	}
	in := st.prepares[0]
	if len(in.WinDrivers) != 1 || in.WinDrivers[0] != "intel-i40e" {
		t.Fatalf("勾选应只透传合法包名，实得 %v", in.WinDrivers)
	}
	if in.WinDriversMode != "custom" {
		t.Fatalf("模式应透传 custom，实得 %q", in.WinDriversMode)
	}
}

func TestPxe_PlanPrepare_DriverModeOff(t *testing.T) {
	e, repo := newTemplateTestEnv(t)
	planID, err := repo.Create("batch", "Linux 方案误开驱动",
		`{"target_os":"kylin","win_drivers_mode":"off","win_drivers":["intel-i40e"]}`, "")
	if err != nil {
		t.Fatal(err)
	}
	st := &planPXE{targets: []pxe.BootTarget{{
		MAC: "00:0c:29:12:17:88", IP: "192.168.17.228", Hostname: "lk-a", PlanID: planID,
	}}}
	e.app.SetPXE(st)
	req(t, e.router, http.MethodPost, "/pxe/admission/prepare", testHost,
		csrfHeader(e), formBody(url.Values{"mac": {"000c29121788"}}),
		"application/x-www-form-urlencoded")
	if len(st.prepares) != 1 {
		t.Fatalf("应备料 1 次，实得 %d", len(st.prepares))
	}
	in := st.prepares[0]
	if in.WinDriversMode != "off" || len(in.WinDrivers) != 0 {
		t.Fatalf("off 应清空选中列表，实得 mode=%q names=%v", in.WinDriversMode, in.WinDrivers)
	}
}

func TestPxeConfigPage_ShowsDriverPickBlock(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodGet, "/pxe-config", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("/pxe-config 应 200，得到 %d", w.Code)
	}
	b := w.Body.String()
	for _, want := range []string{
		"data-wb-driver-block",
		"data-wb-driver-enable",
		"data-wb-driver-mode-pick",
		"data-wb-driver-pick-open",
		"data-wb-driver-catalog",
		"Windows 驱动注入",
	} {
		if !strings.Contains(b, want) {
			t.Fatalf("方案表单缺驱动注入块 %q", want)
		}
	}
	if strings.Contains(b, "data-wb-driver-toggle") {
		t.Fatal("旧的单一「全部注入」开关应已被主开关 + radio 取代")
	}
}
