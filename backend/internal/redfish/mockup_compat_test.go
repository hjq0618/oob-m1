package redfish

// mockup_compat_test.go —— 用 DMTF 官方 Redfish-Mockup-Server 的公开样本做「离线对拍」。
//
// 背景：现场没有真实 BMC，带外 Redfish 结论不能靠自造 JSON 自证。这里把 DMTF
// 公开 mockup（public-rackmount1）当成一台「第三方实现」的 BMC，用 httptest 提供
// 静态资源树，再让产品自己的 realClient 去读，逐项记录「产品解析结果 vs 样本原值」。
//
// 运行：
//   $env:REDFISH_MOCKUP_DIR = 'D:\test\redfish-mockup\Redfish-Mockup-Server-main\public-rackmount1'
//   go test ./internal/redfish -run TestDMTFMockupCompat -v
// 未设置 REDFISH_MOCKUP_DIR 时直接 Skip，不影响常规全量测试。
//
// 注意：结论只到「样本对拍」，不代表任何厂商兼容性已验证。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// mockupDir 返回样本根目录；未配置则空串。
func mockupDir() string {
	return strings.TrimSpace(os.Getenv("REDFISH_MOCKUP_DIR"))
}

// mockupServer 把样本目录映射成 /redfish/v1/... 的只读 HTTP 服务。
// 目录里每个虚拟路径对应 <dir>/<path>/index.json；POST 动作统一 204。
func mockupServer(t *testing.T, root string) *httptest.Server {
	t.Helper()
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		rel := strings.TrimPrefix(r.URL.Path, "/redfish/v1")
		rel = strings.Trim(rel, "/")
		fp := filepath.Join(root, filepath.FromSlash(rel), "index.json")
		b, err := os.ReadFile(fp)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(b)
	})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

// TestDMTFMockupCompat 对 DMTF 公开 mockup 逐项对拍，结果写 JSON 供报告引用。
func TestDMTFMockupCompat(t *testing.T) {
	root := mockupDir()
	if root == "" {
		t.Skip("REDFISH_MOCKUP_DIR 未设置，跳过 DMTF mockup 对拍")
	}
	if _, err := os.Stat(filepath.Join(root, "index.json")); err != nil {
		t.Fatalf("样本目录不正确（缺 index.json）：%v", err)
	}
	srv := mockupServer(t, root)
	c := newRealClient(srv.URL, "Basic dGVzdDp0ZXN0", 5*time.Second, 0, nil)

	rep := map[string]any{}

	// 1) 服务根发现
	disc, err := c.Discover()
	if err != nil {
		t.Fatalf("Discover 失败：%v", err)
	}
	if disc.RedfishVersion == "" {
		t.Errorf("ServiceRoot 未解析出 RedfishVersion")
	}
	if len(disc.Systems) == 0 || len(disc.Chassis) == 0 {
		t.Fatalf("Discover 未展开 Systems/Chassis：%+v", disc)
	}
	c.systemID = disc.Systems[0].ID
	c.chassisID = disc.Chassis[0].ID
	if len(disc.Managers) > 0 {
		c.managerID = disc.Managers[0].ID
	}
	rep["discover"] = map[string]any{
		"redfish_version": disc.RedfishVersion,
		"systems":         ids(disc.Systems),
		"chassis":         ids(disc.Chassis),
		"managers":        ids(disc.Managers),
		"vendor":          disc.Vendor,
	}

	// 2) 电源动作 + 状态回读
	pr, err := c.Power("on")
	rep["power"] = map[string]any{"err": errStr(err), "state": pr.Status,
		"power_state": pr.CurrentPowerState, "detail": pr.Detail}
	if err != nil {
		t.Errorf("Power(on) 失败：%v", err)
	}
	if pr.CurrentPowerState == "" {
		t.Errorf("Power 回读 CurrentPowerState 为空")
	}

	// 3) 温度
	th, err := c.Thermal()
	rep["thermal"] = map[string]any{"err": errStr(err), "status": th.Status,
		"power_state": th.PowerState, "health": th.Health,
		"readings": th.Temperatures, "count": len(th.Temperatures)}
	if err != nil {
		t.Errorf("Thermal 失败：%v", err)
	}
	if len(th.Temperatures) == 0 {
		t.Errorf("Thermal 解析出 0 条温度")
	}

	// 4) 资产清单
	inv, err := c.Inventory()
	rep["inventory"] = map[string]any{"err": errStr(err), "status": inv.Status,
		"count": len(inv.Items), "items": inv.Items}
	if err != nil {
		t.Errorf("Inventory 失败：%v", err)
	}
	if len(inv.Items) == 0 {
		t.Errorf("Inventory 解析出 0 条")
	}

	// 5) 日志
	lg, err := c.Logs()
	rep["logs"] = map[string]any{"err": errStr(err), "status": lg.Status,
		"count": len(lg.Entries), "entries": lg.Entries}
	if err != nil {
		t.Errorf("Logs 失败：%v", err)
	}

	// 6) 固件清单
	fw, err := c.FirmwareInventory()
	rep["firmware"] = map[string]any{"err": errStr(err), "status": fw.Status,
		"count": len(fw.Inventory), "entries": fw.Inventory}
	if err != nil {
		t.Errorf("FirmwareInventory 失败：%v", err)
	}
	for _, e := range fw.Inventory {
		if e.Version == "" || e.Name == "" {
			t.Errorf("固件条目未展开成员详情：%+v", e)
		}
	}

	// 7) 虚拟介质列表（样本是纯引用集合，必须逐成员展开）
	vm, err := c.VMediaList()
	rep["vmedia"] = map[string]any{"err": errStr(err), "status": vm.Status,
		"count": len(vm.Media), "media": vm.Media}
	if err != nil {
		t.Errorf("VMediaList 失败：%v", err)
	}
	if len(vm.Media) != 2 {
		t.Errorf("VMediaList 期望 2 个成员（CD1/Floppy1），实际 %d", len(vm.Media))
	}

	// 8) 挂载 / 弹出动作
	vi, errI := c.VMediaInsert("CD1", "https://192.168.17.1/images/uos.iso")
	rep["vmedia_insert"] = map[string]any{"err": errStr(errI), "status": vi.Status}
	if errI != nil {
		t.Errorf("VMediaInsert 失败：%v", errI)
	}
	ve, errE := c.VMediaEject("CD1")
	rep["vmedia_eject"] = map[string]any{"err": errStr(errE), "status": ve.Status}
	if errE != nil {
		t.Errorf("VMediaEject 失败：%v", errE)
	}
	// 非法协议必须前置拦截，一个请求都不发。
	if _, err := c.VMediaInsert("CD1", "file:///etc/passwd"); err == nil {
		t.Errorf("非 http(s) 的 imageURI 未被拦截")
	}

	// 9) 引导设备一次性设置（Redfish 侧已有）
	errB := c.SetBootTargetOnce("Hdd", c.profile.System(c.systemIDOr()))
	rep["boot_once_hdd"] = map[string]any{"err": errStr(errB)}
	if errB != nil {
		t.Errorf("SetBootTargetOnce(Hdd) 失败：%v", errB)
	}

	if out := strings.TrimSpace(os.Getenv("REDFISH_MOCKUP_REPORT")); out != "" {
		b, _ := json.MarshalIndent(rep, "", "  ")
		if err := os.WriteFile(out, b, 0o644); err != nil {
			t.Logf("写报告失败：%v", err)
		} else {
			t.Logf("对拍结果已写入 %s", out)
		}
	}
}

func ids(rs []ResourceRef) []string {
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.ID)
	}
	return out
}

func errStr(err error) string {
	if err == nil {
		return ""
	}
	return AsCode(err)
}
