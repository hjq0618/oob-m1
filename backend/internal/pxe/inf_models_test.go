package pxe

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"
)

// testINFIntel 复刻真实 i40eb68.inf 的骨架：两个装饰段 + 一个空的基段。
const testINFIntel = `; test inf
[Version]
Signature   = "$Windows NT$"
Class       = Net
Provider    = %Intel%
CatalogFile = i40eb68.cat
DriverVer   = 09/12/2022,1.16.202.6

[Manufacturer]
%Intel% = Intel, NTamd64.10.0, NTamd64.10.0.1

[Intel]

[Intel.NTamd64.10.0]
%Desc1% = F37CF, PCI\VEN_8086&DEV_37D0&SUBSYS_00018086
%Desc2% = F37D1, PCI\VEN_8086&DEV_37D1
%Desc3% = F37D0, PCI\VEN_8086&DEV_37D2, PCI\VEN_8086&DEV_37D3

[Intel.NTamd64.10.0.1]
%Desc4% = F37D0, PCI\VEN_8086&DEV_37D0
`

const testINFGeneric = `[Version]
Signature = "$Windows NT$"
Class = System

[Manufacturer]
%V% = Vendor, NTamd64

[Vendor.NTamd64]
%D% = Inst, PCI\VEN_8086&DEV_A123
`

const testINFx86Only = `[Version]
Signature = "$Windows NT$"

[Manufacturer]
%V% = Vendor, NTx86.10.0

[Vendor.NTx86.10.0]
%D% = Inst, PCI\VEN_8086&DEV_BEEF
`

// testINFWin8Seg 复刻 vmxnet3.inf 的形态：只声明 NTamd64.6.2（Windows 8 / 2012 代）。
// Windows 的段选择规则会把它用在更高版本（10.0.x）上，产品判定必须跟着一致。
const testINFWin8Seg = `[Version]
Signature = "$Windows NT$"
Class = Net
Provider = %MSFT%
DriverVer = 01/01/2009, 1.8.17.0

[Manufacturer]
%MSFT% = vmxnet3, NTamd64.6.2

[vmxnet3.NTamd64.6.2]
%vmxnet3.DeviceDesc% = vmxnet3.ndis630.x64.ndi, PCI\VEN_15AD&DEV_07B0
`

const testINFRange = `[Version]
Signature = "$Windows NT$"

[Manufacturer]
%V% = Vendor, NTamd64.6.1...NTamd64.10.0

[Vendor.NTamd64.6.1...NTamd64.10.0]
%D% = Inst, PCI\VEN_8086&DEV_1234
`

const testINFNoMfr = `[Version]
Signature = "$Windows NT$"

[Vendor.NTamd64.10.0]
%D% = Inst, PCI\VEN_8086&DEV_5678
`

const testINFWorkstationOnly = `[Version]
Signature = "$Windows NT$"

[Manufacturer]
%V% = Vendor, NTamd64.10.0.1

[Vendor.NTamd64.10.0.1]
%D% = Inst, PCI\VEN_8086&DEV_9999
`

func ptrBool(v bool) *bool { return &v }

func TestParseINF_IntelLike(t *testing.T) {
	info := ParseINF([]byte(testINFIntel))
	if !info.SignatureOK {
		t.Fatal("Signature 未识别为 $Windows NT$")
	}
	if info.Class != "Net" || info.CatalogFile != "i40eb68.cat" {
		t.Fatalf("Version 段字段解析错误：class=%q cat=%q", info.Class, info.CatalogFile)
	}
	if info.HardwareIDCount != 5 { // 3 行 Models，其中一行带两个硬件 ID
		t.Fatalf("硬件 ID 计数 = %d，期望 5", info.HardwareIDCount)
	}
	if len(info.ModelSections) != 3 {
		t.Fatalf("段数 = %d，期望 3（Intel 空段 + 两个装饰段）", len(info.ModelSections))
	}
	// 空基段不应贡献任何模型
	for _, s := range info.ModelSections {
		if s.Name == "Intel" && len(s.Models) != 0 {
			t.Fatalf("空基段 [Intel] 不该有模型，实得 %d", len(s.Models))
		}
	}
	for _, s := range info.ModelSections {
		if s.Name == "Intel.NTamd64.10.0" {
			if !s.Decoration.HasVersion || s.Decoration.Major != 10 || s.Decoration.Minor != 0 {
				t.Fatalf("装饰解析错误：%+v", s.Decoration)
			}
			if s.Decoration.Build != 0 {
				t.Fatalf("NTamd64.10.0 不该带 build，实得 %d", s.Decoration.Build)
			}
		}
		if s.Name == "Intel.NTamd64.10.0.1" {
			if s.Decoration.ProductType != 1 {
				t.Fatalf("NTamd64.10.0.1 第 3 位应判为产品类型 1（工作站），实得 %d", s.Decoration.ProductType)
			}
		}
	}
	// 多硬件 ID 行必须全部展开
	for _, s := range info.ModelSections {
		for _, m := range s.Models {
			if m.Description == "%Desc3%" && len(m.HardwareIDs) != 2 {
				t.Fatalf("%%Desc3%% 应有两个硬件 ID，实得 %d", len(m.HardwareIDs))
			}
		}
	}
}

func TestEvalINFApplicability_Table(t *testing.T) {
	cases := []struct {
		name     string
		inf      string
		target   INFTarget
		wantTier string
		wantSec  string
	}{
		{
			name:     "Server2019 命中 10.0 段 → 精确",
			inf:      testINFIntel,
			target:   INFTarget{Arch: "amd64", Build: 17763, Server: ptrBool(true)},
			wantTier: INFTierPrecise,
			wantSec:  "Intel.NTamd64.10.0",
		},
		{
			name:     "只有 NTamd64 泛段 → 泛段",
			inf:      testINFGeneric,
			target:   INFTarget{Arch: "amd64", Build: 17763},
			wantTier: INFTierBroad,
			wantSec:  "Vendor.NTamd64",
		},
		{
			name:     "2008R2 对 10.0 段 → 不适用",
			inf:      testINFIntel,
			target:   INFTarget{Arch: "amd64", Build: 7601},
			wantTier: INFTierNotApplicable,
		},
		{
			// 2026-12-04 B4：Windows 段选择规则取「不高于目标的最高段」，
			// vmxnet3.inf 只有 6.2 段，在 Server 2019（10.0.17763）上可用。
			name:     "6.2 段对 Server 2019 → 向下兼容，判适用",
			inf:      testINFWin8Seg,
			target:   INFTarget{Arch: "amd64", Build: 17763, Server: ptrBool(true)},
			wantTier: INFTierPrecise,
			wantSec:  "vmxnet3.NTamd64.6.2",
		},
		{
			name:     "仅 x86 段对 amd64 → 不适用",
			inf:      testINFx86Only,
			target:   INFTarget{Arch: "amd64", Build: 17763},
			wantTier: INFTierNotApplicable,
		},
		{
			name:     "build 未检出 → 未判定",
			inf:      testINFIntel,
			target:   INFTarget{Arch: "amd64", Build: 0},
			wantTier: INFTierUndetermined,
		},
		{
			name:     "缺 [Manufacturer] 走启发式 → 仍能精确",
			inf:      testINFNoMfr,
			target:   INFTarget{Arch: "amd64", Build: 20348},
			wantTier: INFTierPrecise,
			wantSec:  "Vendor.NTamd64.10.0",
		},
		{
			name:     "范围段 6.1...10.0 命中 2012R2",
			inf:      testINFRange,
			target:   INFTarget{Arch: "amd64", Build: 9600},
			wantTier: INFTierPrecise,
		},
		{
			name:     "仅工作站段的驱动对 Server → 不适用",
			inf:      testINFWorkstationOnly,
			target:   INFTarget{Arch: "amd64", Build: 17763, Server: ptrBool(true)},
			wantTier: INFTierNotApplicable,
		},
		{
			name:     "仅工作站段的驱动对客户端版 → 精确",
			inf:      testINFWorkstationOnly,
			target:   INFTarget{Arch: "amd64", Build: 17763, Server: ptrBool(false)},
			wantTier: INFTierPrecise,
		},
		{
			name:     "产品类型未知时不拿它卡人 → 精确",
			inf:      testINFWorkstationOnly,
			target:   INFTarget{Arch: "amd64", Build: 17763},
			wantTier: INFTierPrecise,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			info := ParseINF([]byte(tc.inf))
			app := EvalINFApplicability(info, tc.target)
			if app.Tier != tc.wantTier {
				t.Fatalf("tier = %q，期望 %q（detail=%q）", app.Tier, tc.wantTier, app.Detail)
			}
			if tc.wantSec != "" && app.Section != tc.wantSec {
				t.Fatalf("section = %q，期望 %q", app.Section, tc.wantSec)
			}
			if app.Detail == "" {
				t.Fatal("Detail 不能为空：页面要拿它解释结论")
			}
		})
	}
}

func TestParseINF_NoSections(t *testing.T) {
	info := ParseINF([]byte("这不是一个 INF\n"))
	app := EvalINFApplicability(info, INFTarget{Arch: "amd64", Build: 17763})
	if app.Tier != INFTierUndetermined {
		t.Fatalf("无段文本应为未判定，实得 %q", app.Tier)
	}
	if len(info.Warnings) == 0 {
		t.Fatal("应给出告警说明 INF 不可解析")
	}
}

func TestParseINF_UTF16BOM(t *testing.T) {
	var b []byte
	b = append(b, 0xFF, 0xFE)
	for _, u := range utf16.Encode([]rune(testINFIntel)) {
		b = append(b, byte(u), byte(u>>8))
	}
	info := ParseINF(b)
	if !info.SignatureOK || info.HardwareIDCount != 5 {
		t.Fatalf("UTF-16LE INF 解析失败：sig=%v ids=%d", info.SignatureOK, info.HardwareIDCount)
	}
}

func TestParseINF_UTF16NoBOM(t *testing.T) {
	// 厂商常见写法：UTF-16LE 但不带 BOM（Intel 的部分 INF 就是这样）。
	var b []byte
	for _, u := range utf16.Encode([]rune(testINFIntel)) {
		b = append(b, byte(u), byte(u>>8))
	}
	info := ParseINF(b)
	if !info.SignatureOK || info.HardwareIDCount != 5 {
		t.Fatalf("无 BOM 的 UTF-16LE INF 解析失败：sig=%v ids=%d", info.SignatureOK, info.HardwareIDCount)
	}
	if len(info.ModelSections) != 3 {
		t.Fatalf("段数 = %d，期望 3", len(info.ModelSections))
	}
}

func TestINFDecoration_LegacyBuild(t *testing.T) {
	d, ok := parseINFDecoration("NTamd64.10.0.17763")
	if !ok || d.Build != 17763 || d.ProductType != 0 {
		t.Fatalf("厂商把 build 写在第 3 位时解析错误：%+v ok=%v", d, ok)
	}
	if arch := winArchOf("9"); arch != "amd64" {
		t.Fatalf("WIM ARCH=9 应归一为 amd64，实得 %q", arch)
	}
	if maj, min := osMajorMinorOfBuild(17763); maj != 10 || min != 0 {
		t.Fatalf("17763 应为 10.0，实得 %d.%d", maj, min)
	}
}

func TestINFApplicability_SectionSummaries(t *testing.T) {
	info := ParseINF([]byte(testINFIntel))
	app := EvalINFApplicability(info, INFTarget{Arch: "amd64", Build: 17763, Server: ptrBool(true)})
	sum := app.SectionSummaries()
	if len(sum) != 2 {
		t.Fatalf("应有 2 条段结论（空基段不计），实得 %d：%v", len(sum), sum)
	}
	joined := strings.Join(sum, "\n")
	if !strings.Contains(joined, "✓ Intel.NTamd64.10.0") {
		t.Fatalf("精确段应标 ✓：%s", joined)
	}
	if !strings.Contains(joined, "✗ Intel.NTamd64.10.0.1") {
		t.Fatalf("工作站段对 Server 应标 ✗：%s", joined)
	}
}

func TestINFApplicability_LegacyProductTypeLenient(t *testing.T) {
	// NTamd64.10.0.1 在“产品类型未知”时应视为可匹配，而不是直接判 ✗。
	info := ParseINF([]byte(testINFWorkstationOnly))
	app := EvalINFApplicability(info, INFTarget{Arch: "amd64", Build: 19045})
	if app.Tier != INFTierPrecise {
		t.Fatalf("产品类型未知应为精确，实得 %q（%s）", app.Tier, app.Detail)
	}
}

// TestParseINF_RealPackageIfProvided 读真实驱动包的 INF（默认 skip，给真机/发布前核对用）。
// 用法：OOB_INF_PROBE=<inf 路径> go test ./internal/pxe -run RealPackage -v
func TestParseINF_RealPackageIfProvided(t *testing.T) {
	probe := strings.TrimSpace(os.Getenv("OOB_INF_PROBE"))
	if probe == "" {
		t.Skip("未设置 OOB_INF_PROBE，跳过真实 INF 核对")
	}
	data, err := os.ReadFile(filepath.Clean(probe))
	if err != nil {
		t.Fatalf("读取 %s 失败：%v", probe, err)
	}
	info := ParseINF(data)
	if !info.SignatureOK {
		t.Fatalf("真实 INF 的 Signature 未被识别")
	}
	app := EvalINFApplicability(info, NewINFTarget(17763, "amd64", "Windows Server 2019 SERVERSTANDARDCORE"))
	if app.Tier != INFTierPrecise {
		t.Fatalf("i40e 包对 Server 2019 应为精确，实得 %q：%s\n%s",
			app.Tier, app.Detail, strings.Join(app.SectionSummaries(), "\n"))
	}
	t.Logf("real inf: class=%s provider=%s ids=%d sections=%d verdict=%s/%s",
		info.Class, info.Provider, info.HardwareIDCount, len(info.ModelSections), app.Tier, app.Section)
}
