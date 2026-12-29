package web

// handler_pxecfg_v4_test.go —— v4 C 路回归断言：
//   C1 OS 字段共享片段（具名模板可解析 + 渲染页 OS-only 标记 + profile 字段集合相等）
//   C3 序列化按 OS-only 容器判据（app.js 契约守卫）
//   E3 停用语义说明（停用不清场，既有任务保留可取消）
//   D2 static_ip 空值表达「未设置（走 DHCP）」，不得渲染 0.0.0.0、不得必填红框
//
// 字段集合一律做集合比对（排序后逐键相等），不做「文本包含某词」的弱断言。

import (
	"net/http"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// v4ExpectedProfileFields 是结构化应答表单在 /pxe-config 页应渲染的
// data-wb-profile-field 完整集合（partition-field 单元格不在此列）。
// v5 第一组：install_mode（安装方式）控件已下线，不再出现在渲染结果中。
// P1：分区方式由 partition(auto|custom) 升级为 partition_mode 四模式，旧字段不再渲染。
var v4ExpectedProfileFields = []string{
	"target_os", "answer_format",
	"win_image_mode", "win_image_key", "win_source_path", "win_admin_password",
	// product_key：Windows 装机必填（T-141）。此前只在已下线的一键装机表单里按次填写，
	// 现在随结构化 profile 保存，故纳入渲染契约。
	"product_key",
	"partition_mode", "root_size", "boot_size", "swap_size", "home_size", "lvm", "custom_part",
	// disk_size_gb：可选磁盘容量声明（空=未声明），P4 容量前置校验的输入。
	"disk_size_gb",
	// firmware：目标固件（auto|bios|uefi）。auto 备两套产物，此前只能写 JSON，
	// 页面上没有控件；补 UI 后纳入渲染契约。
	"firmware",
	"win_partition_mode",
	"hostname", "ip_mode", "static_ip", "netmask", "gateway", "dns", "timezone", "ntp", "desktop",
	"locale", "keyboard",
	"root_password",
}

var v4FieldNameRe = regexp.MustCompile(`data-wb-profile-field="([^"]+)"`)

// v4FragmentDefines 是 _pxe_os_fields.html 对外暴露的全部具名模板。
// v5 第一组：pxeOsLinuxInstallMode 随 install_mode 下线整体删除；新增
// pxeOsLinuxCustomPart（手写分区指令独立切片，供 /pxe 第三层与 /pxe-config 高级折叠引用）。
var v4FragmentDefines = []string{
	"pxeOsFields", "pxeOsFieldsLinux", "pxeOsFieldsWindows",
	"pxeOsWindowsImage",
	"pxeOsLinuxDisk", "pxeOsWindowsDisk",
	"pxeOsLinuxDesktop", "pxeOsLinuxCustomPart", "pxeOsWindowsCredentialNote",
}

func TestPxeConfig_OsFragmentDefinesResolved(t *testing.T) {
	e := newTestEnv(t)
	for _, name := range v4FragmentDefines {
		if !e.app.renderer.Has(name) {
			t.Fatalf("共享片段具名模板 %q 未解析成功（_pxe_os_fields.html 未被 ParseFS 收录或 define 名不符）", name)
		}
	}
}

// TestPxeConfig_RenderedProfileFieldSetMatchContract —— 渲染后的 /pxe-config 页
// profile 字段集合必须与 v4ExpectedProfileFields 集合逐项相等（不增不减）。
func TestPxeConfig_RenderedProfileFieldSetMatchContract(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodGet, "/pxe-config", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("/pxe-config → %d，期望 200", w.Code)
	}
	body := w.Body.String()

	var got []string
	for _, m := range v4FieldNameRe.FindAllStringSubmatch(body, -1) {
		got = append(got, m[1])
	}
	sort.Strings(got)
	want := append([]string(nil), v4ExpectedProfileFields...)
	sort.Strings(want)

	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("渲染页 profile 字段集合 = %v，契约 = %v；两边必须一致", got, want)
	}

	// 两个 OS 侧容器标记必须出现在渲染页（C3 序列化判据锚点）。
	if !strings.Contains(body, `data-wb-os-only="linux"`) {
		t.Fatal("渲染页缺少 data-wb-os-only=\"linux\" 容器标记")
	}
	if !strings.Contains(body, `data-wb-os-only="windows"`) {
		t.Fatal("渲染页缺少 data-wb-os-only=\"windows\" 容器标记")
	}
}

// TestPxeConfig_StopSemanticsNote —— E3（多目标口径）：停用语义说明随数据面配置一起
// 归到「装机服务」页：必须说明「停用不只是不再响应：在跑任务会被终止并结算（删本次产物、
// 还地址），准入清单全保留」；不得写成停用=清场/撤准入。
func TestPxeConfig_StopSemanticsNote(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodGet, "/pxe-service", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("/pxe-service → %d，期望 200", w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{
		"停用 = 停监听 + 终止在跑任务",
		"准入清单全保留",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("停用语义说明缺少 %q", want)
		}
	}
	if strings.Contains(body, "停用即清空") || strings.Contains(body, "停用后任务删除") ||
		strings.Contains(body, "撤销当前全部准入") {
		t.Fatal("停用语义被表述为清场/撤准入，与契约不符")
	}
}

// TestPxeConfig_StaticIpEmptyState —— D2：static_ip 空值展示「未设置（走 DHCP）」；
// 控件不得带 required（必填红框），也不得把空值渲染成 0.0.0.0。
func TestPxeConfig_StaticIpEmptyState(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodGet, "/pxe-config", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("/pxe-config → %d，期望 200", w.Code)
	}
	body := w.Body.String()

	tagRe := regexp.MustCompile(`<(?:input|select)\b[^>]*name="static_ip"[^>]*>`)
	matches := tagRe.FindAllString(body, -1)
	if len(matches) != 1 {
		t.Fatalf("static_ip 控件标签命中 %d 处，期望 1 处", len(matches))
	}
	tag := matches[0]

	if !strings.Contains(tag, `placeholder="未设置（走 DHCP）"`) {
		t.Fatalf("static_ip 空值占位应为「未设置（走 DHCP）」，标签：%s", tag)
	}
	if strings.Contains(tag, "required") {
		t.Fatalf("static_ip 不得为必填控件（空值走 DHCP），标签：%s", tag)
	}
	// 空态不得带红框 / 无效样式（aria-invalid、无效类、必填红标），不只看渲染文本。
	for _, bad := range []string{`aria-invalid="true"`, "wb-input--invalid", "wb-field-error", "wb-form__required"} {
		if strings.Contains(tag, bad) {
			t.Fatalf("static_ip 空态不得带红框/必填样式 %q，标签：%s", bad, tag)
		}
	}
	if strings.Contains(tag, `value="0.0.0.0"`) {
		t.Fatalf("static_ip 空值不得渲染为 0.0.0.0，标签：%s", tag)
	}
	// 静态模式填写实际 IP 时占位示例仍保留在说明文案里。
	if !strings.Contains(body, "192.168.17.222") {
		t.Fatal("static_ip 静态模式的 IP 填写示例缺失")
	}
}

// TestPxeConfig_OsSideSerializationGate —— C3：app.js 序列化必须按 OS-only 容器
// 判据排除不匹配侧字段；判据锚点 data-wb-os-only 与辅助函数不得缺失。
func TestPxeConfig_OsSideSerializationGate(t *testing.T) {
	jsRaw, err := FS.ReadFile("static/app.js")
	if err != nil {
		t.Fatalf("读取 app.js 失败: %v", err)
	}
	js := string(jsRaw)

	for _, want := range []string{
		"function profileFieldOsSide",
		"data-wb-os-only",
		"sideWin !== curWin",
	} {
		if !strings.Contains(js, want) {
			t.Fatalf("app.js 缺少 C3 序列化判据锚点 %q", want)
		}
	}
}
