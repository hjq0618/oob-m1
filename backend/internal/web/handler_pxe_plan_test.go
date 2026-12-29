package web

// handler_pxe_plan_test.go —— 阶段 3 ③ 装机计划：按台备料。
//
// 关注点：
//   - 未选方案的机器不许备料（只回提示，不落产物）；
//   - 有方案时把准入的 MAC / IP / 主机名喂给 PrepareInstall，并登记任务；
//   - 已锁定的机器跳过，不重复备料。

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"oob-m1/internal/pxe"
)

// planPXE 记录备料输入与建任务次数，lockedMAC 命中的机器视为已锁定。
type planPXE struct {
	stubPXE
	targets   []pxe.BootTarget
	lockedMAC string
	prepares  []pxe.InstallInput
	tasks     int
}

func (p *planPXE) ListBootTargets() []pxe.BootTarget { return p.targets }
func (p *planPXE) AdmissionLocked(mac string) bool   { return mac == p.lockedMAC }
func (p *planPXE) Config() (pxe.PXEConfig, error) {
	cfg := pxe.DefaultConfig()
	cfg.Bind = "192.168.17.1"
	cfg.DHCPMode = "standalone"
	return cfg, nil
}
func (p *planPXE) PrepareInstall(in pxe.InstallInput) (pxe.InstallPlan, error) {
	p.prepares = append(p.prepares, in)
	return pxe.InstallPlan{RepoReady: true}, nil
}
func (p *planPXE) RegisterInstallTaskFor(macHex, ip string, assetID int64, protocol string) string {
	p.tasks++
	return "task-" + macHex
}

func TestPxe_PlanPrepare_RequiresPlan(t *testing.T) {
	e, _ := newTemplateTestEnv(t)
	st := &planPXE{targets: []pxe.BootTarget{{
		MAC: "00:0c:29:85:df:35", IP: "192.168.17.98", Hostname: "node-a",
	}}}
	e.app.SetPXE(st)

	w := req(t, e.router, http.MethodPost, "/pxe/admission/prepare", testHost,
		csrfHeader(e), formBody(url.Values{"mac": {"000c2985df35"}}),
		"application/x-www-form-urlencoded")
	var body struct {
		OK       bool `json:"ok"`
		Prepared int  `json:"prepared"`
		Failures []struct {
			MAC  string `json:"mac"`
			Text string `json:"text"`
		} `json:"failures"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应应为 JSON: %v body=%s", err, w.Body.String())
	}
	if body.OK || body.Prepared != 0 || len(body.Failures) != 1 {
		t.Fatalf("未选方案不允许备料: %+v", body)
	}
	if !strings.Contains(body.Failures[0].Text, "还没选装机方案") {
		t.Fatalf("失败原因应指向「未选方案」: %+v", body.Failures[0])
	}
	if len(st.prepares) != 0 || st.tasks != 0 {
		t.Fatal("未选方案时不得落产物、不得建任务")
	}
}

func TestPxe_PlanPrepare_PreparesFromAdmissionFacts(t *testing.T) {
	e, repo := newTemplateTestEnv(t)
	if _, err := repo.Create("iso", "麒麟ISO", `{"os_key":"kylin","os_version":"10"}`, ""); err != nil {
		t.Fatal(err)
	}
	isoID, err := repo.Create("iso", "麒麟ISO2", `{"os_key":"kylin","iso_sha256":"abcd"}`, "")
	if err != nil {
		t.Fatal(err)
	}
	planID, err := repo.Create("batch", "批量方案", `{"iso_id":"`+pxcItr(isoID)+`","target_os":"kylin"}`, "")
	if err != nil {
		t.Fatal(err)
	}
	st := &planPXE{targets: []pxe.BootTarget{{
		MAC: "00:0c:29:85:df:35", IP: "192.168.17.98", Netmask: "255.255.255.0",
		Gateway: "192.168.17.1", Hostname: "node-a", AssetID: 7, PlanID: planID,
	}}}
	e.app.SetPXE(st)

	w := req(t, e.router, http.MethodPost, "/pxe/admission/prepare", testHost,
		csrfHeader(e), formBody(url.Values{"mac": {"000c2985df35"}}),
		"application/x-www-form-urlencoded")
	var body struct {
		OK       bool `json:"ok"`
		Prepared int  `json:"prepared"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || !body.OK || body.Prepared != 1 {
		t.Fatalf("应备料 1 台: %v body=%s", err, w.Body.String())
	}
	if len(st.prepares) != 1 || st.tasks != 1 {
		t.Fatalf("备料 1 次、建任务 1 次，得到 prepares=%d tasks=%d", len(st.prepares), st.tasks)
	}
	in := st.prepares[0]
	if in.MAC != "00:0c:29:85:df:35" || in.TargetIP != "192.168.17.98" ||
		in.Hostname != "node-a" || in.AssetID != 7 || in.TargetOS != "kylin" {
		t.Fatalf("备料输入必须来自准入事实与方案: %+v", in)
	}
}

func TestPxe_PlanPrepare_SkipsLocked(t *testing.T) {
	e, repo := newTemplateTestEnv(t)
	planID, err := repo.Create("batch", "批量方案", `{"target_os":"kylin"}`, "")
	if err != nil {
		t.Fatal(err)
	}
	st := &planPXE{lockedMAC: "000c2985df36", targets: []pxe.BootTarget{
		{MAC: "00:0c:29:85:df:35", IP: "192.168.17.98", PlanID: planID},
		{MAC: "00:0c:29:85:df:36", IP: "192.168.17.99", PlanID: planID},
	}}
	e.app.SetPXE(st)

	w := req(t, e.router, http.MethodPost, "/pxe/admission/prepare", testHost,
		csrfHeader(e), formBody(url.Values{"mac": {"000c2985df35", "000c2985df36"}}),
		"application/x-www-form-urlencoded")
	var body struct {
		OK       bool `json:"ok"`
		Prepared int  `json:"prepared"`
		Skpped   int  `json:"skipped"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应应为 JSON: %v body=%s", err, w.Body.String())
	}
	if body.Prepared != 1 || st.tasks != 1 {
		t.Fatalf("锁定的那台应跳过: %+v tasks=%d", body, st.tasks)
	}
	if !strings.Contains(w.Body.String(), `"skipped":1`) {
		t.Fatalf("响应应带 skipped=1: %s", w.Body.String())
	}
}

func TestPxeConsole_PlanSectionRendered(t *testing.T) {
	e := newTestEnv(t)
	e.app.SetPXE(stubPXE{})
	w := req(t, e.router, http.MethodGet, "/pxe", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /pxe 应 200，得到 %d", w.Code)
	}
	for _, want := range []string{"③ 装机计划", `id="pxe-plan"`, "data-wb-adjprepare"} {
		if !strings.Contains(w.Body.String(), want) {
			t.Fatalf("装机计划区缺少 %q", want)
		}
	}
}

// itoa 是测试内的小工具，避免为了拼 JSON 再引 strconv。
func pxcItr(n int64) string {
	if n == 0 {
		return "0"
	}
	s := ""
	for n > 0 {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	return s
}
