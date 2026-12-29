package ipmi

// fru_test.go —— FRU 区解析与偏移解算的回归用例。
//
// 覆盖三个曾导致「厂商文本格式异常」的根因：
//  1. Common Header 里的区起始位置被当成区长度；
//  2. 产品区解析从区长度字节起算，未跳过长度 + 语言码；
//  3. 按类型码查表而非按固定顺序回填字段。

import (
	"strings"
	"testing"
)

// buildFRUArea 构造一个信息区。start=3 表示产品区，start=6 表示板卡区。
func buildFRUArea(start int, fields []string, endMark bool) []byte {
	body := []byte{0x01, 0x00, 0x00} // version + length 占位 + language
	if start == 6 {
		body = append(body, 0x30, 0xf0, 0xa3) // 生产日期（0xf0 曾被误判为 8-bit ASCII 字段）
	}
	for _, f := range fields {
		b := []byte(f)
		body = append(body, 0xC0|byte(len(b)))
		body = append(body, b...)
	}
	if endMark {
		body = append(body, 0xC1)
	}
	for (len(body)+1)%8 != 0 {
		body = append(body, 0x00)
	}
	body[1] = byte((len(body) + 1) / 8)
	sum := byte(0)
	for _, b := range body {
		sum += b
	}
	body = append(body, byte(-int(sum)))
	return body
}

func TestParseFRUProduct_OrderedFields(t *testing.T) {
	area := buildFRUArea(3, []string{
		"OOB-SIM Technology", "SIM-SERVER-2U", "SIM-PN-0001",
		"1.0", "SIMSN20261205", "ASSET-SIM-01", "FRU-SIM",
	}, true)

	got, err := parseFRUProduct(area)
	if err != nil {
		t.Fatalf("解析产品区失败：%v", err)
	}
	want := map[string]string{
		"厂商": "OOB-SIM Technology", "产品名称": "SIM-SERVER-2U",
		"型号": "SIM-PN-0001", "产品版本": "1.0",
		"序列号": "SIMSN20261205", "资产标签": "ASSET-SIM-01",
		"FRU 文件 ID": "FRU-SIM",
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("%s 期望 %q，实际 %q（完整：%v）", k, v, got[k], got)
		}
	}
}

func TestParseFRUProduct_EndMarkStops(t *testing.T) {
	// 只有 3 个字段 + 结束标记：不得把结束标记或填充当成后续字段。
	area := buildFRUArea(3, []string{"Vendor", "Prod", "Model"}, true)
	got, err := parseFRUProduct(area)
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if len(got) != 3 {
		t.Fatalf("字段数期望 3，实际 %d（%v）", len(got), got)
	}
	if got["序列号"] != "" {
		t.Fatalf("结束标记后不应产生字段，实际序列号=%q", got["序列号"])
	}
}

func TestParseFRUProduct_EmptyFieldKeepsOrder(t *testing.T) {
	// 空字段（长度 0）占位，后续字段不得前移。
	area := buildFRUArea(3, []string{"Vendor", "", "Model"}, true)
	got, err := parseFRUProduct(area)
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if got["产品名称"] != "" {
		t.Fatalf("产品名称应为空，实际 %q", got["产品名称"])
	}
	if got["型号"] != "Model" {
		t.Fatalf("型号期望 Model，实际 %q（%v）", got["型号"], got)
	}
}

func TestParseFRUBoard_SkipsManufactureDate(t *testing.T) {
	area := buildFRUArea(6, []string{
		"OOB-SIM Technology", "SIM-MB-X99", "BDSN2026120501", "MB-PN-0007", "MB-FRU-SIM",
	}, true)

	got, err := parseFRUBoard(area)
	if err != nil {
		t.Fatalf("解析板卡区失败：%v", err)
	}
	if got["厂商"] != "OOB-SIM Technology" || got["产品名称"] != "SIM-MB-X99" {
		t.Fatalf("板卡字段错位：%v", got)
	}
	if got["部件号"] != "MB-PN-0007" {
		t.Fatalf("部件号期望 MB-PN-0007，实际 %q", got["部件号"])
	}
}

func TestParseFRUProduct_Invalid(t *testing.T) {
	if _, err := parseFRUProduct([]byte{0x01}); err == nil {
		t.Fatal("过短输入应报错")
	}
	if _, err := parseFRUProduct([]byte{0x02, 0x01, 0x00, 0xC3, 'a', 'b'}); err == nil {
		t.Fatal("版本字节非 0x01 应报错")
	}
	if _, err := parseFRUProduct([]byte{0x01, 0x01, 0x00, 0x00, 0x00, 0x00}); err == nil {
		t.Fatal("无任何字段时应报错")
	}
}

func TestFRUAreaOffsets(t *testing.T) {
	// 头部是「起始位置（8 字节单位）」，不是长度：board=1 → 8，product=11 → 88。
	common := []byte{0x01, 0x00, 0x00, 0x01, 0x0b, 0x00, 0x00, 0xf3}
	boardOff, productOff := fruAreaOffsets(common)
	if boardOff != 8 || productOff != 88 {
		t.Fatalf("偏移解算错误：board=%d product=%d（期望 8 / 88）", boardOff, productOff)
	}
	if b, p := fruAreaOffsets([]byte{0x01}); b != 0 || p != 0 {
		t.Fatalf("过短头部应返回 0/0，实际 %d/%d", b, p)
	}
}

func TestFormatFRUFields_NoPassword(t *testing.T) {
	s := formatFRUFields(map[string]string{"厂商": "ACME"})
	if !strings.Contains(s, "ACME") {
		t.Fatalf("格式化结果不含字段值：%s", s)
	}
}
