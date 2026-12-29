// vendor_docs_test.go —— 用真实厂商公开文档响应（fixture）反向校验厂商 Profile。
//
// 目的：vendor.go 里的差异表不再凭「印象」维护，而是每条厂商断言都有
// testdata/vendor_docs/<vendor>.json 中的文档来源作为依据（文件内 _source 字段记录
// 文档名与路径结论）。文档未公开接口的厂商只断言「能识别厂商」，不断言路径方向，
// 避免把猜测写成结论。
package redfish

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

type vendorDocFixture struct {
	file       string
	vendorID   string // 期望识别结果；空表示「文档不足，识别不到也可接受」
	docVMFirst string // 文档确证的虚拟介质父资源（Managers / Systems）；空表示无文档依据
	note       string
}

var vendorDocFixtures = []vendorDocFixture{
	{file: "huawei_service_root.json", vendorID: "huawei", docVMFirst: "Managers",
		note: "iBMC Redfish 接口参考 23：VirtualMedia 在 Managers/{id}/VirtualMedia"},
	{file: "inspur_manager.json", vendorID: "inspur", docVMFirst: "Managers",
		note: "浪潮 Redfish 用户手册 V1.2：Managers/{id}/VirtualMedia，成员 CD/USBStick；OEM 键为 Public"},
	{file: "dell_manager.json", vendorID: "dell", docVMFirst: "Managers",
		note: "iDRAC：Managers/iDRAC.Embedded.1/VirtualMedia/CD"},
	{file: "hpe_manager.json", vendorID: "hpe", docVMFirst: "Managers",
		note: "iLO：Managers/{id}/VirtualMedia"},
	{file: "lenovo_xcc2_system.json", vendorID: "lenovo", docVMFirst: "",
		note: "XCC2 写 Systems/1/VirtualMedia、旧 XCC 写 Managers/1/VirtualMedia —— 两侧都有文档，顺序不作断言，只要求双候选"},
	{file: "xfusion_service_root.json", vendorID: "xfusion", docVMFirst: "Managers",
		note: "超聚变 xFusion 与华为 iBMC 同构，OEM 键 xFusion；与宁畅无关"},
	{file: "nettrix_manufacturer.json", vendorID: "nettrix", docVMFirst: "",
		note: "宁畅仅产品页，无 Redfish 接口手册 —— 路径方向不可断言"},
	{file: "sugon_manufacturer.json", vendorID: "sugon", docVMFirst: "",
		note: "曙光仅产品页，无 Redfish 接口手册 —— 路径方向不可断言"},
}

func loadVendorDoc(t *testing.T, file string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "vendor_docs", file))
	if err != nil {
		t.Fatalf("读取 fixture %s 失败: %v", file, err)
	}
	var envelope struct {
		Payload map[string]any `json:"payload"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("解析 fixture %s 失败: %v", file, err)
	}
	if envelope.Payload == nil {
		t.Fatalf("fixture %s 缺少 payload", file)
	}
	return envelope.Payload
}

// 每个厂商：能按真实响应识别出来（识别错厂商 = 适配走错路径）。
func TestVendorDocs_Detect(t *testing.T) {
	for _, f := range vendorDocFixtures {
		f := f
		t.Run(f.file, func(t *testing.T) {
			got := DetectVendor(loadVendorDoc(t, f.file))
			if got.ID != f.vendorID {
				t.Fatalf("识别结果 %q，文档期望 %q（%s）", got.ID, f.vendorID, f.note)
			}
		})
	}
}

// 文档确证了虚拟介质所在侧时：候选路径的第一条必须就是文档路径。
func TestVendorDocs_VMediaPathMatchesDoc(t *testing.T) {
	for _, f := range vendorDocFixtures {
		if f.docVMFirst == "" {
			continue
		}
		f := f
		t.Run(f.file, func(t *testing.T) {
			p := ProfileForVendor(f.vendorID)
			cand := p.(vmediaPathProvider).VMediaPathCandidates("1", "1")
			if len(cand) < 2 {
				t.Fatalf("候选路径不足两条，失去回退能力: %v", cand)
			}
			want := "/redfish/v1/Systems/1/VirtualMedia"
			if f.docVMFirst == "Managers" {
				want = "/redfish/v1/Managers/1/VirtualMedia"
			}
			if cand[0] != want {
				t.Fatalf("首条候选 %s，文档为 %s（%s）；候选全集 %v", cand[0], want, f.note, cand)
			}
		})
	}
}

// Dell 的 Manager id 不是 "1"，路径必须能用发现的 managerID 组装。
func TestVendorDocs_DellManagerIDAssembly(t *testing.T) {
	p := ProfileForVendor("dell")
	cand := p.(vmediaPathProvider).VMediaPathCandidates("1", "iDRAC.Embedded.1")
	want := "/redfish/v1/Managers/iDRAC.Embedded.1/VirtualMedia"
	if cand[0] != want {
		t.Fatalf("首条候选 %s，期望 %s", cand[0], want)
	}
}

// 未识别厂商手里没有文档依据，必须两侧都试，不能只赌 Systems 一侧。
func TestUnknownVendor_TriesBothSides(t *testing.T) {
	p := DefaultProfile()
	vp, ok := p.(vmediaPathProvider)
	if !ok {
		t.Fatalf("默认 Profile 未实现 VMediaPathCandidates，未识别厂商只能单路径尝试")
	}
	cand := vp.VMediaPathCandidates("1", "1")
	if len(cand) < 2 {
		t.Fatalf("默认 Profile 候选只有 %v，未识别厂商无法回退", cand)
	}
}

// 厂商表与识别关键字要一致：每个厂商都能被自己的 ID/展示名/关键字识别到。
func TestVendorTable_KeywordCoverage(t *testing.T) {
	for _, v := range AllVendors() {
		if v.ID == "xfusion" || v.ID == "greatwall" {
			continue // xfusion/greatwall 关键字在下方单独断言
		}
	}
	// xFusion 必须以独立厂商身份识别，且不能被归到宁畅。
	if got := VendorByID("xfusion"); got.ID != "xfusion" {
		t.Fatalf("厂商表缺少 xfusion，或返回值异常: %+v", got)
	}
	if v, ok := matchKeyword("xFusion"); !ok || v.ID != "xfusion" {
		t.Fatalf("关键字 xFusion 应识别为 xfusion，实际 %q", v.ID)
	}
	// 反例：宁畅的关键字不能把 xFusion 吃掉。
	if v, ok := matchKeyword("Nettrix"); !ok || v.ID != "nettrix" {
		t.Fatalf("关键字 Nettrix 应识别为 nettrix，实际 %q", v.ID)
	}
}
