package web

// handler_pxe_oneclick_test.go —— 一键装机 / 总闸 / 确认成功出口 OOB 关闭回归。
// 口径：所有 POST 带 CSRF（头通道）；业务失败 200 + Toast；确认片段无成功 Toast、
// 无 OOB 清空；成功出口 = 结果片段 + OOB 清空 + HX-Trigger showToast(success)。

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"oob-m1/internal/pipeline"
)

// assertOOBDialogCleared 断言「确认后成功出口」携带 OOB 清空片段与成功 Toast。
func assertOOBDialogCleared(t *testing.T, w *httptest.ResponseRecorder, okCode string) {
	t.Helper()
	body := w.Body.String()
	if !contains(body, `id="dialog-slot"`) || !contains(body, `hx-swap-oob="true"`) {
		t.Fatalf("成功出口必须 OOB 清空 #dialog-slot（关闭确认弹框），实际: %q", body)
	}
	if !contains(w.Header().Get("HX-Trigger"), asciiJSONEscape(Text(okCode))) {
		t.Fatalf("成功出口必须 Toast(%s)，得到 %q", okCode, w.Header().Get("HX-Trigger"))
	}
}

// TestPxe_Delete_SuccessOOBClosesDialog：删除确认后成功出口追加 OOB 清空片段。
func TestPxe_Delete_SuccessOOBClosesDialog(t *testing.T) {
	e := newTestEnv(t)
	createAsset(t, e, "A", "192.0.2.10", "pw") // id=1
	w := req(t, e.router, http.MethodPost, "/assets/1/delete", testHost, csrfHeader(e),
		formBody(makeV("csrf_token", e.app.csrf.Token())), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK {
		t.Fatalf("删除应 200，得到 %d", w.Code)
	}
	if !contains(w.Body.String(), dialogSlotClearHTML()) {
		t.Fatal("删除成功响应必须 OOB 清空 #dialog-slot（关闭确认弹框）")
	}
}

// TestPxe_BatchCreate_SuccessOOBClosesDialog：批量创建高危动作二次确认 → 成功 OOB 清空。
func TestPxe_BatchCreate_SuccessOOBClosesDialog(t *testing.T) {
	e := newTestEnv(t)
	// 未确认：确认片段，绝不带成功 Toast。
	w := postBatch(t, e, "/batch", url.Values{"action": {"power-off"}, "asset_ids": {"1,2"}})
	if w.Code != http.StatusOK || !contains(w.Body.String(), `id="dialog-slot"`) {
		t.Fatalf("高危批量动作无 confirm 必须 200 + #dialog-slot 确认片段，得到 %d", w.Code)
	}
	if contains(w.Header().Get("HX-Trigger"), asciiJSONEscape(Text("OK-M5-01"))) {
		t.Fatal("未确认的批量创建绝不能返回成功 Toast(OK-M5-01)")
	}
	// 确认后成功：结果片段 + OOB 清空 + 成功 Toast。
	w = postBatch(t, e, "/batch", url.Values{"action": {"power-off"}, "asset_ids": {"1,2"}, "confirm": {"1"}})
	if w.Code != http.StatusOK {
		t.Fatalf("确认后批量创建应 200，得到 %d", w.Code)
	}
	assertOOBDialogCleared(t, w, "OK-M5-01")
}

// TestPxe_BatchCancel_SuccessOOBClosesDialog：批量取消成功出口 OOB 清空。
// 用阻塞 runner 让任务保持「运行中」，确保 CancelJob 走成功分支。
func TestPxe_BatchCancel_SuccessOOBClosesDialog(t *testing.T) {
	e := newTestEnv(t)
	runner := newCountingRunner(nil)
	gate := make(chan struct{})
	defer close(gate)
	runner.blockAt(1, 1, gate)
	runner.blockAt(2, 1, gate)
	e.pipe.SetRunner(runner)
	w := postBatch(t, e, "/batch", url.Values{
		"action": {"power-off"}, "asset_ids": {"1,2"}, "confirm": {"1"},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("前置建单应 200，得到 %d", w.Code)
	}
	jobID := e.pipe.ListJobs()[0].ID
	w = postBatch(t, e, "/batch/"+jobID+"/cancel", url.Values{})
	if w.Code != http.StatusOK {
		t.Fatalf("取消应 200，得到 %d", w.Code)
	}
	assertOOBDialogCleared(t, w, "OK-M5-02")
}

// TestPxe_BatchRetrySkip_SuccessOOBClosesDialog：retry / skip 确认后成功出口 OOB 清空。
func TestPxe_BatchRetrySkip_SuccessOOBClosesDialog(t *testing.T) {
	for _, op := range []string{"retry", "skip"} {
		t.Run(op, func(t *testing.T) {
			e := newTestEnv(t)
			runner := newCountingRunner(map[int64]int{2: 99}) // 资产 2 恒定失败
			e.pipe.SetRunner(runner)
			w := postBatch(t, e, "/batch", url.Values{
				"action": {"power-off"}, "asset_ids": {"1,2,3"}, "confirm": {"1"},
			})
			if w.Code != http.StatusOK {
				t.Fatalf("前置建单应 200，得到 %d", w.Code)
			}
			jobID := e.pipe.ListJobs()[0].ID
			waitItemStage(t, e.pipe, jobID, 2, pipeline.ItemFailed)
			waitJobStatus(t, e.pipe, jobID, pipeline.StatusCompleted)
			okCode := "OK-M5-06"
			if op == "skip" {
				okCode = "OK-M5-07"
			}
			path := "/batch/" + jobID + "/" + op
			// 未确认：确认片段，无成功 Toast。
			w = postBatch(t, e, path, url.Values{})
			if w.Code != http.StatusOK || !contains(w.Body.String(), `id="dialog-slot"`) {
				t.Fatalf("%s 无 confirm 必须 200 + #dialog-slot 确认片段，得到 %d", op, w.Code)
			}
			if contains(w.Header().Get("HX-Trigger"), asciiJSONEscape(Text(okCode))) {
				t.Fatalf("未确认的 %s 绝不能返回成功 Toast(%s)", op, okCode)
			}
			// 确认后成功：结果片段 + OOB 清空 + 成功 Toast。
			w = postBatch(t, e, path, url.Values{"confirm": {"1"}})
			if w.Code != http.StatusOK {
				t.Fatalf("%s confirm=1 应 200，得到 %d", op, w.Code)
			}
			assertOOBDialogCleared(t, w, okCode)
		})
	}
}

// TestPxe_OptIn_ConfirmGate：总闸二次确认双闸 + 开/关成功文案 + OOB 关闭。
func TestPxe_OptIn_ConfirmGate(t *testing.T) {
	e := newTestEnv(t)
	const ct = "application/x-www-form-urlencoded"
	// 不带 confirm → 确认片段，HX-Trigger 不含 OK-PXE-12/13。
	w := req(t, e.router, http.MethodPost, "/pxe/service/optin", testHost, csrfHeader(e),
		formBody(makeV("csrf_token", e.app.csrf.Token(), "on", "1")), ct)
	if w.Code != http.StatusOK || !contains(w.Body.String(), `id="dialog-slot"`) {
		t.Fatalf("总闸无 confirm 必须 200 + #dialog-slot 确认片段，得到 %d", w.Code)
	}
	if w.Header().Get("HX-Retarget") != "#dialog-slot" || w.Header().Get("HX-Reswap") != "outerHTML" {
		t.Fatal("确认片段必须 HX-Retarget: #dialog-slot + HX-Reswap: outerHTML")
	}
	trig := w.Header().Get("HX-Trigger")
	if contains(trig, asciiJSONEscape(Text("OK-PXE-12"))) || contains(trig, asciiJSONEscape(Text("OK-PXE-13"))) {
		t.Fatal("未确认的请求绝不能返回成功 Toast(OK-PXE-12/13)")
	}
	// 确认开启 → OK-PXE-12 + OOB 清空。
	w = req(t, e.router, http.MethodPost, "/pxe/service/optin", testHost, csrfHeader(e),
		formBody(makeV("csrf_token", e.app.csrf.Token(), "on", "1", "confirm", "1")), ct)
	if w.Code != http.StatusOK {
		t.Fatalf("确认开启应 200，得到 %d", w.Code)
	}
	if !contains(w.Header().Get("HX-Trigger"), asciiJSONEscape(Text("OK-PXE-12"))) {
		t.Fatal("开启总闸成功必须 Toast(OK-PXE-12)")
	}
	if !contains(w.Body.String(), dialogSlotClearHTML()) {
		t.Fatal("开启总闸成功必须 OOB 清空 #dialog-slot")
	}
	// 确认关闭 → OK-PXE-13。
	w = req(t, e.router, http.MethodPost, "/pxe/service/optin", testHost, csrfHeader(e),
		formBody(makeV("csrf_token", e.app.csrf.Token(), "on", "0", "confirm", "1")), ct)
	if w.Code != http.StatusOK || !contains(w.Header().Get("HX-Trigger"), asciiJSONEscape(Text("OK-PXE-13"))) {
		t.Fatal("关闭总闸成功必须 200 + Toast(OK-PXE-13)")
	}
}
