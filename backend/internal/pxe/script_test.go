package pxe

// script_test.go —— 协议级自测第 ④ 类（渲染共享基础部分）：iPXE 字符白名单 /
// 转义、占位符检测、确定性短名与 IPv4 判定。
//
// 老式生成链路（ScriptVars / ValidateScriptVars / buildScript / GenerateScript /
// PreviewScript）已整体删除，其专属测试随之移除；本文件只覆盖仍被 E-60
// 应答渲染与 install.go 共用的纯函数，无需启用服务或绑定端口。

import (
	"strings"
	"testing"
)

func TestScript_IpxeSafeAndEscape(t *testing.T) {
	allowed := []string{"ubuntu", "24.04", "192.168.10.1", "answer/default.ks", "a-b_C.1:x/y"}
	for _, s := range allowed {
		if !ipxeSafe(s) {
			t.Errorf("合法字符被误拒: %q", s)
		}
	}
	// 换行 / 引号 / $ { } / 反引号 / 空格 / ; | & < > \ 一律拒绝。
	dangerous := []string{
		"a\nb", "a\rb", "a\"b", "a'b", "a$b", "a{b", "a}b", "${x}",
		"a`b", "a b", "a;b", "a|b", "a&b", "a<b", "a>b", "a\\b",
		"a(b)", "a*b", "a?b", "a#b", "a%b", "a@b", "a\tb", "中文",
		"", // 空值 ipxeSafe 为 false（校验阶段另判）
	}
	for _, s := range dangerous {
		if ipxeSafe(s) {
			t.Errorf("危险字符未拒绝: %q", s)
		}
	}
	// escapeIPXE 把非法字符替换为 '_'，保留 / 与 :（清单相对路径 / URL 片段）。
	if got := escapeIPXE("a\nb\"c${d}|e"); got != "a_b_c__d__e" {
		t.Fatalf("escapeIPXE 结果不符: %q", got)
	}
	if got := escapeIPXE("answer/default.ks"); got != "answer/default.ks" {
		t.Fatalf("合法路径不应被改动: %q", got)
	}
}

func TestScript_SubstituteAndPlaceholderDetection(t *testing.T) {
	// 正常替换。
	vars := map[string]string{"A": "v1", "B": "v2"}
	out, err := substitute("x=@@A@@ y=@@B@@ z", vars)
	if err != nil || out != "x=v1 y=v2 z" {
		t.Fatalf("substitute 不符: out=%q err=%v", out, err)
	}
	// 未闭合 / 缺变量 / 空值 / 非法值 → errPlaceholder。
	for name, tc := range map[string]struct {
		tpl  string
		vars map[string]string
	}{
		"unclosed": {"@@A", vars},
		"missing":  {"@@MISSING@@", vars},
		"empty":    {"@@A@@", map[string]string{"A": ""}},
		"unsafe":   {"@@A@@", map[string]string{"A": "a\nb"}},
		"leftover": {"@@A@@ {{junk}}", vars},
		"junk":     {"@@A@@ }}", vars},
	} {
		if _, err := substitute(tc.tpl, tc.vars); err == nil {
			t.Errorf("%s 应报占位符/非法值错误", name)
		}
	}
	// assertNoPlaceholder 明确禁止真实凭据/密文/主密钥进入产物。
	for _, forbidden := range []string{
		"a@@b", "a{{b", "a}}b",
		"-----BEGIN PRIVATE KEY-----", "password_enc=xxx", "OOB_MASTER_KEY=1",
	} {
		if err := assertNoPlaceholder([]byte(forbidden)); err == nil {
			t.Errorf("禁串 %q 未被拒绝", forbidden)
		}
	}
	if err := assertNoPlaceholder([]byte("#!ipxe\necho ok\n")); err != nil {
		t.Fatalf("干净产物不应报错: %v", err)
	}
}

func TestScript_ShortHashDeterministic(t *testing.T) {
	a := shortHash("ubuntu|24.04")
	b := shortHash("ubuntu|24.04")
	c := shortHash("centos-rhel|9")
	if a != b || a == c || len(a) < 8 {
		t.Fatalf("shortHash 应确定性且区分输入: a=%q b=%q c=%q", a, b, c)
	}
	if strings.ContainsAny(a, "/\\\n\"$") {
		t.Fatal("shortHash 结果必须清单名安全")
	}
}

func TestScript_ValidIPv4Boundaries(t *testing.T) {
	if !validIPv4("192.168.1.1") || validIPv4("256.1.1.1") ||
		validIPv4("0.0.0.0") || validIPv4("::1") || validIPv4("host") {
		t.Fatal("validIPv4 边界判定不符")
	}
}
