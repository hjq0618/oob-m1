package pxe

// script.go —— 渲染共享基础：iPXE 字符白名单/转义、占位符检测、确定性短名与
// generated/ 原子落盘（BR-PXE-08）。
//
// 老式生成链路（ScriptVars → buildScript → GenerateScript/PreviewScript →
// generated/script|menu/*.ipxe）已整体下线：一键装机 PrepareInstall 完全不依赖它。
// 本文件保留的 ipxeSafe / escapeIPXE / baseTemplateVars / substitute /
// assertNoPlaceholder / shortHash / writeGenerated 由 E-60 应答渲染与 install.go
// 共用，删除会打断仍在使用的生成/渲染链，故保留。
//
// 渲染后仍校验「无未替换占位符」，否则 T-78，不生成、不落盘；
// 模板内口令、密钥、产品密钥、域凭据恒为占位符，绝不内嵌真实值。

import (
	"errors"
	"net"
	"os"
	"path"
	"path/filepath"
	"strings"
)

var errPlaceholder = errors.New("pxe: unreplaced placeholder")

// ipxeSafe 是注入防护的字符白名单：字母/数字 + . - _ / : ；
// 换行、引号、反斜杠、$、{ }、反引号、空格、; | & < > 一律拒绝。
func ipxeSafe(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '.', c == '-', c == '_', c == '/', c == ':':
		default:
			return false
		}
	}
	return true
}

// escapeIPXE 把非法字符替换为 '_'（防御性转义）。保留 / 与 : 是为了清单内
// 相对路径与 URL 片段；E-60 的 resolveTemplateVars 在白名单校验后调用它。
func escapeIPXE(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, c := range s {
		if ipxeSafe(string(c)) {
			b.WriteRune(c)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

func validIPv4(s string) bool {
	ip := net.ParseIP(s)
	return ip != nil && ip.To4() != nil && !ip.IsUnspecified()
}

// assertNoPlaceholder 检测渲染结果是否残留未替换占位符 / 注入片段 / 真实密文标记。
// 注意：模板内合法的 iPXE 变量（如 ${selected}）不属于「用户输入注入」；
// 用户输入在 resolveTemplateVars / substitute 阶段由 ipxeSafe 拒绝 $ { }。
func assertNoPlaceholder(b []byte) error {
	s := string(b)
	if strings.Contains(s, "@@") || strings.Contains(s, "{{") || strings.Contains(s, "}}") {
		return errPlaceholder
	}
	// 明确禁止真实凭据/密文/主密钥进入产物。
	for _, forbidden := range []string{
		"BEGIN PRIVATE KEY", "password_enc", "OOB_MASTER_KEY", "PRIVATE KEY-----",
	} {
		if strings.Contains(s, forbidden) {
			return errPlaceholder
		}
	}
	return nil
}

// substitute 替换 @@KEY@@ 占位符；任何缺失/空值/未闭合都返回 errPlaceholder。
func substitute(tpl string, vars map[string]string) (string, error) {
	var b strings.Builder
	rest := tpl
	for {
		i := strings.Index(rest, "@@")
		if i < 0 {
			b.WriteString(rest)
			break
		}
		b.WriteString(rest[:i])
		rest = rest[i+2:]
		j := strings.Index(rest, "@@")
		if j < 0 {
			return "", errPlaceholder // 未闭合
		}
		key := rest[:j]
		val, ok := vars[key]
		if !ok || val == "" || !ipxeSafe(val) {
			return "", errPlaceholder // 缺变量 / 非法值
		}
		b.WriteString(val)
		rest = rest[j+2:]
	}
	out := b.String()
	if err := assertNoPlaceholder([]byte(out)); err != nil {
		return "", err
	}
	return out, nil
}

// baseTemplateVars 提供 E-60 应答模板全部占位符的安全默认值；敏感值恒为固定
// 占位文本，绝不接受用户传入真实口令/密钥（resolveTemplateVars 只放行非敏感键）。
func baseTemplateVars() map[string]string {
	return map[string]string{
		"OS_TYPE":         "ubuntu",
		"OS_VERSION":      "24.04",
		"TARGET_IP":       "127.0.0.1",
		"GATEWAY":         "127.0.0.1",
		"HOSTNAME":        "oob-node",
		"NEXT_SERVER":     "127.0.0.1",
		"ANSWER_FILE":     "answer/default.ks",
		"KERNEL":          "kernel/default/vmlinuz",
		"INITRD":          "initrd/default/initrd",
		"MENU_NAME":       "default",
		"ANSWER_URL":      "http://127.0.0.1/answer/default.ks",
		"ROOT_PASSWORD":   "__SET_BY_ADMIN__",
		"PRODUCT_KEY":     "__SET_BY_ADMIN__",
		"DOMAIN_PASSWORD": "__SET_BY_ADMIN__",
	}
}

// shortHash 取 sha256 前 12 位作确定性短名（不含用户输入原文）。
func shortHash(s string) string {
	h := sha256Bytes([]byte(s))
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

// writeGenerated 把生成产物原子落盘到 <assetdir>/generated/ 下，并写入
// <name>.sig（HMAC hex）+ 纳入清单。失败不落半成品。
func (s *Service) writeGenerated(relName string, data []byte, kind string) (string, string, error) {
	clean, ok := safeManifestName(path.Join("generated", relName))
	if !ok {
		return "", "", NewErr(CodeScript)
	}
	s.mu.RLock()
	dir := s.cfg.AssetDir
	max := s.cfg.ISOMaxBytes
	s.mu.RUnlock()
	if max <= 0 {
		max = defaultISOMaxBytes
	}
	if err := ensureDir(filepath.Join(dir, "generated")); err != nil {
		return "", "", NewErr(CodeScript)
	}
	full := filepath.Join(dir, filepath.FromSlash(clean))
	sha, err := atomicWrite(full, bytesReader(data), max)
	if err != nil {
		return "", "", NewErr(CodeScript)
	}
	mac := s.sign(data)
	if len(mac) == 0 {
		_ = os.Remove(full)
		return "", "", NewErr(CodeDistIntegrity)
	}
	macHex := hexEncode(mac)
	if err := atomicWriteBytes(full+".sig", []byte(macHex)); err != nil {
		_ = os.Remove(full)
		return "", "", NewErr(CodeScript)
	}
	if m, merr := s.ensureManifest(); merr == nil {
		_ = m.AddOrUpdate(ManifestItem{
			Name: clean, Arch: "any", Version: "1", License: "self",
			Source: "generated", ExpectedSHA256: sha, Kind: kind,
			HMACSHA256: macHex, Present: true, VerifyStatus: "校验通过",
		})
	}
	return sha, macHex, nil
}
