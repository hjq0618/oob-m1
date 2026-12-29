// vendor.go —— 厂商识别与厂商 Profile（含国内外主流 BMC）。
//
// 设计：DMTF 标准路径覆盖大多数场景，但各厂商在虚拟介质位置、日志路径、
// OEM 字段上存在差异。这里把差异收敛成「厂商静态表 + 有序候选路径」：
// 客户端按候选顺序探测，命中即用；未识别厂商回落到 DMTF 标准，不阻断任何操作。
//
// 边界：本表基于各厂商公开 Redfish 文档与常见机型整理，属「仿真认证级」；
// 未在真机验证，不得对外宣称某厂商已适配。
package redfish

import (
	"strings"
)

// Vendor —— 一家 BMC 厂商的适配描述。
type Vendor struct {
	ID      string // 内部标识：dell / hpe / lenovo / supermicro / huawei / inspur / nettrix / sugon / greatwall
	Display string // 展示名
	// VMediaFirst 虚拟介质优先父资源：Managers 或 Systems。
	// 两个路径都会尝试，这里只决定优先级（部分国产 BMC 只实现了其中一侧）。
	VMediaFirst string
	// LogService 优先日志服务名；空则用 DMTF 的 Log1。
	LogService string
}

var vendorTable = []Vendor{
	// Dell iDRAC 的虚拟介质在 Managers 侧（/redfish/v1/Managers/iDRAC.Embedded.1/VirtualMedia/CD），
	// 依据 iDRAC 故障排查文档与 iDRAC Terraform 资源的导入路径。
	{ID: "dell", Display: "Dell iDRAC", VMediaFirst: "Managers", LogService: "Log1"},
	{ID: "hpe", Display: "HPE iLO", VMediaFirst: "Managers", LogService: "Log1"},
	{ID: "lenovo", Display: "Lenovo XCC", VMediaFirst: "Managers", LogService: "Log1"},
	{ID: "supermicro", Display: "Supermicro", VMediaFirst: "Systems", LogService: "Log1"},
	{ID: "huawei", Display: "华为 iBMC", VMediaFirst: "Managers", LogService: "Log1"},
	{ID: "inspur", Display: "浪潮", VMediaFirst: "Managers", LogService: "Log1"},
	{ID: "xfusion", Display: "超聚变", VMediaFirst: "Managers", LogService: "Log1"},
	{ID: "nettrix", Display: "宁畅", VMediaFirst: "Systems", LogService: "Log1"},
	{ID: "sugon", Display: "曙光", VMediaFirst: "Systems", LogService: "Log1"},
	{ID: "greatwall", Display: "长城", VMediaFirst: "Systems", LogService: "Log1"},
}

// 识别关键字：先看 ServiceRoot/System 的 Oem 键，再看 Model / Name / Manufacturer。
// 注：浪潮的 OEM 键是 Public 而非 Inspur，靠 Oem 键识别不到，必须靠 Manufacturer/Model 文本；
// 超聚变（xFusion）是独立厂商，只与其同构（Managers 侧、Oem.xFusion），不得并入宁畅。
var vendorKeywords = []struct {
	id   string
	keys []string
}{
	{"dell", []string{"dell", "idrac"}},
	{"hpe", []string{"hpe", "hp", "ilo", "proliant"}},
	{"lenovo", []string{"lenovo", "xcc", "thinksystem"}},
	{"supermicro", []string{"supermicro", "smc"}},
	{"huawei", []string{"huawei", "ibmc", "hisilicon"}},
	{"inspur", []string{"inspur", "浪潮"}},
	{"xfusion", []string{"xfusion", "超聚变"}},
	{"nettrix", []string{"nettrix", "宁畅"}},
	{"sugon", []string{"sugon", "曙光", "dawning"}},
	{"greatwall", []string{"greatwall", "长城"}},
}

// DetectVendor 从 Redfish 响应（ServiceRoot / ComputerSystem / Chassis / Manager）
// 推断厂商。识别不到返回 ID 为空，调用方用 DMTF 标准 Profile。
func DetectVendor(m map[string]any) Vendor {
	if m == nil {
		return Vendor{}
	}
	// 1) Oem 对象的键名（如 {"Dell": {...}} / {"Hpe": {...}} / {"Huawei": {...}}）
	if oem := asMap(m["Oem"]); oem != nil {
		for k := range oem {
			if v, ok := matchKeyword(k); ok {
				return v
			}
		}
	}
	// 2) 文本字段
	for _, key := range []string{"Model", "Manufacturer", "Name", "Vendor", "OemVendor"} {
		if v, ok := matchKeyword(strField(m, key)); ok {
			return v
		}
	}
	// 3) Oem 里的 OEM 私有字段值（部分厂商把型号写在 Oem 下）
	if oem := asMap(m["Oem"]); oem != nil {
		for _, val := range oem {
			if v, ok := matchKeyword(scalarString(val)); ok {
				return v
			}
		}
	}
	return Vendor{}
}

func matchKeyword(s string) (Vendor, bool) {
	if s == "" {
		return Vendor{}, false
	}
	low := strings.ToLower(s)
	for _, kw := range vendorKeywords {
		for _, k := range kw.keys {
			if strings.Contains(low, strings.ToLower(k)) {
				return VendorByID(kw.id), true
			}
		}
	}
	return Vendor{}, false
}

// VendorByID 按内部标识取厂商描述；未知返回空 Vendor。
func VendorByID(id string) Vendor {
	for _, v := range vendorTable {
		if v.ID == id {
			return v
		}
	}
	return Vendor{}
}

// AllVendors 返回厂商表副本，供单测与后续 UI 选择（只读语义）。
func AllVendors() []Vendor {
	out := make([]Vendor, len(vendorTable))
	copy(out, vendorTable)
	return out
}

// ProfileForVendor 返回带厂商差异的 Profile；id 为空或未知返回 DMTF 标准 Profile。
func ProfileForVendor(id string) Profile {
	v := VendorByID(id)
	if v.ID == "" {
		return DefaultProfile()
	}
	return vendorProfile{defaultProfile: defaultProfile{}, vendor: v}
}

// vmediaPathProvider 是 Profile 的可选扩展：给出虚拟介质候选路径（按优先级）。
// 不让主接口背这个能力，避免所有实现被迫扩签名。
type vmediaPathProvider interface {
	VMediaPathCandidates(systemID, managerID string) []string
}

// vendorProfile 在 DMTF 行为之上只改虚拟介质路径与日志服务名，其余复用 defaultProfile。
type vendorProfile struct {
	defaultProfile
	vendor Vendor
}

var _ Profile = vendorProfile{}
var _ vmediaPathProvider = vendorProfile{}

// vmediaManagerID 组装 Managers 路径时使用的 id；调用方未给则用 "1"（多数国产 BMC 的 Manager id）。
func vmediaManagerID(id string) string {
	if strings.TrimSpace(id) != "" {
		return strings.TrimSpace(id)
	}
	return "1"
}

func (p vendorProfile) VMediaPathCandidates(systemID, managerID string) []string {
	managersPath := serviceRootPath + "/Managers/" + seg(vmediaManagerID(managerID)) + "/VirtualMedia"
	systemsPath := serviceRootPath + "/Systems/" + seg(systemID) + "/VirtualMedia"
	if p.vendor.VMediaFirst == "Managers" {
		return []string{managersPath, systemsPath}
	}
	return []string{systemsPath, managersPath}
}

func (p vendorProfile) VirtualMedia(systemID string) string {
	return p.VMediaPathCandidates(systemID, "")[0]
}

// LogService 覆盖：厂商表当前统一 Log1，保留差异入口（后续按机型补 Log2 等）。
func (p vendorProfile) LogService(systemID string) string {
	name := p.vendor.LogService
	if name == "" {
		name = "Log1"
	}
	return serviceRootPath + "/Systems/" + seg(systemID) + "/LogServices/" + seg(name) + "/Entries"
}
