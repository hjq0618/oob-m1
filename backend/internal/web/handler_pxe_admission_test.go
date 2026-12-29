package web

// handler_pxe_admission_test.go —— 阶段 3 ② 准入清单端点契约。
//
// 关注点：
//   - GET /ui/pxe/admission 已下线（应 404）：② 区改由服务端直出首屏，页面不再消费该 JSON；
//   - 新增 / 修改成功返回 row + 固定 Toast 文案；MAC 缺失按 T-85 走 200+Toast；
//   - 删除是高危动作：首次只回确认对话框（#dialog-slot），confirm=1 才执行；
//   - 选方案只接受 plan_id>0。

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestPxe_AdmissionListRoute_Removed(t *testing.T) {
	// 只读 JSON 通道随 UI 收敛下线：② 区改由服务端直出首屏 + 写后整页刷新，
	// 页面不再消费该端点，故路由删除（必须 404，不得残留半死接口）。
	e := newTestEnv(t)
	e.app.SetPXE(stubPXE{})

	w := req(t, e.router, http.MethodGet, "/ui/pxe/admission", testHost, nil, nil, "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("GET /ui/pxe/admission 已下线，应 404，得到 %d", w.Code)
	}
}

func TestPxe_AdmissionUpsert_ReturnsRow(t *testing.T) {
	e := newTestEnv(t)
	e.app.SetPXE(stubPXE{})

	w := req(t, e.router, http.MethodPost, "/pxe/admission/upsert", testHost,
		csrfHeader(e), formBody(url.Values{
			"mac": {"00:0c:29:85:df:35"}, "hostname": {"node-a"},
		}), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK {
		t.Fatalf("upsert 应 200，得到 %d", w.Code)
	}
	var body struct {
		OK  bool         `json:"ok"`
		Row AdmissionRow `json:"row"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应应为 JSON: %v（body=%s）", err, w.Body.String())
	}
	if !body.OK || body.Row.MACHex != "000c2985df35" {
		t.Fatalf("upsert 返回不符: %+v", body)
	}
}

// 缺 MAC 不是 4xx：按 D-05 铁律返回 200 + 固定文案 Toast。
func TestPxe_AdmissionUpsert_MissingMACIsToast(t *testing.T) {
	e := newTestEnv(t)
	e.app.SetPXE(stubPXE{})

	w := req(t, e.router, http.MethodPost, "/pxe/admission/upsert", testHost,
		csrfHeader(e), formBody(url.Values{"hostname": {"x"}}),
		"application/x-www-form-urlencoded")
	if w.Code != http.StatusOK {
		t.Fatalf("缺 MAC 应 200 + Toast，得到 %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), Text("T-85")) {
		t.Fatal("缺 MAC 应下发 T-85 固定文案")
	}
}

func TestPxe_AdmissionDelete_ConfirmThenRun(t *testing.T) {
	e := newTestEnv(t)
	e.app.SetPXE(stubPXE{})

	// 不带 confirm=1：服务端兜底拒绝（页面侧有自己的确认面板）。
	w := req(t, e.router, http.MethodPost, "/pxe/admission/delete", testHost,
		csrfHeader(e), formBody(url.Values{"mac": {"000c2985df35"}}),
		"application/x-www-form-urlencoded")
	if w.Code != http.StatusOK {
		t.Fatalf("未确认删除应 200 + Toast，得到 %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), Text("T-85")) {
		t.Fatal("未确认删除必须被拒（T-85 固定文案）")
	}

	// 第二次：带 confirm=1 才真正执行。
	w = req(t, e.router, http.MethodPost, "/pxe/admission/delete", testHost,
		csrfHeader(e), formBody(url.Values{"mac": {"000c2985df35"}, "confirm": {"1"}}),
		"application/x-www-form-urlencoded")
	if w.Code != http.StatusOK {
		t.Fatalf("确认删除应 200，得到 %d", w.Code)
	}
	var body struct {
		OK bool `json:"ok"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || !body.OK {
		t.Fatalf("确认删除应返回 ok=true: %v body=%s", err, w.Body.String())
	}
}

func TestPxe_AdmissionPlan_RequiresPositivePlanID(t *testing.T) {
	e := newTestEnv(t)
	e.app.SetPXE(stubPXE{})

	w := req(t, e.router, http.MethodPost, "/pxe/admission/plan", testHost,
		csrfHeader(e), formBody(url.Values{"mac": {"000c2985df35"}, "plan_id": {"0"}}),
		"application/x-www-form-urlencoded")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), Text("T-85")) {
		t.Fatalf("plan_id=0 应 200 + T-85，得到 %d body=%s", w.Code, w.Body.String())
	}

	w = req(t, e.router, http.MethodPost, "/pxe/admission/plan", testHost,
		csrfHeader(e), formBody(url.Values{"mac": {"000c2985df35"}, "plan_id": {"5"}}),
		"application/x-www-form-urlencoded")
	var body struct {
		OK     bool `json:"ok"`
		Joined int  `json:"joined"`
		Locked int  `json:"locked"`
		Missed int  `json:"missing"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || !body.OK || body.Joined != 1 {
		t.Fatalf("合法 plan_id 应记录到该台（joined=1）: %v body=%s", err, w.Body.String())
	}
}
