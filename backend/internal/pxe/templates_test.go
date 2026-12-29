package pxe

// templates_test.go —— 协议级自测第 ④ 类（应答模板部分）：四份自研纯文本
// 模板的黄金快照 + 变量注入转义 + 复合整行占位符预替换 + 占位符检测 +
// 敏感键拒绝 + 脱敏红线。//go:embed 仅含自研纯文本；全部离线，零 GPL 二进制。
//
// 本轮新增：控制台预览（renderTemplate / Service.RenderTemplate）必须同样输出
// bootproto=dhcp + 带端口安装源 URL；复合整行值的注入字符必须 fail-closed。

import (
	"strconv"
	"strings"
	"testing"
)

func TestTemplates_ListAndEmbeddedText(t *testing.T) {
	list := ListTemplates()
	if len(list) != 4 {
		t.Fatalf("应恰有 4 份默认应答模板，得到 %d", len(list))
	}
	want := map[string]string{
		"kickstart": "answer", "preseed": "answer",
		"autoinstall": "answer", "unattend": "answer",
	}
	for _, e := range list {
		if want[e.Name] != e.Kind {
			t.Errorf("模板 %q kind 不符: %q", e.Name, e.Kind)
		}
		if e.Description == "" {
			t.Errorf("模板 %q 缺描述", e.Name)
		}
		// 每份模板都能从 embed.FS 读到非空纯文本（源文件恒为 <name>.txt）。
		if _, ok := templateExt[e.Name]; !ok {
			t.Fatalf("模板 %q 缺扩展名映射", e.Name)
		}
		txt, ok := templateText(e.Name + ".txt")
		if !ok || len(txt) == 0 {
			t.Fatalf("模板 %q 读不到嵌入文本", e.Name)
		}
		// embed 内容绝不内嵌真实凭据：敏感值必须是占位符。
		if strings.Contains(txt, "OOB_MASTER_KEY") || strings.Contains(txt, "BEGIN PRIVATE KEY") {
			t.Fatalf("模板 %q 含真实凭据标记", e.Name)
		}
	}
	if _, ok := templateText("does-not-exist.txt"); ok {
		t.Fatal("不存在的模板不得命中")
	}
	if _, ok := templateText("../../etc/passwd"); ok {
		t.Fatal("embed 路径穿越必须失败")
	}
}

func TestTemplates_RenderGoldenAllFour(t *testing.T) {
	// 默认变量集下渲染，产物确定性，逐字节黄金快照。
	for _, name := range []string{"kickstart", "preseed", "autoinstall", "unattend"} {
		b, err := renderTemplate(name, nil)
		if err != nil {
			t.Fatalf("renderTemplate(%s) 失败: %v", name, err)
		}
		golden(t, "golden_"+name+"."+templateExt[name], b)
		if err := assertNoPlaceholder(b); err != nil {
			t.Errorf("%s 产物残留占位符: %v", name, err)
		}
		s := string(b)
		for _, leak := range []string{
			"@@", "{{", "}}", "OOB_MASTER_KEY", "password_enc",
			"BEGIN PRIVATE KEY",
		} {
			if strings.Contains(s, leak) {
				t.Errorf("%s 产物泄漏 %q", name, leak)
			}
		}
		// 敏感值恒为固定占位文本（客户自备，工具绝不内嵌真实值）。
		if !strings.Contains(s, "__SET_BY_ADMIN__") {
			t.Errorf("%s 缺敏感值占位符 __SET_BY_ADMIN__", name)
		}
		if name == "kickstart" {
			// 麒麟 V10 comps 无 minimal environment（真实 id 为 minimal-environment，
			// 仅含 core 组）；写 @^minimal 会让 Anaconda 包安装阶段停在
			// "missing groups or modules: @minimal" 交互确认。必须输出跨发行版通用的 @core。
			// 逐行检查非注释行：注释里允许出现旧组名做说明，但真正下发的包组必须是 @core。
			hasCore := false
			for _, line := range strings.Split(s, "\n") {
				trimmed := strings.TrimSpace(line)
				if trimmed == "" || strings.HasPrefix(trimmed, "#") {
					continue
				}
				if trimmed == "@core" || strings.HasPrefix(trimmed, "@core ") {
					hasCore = true
				}
				if trimmed == "@^minimal" || trimmed == "@minimal" || strings.HasPrefix(trimmed, "@^minimal ") || strings.HasPrefix(trimmed, "@minimal ") {
					t.Errorf("kickstart 有效包组行不得为麒麟不存在的 minimal 组\n%s", s)
				}
			}
			if !hasCore {
				t.Errorf("kickstart 应含跨发行版最小安装组 @core\n%s", s)
			}
			// 新版预期：默认完全 DHCP + 带端口安装源 URL，不再是旧版静态行 / 缺端口假目录。
			for _, want := range []string{
				"network --bootproto=dhcp --hostname=oob-node",
				"url --url=http://127.0.0.1:" + strconv.Itoa(defaultHTTPPort) + "/iso/",
			} {
				if !strings.Contains(s, want) {
					t.Errorf("kickstart 黄金快照缺新版内容 %q", want)
				}
			}
			for _, bad := range []string{
				"--bootproto=static", "/iso/24.04", "url --url=http://127.0.0.1/iso",
			} {
				if strings.Contains(s, bad) {
					t.Errorf("kickstart 黄金快照仍含旧版错误 %q", bad)
				}
			}
		}
	}
}

func TestTemplates_RenderVariableWhitelistAndEscaping(t *testing.T) {
	// 合法非敏感变量覆盖生效：新版默认「完全 DHCP」+ 安装源 URL 必带端口，
	// 不再写死静态 IP、不再拼 /iso/<OS_VERSION> 假目录。
	b, err := renderTemplate("kickstart", map[string]string{
		"hostname":    "node-01",
		"os_version":  "9.3",
		"target_ip":   "10.0.0.5",
		"gateway":     "10.0.0.1",
		"next_server": "10.0.0.2",
		"http_port":   "18081",
	})
	if err != nil {
		t.Fatalf("合法变量应渲染成功: %v", err)
	}
	s := string(b)
	for _, want := range []string{
		"network --bootproto=dhcp --hostname=node-01",
		"url --url=http://10.0.0.2:18081/iso/",
		"__SET_BY_ADMIN__",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("渲染结果缺新版内容 %q\n%s", want, s)
		}
	}
	for _, bad := range []string{
		"--bootproto=static", "/iso/9.3", ":80/", "@@",
	} {
		if strings.Contains(s, bad) {
			t.Errorf("渲染结果含旧版/注入错误 %q\n%s", bad, s)
		}
	}
	// dhcp_mode=off：按原规格退化成静态行，目标 IP / 网关 / hostname 全部生效。
	b2, err := renderTemplate("kickstart", map[string]string{
		"dhcp_mode":   "off",
		"hostname":    "node-01",
		"target_ip":   "10.0.0.5",
		"gateway":     "10.0.0.1",
		"next_server": "10.0.0.2",
		"http_port":   "18081",
	})
	if err != nil {
		t.Fatalf("off 模式应渲染成功: %v", err)
	}
	s2 := string(b2)
	for _, want := range []string{
		"network --bootproto=static --ip=10.0.0.5 --netmask=255.255.255.0 --gateway=10.0.0.1 --nameserver=10.0.0.1 --hostname=node-01",
		"url --url=http://10.0.0.2:18081/iso/",
	} {
		if !strings.Contains(s2, want) {
			t.Errorf("off 模式缺内容 %q\n%s", want, s2)
		}
	}
	if strings.Contains(s2, "--bootproto=dhcp") || strings.Contains(s2, "@@") {
		t.Errorf("off 模式不应出现 DHCP/残留占位符\n%s", s2)
	}

	// 未知键 / 敏感键一律拒绝（口令/产品密钥/域凭据不接受用户输入）。
	rejectedKeys := []string{
		"root_password", "product_key", "domain_password", "password",
		"unknown", "ROOT_PASSWORD", "ADMIN_PASSWORD", "NETWORK_LINE", "IMGARGS_NET",
	}
	for _, k := range rejectedKeys {
		if _, err := renderTemplate("kickstart", map[string]string{k: "x"}); AsCode(err) != CodeTemplate {
			t.Errorf("键 %q 应归一 T-79（整行占位符绝不进白名单）", k)
		}
	}
	// 白名单键但含注入字符 → T-79。
	injections := []string{
		"node-01\nrootpw", "node;reboot", "node|sh", "node`id`",
		"${x}", "node\"x", "node\\x", "node x", "10.0.0.5;echo",
	}
	for _, inj := range injections {
		if _, err := renderTemplate("kickstart", map[string]string{"hostname": inj}); AsCode(err) != CodeTemplate {
			t.Errorf("hostname 注入 %q 应归一 T-79", inj)
		}
	}
	// 新增标量键的边界：端口必须是整数、dhcp_mode 只认三值、install_url 必须带端口 IPv4。
	for _, bad := range []string{"80;echo", "0", "65536", "abc", "80 "} {
		if _, err := renderTemplate("kickstart", map[string]string{"http_port": bad}); AsCode(err) != CodeTemplate {
			t.Errorf("http_port=%q 应归一 T-79", bad)
		}
	}
	for _, bad := range []string{"standalone\nip=dhcp", "proxy;reboot", "static", "", "DHCP"} {
		if _, err := renderTemplate("kickstart", map[string]string{"dhcp_mode": bad}); AsCode(err) != CodeTemplate {
			t.Errorf("dhcp_mode=%q 应归一 T-79", bad)
		}
	}
	for _, bad := range []string{
		"http://10.0.0.2/iso/",                       // 缺端口，绝不回落 80
		"http://example.com:8081/iso/",               // server 非 IPv4
		"http://10.0.0.2:8081/iso/@@ROOT_PASSWORD@@", // 占位符注入
		"http://10.0.0.2:8081/iso/x;reboot",          // 分号注入
		"http://10.0.0.2:8081/iso/ x",                // 空格注入
		"http://10.0.0.2:0/iso/",                     // 非法端口
	} {
		if _, err := renderTemplate("kickstart", map[string]string{"install_url": bad}); AsCode(err) != CodeTemplate {
			t.Errorf("install_url=%q 应归一 T-79", bad)
		}
	}
	// IP 类变量必须是 IPv4 字面量。
	for _, k := range []string{"target_ip", "gateway", "next_server"} {
		for _, bad := range []string{"example.com", "0.0.0.0", "::1", "999.1.1.1"} {
			if _, err := renderTemplate("preseed", map[string]string{k: bad}); AsCode(err) != CodeTemplate {
				t.Errorf("%s=%q 应归一 T-79", k, bad)
			}
		}
	}
	// 模板名不存在 → T-79。
	if _, err := renderTemplate("ghost", nil); AsCode(err) != CodeTemplate {
		t.Fatal("不存在的模板应归一 T-79")
	}
}

// TestTemplates_CompositeInjectionRejected 直接验证复合整行预替换的 fail-closed：
// 往复合变量塞 @@ / 空格 / 分号 / 换行 / 引号 / $ / 反斜杠 等片段，
// 必须返回错误，且输出中绝不出现注入片段。
func TestTemplates_CompositeInjectionRejected(t *testing.T) {
	// ① 复合占位符名字绝不进白名单：尝试从 vars 直接塞整行值一律 T-79。
	for _, k := range []string{"NETWORK_LINE", "IMGARGS_NET", "network_line", "imgargs_net"} {
		if _, err := renderTemplate("kickstart", map[string]string{k: "network --bootproto=dhcp --hostname=x;reboot"}); AsCode(err) != CodeTemplate {
			t.Errorf("键 %q 应归一 T-79（整行值绝不交给 substitute）", k)
		}
	}
	// ② 通用注入元字符对三个复合键都必须拒绝（@@ / 换行 / 引号 / ; / $ / 反斜杠 / 花括号 / 管道）。
	genericBad := []string{
		"network --bootproto=dhcp --hostname=oob-node @@ROOT_PASSWORD@@",
		"network --bootproto=dhcp --hostname=oob-node\nurl --url=http://evil/",
		"network --bootproto=dhcp --hostname=\"oob-node\"",
		"network --bootproto=dhcp --hostname=oob-node;reboot",
		"network --bootproto=dhcp --hostname=${x}",
		`network --bootproto=dhcp --hostname=oob-node\evil`,
		"ip=dhcp gw=1.1.1.1|reboot",
		"http://127.0.0.1:8081/iso/a@@b",
	}
	for _, key := range renderCompositeKeys {
		for _, bad := range genericBad {
			out, err := applyCompositePlaceholders("@@"+key+"@@", map[string]string{key: bad})
			if err == nil {
				t.Errorf("键 %q 注入 %q 未拒绝", key, bad)
				continue
			}
			if strings.Contains(out, bad) || strings.Contains(out, "@@") {
				t.Errorf("键 %q 注入 %q 泄漏进输出: %q", key, bad, out)
			}
		}
	}
	// ③ INSTALL_URL 是纯 URL：空格 / 缺端口 / 非 IPv4 / 分号 / 换行全部拒绝（输出不含注入片段）。
	for _, bad := range []string{
		"http://127.0.0.1:8081/iso/a b",
		"http://127.0.0.1/iso/",
		"http://example.com:8081/iso/",
		"http://127.0.0.1:8081/iso/x;reboot",
		"http://127.0.0.1:8081/iso/\nreboot",
		"http://127.0.0.1:8081/iso/a=b",
	} {
		out, err := applyCompositePlaceholders("@@INSTALL_URL@@", map[string]string{"INSTALL_URL": bad})
		if err == nil || strings.Contains(out, bad) || strings.Contains(out, "@@") {
			t.Errorf("INSTALL_URL 注入 %q 未 fail-closed: err=%v out=%q", bad, err, out)
		}
	}
	// ④ 喂给复合行的标量组件（hostname / target_ip / gateway）带注入字符 → T-79，
	//    且 compositeNetworkLine / compositeImgargsNet 绝不把注入片段拼进返回值。
	for _, inj := range []string{"node;reboot", "node\nrootpw", "node x", "${x}", "node\\x", "node|sh"} {
		if _, err := renderTemplate("kickstart", map[string]string{"hostname": inj}); AsCode(err) != CodeTemplate {
			t.Errorf("hostname 注入 %q 应归一 T-79", inj)
		}
		if got, err := compositeNetworkLine("standalone", "10.0.0.5", "10.0.0.1", inj); err == nil || strings.Contains(got, inj) {
			t.Errorf("compositeNetworkLine 未拒绝 hostname 注入 %q: err=%v got=%q", inj, err, got)
		}
	}
	for _, inj := range []string{"10.0.0.5;echo", "10.0.0.5\necho", "10.0.0.5 gw=1.1.1.1"} {
		for _, k := range []string{"target_ip", "gateway"} {
			vars := map[string]string{k: inj}
			if _, err := renderTemplate("kickstart", vars); AsCode(err) != CodeTemplate {
				t.Errorf("%s 注入 %q 应归一 T-79", k, inj)
			}
		}
		if got, err := compositeImgargsNet("off", inj, "10.0.0.1"); err == nil || strings.Contains(got, inj) {
			t.Errorf("compositeImgargsNet 未拒绝 target_ip 注入 %q: err=%v got=%q", inj, err, got)
		}
	}
	// ⑤ 不含复合占位符的模板：预替换必须严格 no-op（逐字相等）。
	plain := "#!ipxe\nkernel @@BASE_URL@@@@KERNEL@@\n"
	for _, name := range []string{"preseed", "autoinstall", "unattend"} {
		tpl, ok := templateText(name + ".txt")
		if !ok {
			t.Fatalf("模板 %q 读取失败", name)
		}
		got, err := applyCompositePlaceholders(tpl, map[string]string{
			"NETWORK_LINE": "network --bootproto=dhcp --hostname=oob-node",
			"IMGARGS_NET":  "ip=dhcp",
			"INSTALL_URL":  "http://127.0.0.1:8081/iso/",
		})
		if err != nil || got != tpl {
			t.Errorf("模板 %q 的复合预替换应 no-op: err=%v got=%q", name, err, got)
		}
	}
	if got, err := applyCompositePlaceholders(plain, map[string]string{"IMGARGS_NET": "ip=dhcp"}); err != nil || got != plain {
		t.Errorf("菜单模板无 IMGARGS_NET 占位符时应 no-op: err=%v got=%q", err, got)
	}
}

// TestTemplates_KickstartPreviewDefaults 证明「控制台模板预览/生成应答」生产路径
// 现在也输出 bootproto=dhcp + 带端口 URL（不再有静态 IP / 缺端口 /iso/SP3 假绿）。
func TestTemplates_KickstartPreviewDefaults(t *testing.T) {
	port := strconv.Itoa(defaultHTTPPort)
	full, err := resolveTemplateVars(nil)
	if err != nil {
		t.Fatalf("预览默认值解析失败: %v", err)
	}
	composites, err := compositeForRender(full)
	if err != nil {
		t.Fatalf("预览复合片段拼装失败: %v", err)
	}
	if composites["NETWORK_LINE"] != "network --bootproto=dhcp --hostname=oob-node" {
		t.Errorf("预览 network 行不符: %q", composites["NETWORK_LINE"])
	}
	if composites["IMGARGS_NET"] != "ip=dhcp" {
		t.Errorf("预览 imgargs 网络段不符: %q", composites["IMGARGS_NET"])
	}
	if composites["INSTALL_URL"] != "http://127.0.0.1:"+port+"/iso/" {
		t.Errorf("预览安装源 URL 不符: %q", composites["INSTALL_URL"])
	}

	b, err := renderTemplate("kickstart", nil)
	if err != nil {
		t.Fatalf("纯函数预览失败: %v", err)
	}
	s := string(b)
	for _, want := range []string{
		"network --bootproto=dhcp --hostname=oob-node",
		"url --url=http://127.0.0.1:" + port + "/iso/",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("纯函数预览缺 %q\n%s", want, s)
		}
	}
	for _, bad := range []string{"--bootproto=static", "/iso/24.04", "url --url=http://127.0.0.1/iso", "@@"} {
		if strings.Contains(s, bad) {
			t.Errorf("纯函数预览含旧版错误 %q\n%s", bad, s)
		}
	}

	// Service.RenderTemplate（E-60 控制台端点）落盘产物同样必须是新版内容。
	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.AssetDir = dir
	s2 := NewService(nil, nil, nil, nil, cfg)
	res, err := s2.RenderTemplate("kickstart", nil)
	if err != nil {
		t.Fatalf("Service.RenderTemplate(kickstart,nil) 失败: %v", err)
	}
	if !strings.Contains(res.Text, "network --bootproto=dhcp --hostname=oob-node") ||
		!strings.Contains(res.Text, "url --url=http://127.0.0.1:"+port+"/iso/") ||
		strings.Contains(res.Text, "--bootproto=static") ||
		strings.Contains(res.Text, "/iso/24.04") ||
		strings.Contains(res.Text, "@@") {
		t.Errorf("控制台生成的 generated/answer/*.ks 仍是旧版错误内容:\n%s", res.Text)
	}
	if res.Text != string(b) {
		t.Errorf("Service.RenderTemplate 与纯函数预览产物不一致")
	}
	if !strings.HasPrefix(res.Name, "generated/answer/kickstart-") {
		t.Errorf("控制台预览产物名不符: %q", res.Name)
	}
	// -v 下打印控制台预览产物的两条关键行，作为「预览面不再假绿」的可核对证据。
	for _, line := range strings.Split(res.Text, "\n") {
		if strings.HasPrefix(line, "network ") || strings.HasPrefix(line, "url --url=") {
			t.Logf("控制台预览产物 %s 关键行: %s", res.Name, line)
		}
	}
}

func TestTemplates_ServiceTemplatesAndRender(t *testing.T) {
	s := NewService(nil, nil, nil, nil, DefaultConfig())
	// Templates 只读清单，未启用亦可打开（控制台恒可打开，E-59）。
	list, err := s.Templates()
	if err != nil || len(list) != 4 {
		t.Fatalf("Templates 应返回 4 份: err=%v len=%d", err, len(list))
	}
	// RenderTemplate 落盘 + SHA256 + HMAC；产物正文与纯函数一致。
	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.AssetDir = dir
	s2 := NewService(nil, nil, nil, nil, cfg)
	res, err := s2.RenderTemplate("preseed", map[string]string{"hostname": "pxe-node"})
	if err != nil {
		t.Fatalf("RenderTemplate 失败: %v", err)
	}
	if res.Name == "" || len(res.Sha256) != 64 || len(res.HMACSHA256) != 64 || res.Text == "" {
		t.Fatalf("RenderTemplate 结果字段不全: %+v", res)
	}
	if !strings.Contains(res.Text, "pxe-node") {
		t.Fatal("渲染产物未注入 hostname")
	}
	pure, err := renderTemplate("preseed", map[string]string{"hostname": "pxe-node"})
	if err != nil || res.Text != string(pure) {
		t.Fatal("Service.RenderTemplate 与纯函数产物不一致")
	}
	if !s2.verifyHex([]byte(res.Text), res.HMACSHA256) {
		t.Fatal("RenderTemplate 的 HMAC 应可校验")
	}
	// 未知键 → T-79，不落盘。
	if _, err := s2.RenderTemplate("kickstart", map[string]string{"root_password": "hunter2"}); AsCode(err) != CodeTemplate {
		t.Fatal("敏感键应归一 T-79")
	}
	if _, err := s2.RenderTemplate("ghost", nil); AsCode(err) != CodeTemplate {
		t.Fatal("不存在的模板应归一 T-79")
	}
}
