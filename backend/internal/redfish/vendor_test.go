package redfish

import (
	"strings"
	"testing"
)

// ---- 厂商识别：九家（含五家国内）----

func TestDetectVendorByOemKey(t *testing.T) {
	cases := []struct {
		key  string
		want string
	}{
		{"Dell", "dell"},
		{"Hpe", "hpe"},
		{"Lenovo", "lenovo"},
		{"Supermicro", "supermicro"},
		{"Huawei", "huawei"},
		{"Inspur", "inspur"},
		{"Nettrix", "nettrix"},
		{"Sugon", "sugon"},
		{"GreatWall", "greatwall"},
	}
	for _, c := range cases {
		got := DetectVendor(map[string]any{"Oem": map[string]any{c.key: map[string]any{}}})
		if got.ID != c.want {
			t.Fatalf("Oem 键 %q 识别为 %q，期望 %q", c.key, got.ID, c.want)
		}
	}
}

func TestDetectVendorByModelKeyword(t *testing.T) {
	cases := []struct {
		model string
		want  string
	}{
		{"PowerEdge R750 (iDRAC9)", "dell"},
		{"ProLiant DL380 Gen10", "hpe"},
		{"ThinkSystem SR650", "lenovo"},
		{"Huawei 2288H V5 iBMC", "huawei"},
		{"浪潮 NF5280M6", "inspur"},
		{"宁畅 X640 G40", "nettrix"},
		{"曙光 I620-G30", "sugon"},
		{"长城擎天 DF720", "greatwall"},
		{"Supermicro X11DPi-N", "supermicro"},
	}
	for _, c := range cases {
		got := DetectVendor(map[string]any{"Model": c.model})
		if got.ID != c.want {
			t.Fatalf("Model %q 识别为 %q，期望 %q", c.model, got.ID, c.want)
		}
	}
}

func TestDetectVendorUnknown(t *testing.T) {
	if v := DetectVendor(map[string]any{"Model": "Generic Server"}); v.ID != "" {
		t.Fatalf("未知厂商应返回空，得到 %q", v.ID)
	}
	if v := DetectVendor(nil); v.ID != "" {
		t.Fatalf("nil 应返回空，得到 %q", v.ID)
	}
}

// ---- 厂商 Profile：虚拟介质候选顺序 ----

func TestVMediaPathCandidatesOrder(t *testing.T) {
	sys := "System.Embedded.1"
	mgr := "1"
	managersPath := "/redfish/v1/Managers/1/VirtualMedia"
	systemsPath := "/redfish/v1/Systems/System.Embedded.1/VirtualMedia"

	cases := []struct {
		vendor string
		first  string
	}{
		{"hpe", managersPath},
		{"lenovo", managersPath},
		{"huawei", managersPath},
		{"inspur", managersPath},
		{"xfusion", managersPath},
		{"dell", managersPath},
		{"supermicro", systemsPath},
		{"nettrix", systemsPath},
		{"sugon", systemsPath},
		{"greatwall", systemsPath},
	}
	for _, c := range cases {
		p := ProfileForVendor(c.vendor)
		prov, ok := p.(vmediaPathProvider)
		if !ok {
			t.Fatalf("%s Profile 未实现候选路径扩展", c.vendor)
		}
		paths := prov.VMediaPathCandidates(sys, mgr)
		if len(paths) != 2 || paths[0] != c.first {
			t.Fatalf("%s 候选路径 = %v，期望首项 %s", c.vendor, paths, c.first)
		}
	}
}

func TestProfileForVendorUnknownFallsBackToDefault(t *testing.T) {
	p := ProfileForVendor("")
	if p.ServiceRoot() != "/redfish/v1" {
		t.Fatalf("未知厂商应回落 DMTF ServiceRoot，得到 %s", p.ServiceRoot())
	}
	if p.VirtualMedia("1") != "/redfish/v1/Systems/1/VirtualMedia" {
		t.Fatalf("DMTF 虚拟介质路径不符合标准：%s", p.VirtualMedia("1"))
	}
}

func TestAllVendorsContainsDomestic(t *testing.T) {
	need := map[string]bool{"huawei": false, "inspur": false, "nettrix": false, "sugon": false, "greatwall": false}
	for _, v := range AllVendors() {
		if _, ok := need[v.ID]; ok {
			need[v.ID] = true
		}
		if v.Display == "" {
			t.Fatalf("厂商 %s 缺少展示名", v.ID)
		}
	}
	for id, ok := range need {
		if !ok {
			t.Fatalf("厂商表缺少国内厂商 %s", id)
		}
	}
}

// ---- 日志路径：厂商表当前统一 Log1，但必须仍是合法 DMTF 路径 ----

func TestVendorLogServicePath(t *testing.T) {
	p := ProfileForVendor("huawei")
	if got := p.LogService("1"); !strings.HasPrefix(got, "/redfish/v1/Systems/1/LogServices/") {
		t.Fatalf("日志路径异常：%s", got)
	}
}
