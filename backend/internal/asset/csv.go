package asset

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"unicode/utf8"

	"oob-m1/internal/store"
)

const (
	maxCSVBytes = 5 << 20 // 5 MB
	maxCSVRows  = 10000
)

// 方案 A：按列名取值，必需列集合固定 9 列；允许额外只读列（V-12 静默忽略）。
// 严禁逐字表头比对 —— 否则 14 列导出文件无法回导，闭环断裂。
var requiredCSVColumns = []string{
	"name", "bmc_ip", "protocol", "vendor", "username", "password", "group", "port", "tags",
}

// 导出列：契约 §8.2 的逐字列名清单（id…updated_at）。
// 注：上游文档称「固定 14 列」，但该清单实际只列出 13 个列名；
// 以列名清单为权威（不含任何口令/派生列），计数差异已在自测报告中作为待确认项上报。
var exportColumns = []string{
	"id", "name", "bmc_ip", "protocol", "vendor", "username", "group", "port", "tags",
	"probe_status", "last_probe_at", "created_at", "updated_at",
}

var fieldOrder = []string{"name", "bmc_ip", "protocol", "vendor", "username", "password", "group", "port", "tags"}

// redactedPlaceholder 是凭据类列在导入报告中的脱敏占位：原值绝不进入报告。
const redactedPlaceholder = "***"

// credentialCSVColumns 为凭据类列：失败时只回显列名，原值以脱敏占位代替。
// 注：username 属台账可见列（与 13 列导出口径一致），不在此列；password 为口令列，必须脱敏。
var credentialCSVColumns = map[string]struct{}{"password": {}}

// ImportDetail 含行号 + 原因编码 + 出错列名 + 出错列原值。
// 回显仅限「校验失败的那一列」：凭据列原值恒为脱敏占位，其余列回显原始值以便定位；
// 文件级失败 / 列数不符 / 重复跳过时 Field 与 RawValue 为空。
type ImportDetail struct {
	Line       int
	ReasonCode string
	Field      string
	RawValue   string
}

// ImportReport 是 E-14 的响应数据。
type ImportReport struct {
	Total     int
	Inserted  int
	Skipped   int
	Failed    int
	Status    string // 全部成功 / 部分失败 / 整体失败
	Details   []ImportDetail
	Summary   string // T-36，系统生成计数插值
	FileError string // 文件级原因编码（R-NOFILE / R-HEADER / R-ENCODING / R-SIZE / R-ROWS）
}

func fileFailure(reason string) ImportReport {
	return ImportReport{
		Status:    "整体失败",
		FileError: reason,
		Details:   []ImportDetail{{Line: 0, ReasonCode: reason}},
	}
}

// firstErrorField 按 fieldOrder 取首个出错字段及其错误码，便于报告定位到具体列。
func firstErrorField(ferrs FieldErrors) (field, code string) {
	for _, f := range fieldOrder {
		if code, ok := ferrs[f]; ok {
			return f, code
		}
	}
	return "", CodeT01
}

// rawValueFor 取出错列原值；凭据列返回脱敏占位，绝不把口令写进报告。
func rawValueFor(field string, raws map[string]string) string {
	if field == "" {
		return ""
	}
	if _, ok := credentialCSVColumns[field]; ok {
		return redactedPlaceholder
	}
	return raws[field]
}

// fieldCodeToReason：T-01 → R-V01，T-10 → R-V10。
func fieldCodeToReason(code string) string {
	return strings.Replace(code, "T-", "R-V", 1)
}

func columnIndex(header []string) map[string]int {
	idx := make(map[string]int, len(header))
	for i, h := range header {
		h = strings.TrimSpace(h)
		if _, dup := idx[h]; !dup {
			idx[h] = i
		}
	}
	return idx
}

// csvSafe 在导出序列化层对公式注入高危前缀加单引号（DB 不改写值，保证闭环一致）。
func csvSafe(s string) string {
	if s == "" {
		return ""
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	}
	return s
}

// unCsvSafe 是 csvSafe 的对称还原：仅当首字符为单引号、且次字符属于
// 公式注入高危集合（= + - @ \t \r）时，剥离前导单引号以恢复原始值；
// 其余情形一律原样返回 —— 包括真实的前导单引号（次字符不在集合中，如
// 'abc / 仅一个 ' 字符）、空串与任意普通值，确保「导出→编辑→再导入」
// 闭环值保真，同时绝不误伤用户真实数据。
func unCsvSafe(s string) string {
	if len(s) > 1 && s[0] == '\'' {
		switch s[1] {
		case '=', '+', '-', '@', '\t', '\r':
			return s[1:]
		}
	}
	return s
}

// ExportCSV 生成 E-15 下载体：UTF-8 BOM + 固定 13 列 + 公式注入转义。
func (s *Service) ExportCSV(q ListQuery) ([]byte, error) {
	rows, err := store.ExportRows(s.db, q)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	buf.Write([]byte{0xEF, 0xBB, 0xBF}) // UTF-8 BOM
	w := csv.NewWriter(&buf)
	if err := w.Write(exportColumns); err != nil {
		return nil, err
	}
	for _, v := range rows {
		rec := []string{
			strconv.FormatInt(v.ID, 10), csvSafe(v.Name), csvSafe(v.BMCIp), csvSafe(v.Protocol),
			csvSafe(v.Vendor), csvSafe(v.Username), csvSafe(v.Group), csvSafe(v.Port), csvSafe(v.Tags),
			csvSafe(v.ProbeStatus), csvSafe(v.LastProbeAt), csvSafe(v.CreatedAt), csvSafe(v.UpdatedAt),
		}
		if err := w.Write(rec); err != nil {
			return nil, err
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return nil, err
	}
	slog.Info("csv export", "code", "E-CSV", "action", "export", "result", "ok", "rows", len(rows))
	return buf.Bytes(), nil
}

// ImportCSV 内存解析 multipart 文件（不落临时文件），逐行容错、部分成功照常入库。
// 文件级失败整批不入库；报告只含计数 + {line, reasonCode}。
func (s *Service) ImportCSV(src io.Reader) (ImportReport, error) {
	data, err := io.ReadAll(io.LimitReader(src, maxCSVBytes+1))
	if err != nil {
		slog.Error("csv read failed", "code", "E-CSV", "action", "import", "result", "fail")
		return fileFailure("R-ENCODING"), nil
	}
	if len(data) > maxCSVBytes {
		return fileFailure("R-SIZE"), nil
	}
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF}) // BOM 自动剥离
	if !utf8.Valid(data) {
		return fileFailure("R-ENCODING"), nil
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return fileFailure("R-HEADER"), nil
	}

	r := csv.NewReader(bytes.NewReader(data))
	r.FieldsPerRecord = -1 // 自行按表头字段数判定，便于逐行报告 R-FIELDCOUNT
	r.LazyQuotes = false   // 非 CSV 内容拒绝

	header, err := r.Read()
	if err != nil {
		return fileFailure("R-HEADER"), nil
	}
	for i := range header {
		header[i] = strings.TrimSpace(header[i])
	}
	idx := columnIndex(header)
	// 闭环兼容裁定（上报主理人的待确认项）：
	// 标准模板的 9 必需列含 password；但 M1 导出的固定 13 列台账视图不含任何口令列。
	// 契约 §8.1「闭环保证」与 §12.2 用例 11 要求 13 列导出文件可直接再导入，
	// 故 password 作为「条件可选列」：缺失时按全空处理（等价于不设置/不修改口令），
	// 其余 8 列仍严格必需，缺任一 → R-HEADER 整体失败。
	for _, col := range requiredCSVColumns {
		if col == "password" {
			continue
		}
		if _, ok := idx[col]; !ok {
			return fileFailure("R-HEADER"), nil
		}
	}
	passwordCol, hasPasswordColumn := idx["password"]

	// 先收集到内存再判定行数上限，避免「入库一半才发现超 10000 行」。
	records := make([][]string, 0)
	for len(records) <= maxCSVRows {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			slog.Error("csv parse failed", "code", "E-CSV", "action", "import", "result", "fail")
			return fileFailure("R-HEADER"), nil
		}
		records = append(records, rec)
	}
	if len(records) > maxCSVRows {
		return fileFailure("R-ROWS"), nil
	}

	report := ImportReport{Total: len(records), Details: make([]ImportDetail, 0)}
	seen := map[string]struct{}{} // CSV 内部自重复首行胜出
	fail := func(line int, reason, field, raw string) {
		report.Failed++
		report.Details = append(report.Details, ImportDetail{Line: line, ReasonCode: reason, Field: field, RawValue: raw})
	}
	skip := func(line int, reason string) {
		report.Skipped++
		report.Details = append(report.Details, ImportDetail{Line: line, ReasonCode: reason})
	}

	// 整批一个事务 + 逐行判定 + 一次 COMMIT；UNIQUE 为并发兜底。
	tx, err := s.db.Begin()
	if err != nil {
		slog.Error("begin import transaction failed", "code", "E-DB", "action", "import", "result", "fail")
		return report, err
	}
	defer func() { _ = tx.Rollback() }()

	for i, rec := range records {
		line := i + 2 // 表头为第 1 行
		if len(rec) != len(header) {
			fail(line, "R-FIELDCOUNT", "", "")
			continue
		}
		password := ""
		if hasPasswordColumn {
			password = rec[passwordCol]
		}
		in := Input{
			Name:     unCsvSafe(rec[idx["name"]]),
			BMCIp:    unCsvSafe(rec[idx["bmc_ip"]]),
			Protocol: unCsvSafe(rec[idx["protocol"]]),
			Vendor:   unCsvSafe(rec[idx["vendor"]]),
			Username: unCsvSafe(rec[idx["username"]]),
			Password: password, // 导出无口令列、且真实口令首字符可能是单引号，故不还原
			Group:    unCsvSafe(rec[idx["group"]]),
			Port:     unCsvSafe(rec[idx["port"]]),
			Tags:     unCsvSafe(rec[idx["tags"]]),
		}
		// 出错列原值快照：仅用于失败行定位回显；凭据列在 rawValueFor 内脱敏。
		raws := map[string]string{
			"name":     in.Name,
			"bmc_ip":   in.BMCIp,
			"protocol": in.Protocol,
			"vendor":   in.Vendor,
			"username": in.Username,
			"password": password,
			"group":    in.Group,
			"port":     in.Port,
			"tags":     in.Tags,
		}
		c, ferrs := Validate(in)
		if len(ferrs) > 0 {
			field, code := firstErrorField(ferrs)
			fail(line, fieldCodeToReason(code), field, rawValueFor(field, raws))
			continue
		}
		if _, dup := seen[c.BMCIp]; dup {
			skip(line, "R-DUP")
			continue
		}
		enc, ok := s.encryptIfAny(c.Password, "import")
		if !ok {
			fail(line, "R-V07", "password", redactedPlaceholder)
			continue
		}
		if _, err := store.Insert(tx, toWrite(c, enc)); err != nil {
			seen[c.BMCIp] = struct{}{}
			if errors.Is(err, store.ErrDuplicateBMCIp) {
				skip(line, "R-DUP") // 库内已有 → 幂等重导
				continue
			}
			slog.Error("csv row insert failed", "code", "E-DB", "action", "import", "result", "fail", "line", line)
			fail(line, "R-V02", "", "")
			continue
		}
		seen[c.BMCIp] = struct{}{}
		report.Inserted++
	}

	if err := tx.Commit(); err != nil {
		slog.Error("import commit failed", "code", "E-DB", "action", "import", "result", "fail")
		return report, err
	}

	report.Status = "全部成功"
	if report.Failed > 0 {
		report.Status = "部分失败"
	}
	report.Summary = fmt.Sprintf("导入完成：共 %d 行，成功 %d，跳过 %d，失败 %d，详见下方明细",
		report.Total, report.Inserted, report.Skipped, report.Failed)
	slog.Info("csv import summary", "code", "E-CSV", "action", "import", "result", "ok",
		"total", report.Total, "inserted", report.Inserted, "skipped", report.Skipped, "failed", report.Failed)
	return report, nil
}
