package asset

import (
	"net"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ValidateIP 是 V-02 的唯一实现，同时供探活前防 SSRF 复用。
// 仅接受 IPv4 / IPv6 字面量：字符集白名单 + net.ParseIP 双重判定，
// 禁域名 / URL scheme / 路径 / 空白 / 命令字符（/ # ? & ; $ ` | \ 等）。
func ValidateIP(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') ||
			(r >= 'A' && r <= 'F') || r == '.' || r == ':' {
			continue
		}
		return false
	}
	return net.ParseIP(s) != nil
}

func runeLen(s string) int { return utf8.RuneCountInString(s) }

func hasControl(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// normalizeTags 实现 V-09：英文分号分隔、单标签 ≤32、≤10 个、去重、无控制字符。
// 输出统一为无首尾分号的 "a;b" 形式（配合 tag 筛选的分号边界匹配）。
func normalizeTags(raw string) (string, bool) {
	if strings.TrimSpace(raw) == "" {
		return "", true
	}
	seen := map[string]struct{}{}
	out := make([]string, 0, 10)
	for _, part := range strings.Split(raw, ";") {
		tag := strings.TrimSpace(part)
		if tag == "" {
			continue
		}
		if runeLen(tag) > 32 || hasControl(tag) {
			return "", false
		}
		if _, dup := seen[tag]; dup {
			continue
		}
		seen[tag] = struct{}{}
		out = append(out, tag)
		if len(out) > 10 {
			return "", false
		}
	}
	return strings.Join(out, ";"), true
}

// Validate 执行 V-01、V-02、V-04~V-10 的逐字段校验并归一。
// V-03（唯一键）由 service 层 + DB UNIQUE 兜底；V-11 由中间件；V-12 由 Input 结构。
// 失败返回字段级错误码，绝不回显任何用户输入值。
func Validate(in Input) (Clean, FieldErrors) {
	errs := FieldErrors{}
	c := Clean{}

	// V-01 name
	c.Name = strings.TrimSpace(in.Name)
	if n := runeLen(c.Name); n < 1 || n > 64 || hasControl(c.Name) {
		errs["name"] = CodeT01
	}

	// V-02 bmc_ip：严格字面量，不做首尾空白归一（V-02 明确「不含空白」，
	// 且与探活前复用的 ValidateIP 保持同一判定，防 SSRF/命令注入）。
	c.BMCIp = in.BMCIp
	if !ValidateIP(c.BMCIp) {
		errs["bmc_ip"] = CodeT02
	}

	// V-04 protocol（忽略大小写归一；统一存储形态 IPMI / Redfish）
	switch strings.ToLower(strings.TrimSpace(in.Protocol)) {
	case "ipmi":
		c.Protocol = "IPMI"
	case "redfish":
		c.Protocol = "Redfish"
	default:
		c.Protocol = strings.TrimSpace(in.Protocol)
		errs["protocol"] = CodeT04
	}

	// V-05 vendor
	c.Vendor = strings.TrimSpace(in.Vendor)
	if runeLen(c.Vendor) > 64 || hasControl(c.Vendor) {
		errs["vendor"] = CodeT05
	}

	// V-06 username（口令非空时必填）+ 长度
	c.Username = strings.TrimSpace(in.Username)
	c.Password = in.Password // 口令不做 trim，保留原始字节语义
	if runeLen(c.Username) > 64 || hasControl(c.Username) ||
		(c.Password != "" && c.Username == "") {
		errs["username"] = CodeT06
	}

	// V-07 password（≤256、无 NUL、无复杂度要求）
	if runeLen(c.Password) > 256 || strings.ContainsRune(c.Password, '\x00') {
		errs["password"] = CodeT07
	}

	// V-08 group
	c.Group = strings.TrimSpace(in.Group)
	if runeLen(c.Group) > 64 || hasControl(c.Group) {
		errs["group"] = CodeT08
	}

	// V-09 tags
	tags, ok := normalizeTags(in.Tags)
	if !ok {
		errs["tags"] = CodeT09
	} else {
		c.Tags = tags
	}

	// V-10 port（空或 1..65535 纯整数，不回写协议推导值）
	port := strings.TrimSpace(in.Port)
	if port == "" {
		c.Port = nil
	} else {
		digitsOnly := true
		for _, r := range port {
			if r < '0' || r > '9' {
				digitsOnly = false
				break
			}
		}
		n, err := strconv.Atoi(port)
		if !digitsOnly || err != nil || n < 1 || n > 65535 {
			errs["port"] = CodeT10
		} else {
			c.Port = &n
		}
	}

	return c, errs
}
