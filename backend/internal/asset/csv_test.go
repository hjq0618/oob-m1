package asset

import (
	"bytes"
	"encoding/base64"
	"encoding/csv"
	"fmt"
	"os"
	"strings"
	"testing"

	"oob-m1/internal/config"
	"oob-m1/internal/cred"
	"oob-m1/internal/store"
)

func newTestService(t *testing.T) (*Service, string) {
	t.Helper()
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = byte(i + 1)
	}
	t.Setenv(config.EnvMasterKey, base64.StdEncoding.EncodeToString(raw))
	mk, err := cred.LoadMasterKey(config.Config{})
	if err != nil {
		t.Fatal(err)
	}
	path := t.TempDir() + "/asset-test.db"
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return NewService(db, cred.NewCipher(mk)), path
}

func csvData(t *testing.T, rows [][]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	for _, r := range rows {
		if err := w.Write(r); err != nil {
			t.Fatal(err)
		}
	}
	w.Flush()
	return buf.Bytes()
}

var header9 = []string{"name", "bmc_ip", "protocol", "vendor", "username", "password", "group", "port", "tags"}

func row(name, ip, protocol string) []string {
	return []string{name, ip, protocol, "", "admin", "", "机房A", "", "prod"}
}

func TestExportCSV_Fixed14ColumnsBOMAndFormulaEscape(t *testing.T) {
	s, _ := newTestService(t)
	res := s.Create(Input{
		Name: "=1+1", BMCIp: "192.0.2.1", Protocol: "IPMI",
		Username: "admin", Password: "SuperSecret123", Group: "+SUM(A1)",
	})
	if !res.OK {
		t.Fatalf("创建失败: %+v", res)
	}
	data, err := s.ExportCSV(ListQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(data, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatal("导出必须带 UTF-8 BOM")
	}
	records, err := csv.NewReader(bytes.NewReader(data[3:])).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 || len(records[0]) != len(exportColumns) {
		t.Fatalf("应为 1 行表头 + 1 行数据，且列名清单逐字一致（%d 列），得到 %d 行/%d 列",
			len(exportColumns), len(records), len(records[0]))
	}
	if strings.Join(records[0], ",") != strings.Join(exportColumns, ",") {
		t.Fatalf("导出列名锁定 14 列，得到 %v", records[0])
	}
	for _, col := range []string{"password", "password_enc", "has_credential"} {
		for _, h := range records[0] {
			if h == col {
				t.Fatalf("导出不得含列 %q", col)
			}
		}
	}
	if records[1][1] != "'=1+1" {
		t.Fatalf("公式注入值应前置单引号，得到 %q", records[1][1])
	}
	if records[1][6] != "'+SUM(A1)" {
		t.Fatalf("分组的 + 前缀也应转义，得到 %q", records[1][6])
	}
	body := string(data)
	for _, leak := range []string{"SuperSecret123", "OOBAGE", "password_enc"} {
		if strings.Contains(body, leak) {
			t.Fatalf("导出体泄露 %q", leak)
		}
	}
}

func TestExportCSV_EmptyDBStillReturnsHeader(t *testing.T) {
	s, _ := newTestService(t)
	data, err := s.ExportCSV(ListQuery{})
	if err != nil {
		t.Fatal(err)
	}
	records, _ := csv.NewReader(bytes.NewReader(data[3:])).ReadAll()
	if len(records) != 1 || len(records[0]) != len(exportColumns) {
		t.Fatal("空库导出应仅返回表头（EX-25）")
	}
}

func TestImportCSV_SchemeA_ByColumnNameAndColumnReorder(t *testing.T) {
	s, _ := newTestService(t)
	// 打乱列顺序 + 追加只读列，仍必须按列名取值、只读列静默忽略。
	header := []string{"tags", "id", "group", "port", "password", "username", "vendor", "protocol", "bmc_ip", "name", "probe_status"}
	data := csvData(t, [][]string{
		header,
		{"prod", "999", "机房A", "443", "", "admin", "Dell", "Redfish", "192.0.2.30", "乱序资产", "可达"},
	})
	report, err := s.ImportCSV(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if report.Inserted != 1 || report.Failed != 0 {
		t.Fatalf("按列名取值失败: %+v", report)
	}
	v, found, _ := s.Get(1)
	if !found || v.Name != "乱序资产" || v.Group != "机房A" || v.ProbeStatus != "未探测" {
		t.Fatalf("只读字段必须被忽略且默认值正确: %+v", v)
	}
	if v.ID == 999 {
		t.Fatal("id 只读字段不得被写入")
	}
}

func TestImportCSV_ClosedLoop_14ColumnExportReimportIsIdempotent(t *testing.T) {
	s, _ := newTestService(t)
	for _, ip := range []string{"192.0.2.40", "192.0.2.41"} {
		if r := s.Create(Input{Name: "资产", BMCIp: ip, Protocol: "IPMI", Username: "admin", Password: "old-secret"}); !r.OK {
			t.Fatalf("准备数据失败: %+v", r)
		}
	}
	exported, _ := s.ExportCSV(ListQuery{})

	for round := 1; round <= 2; round++ {
		report, err := s.ImportCSV(bytes.NewReader(exported))
		if err != nil {
			t.Fatal(err)
		}
		if report.FileError != "" {
			t.Fatalf("第 %d 轮：14 列导出文件不得整体失败，得到 %+v", round, report)
		}
		if report.Total != 2 || report.Inserted != 0 || report.Skipped != 2 {
			t.Fatalf("第 %d 轮：闭环应全部 skip 且不新增，得到 %+v", round, report)
		}
		for _, d := range report.Details {
			if d.ReasonCode != "R-DUP" {
				t.Fatalf("第 %d 轮：应为 R-DUP，得到 %+v", round, d)
			}
		}
		_, total, _ := s.List(ListQuery{})
		if total != 2 {
			t.Fatalf("第 %d 轮：记录数应恒为 2，得到 %d", round, total)
		}
	}
}

func TestImportCSV_RowLevelToleranceAndDuplicateSkip(t *testing.T) {
	s, _ := newTestService(t)
	rows := [][]string{
		header9,
		row("A", "192.0.2.50", "IPMI"),
		row("B", "not-an-ip", "IPMI"), // R-V02
		row("C", "192.0.2.51", "Redfish"),
		row("D", "192.0.2.50", "IPMI"), // CSV 内部自重复 → R-DUP
		row("E", "192.0.2.52", "SSH"),  // R-V04
	}
	data := csvData(t, rows)
	report, err := s.ImportCSV(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if report.Total != 5 || report.Inserted != 2 || report.Skipped != 1 || report.Failed != 2 {
		t.Fatalf("逐行容错计数错误: %+v", report)
	}
	if report.Status != "部分失败" {
		t.Fatalf("应为部分失败，得到 %q", report.Status)
	}
	_, total, _ := s.List(ListQuery{})
	if total != 2 {
		t.Fatalf("有效行应照常入库，得到 %d", total)
	}
}

func TestImportCSV_FileLevelFailures(t *testing.T) {
	s, _ := newTestService(t)

	cases := []struct {
		name string
		data []byte
		want string
	}{
		{"空文件", []byte(""), "R-HEADER"},
		{"非 CSV 内容", []byte("this is not a csv at all"), "R-HEADER"},
		{"缺必需列", csvData(t, [][]string{{"name", "bmc_ip"}, {"A", "192.0.2.1"}}), "R-HEADER"},
		{"非 UTF-8", []byte{0xFF, 0xFE, 0x00, 0x41}, "R-ENCODING"},
		{"超 5MB", bytes.Repeat([]byte("a"), maxCSVBytes+1), "R-SIZE"},
	}
	for _, tc := range cases {
		report, err := s.ImportCSV(bytes.NewReader(tc.data))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if report.FileError != tc.want || report.Status != "整体失败" {
			t.Fatalf("%s: 期望 %s，得到 %+v", tc.name, tc.want, report)
		}
	}

	// 10001 数据行 → R-ROWS，整批不入库。
	rows := make([][]string, 0, maxCSVRows+2)
	rows = append(rows, header9)
	for i := 0; i <= maxCSVRows; i++ {
		rows = append(rows, row("N", fmt.Sprintf("198.51.100.%d", i%250+1), "IPMI"))
	}
	report, err := s.ImportCSV(bytes.NewReader(csvData(t, rows)))
	if err != nil {
		t.Fatal(err)
	}
	if report.FileError != "R-ROWS" {
		t.Fatalf("超行数应 R-ROWS，得到 %+v", report)
	}
	_, total, _ := s.List(ListQuery{})
	if total != 0 {
		t.Fatalf("整体失败不得入库任何行，得到 %d", total)
	}
}

func TestImportCSV_FieldCountMismatchAndReportEchoesOnlyFailedColumn(t *testing.T) {
	s, _ := newTestService(t)
	rows := [][]string{
		header9,
		row("A", "192.0.2.60", "IPMI"),
		{"B", "192.0.2.61"}, // 字段数不符
	}
	report, err := s.ImportCSV(bytes.NewReader(csvData(t, rows)))
	if err != nil {
		t.Fatal(err)
	}
	if report.Inserted != 1 || report.Failed != 1 || report.Details[0].ReasonCode != "R-FIELDCOUNT" {
		t.Fatalf("字段数不符应逐行失败 R-FIELDCOUNT: %+v", report)
	}

	// 新契约（R-14）：校验失败行回显出错列名 + 原值；口令列原值脱敏为 ***。
	pwdSecret := "SuperSecretValue_DoNotLeak"
	badIP := "not-an-ip-and-secret"
	rows = [][]string{
		header9,
		{"A", badIP, "IPMI", "", "admin", pwdSecret, "机房", "", "tag"},
	}
	report, _ = s.ImportCSV(bytes.NewReader(csvData(t, rows)))
	if report.Failed != 1 {
		t.Fatalf("应失败 1 行，得到 %+v", report)
	}
	d := report.Details[0]
	if d.Field != "bmc_ip" || d.RawValue != badIP {
		t.Fatalf("应回显出错列 bmc_ip 原值，得到 %+v", d)
	}
	blob := fmt.Sprintf("%+v", report)
	for _, leak := range []string{pwdSecret} {
		if strings.Contains(blob, leak) {
			t.Fatalf("导入报告泄露口令列原值 %q", leak)
		}
	}
	// 非出错列的值不进报告：username / group 仅在出错列才回显。
	if strings.Contains(blob, "admin") || strings.Contains(blob, "机房") {
		t.Fatalf("非出错列值不得回显: %s", blob)
	}

	// 口令列自身校验失败（V-07）：列名回显，原值脱敏。
	longPwd := strings.Repeat("x", 300)
	rows = [][]string{
		header9,
		{"B", "192.0.2.62", "IPMI", "", "admin", longPwd, "机房", "", "tag"},
	}
	report, _ = s.ImportCSV(bytes.NewReader(csvData(t, rows)))
	if report.Failed != 1 {
		t.Fatalf("口令超长应失败 1 行，得到 %+v", report)
	}
	d = report.Details[0]
	if d.Field != "password" || d.RawValue != redactedPlaceholder {
		t.Fatalf("口令列失败应脱敏占位，得到 %+v", d)
	}
	if strings.Contains(fmt.Sprintf("%+v", report), longPwd) {
		t.Fatal("口令超长原值不得进入报告")
	}
}

func TestImportCSV_BOMAndCredentialNeverPlaintextAtRest(t *testing.T) {
	s, dbPath := newTestService(t)
	data := csvData(t, [][]string{
		header9,
		{"A", "192.0.2.70", "IPMI", "", "admin", "PlaintextPassw0rd", "机房", "", "prod"},
	})
	withBOM := append([]byte{0xEF, 0xBB, 0xBF}, data...)
	report, err := s.ImportCSV(bytes.NewReader(withBOM))
	if err != nil || report.Inserted != 1 {
		t.Fatalf("BOM 应自动剥离: report=%+v err=%v", report, err)
	}
	raw, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("PlaintextPassw0rd")) {
		t.Fatal("数据库全文不得出现明文口令")
	}
	if !bytes.Contains(raw, []byte("OOBAGE1:")) {
		t.Fatal("数据库应仅存 OOBAGE1 密文")
	}
}
