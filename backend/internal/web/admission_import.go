package web

// admission_import.go —— ② 准入清单的批量导入解析（CSV / xlsx，标准库实现，不引第三方依赖）。
//
// 口径：
//   - 列顺序固定：MAC / 期望IP / 主机名 / 资产ID；首行若是表头（首列含 mac 字样）自动跳过。
//   - CSV 用 encoding/csv（容忍 BOM、自动去空格）；xlsx 用 archive/zip + encoding/xml
//     读 sharedStrings 与 sheet1（只取值，不求样式、公式、合并单元格）。
//   - 解析只负责「变成行」，合法性（MAC 形态、IP 形态、容量）仍由 pxe 层判定，
//     这样导入与逐台登记走同一条校验路径，不会出现两套规则。

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	admissionImportMaxBytes = 2 << 20 // 2 MB：准入清单上限 30 台，文件不会大
	admissionImportMaxRows  = 300     // 防误传超大表把池刷爆
)

var (
	errImportEmpty   = errors.New("admission import: empty table")
	errImportTooMany = errors.New("admission import: too many rows")
	errImportFormat  = errors.New("admission import: unsupported format")
)

// admissionImportRow 是一行解析结果（Line 从 1 起，与用户看到的表行号一致）。
type admissionImportRow struct {
	Line     int
	MAC      string
	IP       string
	Hostname string
	AssetID  string
	Err      string // 行内解析错误（不入库，进报告）
}

// parseAdmissionTable 按文件名后缀 / 内容魔数选择解析器。
func parseAdmissionTable(name string, data []byte) ([]admissionImportRow, error) {
	if len(data) == 0 {
		return nil, errImportEmpty
	}
	isZip := len(data) > 4 && bytes.HasPrefix(data, []byte("PK\x03\x04"))
	lower := strings.ToLower(name)
	switch {
	case isZip || strings.HasSuffix(lower, ".xlsx"):
		if !isZip {
			return nil, errImportFormat
		}
		table, err := parseXLSXTable(data)
		if err != nil {
			return nil, err
		}
		return tableToRows(table)
	case strings.HasSuffix(lower, ".csv"), strings.HasSuffix(lower, ".txt"):
		table, err := parseCSVTable(data)
		if err != nil {
			return nil, err
		}
		return tableToRows(table)
	default:
		// 无后缀时按内容猜：能当 CSV 解析就用 CSV，否则报不支持。
		table, err := parseCSVTable(data)
		if err != nil || len(table) == 0 {
			return nil, errImportFormat
		}
		return tableToRows(table)
	}
}

// parseCSVTable 读 CSV（去 BOM、去首尾空格、丢弃全空行）。
func parseCSVTable(data []byte) ([][]string, error) {
	// 逐个 BOM 都剔掉，避免 Excel 另存后首列变成不可见字符。
	raw := bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	r := csv.NewReader(bytes.NewReader(raw))
	r.FieldsPerRecord = -1
	r.TrimLeadingSpace = true
	var out [][]string
	for {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, errImportFormat
		}
		cells := make([]string, len(rec))
		blank := true
		for i, c := range rec {
			cells[i] = strings.TrimSpace(c)
			if cells[i] != "" {
				blank = false
			}
		}
		if blank {
			continue
		}
		out = append(out, cells)
	}
	if len(out) == 0 {
		return nil, errImportEmpty
	}
	return out, nil
}

// parseXLSXTable 读 xlsx 的第一张 sheet，返回按列顺序的二维文本表。
// 只依赖两个固定路径：xl/sharedStrings.xml 与 xl/worksheets/sheet1.xml（缺失时退到任意 sheet）。
func parseXLSXTable(data []byte) ([][]string, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, errImportFormat
	}
	shared, _ := readSharedStrings(zr)
	sheet, err := readSheetXML(zr)
	if err != nil {
		return nil, err
	}
	return sheetToTable(sheet, shared), nil
}

// readSharedStrings 读共享字符串表；缺失或损坏时返回空表（单元格文本会退化为空）。
func readSharedStrings(zr *zip.Reader) ([]string, error) {
	f := findZipFile(zr, "xl/sharedStrings.xml")
	if f == nil {
		return nil, errors.New("no sharedStrings")
	}
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()

	var sst struct {
		SI []struct {
			T string `xml:"t"`
			R []struct {
				T string `xml:"t"`
			} `xml:"r"`
		} `xml:"si"`
	}
	if err := xml.NewDecoder(rc).Decode(&sst); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(sst.SI))
	for _, si := range sst.SI {
		var b strings.Builder
		b.WriteString(si.T)
		for _, r := range si.R {
			b.WriteString(r.T)
		}
		out = append(out, b.String())
	}
	return out, nil
}

// sheetCell 是 sheet XML 里一个 <c> 的取值（字符串索引或内联文本）。
type sheetCell struct {
	Ref    string
	Type   string
	Value  string
	Inline string
}

// sheetRow 是 <row> 下按出现顺序的单元格。
type sheetRow []sheetCell

func readSheetXML(zr *zip.Reader) ([]sheetRow, error) {
	f := findZipFile(zr, "xl/worksheets/sheet1.xml")
	if f == nil {
		for _, zf := range zr.File {
			if strings.HasPrefix(zf.Name, "xl/worksheets/") && strings.HasSuffix(zf.Name, ".xml") {
				f = zf
				break
			}
		}
	}
	if f == nil {
		return nil, errImportFormat
	}
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()

	var rows []sheetRow
	var cur sheetRow
	var cell *sheetCell
	dec := xml.NewDecoder(rc)
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, errImportFormat
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "row":
				cur = sheetRow{}
			case "c":
				cell = &sheetCell{}
				for _, a := range t.Attr {
					switch a.Name.Local {
					case "r":
						cell.Ref = a.Value
					case "t":
						cell.Type = a.Value
					}
				}
			case "v":
				if cell != nil {
					cell.Value = readCharData(dec)
				}
			case "t":
				// 内联字符串 <is><t>…</t></is>
				if cell != nil {
					cell.Inline += readCharData(dec)
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "c":
				if cell != nil {
					cur = append(cur, *cell)
					cell = nil
				}
			case "row":
				rows = append(rows, cur)
				cur = nil
			}
		}
	}
	return rows, nil
}

// readCharData 读到下一个结束标签为止的文本。
func readCharData(dec *xml.Decoder) string {
	var b strings.Builder
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.CharData:
			b.Write([]byte(t))
		case xml.EndElement:
			return b.String()
		}
	}
	return b.String()
}

// sheetToTable 把 sheet 行转成二维文本；列位置来自单元格 ref（A1 → 0）。
func sheetToTable(rows []sheetRow, shared []string) [][]string {
	out := make([][]string, 0, len(rows))
	for _, r := range rows {
		if len(r) == 0 {
			continue
		}
		width := 0
		vals := map[int]string{}
		for _, c := range r {
			idx := columnIndex(c.Ref)
			if idx < 0 {
				continue
			}
			v := c.Inline
			if v == "" && c.Value != "" {
				if c.Type == "s" {
					if n, ok := atoiSafe(c.Value); ok && n >= 0 && n < len(shared) {
						v = shared[n]
					}
				} else {
					v = c.Value
				}
			}
			vals[idx] = strings.TrimSpace(v)
			if idx+1 > width {
				width = idx + 1
			}
		}
		cells := make([]string, width)
		blank := true
		for i := range cells {
			cells[i] = vals[i]
			if cells[i] != "" {
				blank = false
			}
		}
		if blank {
			continue
		}
		out = append(out, cells)
	}
	return out
}

// columnIndex 把 "B12" 这样的引用转成 0 基列号；非法返回 -1。
func columnIndex(ref string) int {
	col := 0
	seen := false
	for _, r := range ref {
		if r >= 'A' && r <= 'Z' {
			col = col*26 + int(r-'A'+1)
			seen = true
			continue
		}
		if r >= 'a' && r <= 'z' {
			col = col*26 + int(r-'a'+1)
			seen = true
			continue
		}
		break
	}
	if !seen {
		return -1
	}
	return col - 1
}

func atoiSafe(s string) (int, bool) {
	n := 0
	if s == "" {
		return 0, false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
		n = n*10 + int(r-'0')
	}
	return n, true
}

func findZipFile(zr *zip.Reader, name string) *zip.File {
	for _, f := range zr.File {
		if f.Name == name {
			return f
		}
	}
	return nil
}

// validAdmissionMAC 判断一个单元格值是否是合法 MAC（去分隔符后必须是 12 位 hex）。
// 导入在调 pxe 之前先过这一关：格式错的行直接进报告，不会去打库或占池。
func validAdmissionMAC(s string) bool {
	m := macHexOf(s)
	if len(m) != 12 {
		return false
	}
	for _, r := range m {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// tableToRows 把二维表转成导入行；首行表头自动识别（首列含 "mac" 字样）。
func tableToRows(table [][]string) ([]admissionImportRow, error) {
	if len(table) == 0 {
		return nil, errImportEmpty
	}
	start := 0
	if looksLikeHeader(table[0]) {
		start = 1
	}
	rows := table[start:]
	if len(rows) == 0 {
		return nil, errImportEmpty
	}
	if len(rows) > admissionImportMaxRows {
		return nil, errImportTooMany
	}
	out := make([]admissionImportRow, 0, len(rows))
	for i, rec := range rows {
		row := admissionImportRow{Line: start + i + 1}
		pick := func(k int) string {
			if k < len(rec) {
				return strings.TrimSpace(rec[k])
			}
			return ""
		}
		row.MAC, row.IP, row.Hostname, row.AssetID = pick(0), pick(1), pick(2), pick(3)
		out = append(out, row)
	}
	return out, nil
}

func looksLikeHeader(rec []string) bool {
	if len(rec) == 0 {
		return false
	}
	first := strings.ToLower(strings.TrimSpace(rec[0]))
	return strings.Contains(first, "mac") || strings.Contains(first, "地址") || first == "硬件地址"
}

// admissionImportReportText 生成一行给用户的汇总口径（不含用户输入原文）。
func admissionImportReportText(created, skipped, failed int) string {
	return fmt.Sprintf("导入完成：成功 %d 台，跳过 %d 台，失败 %d 台。", created, skipped, failed)
}
