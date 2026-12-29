package web

// admission_import_test.go —— ② 批量导入（CSV / xlsx）与批量删除。
//
// 关注点：
//   - 解析：表头自动跳过、BOM 清理、列顺序固定、xlsx 共享字符串与内联文本都能取值；
//   - 导入：逐台走 UpsertAdmission，锁定的跳过并计入 skipped，失败的行带错误码文案；
//   - 批量删除：只删未锁定，未确认一律拒绝。

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestParseAdmissionCSV_HeaderSkippedAndColumns(t *testing.T) {
	data := []byte("\xEF\xBB\xBFMAC,IP,Hostname,AssetID\r\n00:0c:29:85:df:35,192.168.17.98,node-a,7\r\n00:0c:29:85:df:36,,node-b,\r\n")
	rows, err := parseAdmissionTable("list.csv", data)
	if err != nil {
		t.Fatalf("parse CSV: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("应解析出 2 行，得到 %d", len(rows))
	}
	if rows[0].Line != 2 || rows[0].MAC != "00:0c:29:85:df:35" || rows[0].IP != "192.168.17.98" ||
		rows[0].Hostname != "node-a" || rows[0].AssetID != "7" {
		t.Fatalf("第一行不符: %+v", rows[0])
	}
	if rows[1].Hostname != "node-b" || rows[1].IP != "" {
		t.Fatalf("第二行不符: %+v", rows[1])
	}
}

func TestParseAdmissionXLSX_SharedStringsAndInline(t *testing.T) {
	rows, err := parseAdmissionTable("list.xlsx", buildTestXLSX())
	if err != nil {
		t.Fatalf("parse xlsx: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("应解析出 2 行（含表头共 3 行），得到 %d", len(rows))
	}
	if rows[0].MAC != "00:0c:29:85:df:35" || rows[0].Hostname != "node-a" {
		t.Fatalf("共享字符串行不符: %+v", rows[0])
	}
	if rows[1].MAC != "00:0c:29:85:df:36" || rows[1].Hostname != "node-b" {
		t.Fatalf("内联字符串行不符: %+v", rows[1])
	}
}

// buildTestXLSX 造一个最小 xlsx：sharedStrings + sheet1（A1 表头用共享串，B2 内联串）。
func buildTestXLSX() []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name, body string) {
		w, _ := zw.Create(name)
		_, _ = w.Write([]byte(body))
	}
	add("xl/sharedStrings.xml", `<?xml version="1.0" encoding="UTF-8"?>
<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" count="3">
  <si><t>MAC</t></si>
  <si><t>00:0c:29:85:df:35</t></si>
  <si><t>node-a</t></si>
</sst>`)
	add("xl/worksheets/sheet1.xml", `<?xml version="1.0" encoding="UTF-8"?>
<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>
  <row r="1"><c r="A1" t="s"><v>0</v></c></row>
  <row r="2"><c r="A2" t="s"><v>1</v></c><c r="C2" t="s"><v>2</v></c></row>
  <row r="3"><c r="A3"><is><t>00:0c:29:85:df:36</t></is></c><c r="C3"><is><t>node-b</t></is></c></row>
</sheetData></worksheet>`)
	_ = zw.Close()
	return buf.Bytes()
}

// importPXE 用不到：导入与逐台登记共用同一条 pxe 校验路径，直接复用 stubPXE。

func TestPxe_AdmissionImport_ReportsCounts(t *testing.T) {
	e := newTestEnv(t)
	e.app.SetPXE(stubPXE{})

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("csrf_token", e.app.csrf.Token())
	part, _ := mw.CreateFormFile("file", "list.csv")
	_, _ = part.Write([]byte("MAC,IP,Hostname\n00:0c:29:85:df:35,192.168.17.98,node-a\nnot-a-mac,,x\n"))
	_ = mw.Close()

	w := req(t, e.router, http.MethodPost, "/pxe/admission/import", testHost,
		map[string]string{}, &buf, mw.FormDataContentType())
	if w.Code != http.StatusOK {
		t.Fatalf("import 应 200，得到 %d", w.Code)
	}
	var body struct {
		OK      bool `json:"ok"`
		Created int  `json:"created"`
		Failed  int  `json:"failed"`
		Issues  []struct {
			Line int    `json:"line"`
			Code string `json:"code"`
		} `json:"issues"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应应为 JSON: %v body=%s", err, w.Body.String())
	}
	if body.Created != 1 || body.Failed != 1 {
		t.Fatalf("期望 created=1 failed=1，得到 %+v", body)
	}
	if len(body.Issues) != 1 || body.Issues[0].Line != 3 {
		t.Fatalf("非法行应在第 3 行报错: %+v", body.Issues)
	}
}

func TestPxe_AdmissionBulkDelete_ConfirmGateAndSkipLocked(t *testing.T) {
	e := newTestEnv(t)
	e.app.SetPXE(stubPXE{})

	// 未确认：拒绝。
	w := req(t, e.router, http.MethodPost, "/pxe/admission/bulk-delete", testHost,
		csrfHeader(e), formBody(url.Values{"mac": {"000c2985df35"}}),
		"application/x-www-form-urlencoded")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), Text("T-85")) {
		t.Fatalf("未确认批量删除应 200 + T-85，得到 %d", w.Code)
	}

	// 确认：两台里一台未锁定（stub 恒不锁定）。
	w = req(t, e.router, http.MethodPost, "/pxe/admission/bulk-delete", testHost,
		csrfHeader(e), formBody(url.Values{
			"mac": {"000c2985df35", "000c2985df36"}, "confirm": {"1"},
		}), "application/x-www-form-urlencoded")
	var body struct {
		OK      bool `json:"ok"`
		Deleted int  `json:"deleted"`
		Locked  int  `json:"locked"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || !body.OK || body.Deleted != 2 {
		t.Fatalf("批量删除应删 2 台: %v body=%s", err, w.Body.String())
	}
}

// bulkLockedPXE：把 000c2985df36 视为已锁定，验证批量删除会跳过它。
type bulkLockedPXE struct{ stubPXE }

func (bulkLockedPXE) AdmissionLocked(mac string) bool { return mac == "000c2985df36" }

func TestPxe_AdmissionBulkDelete_SkipsLocked(t *testing.T) {
	e := newTestEnv(t)
	e.app.SetPXE(bulkLockedPXE{})

	w := req(t, e.router, http.MethodPost, "/pxe/admission/bulk-delete", testHost,
		csrfHeader(e), formBody(url.Values{
			"mac": {"000c2985df35", "000c2985df36"}, "confirm": {"1"},
		}), "application/x-www-form-urlencoded")
	var body struct {
		OK      bool `json:"ok"`
		Deleted int  `json:"deleted"`
		Locked  int  `json:"locked"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应应为 JSON: %v body=%s", err, w.Body.String())
	}
	if body.Deleted != 1 || body.Locked != 1 {
		t.Fatalf("期望 deleted=1 locked=1，得到 %+v", body)
	}
}
