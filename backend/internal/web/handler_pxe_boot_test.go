package web

// handler_pxe_boot_test.go —— 阶段 3 ④ 启动目标机。
//
// 关注点：
//   - 没备料（无任务）就下发必须被拒，且不调 BMC；
//   - 无 BMC 的机器只记「手动」，不调用 SetBootPxeOnce；
//   - 有 BMC 凭据时真的下发（是否「已响应」取决于 SetBoot 与电源两步都成功）。

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"oob-m1/internal/pxe"
)

// bootPXE 记录 SetBootPxeOnce 调用次数与 MAC 锁定态。
type bootPXE struct {
	stubPXE
	targets   []pxe.BootTarget
	locked    bool
	bootCalls int
}

func (b *bootPXE) ListBootTargets() []pxe.BootTarget { return b.targets }
func (b *bootPXE) AdmissionLocked(mac string) bool   { return b.locked }
func (b *bootPXE) SetBootPxeOnce(assetID int64, protocol string) (pxe.BootResult, error) {
	b.bootCalls++
	return pxe.BootResult{Status: "ok", TaskID: "t-1"}, nil
}

func bootPost(t *testing.T, e *testEnv, v url.Values) map[string]interface{} {
	t.Helper()
	w := req(t, e.router, http.MethodPost, "/pxe/admission/boot", testHost,
		csrfHeader(e), formBody(v), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK {
		t.Fatalf("boot 应 200，得到 %d", w.Code)
	}
	var body map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应应为 JSON: %v body=%s", err, w.Body.String())
	}
	return body
}

func TestPxe_BootTargets_RequiresPrepared(t *testing.T) {
	e := newTestEnv(t)
	st := &bootPXE{locked: false, targets: []pxe.BootTarget{{
		MAC: "00:0c:29:85:df:35", IP: "192.168.17.98", PlanID: 5,
	}}}
	e.app.SetPXE(st)

	body := bootPost(t, e, url.Values{"mac": {"000c2985df35"}})
	if body["responded"] != float64(0) || st.bootCalls != 0 {
		t.Fatalf("未备料不得下发: %+v bootCalls=%d", body, st.bootCalls)
	}
	fails, _ := body["failures"].([]interface{})
	if len(fails) != 1 || !strings.Contains(body["text"].(string), "被拒") {
		t.Fatalf("应有一条被拒记录: %+v", body)
	}
}

func TestPxe_BootTargets_NoBMCIsManual(t *testing.T) {
	e := newTestEnv(t)
	st := &bootPXE{locked: true, targets: []pxe.BootTarget{{
		MAC: "00:0c:29:85:df:35", IP: "192.168.17.98", AssetID: 0, PlanID: 5,
	}}}
	e.app.SetPXE(st)

	body := bootPost(t, e, url.Values{"mac": {"000c2985df35"}})
	if body["manual"] != float64(1) {
		t.Fatalf("无 BMC 应记「手动」: %+v", body)
	}
	if st.bootCalls != 0 {
		t.Fatal("无 BMC 时不得调用 SetBootPxeOnce")
	}
	// 状态要回写到 ④ 的视图里。
	e.app.SetPXE(st)
	w := req(t, e.router, http.MethodGet, "/pxe", testHost, nil, nil, "")
	if !strings.Contains(w.Body.String(), "手动") || !strings.Contains(w.Body.String(), `id="pxe-boot"`) {
		t.Fatal("④ 区应渲染出「手动」响应状态")
	}
}

func TestPxe_BootTargets_WithCredentialCallsBMC(t *testing.T) {
	e := newTestEnv(t)
	createAsset(t, e, "node-bmc", "192.168.17.60", "secret")
	st := &bootPXE{locked: true, targets: []pxe.BootTarget{{
		MAC: "00:0c:29:85:df:35", IP: "192.168.17.98", AssetID: 1, PlanID: 5,
	}}}
	e.app.SetPXE(st)

	body := bootPost(t, e, url.Values{"mac": {"000c2985df35"}})
	if st.bootCalls != 1 {
		t.Fatalf("有凭据时必须真下发，bootCalls=%d", st.bootCalls)
	}
	// 测试环境的 ipmi 适配器返回成功：启动项写入 + 电源两步都成，记「已响应」。
	if body["responded"] != float64(1) || body["unresponded"] != float64(0) {
		t.Fatalf("两步都成功应记已响应: %+v", body)
	}
	// 响应状态要回写到 ④ 的视图里，页面能读到。
	w := req(t, e.router, http.MethodGet, "/pxe", testHost, nil, nil, "")
	if !strings.Contains(w.Body.String(), "已响应") {
		t.Fatal("④ 区应渲染出「已响应」")
	}
}
