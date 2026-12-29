package pxe

// capability_ledger.go —— 能力表与台账的单一事实源。
//
// 背景（2026-12-02）：状态原本手写在 capability.go 的 buildPartitionCapabilities()
// 里，整机验收结果记在 docs/capability-ledger.csv，两边靠人同步，导致“台账已 V、
// 产品仍按 U 告警”。现在改为：
//
//   docs/capability-ledger.csv  （唯一事实源，随代码入库）
//        ├─ tools/gencap（cmd/gencap）→ internal/pxe/capabilities_ledger.json
//        └─ 运行期：go:embed 该 JSON，覆盖 capability.go 的基础表状态
//
// 忘同步会怎样：capabilities_sync_test.go 用同一函数重算 JSON 并与内嵌版本比较，
// 不一致即 go test 失败（构建脚本先跑测试再 build，因此构建会被挡住）。
//
// 口径：台账只表达 V/U（以及 N/X 的一致性校验）；N/X 的拒绝码与理由仍由
// capability.go 维护，台账与之冲突即报错，避免“两个地方各说一套”。

import (
	"bytes"
	_ "embed"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
)

//go:embed capabilities_ledger.json
var capabilityLedgerJSON []byte

const (
	capLedgerSchema = 1
	capLedgerSource = "docs/capability-ledger.csv"
	// capMediaUnrecorded 是“证据介质未登记”的显式占位；V 行必须有介质标识，
	// 但历史行当时没有记哈希，宁可显式写未登记，也不许空白或编造。
	capMediaUnrecorded = "unrecorded"
)

// ledgerRow 是台账里的一行（已归一化为代码口径）。
type ledgerRow struct {
	Family     string `json:"family"`
	Generation string `json:"generation"`
	Mode       string `json:"mode"`
	Firmware   string `json:"firmware"`
	State      string `json:"state"`
	Ticket     string `json:"ticket,omitempty"`
	VerifiedAt string `json:"verified_at,omitempty"`
	Evidence   string `json:"evidence,omitempty"`
	MediaSHA   string `json:"media_sha,omitempty"`
}

// capabilityLedger 是生成文件的顶层结构。
type capabilityLedger struct {
	Schema int         `json:"schema"`
	Source string      `json:"source"`
	Rows   []ledgerRow `json:"rows"`
}

// BuildCapabilityLedger 从台账 CSV 生成 JSON（缩进固定、行序固定，保证可比对）。
// 生成器与同步测试共用本函数，避免“生成逻辑”和“校验逻辑”两套口径。
func BuildCapabilityLedger(csvPath string) ([]byte, error) {
	raw, err := os.ReadFile(csvPath)
	if err != nil {
		return nil, fmt.Errorf("读取台账失败: %w", err)
	}
	rows, err := parseLedgerCSV(raw)
	if err != nil {
		return nil, err
	}
	ledger := capabilityLedger{Schema: capLedgerSchema, Source: capLedgerSource, Rows: rows}
	out, err := json.MarshalIndent(ledger, "", "  ")
	if err != nil {
		return nil, err
	}
	// 末尾补换行，便于文本工具比对。
	return append(out, '\n'), nil
}

func parseLedgerCSV(raw []byte) ([]ledgerRow, error) {
	r := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))))
	r.FieldsPerRecord = -1
	recs, err := r.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("解析台账 CSV 失败: %w", err)
	}
	if len(recs) == 0 {
		return nil, fmt.Errorf("台账为空")
	}
	idx := map[string]int{}
	for i, h := range recs[0] {
		idx[strings.TrimSpace(h)] = i
	}
	need := []string{"ID", "族", "代际", "模式", "固件", "当前状态", "证据", "更新日期"}
	for _, k := range need {
		if _, ok := idx[k]; !ok {
			return nil, fmt.Errorf("台账缺少列 %q", k)
		}
	}
	cell := func(rec []string, name string) string {
		if i, ok := idx[name]; ok && i < len(rec) {
			return strings.TrimSpace(rec[i])
		}
		return ""
	}
	var out []ledgerRow
	for _, rec := range recs[1:] {
		id := cell(rec, "ID")
		if id == "" {
			continue
		}
		fw := strings.ToLower(cell(rec, "固件"))
		if fw != "bios" && fw != "uefi" {
			return nil, fmt.Errorf("台账行 %s 固件值非法: %q", id, fw)
		}
		family, gen, err := ledgerFamily(cell(rec, "族"), cell(rec, "代际"))
		if err != nil {
			return nil, fmt.Errorf("台账行 %s: %w", id, err)
		}
		mode, err := ledgerMode(cell(rec, "模式"), family)
		if err != nil {
			return nil, fmt.Errorf("台账行 %s: %w", id, err)
		}
		state, err := ledgerState(cell(rec, "当前状态"))
		if err != nil {
			return nil, fmt.Errorf("台账行 %s: %w", id, err)
		}
		row := ledgerRow{
			Family: family, Generation: gen, Mode: mode, Firmware: fw, State: state,
		}
		switch state {
		case string(CapVerified):
			row.VerifiedAt = cell(rec, "更新日期")
			row.Evidence = cell(rec, "证据")
			row.MediaSHA = cell(rec, "介质标识")
			if row.MediaSHA == "" {
				row.MediaSHA = capMediaUnrecorded
			}
			if row.VerifiedAt == "" || row.Evidence == "" {
				return nil, fmt.Errorf("台账行 %s 记为 V，但缺 更新日期/证据", id)
			}
		case string(CapUnverified):
			row.Ticket = capTicketPre + strings.ToUpper(strings.NewReplacer(
				"_", "-", "+", "P", ".", "-").Replace(family+"-"+mode+"-"+fw))
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Family != b.Family {
			return a.Family < b.Family
		}
		if a.Generation != b.Generation {
			return a.Generation < b.Generation
		}
		if a.Mode != b.Mode {
			return a.Mode < b.Mode
		}
		return a.Firmware < b.Firmware
	})
	return out, nil
}

// ledgerFamily 把台账的 族+代际 归一成代码的 family 与 generation。
func ledgerFamily(family, gen string) (string, string, error) {
	switch family {
	case "kickstart":
		switch gen {
		case "el6":
			return FamilyEl6, GenEl6, nil
		case "el7+":
			return FamilyEl7Plus, GenEl7Plus, nil
		}
	case "preseed":
		// 台账以 debian12/ubuntu 记这一组；产品当前只有 Debian 12 计入 44 格，
		// Ubuntu d-i 行仍按默认 U（无台账行即无人验收），不在此伪造 V。
		if strings.HasPrefix(gen, "debian12") {
			return FamilyDebianPreseed, GenDebian, nil
		}
	case "autoinstall":
		if gen == "ubuntu24.04" {
			return FamilyUbuntuAuto, GenUbuntu, nil
		}
	case "autoyast":
		if gen == "leap15.6" {
			return FamilySuseAutoYaST, GenLeap156, nil
		}
	case "windows":
		return FamilyWindows, GenWindows, nil
	}
	return "", "", fmt.Errorf("未知的 族/代际 组合: %q / %q", family, gen)
}

func ledgerMode(mode, family string) (string, error) {
	if family == FamilyWindows {
		switch mode {
		case "auto":
			return WinModeAuto, nil
		case "custom":
			return WinModeCustom, nil
		}
		return "", fmt.Errorf("windows 模式非法: %q", mode)
	}
	switch mode {
	case PartitionAutoPlain, PartitionAutoLVM, PartitionCustomPlain, PartitionAdvanced:
		return mode, nil
	}
	return "", fmt.Errorf("分区模式非法: %q", mode)
}

func ledgerState(s string) (string, error) {
	switch s {
	case "V":
		return string(CapVerified), nil
	case "U":
		return string(CapUnverified), nil
	case "N":
		return string(CapUnimplemented), nil
	case "X":
		return string(CapUnsupported), nil
	}
	return "", fmt.Errorf("状态非法: %q（应为 V/U/N/X）", s)
}

// loadCapabilityLedger 读取内嵌 JSON（构建产物，来自 docs/capability-ledger.csv）。
func loadCapabilityLedger() (capabilityLedger, error) {
	var l capabilityLedger
	if err := json.Unmarshal(capabilityLedgerJSON, &l); err != nil {
		return l, fmt.Errorf("内嵌能力台账 JSON 解析失败: %w", err)
	}
	if l.Schema != capLedgerSchema {
		return l, fmt.Errorf("能力台账 schema=%d，期望 %d", l.Schema, capLedgerSchema)
	}
	return l, nil
}

// applyCapabilityLedger 用台账覆盖基础表：V/U 由台账决定，N/X 必须与代码一致。
func applyCapabilityLedger(base []Capability, ledger capabilityLedger) ([]Capability, error) {
	if len(ledger.Rows) == 0 {
		return base, nil
	}
	index := make(map[string]int, len(base))
	for i, c := range base {
		index[c.Family+"|"+c.Generation+"|"+c.Mode+"|"+string(c.Firmware)] = i
	}
	for _, r := range ledger.Rows {
		key := r.Family + "|" + r.Generation + "|" + r.Mode + "|" + r.Firmware
		i, ok := index[key]
		if !ok {
			return nil, fmt.Errorf("台账行在能力表中不存在: %s（能力表/台账任一处需更新）", key)
		}
		c := &base[i]
		switch CapState(r.State) {
		case CapVerified:
			c.State = CapVerified
			c.Ticket = ""
			c.VerifiedAt = r.VerifiedAt
			c.Evidence = r.Evidence
			c.MediaSHA = r.MediaSHA
			c.Code = ""
			c.Reason = ""
		case CapUnverified:
			// U 行只覆盖“确实是 U”，不覆盖代码里的 N/X（否则会把开发池洗成可放行）。
			if c.State != CapUnverified {
				return nil, fmt.Errorf("台账记 %s 为 U，但能力表为 %s：请先改能力表或台账", key, c.State)
			}
			if r.Ticket != "" {
				c.Ticket = r.Ticket
			}
		case CapUnimplemented:
			if c.State != CapUnimplemented {
				return nil, fmt.Errorf("台账记 %s 为 N，但能力表为 %s", key, c.State)
			}
		case CapUnsupported:
			if c.State != CapUnsupported {
				return nil, fmt.Errorf("台账记 %s 为 X，但能力表为 %s", key, c.State)
			}
		default:
			return nil, fmt.Errorf("台账行 %s 状态未知: %q", key, r.State)
		}
	}
	return base, nil
}
