package asset

import (
	"bytes"
	"encoding/base64"
	"encoding/csv"
	"os"
	"path/filepath"
	"testing"

	"oob-m1/internal/config"
	"oob-m1/internal/cred"
	"oob-m1/internal/store"
)

// bug03TestService 构造一个临时文件态测试服务。
// 独立起名以避免与 csv_test.go 中既有 helper 命名冲突（csv_test.go 当前不可读）。
func bug03TestService(t *testing.T) (*Service, func()) {
	t.Helper()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "oob-bug03.db")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := store.Migrate(db); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = byte(i + 7)
	}
	prev, had := os.LookupEnv(config.EnvMasterKey)
	t.Setenv(config.EnvMasterKey, base64.StdEncoding.EncodeToString(raw))
	mk, err := cred.LoadMasterKey(config.Config{})
	if err != nil {
		t.Fatalf("load master key: %v", err)
	}
	if had {
		t.Setenv(config.EnvMasterKey, prev)
	} else {
		os.Unsetenv(config.EnvMasterKey)
	}
	svc := NewService(db, cred.NewCipher(mk))
	return svc, func() { _ = db.Close(); _ = os.Remove(dbPath) }
}

// TestUnCsvSafe_BoundaryCases 覆盖 BUG-03 的 unCsvSafe 边界（团队裁定清单）：
// 仅单引号自身、真实前导单引号后接普通字符、= + - @ 正向还原、空值、普通值。
func TestUnCsvSafe_BoundaryCases(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", ""},
		{"plain", "host01", "host01"},
		{"equal", "'=1+1", "=1+1"},
		{"plus", "'+SUM(A1)", "+SUM(A1)"},
		{"minus", "'-flag", "-flag"},
		{"at", "'@mention", "@mention"},
		{"tab", "'\tx", "\tx"},
		{"cr", "'\rx", "\rx"},
		{"quote_only", "'", "'"},
		{"quote_then_plain", "'abc", "'abc"},
		{"quote_then_cn", "'正常凭证", "'正常凭证"},
	}
	for _, tc := range cases {
		if got := unCsvSafe(tc.in); got != tc.want {
			t.Fatalf("%s: unCsvSafe(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
}

// TestImportCSV_ExportRoundTripRestoresFormulaValues 验证 BUG-03 根因：
// 导出对 = + - @ 前缀字段加前导单引号防公式注入，再导入必须对称剥离开还原
// 原始值（闭环值保真），不产生失真。
func TestImportCSV_ExportRoundTripRestoresFormulaValues(t *testing.T) {
	svc, cleanup := bug03TestService(t)
	defer cleanup()

	res := svc.Create(Input{
		Name: "=1+1", BMCIp: "192.0.2.80", Protocol: "IPMI",
		Username: "admin", Password: "secret", Group: "+SUM(A1)", Tags: "-flag",
	})
	if !res.OK {
		t.Fatalf("创建失败: %+v", res)
	}

	exported, err := svc.ExportCSV(ListQuery{})
	if err != nil {
		t.Fatalf("导出失败: %v", err)
	}
	// 跳过 UTF-8 BOM（前 3 字节）。
	records, err := csv.NewReader(bytes.NewReader(exported[3:])).ReadAll()
	if err != nil {
		t.Fatalf("导出解析失败: %v", err)
	}
	if len(records) < 2 {
		t.Fatalf("导出应有表头 + 1 行，得到 %d 行", len(records))
	}
	// 导出层必须对高危前缀转义（R-16 不得削弱）。
	if records[1][1] != "'=1+1" {
		t.Fatalf("Name 导出未转义，得到 %q", records[1][1])
	}
	if records[1][6] != "'+SUM(A1)" {
		t.Fatalf("Group 导出未转义，得到 %q", records[1][6])
	}

	// 导出文件原样再导入：DB 值必须恢复为原始值，不带前导单引号（闭环值保真）。
	report, err := svc.ImportCSV(bytes.NewReader(exported))
	if err != nil {
		t.Fatalf("再导入失败: %v", err)
	}
	if report.FileError != "" {
		t.Fatalf("再导入不应整体失败: %+v", report)
	}
	if report.Inserted != 0 || report.Skipped != 1 {
		t.Fatalf("再导入应全部 skip（幂等），得到 %+v", report)
	}

	v, found, err := svc.Get(1)
	if err != nil || !found {
		t.Fatalf("资产应存在: found=%v err=%v", found, err)
	}
	if v.Name != "=1+1" {
		t.Fatalf("Name 闭环失真: %q（应为 =1+1）", v.Name)
	}
	if v.Group != "+SUM(A1)" {
		t.Fatalf("Group 闭环失真: %q（应为 +SUM(A1)）", v.Group)
	}
	if v.Tags != "-flag" {
		t.Fatalf("Tags 闭环失真: %q（应为 -flag）", v.Tags)
	}
}
