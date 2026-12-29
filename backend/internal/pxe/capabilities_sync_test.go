package pxe

// capabilities_sync_test.go —— 台账 → 能力表 的同步门禁。
//
// 忘记同步时 go test 直接失败，构建脚本先跑测试再 build，因此构建会被挡住；
// 不依赖任何人的记忆。

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 台账在仓库根：backend/internal/pxe → ../../../docs/capability-ledger.csv
func ledgerCSVPath() string {
	return filepath.Join("..", "..", "..", "docs", "capability-ledger.csv")
}

func TestCapabilityLedgerInSync(t *testing.T) {
	path := ledgerCSVPath()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("找不到台账 %s：能力表必须由台账生成，不得只改代码", path)
	}
	got, err := BuildCapabilityLedger(path)
	if err != nil {
		t.Fatalf("按台账重算失败: %v", err)
	}
	if !bytes.Equal(got, capabilityLedgerJSON) {
		t.Fatalf("内嵌能力表与台账不一致：请运行\n  go run ./cmd/gencap -ledger ../docs/capability-ledger.csv -out internal/pxe/capabilities_ledger.json")
	}
}

// 台账里记为 V 的格，运行期必须真的不告警（防止“台账写 V、产品仍 U”重现）。
func TestVerifiedCellsHaveNoDebtWarning(t *testing.T) {
	ledger, err := loadCapabilityLedger()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range ledger.Rows {
		if r.State != string(CapVerified) {
			continue
		}
		cfg := profileConfig{PartitionMode: r.Mode, Firmware: r.Firmware}
		if r.Family == FamilyWindows {
			cfg = profileConfig{TargetOS: "windows", WinPartitionMode: r.Mode, Firmware: r.Firmware}
		}
		plans, err := BuildPartitionPlans(cfg, r.Family)
		if err != nil {
			t.Fatalf("%s/%s/%s/%s 应为 V 放行，实得错误 %v", r.Family, r.Generation, r.Mode, r.Firmware, err)
		}
		for _, p := range plans {
			if p.Firmware != Firmware(r.Firmware) {
				continue
			}
			for _, w := range p.Warnings {
				if strings.Contains(w, "尚未完成整机验收") || strings.Contains(w, "证据失效") {
					t.Fatalf("%s/%s/%s/%s 台账已 V 却仍告警: %s", r.Family, r.Generation, r.Mode, r.Firmware, w)
				}
			}
		}
	}
}

// 证据按代际失效：介质换代后同一格必须降 U 并给出专属告警。
func TestCapabilityExpiresOnGenerationChange(t *testing.T) {
	// Debian 12 的证据，喂一份 trixie（debian13）介质：应降 U。
	c := profileConfig{PartitionMode: PartitionCustomPlain, RepoSuite: "trixie", Firmware: string(FirmwareBIOS)}
	plans, err := BuildPartitionPlans(c, FamilyDebianPreseed)
	if err != nil {
		t.Fatalf("换代后应放行并降 U，得到硬拒 %v", err)
	}
	for _, p := range plans {
		if p.Firmware != FirmwareBIOS {
			continue
		}
		found := false
		for _, w := range p.Warnings {
			if strings.Contains(w, "证据失效") && strings.Contains(w, "debian13") {
				found = true
			}
		}
		if !found {
			t.Fatalf("换代后必须告警证据失效，实得 %v", p.Warnings)
		}
	}
	// 同代际不告警。
	plans, err = BuildPartitionPlans(profileConfig{PartitionMode: PartitionCustomPlain, RepoSuite: "bookworm", Firmware: string(FirmwareBIOS)}, FamilyDebianPreseed)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range plans {
		for _, w := range p.Warnings {
			if strings.Contains(w, "证据失效") || strings.Contains(w, "尚未完成整机验收") {
				t.Fatalf("同代际不应告警: %s", w)
			}
		}
	}
}
