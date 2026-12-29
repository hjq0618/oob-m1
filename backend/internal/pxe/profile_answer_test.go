package pxe

// profile_answer_test.go —— 结构化装机配置模板渲染与 SHA512-crypt 自测。
// 全部纯函数 / 临时目录，零端口绑定、零真实 GPL 二进制、零新增依赖。

import (
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// sha512Crypt 与 openssl passwd -6 的交叉验证向量（salt 固定，避免随机性）。
// 向量来源：本机 `openssl passwd -6 -salt <salt> <password>` 实测输出，
// 含 team-lead 独立复核提供的三条 'Hello world!' 向量。
func TestSHA512Crypt_OpenSSLVectors(t *testing.T) {
	cases := []struct{ password, salt, want string }{
		{"password", "abcdefghijklmnop", "$6$abcdefghijklmnop$0aenUFHf897F9u0tURIHOeACWajSuVGa7jgJGyq.DKZm/WXl/IZFvPbneFydBjomEOgM.Sh1m0L3KsS1.H5b//"},
		{"hello", "abcdefghijklmnop", "$6$abcdefghijklmnop$vRqpf9WzVv13MKJy4hd5jALhNQnt4y0RZsj0MrdHWdwA8G8gihD6oj69IwfuemaVekHG0M6jA5HNgthaIaLRR/"},
		{"Hello world!", "saltstring", "$6$saltstring$svn8UoSVapNtMuq1ukKS4tPQd8iKwSMHWjl/O817G3uBnIFNjnQJuesI68u4OTLiBFdcbYEdFCoEOfaS35inz1"},
		{"Hello world!", "abc123", "$6$abc123$cw53HBga5B3Fm8Ymhu2mw0hSV4sSIbJjXypJY7a/uOxiFDjXu3mkyzXaljtSLPcy6NaictWNuaFpRo1ETVtkr1"},
		{"Hello world!", "XYZ", "$6$XYZ$xTPhuHYVm.1twcTjNfXLQfyratnJiCGNp402frQBrGXyoHJPQm8boS6FM229twSRVieorQoZW6s0jcvmb/i/F."},
	}
	for _, tc := range cases {
		got, err := sha512Crypt(tc.password, tc.salt)
		if err != nil {
			t.Fatalf("sha512Crypt(%q, %q) 失败: %v", tc.password, tc.salt, err)
		}
		if got != tc.want {
			t.Fatalf("sha512Crypt(%q, %q)\n got=%s\nwant=%s", tc.password, tc.salt, got, tc.want)
		}
	}
	// 两次随机 salt 必须不同（禁止固定盐 / 可预测盐）。
	a, err := hashPasswordSHA512("same-password")
	if err != nil {
		t.Fatal(err)
	}
	b, err := hashPasswordSHA512("same-password")
	if err != nil {
		t.Fatal(err)
	}
	if a == b || !validCryptHash(a) || !validCryptHash(b) {
		t.Fatalf("随机 salt 失效: %q / %q", a, b)
	}
}

func profileVars() map[string]string {
	return map[string]string{
		"install_url": "http://192.168.17.5:8081/iso/abcdefabcdef/",
		"hostname":    "oob-node",
	}
}

func TestRenderProfileAnswer_AllSections(t *testing.T) {
	body := []byte(`{"__fmt":"profile","install_mode":"graphical","partition":"custom",` +
		`"custom_part":"part /boot --fstype=xfs --size=1024\npart pv.01 --size=1 --grow\nvolgroup vg0 pv.01\nlogvol / --fstype=xfs --name=root --vgname=vg0 --size=1 --grow",` +
		`"hostname":"node1","ip_mode":"static","static_ip":"192.168.17.222",` +
		`"gateway":"192.168.17.2","dns":"192.168.17.2","timezone":"Asia/Shanghai",` +
		`"ntp":"ntp.aliyun.com","desktop":"ukui","root_password":"S3cret!Pass"}`)
	got, err := renderProfileAnswer(body, profileVars())
	if err != nil {
		t.Fatalf("renderProfileAnswer 失败: %v", err)
	}
	wantLines := []string{
		"lang en_US.UTF-8",
		"keyboard us",
		"network --bootproto=static --ip=192.168.17.222 --gateway=192.168.17.2 " +
			"--nameserver=192.168.17.2 --netmask=255.255.255.0 --hostname=oob-node",
		"url --url=http://192.168.17.5:8081/iso/abcdefabcdef/",
		"graphical",
		"rootpw --iscrypted $6$",
		"firewall --disabled",
		"selinux --disabled",
		"bootloader --location=mbr",
		"clearpart --all --initlabel",
		"part /boot --fstype=xfs --size=1024",
		"part pv.01 --size=1 --grow",
		"volgroup vg0 pv.01",
		"logvol / --fstype=xfs --name=root --vgname=vg0 --size=1 --grow",
		"timezone Asia/Shanghai --utc --ntpservers=ntp.aliyun.com",
		"%packages",
		"@^kylin-desktop-environment",
		"%end",
		"%post",
	}
	text := string(got)
	for _, line := range wantLines {
		if !strings.Contains(text, line) {
			t.Fatalf("渲染结果缺行 %q:\n%s", line, text)
		}
	}
	if strings.Contains(text, "skipx") {
		t.Fatal("graphical 模式不得输出 skipx")
	}
	if strings.Contains(text, "autopart") {
		t.Fatal("custom 分区不得输出 autopart")
	}
	if strings.Contains(text, "S3cret!Pass") {
		t.Fatal("明文口令绝不能出现在渲染结果")
	}
	if err := assertNoPlaceholder(got); err != nil {
		t.Fatalf("残留占位符: %v", err)
	}
}

func TestRenderProfileAnswer_DefaultsAndIDempotentHash(t *testing.T) {
	enc, err := sha512Crypt("pw", "abcdefghijklmnop")
	if err != nil {
		t.Fatal(err)
	}
	// 只给必填口令，其余走保守默认；已加密口令不得二次哈希。
	body := []byte(`{"__fmt":"profile","root_password":"` + enc + `"}`)
	got, err := renderProfileAnswer(body, profileVars())
	if err != nil {
		t.Fatal(err)
	}
	text := string(got)
	for _, want := range []string{
		"network --bootproto=dhcp --hostname=oob-node",
		"text\nskipx\n",
		"rootpw --iscrypted " + enc,
		"part /boot --fstype=xfs --size=1024",
		"timezone UTC --utc",
		"@core",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("默认渲染缺 %q:\n%s", want, text)
		}
	}
}

func TestRenderProfileAnswer_LocaleKeyboardByFormat(t *testing.T) {
	cases := []struct {
		name string
		body string
		want []string
		deny []string
	}{
		{
			"kickstart 默认仍是 en_US / us",
			`{"__fmt":"profile","root_password":"Pw!2345"}`,
			[]string{"lang en_US.UTF-8\n", "keyboard us\n"},
			nil,
		},
		{
			"kickstart 中文 + cn",
			`{"__fmt":"profile","locale":"zh_CN.UTF-8","keyboard":"cn","root_password":"Pw!2345"}`,
			[]string{"lang zh_CN.UTF-8\n", "keyboard cn\n"},
			nil,
		},
		{
			"autoinstall 中文 + cn",
			`{"__fmt":"profile","target_os":"ubuntu","locale":"zh_CN.UTF-8","keyboard":"cn","root_password":"Pw!2345"}`,
			[]string{"  locale: zh_CN.UTF-8\n", "    layout: cn\n"},
			nil,
		},
		{
			"preseed 中文 + cn",
			`{"__fmt":"profile","target_os":"ubuntu","answer_format":"preseed","locale":"zh_CN.UTF-8","keyboard":"cn","root_password":"Pw!2345"}`,
			[]string{
				"d-i debian-installer/locale string zh_CN.UTF-8\n",
				"d-i keyboard-configuration/layoutcode string cn\n",
			},
			nil,
		},
		{
			// Windows：模板给了 locale 才写 International-Core，值必须是镜像自带的那套
			// （zh_CN.UTF-8 → zh-CN），否则首启会停在「区域/语言」页。
			"Windows 中文 + cn 写 International-Core",
			`{"__fmt":"profile","target_os":"windows","locale":"zh_CN.UTF-8","keyboard":"cn","root_password":"W!2345"}`,
			[]string{
				"Microsoft-Windows-International-Core",
				"<InputLocale>0804:00000804</InputLocale>",
				"<UILanguage>zh-CN</UILanguage>",
				"<SystemLocale>zh-CN</SystemLocale>",
				"<UserLocale>zh-CN</UserLocale>",
			},
			[]string{"en-US", "zh_CN.UTF-8", "layout: cn"},
		},
		{
			// 不给 locale 时保持旧产物：一个语言字符都不写（英文介质靠镜像默认）。
			"Windows 无 locale 不写语言组件",
			`{"__fmt":"profile","target_os":"windows","root_password":"W!2345"}`,
			[]string{"<ComputerName>"},
			[]string{"<InputLocale>", "<UILanguage>", "Microsoft-Windows-International-Core"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			text := assertRenderedLines(t, mustRenderProfile(t, []byte(tc.body)), tc.want, "Pw!2345")
			for _, bad := range tc.deny {
				if strings.Contains(text, bad) {
					t.Fatalf("%s 不应包含 %q:\n%s", tc.name, bad, text)
				}
			}
		})
	}
}

func TestRenderProfileAnswer_RejectsInjection(t *testing.T) {
	base := map[string]string{
		"__fmt": "profile", "install_mode": "text", "partition": "auto", "ip_mode": "dhcp",
		"hostname": "node1", "root_password": "pw", "desktop": "none",
	}
	tests := []struct {
		name, field, value string
	}{
		{"分区注入@@", "partition", "custom"}, // 下面 custom_part 单独给
		{"主机名空格", "hostname", "bad host"},
		{"时区分号", "timezone", "Asia/Shanghai;id"},
		{"时区花括号", "timezone", "{{bad}}"},
		{"语言注入", "locale", "zh_CN.UTF-8;id"},
		{"键盘换行", "keyboard", "us\nrm -rf /"},
		{"语言非白名单", "locale", "fr_FR.UTF-8"},
		{"键盘非白名单", "keyboard", "de"},
		{"NTP换行", "ntp", "ntp.aliyun.com\nrm -rf /"},
		{"桌面越权", "desktop", "gnome"},
		{"静态IP非法", "ip_mode", "static"},
	}
	for _, tc := range tests {
		fields := make(map[string]string, len(base)+2)
		for k, v := range base {
			fields[k] = v
		}
		fields[tc.field] = tc.value
		switch tc.name {
		case "分区注入@@":
			fields["custom_part"] = "part / @@INSTALL_URL@@"
		case "静态IP非法":
			fields["static_ip"] = "999.1.1.1"
			fields["gateway"] = "192.168.17.2"
			fields["dns"] = "192.168.17.2"
		}
		body, _ := jsonMarshalProfile(fields)
		if _, err := renderProfileAnswer(body, profileVars()); err == nil {
			t.Fatalf("%s 应被拒绝，实际渲染成功: %s", tc.name, body)
		}
	}
	// 空口令必须失败（不允许退化成默认 kickstart 的 __SET_BY_ADMIN__）。
	body, _ := jsonMarshalProfile(map[string]string{"__fmt": "profile"})
	if _, err := renderProfileAnswer(body, profileVars()); err == nil {
		t.Fatal("缺 root_password 必须失败")
	}
	// install_url 缺失/非法必须失败（绝不拼假 URL）。
	body, _ = jsonMarshalProfile(map[string]string{"__fmt": "profile", "root_password": "pw"})
	if _, err := renderProfileAnswer(body, map[string]string{}); err == nil {
		t.Fatal("缺 install_url 必须失败")
	}
}

// TestRenderProfileAnswer_InstallModeDerivedFromDesktop 钉死「安装方式控件删除后」的
// 内置规则：install_mode 字段保留兼容老 body，任意值都不报错、不生效；安装界面由
// desktop 推导——none → text + skipx；选了桌面（ukui/gnome/ubuntu-desktop）→ graphical，
// 不输出 skipx。老 body 带 install_mode=graphical + desktop=none 仍渲染 text。
func TestRenderProfileAnswer_InstallModeDerivedFromDesktop(t *testing.T) {
	cases := []struct {
		name      string
		install   string
		desktop   string
		os        string
		wantMode  string
		wantSkipx bool
	}{
		{"老body graphical + none 仍输出 text", "graphical", "none", "kylin", "text", true},
		{"老body text + ukui 输出 graphical", "text", "ukui", "kylin", "graphical", false},
		{"任意 install_mode 脏值不报错不生效", "bogus;rm -rf /", "none", "kylin", "text", true},
		{"gnome 桌面 graphical", "text", "gnome", "centos-rhel", "graphical", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"__fmt":"profile","target_os":"` + tc.os + `","install_mode":"` + tc.install + `",` +
				`"partition":"auto","ip_mode":"dhcp","desktop":"` + tc.desktop + `","root_password":"Pw!234567"}`)
			got, err := renderProfileAnswer(body, profileVars())
			if err != nil {
				t.Fatalf("%s 渲染失败: %v", tc.name, err)
			}
			text := string(got)
			if !strings.Contains(text, tc.wantMode+"\n") {
				t.Fatalf("%s 缺 %q 行:\n%s", tc.name, tc.wantMode, text)
			}
			if tc.wantSkipx != strings.Contains(text, "skipx\n") {
				t.Fatalf("%s skipx 断言不符:\n%s", tc.name, text)
			}
		})
	}
}

// TestRenderProfileAnswer_InstallModeIgnoredByUbuntuBranches 钉死：autoinstall 与
// preseed 分支不消费 install_mode 字段；两分支产物只随其它字段变化，install_mode
// 有无/取值都零影响（字段删除后行为对比用例）。注意口令哈希每次渲染用随机盐，
// 对比前先归一化 $6$ 哈希行，避免把随机盐差异误判成字段影响。
func TestRenderProfileAnswer_InstallModeIgnoredByUbuntuBranches(t *testing.T) {
	hashRe := regexp.MustCompile(`\$6\$[^\s"]+`)
	normalize := func(b []byte) string {
		return hashRe.ReplaceAllString(string(b), "$6$SALT")
	}
	for _, format := range []string{"", "preseed"} {
		base := `{"__fmt":"profile","target_os":"ubuntu","ip_mode":"dhcp","desktop":"none",` +
			`"root_password":"Auto!2345"`
		if format != "" {
			base += `,"answer_format":"` + format + `"`
		}
		bodyA := []byte(base + `}`)
		bodyB := []byte(base + `,"install_mode":"graphical"}`)
		a, errA := renderProfileAnswer(bodyA, profileVars())
		b, errB := renderProfileAnswer(bodyB, profileVars())
		if errA != nil || errB != nil {
			t.Fatalf("%s 分支渲染失败: errA=%v errB=%v", format, errA, errB)
		}
		if normalize(a) != normalize(b) {
			t.Fatalf("%s 分支产物随 install_mode 变化:\n--- 无字段 ---\n%s\n--- 带字段 ---\n%s", format, a, b)
		}
	}
}

// TestRenderProfileAnswer_RHEL6InstallAndZeroMbrLocked 锁住 RHEL6 世代兼容分支：
// anaconda 13 必须先写 install 声明本次装机、再叠加安装界面；zerombr 只在 el6 输出。
// 这两行不受 install_mode 内置化改动影响，逐字保持不变。
func TestRenderProfileAnswer_RHEL6InstallAndZeroMbrLocked(t *testing.T) {
	body := []byte(`{"__fmt":"profile","target_os":"centos-rhel","partition":"auto",` +
		`"ip_mode":"dhcp","desktop":"none","root_password":"Pw!234567"}`)
	vars := profileVars()
	vars["os_version"] = "6.10"
	got, err := renderProfileAnswer(body, vars)
	if err != nil {
		t.Fatalf("el6 渲染失败: %v", err)
	}
	text := string(got)
	lines := strings.Split(text, "\n")
	installIdx := -1
	modeIdx := -1
	for i, ln := range lines {
		if ln == "install" {
			installIdx = i
		}
		if ln == "text" || ln == "graphical" {
			modeIdx = i
		}
	}
	if installIdx < 0 {
		t.Fatalf("el6 必须输出 install 行:\n%s", text)
	}
	if modeIdx < 0 || installIdx > modeIdx {
		t.Fatalf("install 必须在安装界面行之前: install=%d mode=%d\n%s", installIdx, modeIdx, text)
	}
	if !strings.Contains(text, "zerombr\n") {
		t.Fatalf("el6 必须输出 zerombr:\n%s", text)
	}

	// RHEL7+ 不输出 install/zerombr。
	body7 := []byte(`{"__fmt":"profile","target_os":"centos-rhel","partition":"auto",` +
		`"ip_mode":"dhcp","desktop":"none","root_password":"Pw!234567"}`)
	vars7 := profileVars()
	vars7["os_version"] = "7.9"
	got7, err := renderProfileAnswer(body7, vars7)
	if err != nil {
		t.Fatalf("el7 渲染失败: %v", err)
	}
	text7 := string(got7)
	if strings.Contains(text7, "zerombr\n") {
		t.Fatalf("el7 不得输出 zerombr:\n%s", text7)
	}
}

// TestRenderProfileAnswer_DefaultTargetByDesktop 钉死 DEF-2：%post 的默认 target 随
// desktop 推导——none 落 multi-user.target（不启用图形），桌面落 graphical.target
// （含麒麟/UOS，见 2026-11 变更）；RHEL6 既有 install/zerombr 与 inittab 分支不变。
func TestRenderProfileAnswer_DefaultTargetByDesktop(t *testing.T) {
	render := func(os, desktop, osVer string) string {
		body := []byte(`{"__fmt":"profile","target_os":"` + os + `","partition":"auto",` +
			`"ip_mode":"dhcp","desktop":"` + desktop + `","root_password":"Pw!234567"}`)
		vars := profileVars()
		if osVer != "" {
			vars["os_version"] = osVer
		}
		got, err := renderProfileAnswer(body, vars)
		if err != nil {
			t.Fatalf("%s/%s 渲染失败: %v", os, desktop, err)
		}
		return string(got)
	}

	t.Run("none 落 multi-user 不启用图形", func(t *testing.T) {
		text := render("centos-rhel", "none", "7.9")
		if !strings.Contains(text, "multi-user.target") {
			t.Fatalf("none 应落 multi-user.target:\n%s", text)
		}
		if strings.Contains(text, "graphical.target") {
			t.Fatalf("none 不得出现 graphical.target:\n%s", text)
		}
		if !strings.Contains(text, "text\n") || !strings.Contains(text, "skipx\n") {
			t.Fatalf("none 安装界面应为 text + skipx:\n%s", text)
		}
	})

	t.Run("gnome 落 graphical", func(t *testing.T) {
		text := render("centos-rhel", "gnome", "7.9")
		if !strings.Contains(text, "graphical.target") {
			t.Fatalf("gnome 应落 graphical.target:\n%s", text)
		}
		if strings.Contains(text, "multi-user.target") {
			t.Fatalf("gnome 不得出现 multi-user.target:\n%s", text)
		}
	})

	t.Run("ukui/kylin 落 graphical", func(t *testing.T) {
		// 2026-11 变更：麒麟/UOS 桌面装机同样要显式落 graphical.target。
		// kickstart 的 graphical 只作用于安装界面，不改装后系统的运行级；
		// UOS 20 / 麒麟 V10 都是 systemd，漏写会装完只进文本登录。
		text := render("kylin", "ukui", "")
		if !strings.Contains(text, "@^kylin-desktop-environment\n") {
			t.Fatalf("ukui 应装 kylin 桌面环境:\n%s", text)
		}
		if !strings.Contains(text, "graphical.target") {
			t.Fatalf("kylin 桌面应写 graphical.target:\n%s", text)
		}
		if strings.Contains(text, "multi-user.target") {
			t.Fatalf("kylin 桌面不得落 multi-user.target:\n%s", text)
		}
	})

	t.Run("ukui/uos 装工作站环境并落 graphical", func(t *testing.T) {
		text := render("uos", "ukui", "20")
		if !strings.Contains(text, "@^workstation-product-environment\n") {
			t.Fatalf("UOS 桌面应装 workstation-product-environment:\n%s", text)
		}
		if strings.Contains(text, "@^kylin-desktop-environment") {
			t.Fatalf("UOS 不得沿用麒麟环境 id（comps 里不存在）:\n%s", text)
		}
		if !strings.Contains(text, "graphical.target") {
			t.Fatalf("UOS 桌面应写 graphical.target:\n%s", text)
		}
	})

	t.Run("RHEL6 gnome 既有 inittab 分支不变", func(t *testing.T) {
		text := render("centos-rhel", "gnome", "6.10")
		if !strings.Contains(text, "install\n") || !strings.Contains(text, "zerombr\n") {
			t.Fatalf("el6 既有 install/zerombr 行丢失:\n%s", text)
		}
		if !strings.Contains(text, "sed -i 's/^id:3:initdefault:/id:5:initdefault:/' /etc/inittab") {
			t.Fatalf("el6 桌面 inittab id:5 分支丢失:\n%s", text)
		}
	})
}

// jsonMarshalProfile 用标准库生成紧凑 JSON（测试夹具，与前端 JSON.stringify 同形）。
func jsonMarshalProfile(fields map[string]string) ([]byte, error) {
	return json.Marshal(fields)
}

func TestIsValidCryptHash_RejectsPrefixOnlyPlaintext(t *testing.T) {
	real, err := sha512Crypt("pw", "abcdefghijklmnop")
	if err != nil {
		t.Fatal(err)
	}
	if !IsValidCryptHash(real) {
		t.Fatalf("规范 $6$ 密文应被判真: %s", real)
	}
	for _, fake := range []string{"", "pw", "$6$", "$6$MySecretPlaintext", "$6$abc$short"} {
		if IsValidCryptHash(fake) {
			t.Fatalf("非规范密文不得判真: %q", fake)
		}
	}
}

func TestIsProfileAnswerBody_BypassPayloadDetection(t *testing.T) {
	// Web 层脱敏复用本函数，检测口径必须与渲染侧一致：以下绕过 payload 均须判 true。
	cases := []struct{ name, body string }{
		{"Unicode转义键", `{"\u005f\u005ffmt":"profile","root_password":"SECRET"}`},
		{"大写FMT", `{"__FMT":"profile","root_password":"SECRET"}`},
		{"混合大小写", `{"__Fmt":"profile","root_password":"SECRET"}`},
		{"重复root_password", `{"__fmt":"profile","root_password":"SECRET","root_password":"$6$abc"}`},
		{"尾部畸形JSON", `{"__fmt":"profile","root_password":"SECRET",}`},
	}
	for _, tc := range cases {
		if !IsProfileAnswerBody([]byte(tc.body)) {
			t.Fatalf("%s 应被判为 profile: %s", tc.name, tc.body)
		}
	}
}

func TestProfileAnswer_DetectionAndLegacyText(t *testing.T) {
	if !isProfileAnswerBody([]byte(`{"x":1, "__fmt":"profile"}`)) {
		t.Fatal("宽松 JSON 标记应识别为 profile")
	}
	if !isProfileAnswerBody([]byte(`{"__fmt": "profile", "root_password": "p"}`)) {
		t.Fatal("带空格的 JSON 标记应识别为 profile")
	}
	if isProfileAnswerBody([]byte("lang en_US.UTF-8\nrootpw --plaintext @@ROOT_PASSWORD@@")) {
		t.Fatal("老纯文本 body 不得误判为 profile")
	}
	vars := profileVars()
	vars["http_port"] = "8081"
	vars["dhcp_mode"] = "proxy"
	vars["target_ip"] = "192.168.17.222"
	vars["gateway"] = "192.168.17.2"
	legacy := []byte("# legacy answer body\n@@HOSTNAME@@\n@@INSTALL_URL@@\n")
	got, err := renderAnswerBody(legacy, vars)
	if err != nil {
		t.Fatal(err)
	}
	want := "# legacy answer body\noob-node\nhttp://192.168.17.5:8081/iso/abcdefabcdef/\n"
	if string(got) != want {
		t.Fatalf("纯文本渲染回归:\n got=%q\nwant=%q", got, want)
	}
}

func TestPrepareInstall_ProfileBodyHashesPasswordAndWritesNoPlaintext(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)
	const plain = "Admin!2345"
	body := `{"__fmt":"profile","install_mode":"text","partition":"auto",` +
		`"hostname":"node1","ip_mode":"dhcp","desktop":"ukui",` +
		`"timezone":"Asia/Shanghai","ntp":"ntp.aliyun.com","root_password":"` + plain + `"}`
	in := defaultInstallInput()
	in.AnswerBody = body
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("PrepareInstall(profile) 失败: %v", err)
	}
	answer := readInstallArtifact(t, dir, plan.AnswerName)
	for _, src := range []string{answer, plan.Preview, plan.Summary} {
		if strings.Contains(src, plain) {
			t.Fatalf("明文口令泄漏到产物/返回值: %q", src)
		}
	}
	if !strings.Contains(answer, "rootpw --iscrypted $6$") ||
		!strings.Contains(answer, "@^kylin-desktop-environment") ||
		!strings.Contains(answer, "timezone Asia/Shanghai --utc --ntpservers=ntp.aliyun.com") {
		t.Fatalf("profile 产物内容不符:\n%s", answer)
	}
	if err := assertNoPlaceholder([]byte(answer)); err != nil {
		t.Fatal(err)
	}
}

// ---- 结构化应答多格式扩展：kickstart / autoinstall / preseed / unattend ----

// assertRenderedLines 逐行断言关键产物行存在，并统一检查无占位符 / 无指定明文。
func assertRenderedLines(t *testing.T, got []byte, lines []string, plain string) string {
	t.Helper()
	text := string(got)
	for _, line := range lines {
		if !strings.Contains(text, line) {
			t.Fatalf("渲染结果缺行 %q:\n%s", line, text)
		}
	}
	if plain != "" && strings.Contains(text, plain) {
		t.Fatalf("明文口令泄漏到渲染结果: %s", text)
	}
	if err := assertNoPlaceholder(got); err != nil {
		t.Fatalf("残留占位符: %v\n%s", err, text)
	}
	return text
}

func TestRenderProfileAnswer_FormPartitionsNoLVM(t *testing.T) {
	body := []byte(`{"__fmt":"profile","target_os":"kylin","install_mode":"graphical",` +
		`"ip_mode":"dhcp","hostname":"node1","timezone":"Asia/Shanghai",` +
		`"desktop":"ukui","root_size":"20","boot_size":"1","swap_size":"2",` +
		`"home_size":"10","lvm":false,"root_password":"S3cret!Pass"}`)
	text := assertRenderedLines(t, mustRenderProfile(t, body), []string{
		"part /boot --fstype=xfs --size=1024",
		"part swap --fstype=swap --size=2048",
		"part / --fstype=xfs --size=20480\n", // home>0 时根分区不得 --grow
		"part /home --fstype=xfs --size=10240",
		"rootpw --iscrypted $6$",
		"@^kylin-desktop-environment",
	}, "S3cret!Pass")
	if strings.Contains(text, "autopart") || strings.Contains(text, "--grow") {
		t.Fatalf("非 LVM + 固定分区不应有 autopart / --grow:\n%s", text)
	}
}

func TestRenderProfileAnswer_FormPartitionsLVMAndOSDegradation(t *testing.T) {
	// LVM 开：root_size=0、VG 内另有固定 swap/home → 根分区给 1GB 基线后 --grow；
	// 不得输出裸 --grow（anaconda 要求 logvol 带 --size/--percent/--useexisting）。
	body := []byte(`{"__fmt":"profile","target_os":"uos","lvm":true,` +
		`"root_size":"0","boot_size":"2","swap_size":"1","home_size":"8",` +
		`"root_password":"Lvm!2345"}`)
	assertRenderedLines(t, mustRenderProfile(t, body), []string{
		"part /boot --fstype=xfs --size=2048",
		"part pv.01 --size=1 --grow",
		"volgroup vg0 pv.01",
		"logvol / --vgname=vg0 --size=1024 --grow --name=root",
		"logvol swap --vgname=vg0 --size=1024 --name=swap",
		"logvol /home --vgname=vg0 --size=8192 --name=home",
	}, "Lvm!2345")

	// centos-rhel 走 @core：ukui 在新规则下只允许 kylin/uos（选错组合直接 T-79），
	// 这里用 none 验证空 size + 0 size → 根分区 --grow，不创建 swap/home。
	body = []byte(`{"__fmt":"profile","target_os":"centos-rhel","desktop":"none",` +
		`"root_size":"0","boot_size":"","swap_size":"0","home_size":"0",` +
		`"root_password":"Core!2345"}`)
	text := assertRenderedLines(t, mustRenderProfile(t, body), []string{
		"part /boot --fstype=xfs --size=1024", // boot 空值默认 1
		"part / --fstype=xfs --grow",
		"@core\n",
	}, "Core!2345")
	if strings.Contains(text, "@^kylin-desktop-environment") ||
		strings.Contains(text, "swap") || strings.Contains(text, "/home") {
		t.Fatalf("centos-rhel 降级 / 零分区项不符:\n%s", text)
	}
}

func TestRenderProfileAnswer_OpenEulerCoreOnly(t *testing.T) {
	// openEuler 默认不带桌面：即使 body 只写 none，也必须只出 @core，
	// 绝不能沿用 centos-rhel 的 gnome-desktop-environment（openEuler comps 无该 environment）。
	body := []byte(`{"__fmt":"profile","target_os":"openeuler","desktop":"none",` +
		`"partition_mode":"auto_plain","ip_mode":"dhcp","hostname":"euler-node",` +
		`"root_password":"Euler!2345"}`)
	text := assertRenderedLines(t, mustRenderProfile(t, body), []string{
		"part /boot --fstype=xfs --size=1024",
		"@core\n",
	}, "Euler!2345")
	if strings.Contains(text, "authconfig") {
		t.Fatalf("openEuler kickstart 不得含已移除的 authconfig:\n%s", text)
	}
	if strings.Contains(text, "gnome") || strings.Contains(text, "@^") {
		t.Fatalf("openEuler 不应输出任何桌面组/环境:\n%s", text)
	}
}

func TestRenderProfileAnswer_OpenEulerRejectsDesktop(t *testing.T) {
	// openEuler 只允许 none；gnome/ukui 等任何图形桌面都必须 T-79，不能生成装不上的包组。
	for _, desktop := range []string{"gnome", "ukui"} {
		body := []byte(`{"__fmt":"profile","target_os":"openeuler","desktop":"` + desktop + `",` +
			`"root_password":"Euler!2345"}`)
		if _, err := renderProfileAnswer(body, profileVars()); err == nil || AsCode(err) != CodeTemplate {
			t.Fatalf("openEuler + %s 应返回 T-79，实际 err=%v", desktop, err)
		}
	}
}

func TestRenderProfileAnswer_LVMRootFillsVolumeGroup(t *testing.T) {
	// 无固定 swap/home、根分区用满卷组：必须显式 --percent=100，不得裸 --grow。
	body := []byte(`{"__fmt":"profile","target_os":"kylin","lvm":true,` +
		`"root_size":"0","boot_size":"1","swap_size":"0","home_size":"0",` +
		`"root_password":"Pct!2345"}`)
	text := assertRenderedLines(t, mustRenderProfile(t, body), []string{
		"part pv.01 --size=1 --grow",
		"volgroup vg0 pv.01",
		"logvol / --vgname=vg0 --percent=100 --grow --name=root",
	}, "Pct!2345")
	if strings.Contains(text, "--grow --name=root") && !strings.Contains(text, "--percent=100") {
		t.Fatalf("根分区不得裸 --grow:\n%s", text)
	}
}

func TestRenderProfileAnswer_LVMRootFixedWhenHomePresent(t *testing.T) {
	// 另有固定 /home：根分区给固定大小，不带 --grow，避免抢占 /home 空间。
	body := []byte(`{"__fmt":"profile","target_os":"kylin","lvm":true,` +
		`"root_size":"20","boot_size":"1","swap_size":"2","home_size":"8",` +
		`"root_password":"Home!2345"}`)
	text := assertRenderedLines(t, mustRenderProfile(t, body), []string{
		"logvol / --vgname=vg0 --size=20480 --name=root",
		"logvol swap --vgname=vg0 --size=2048 --name=swap",
		"logvol /home --vgname=vg0 --size=8192 --name=home",
	}, "Home!2345")
	if strings.Contains(text, "root --vgname=vg0 --size=20480 --grow") {
		t.Fatalf("存在固定 /home 时根分区不应 --grow:\n%s", text)
	}
}

func TestRenderProfileAnswer_RejectsBareGrowLogvol(t *testing.T) {
	// 手写 logvol 裸 --grow（无 --size/--percent/--useexisting）必须 T-79 拒绝，
	// 不得把会被 anaconda 判 "No size given for logical volume" 的片段下发。
	body := []byte(`{"__fmt":"profile","target_os":"kylin","partition":"custom",` +
		`"custom_part":"part pv.01 --size=1 --grow\nvolgroup vg0 pv.01\nlogvol / --vgname=vg0 --grow --name=root",` +
		`"root_password":"Bare!2345"}`)
	_, err := renderProfileAnswer([]byte(body), profileVars())
	if err == nil || AsCode(err) != CodeTemplate {
		t.Fatalf("裸 --grow 的 logvol 应返回 T-79，实际 err=%v", err)
	}
}

func TestRenderProfileAnswer_Autoinstall(t *testing.T) {
	body := []byte(`{"__fmt":"profile","target_os":"ubuntu","ip_mode":"static",` +
		`"static_ip":"192.168.17.222","gateway":"192.168.17.2","dns":"192.168.17.2",` +
		`"hostname":"ubuntu-node","timezone":"Asia/Shanghai","lvm":true,` +
		`"root_password":"Auto!2345"}`)
	assertRenderedLines(t, mustRenderProfile(t, body), []string{
		"#cloud-config\nautoinstall:\n",
		"  version: 1",
		"  interactive-sections: []",
		"  timezone: Asia/Shanghai",
		`    hostname: "oob-node"`,
		`    password: "$6$`,
		"          - 192.168.17.222/24",
		"          - to: default",
		"            via: 192.168.17.2",
		"            - 192.168.17.2",
		"      - type: lvm_volgroup",
		"        name: vg0",
		"        devices: [part-pv]",
		"  shutdown: reboot",
		"分区由 PartitionPlan 序列化",
	}, "Auto!2345")
	if strings.Contains(string(mustRenderProfile(t, body)), "fstype: lvm") {
		t.Fatalf("autoinstall 的 PV 不得用 format 表达，否则 subiquity 读 Filesystem.size 会崩")
	}

	// 默认 DHCP + lvm=false → dhcp4 + direct layout。
	body = []byte(`{"__fmt":"profile","target_os":"ubuntu","root_password":"Auto!2345"}`)
	text := assertRenderedLines(t, mustRenderProfile(t, body), []string{
		"        dhcp4: true",
		"        ptable: msdos",
		"        grub_device: true",
	}, "Auto!2345")
	if strings.Contains(text, "action-based") || strings.Contains(text, "autopart") {
		t.Fatalf("autoinstall 不得手写 action config / kickstart 指令:\n%s", text)
	}
	// T-139：curtin 的对齐表只认 msdos/gpt，kickstart 语义的 mbr 不得下发。
	if strings.Contains(text, "ptable: mbr") {
		t.Fatalf("autoinstall 产物不得出现 ptable: mbr（curtin 会 KeyError）:\n%s", text)
	}

	// UEFI：ESP 必须有 flag: boot + grub_device: true 并挂到 /boot/efi，
	// 否则 subiquity 报 did not create needed bootloader partition。
	uefi := `{"__fmt":"profile","target_os":"ubuntu","firmware":"uefi",` +
		`"root_password":"Auto!2345"}`
	uefiText := assertRenderedLines(t, mustRenderProfile(t, []byte(uefi)), []string{
		"        ptable: gpt",
		"        id: part-esp",
		"        flag: boot",
		"        grub_device: true",
		"        path: /boot/efi",
		"        path: swap",
	}, "Auto!2345")
	// 已证伪的死修复：late-commands 在 /target chroot 内执行，改不到安装器
	// live 环境的 cdrom.mount，不能再写进产物（装完自启改由 BMC 复位收尾）。
	if strings.Contains(uefiText, "umount") {
		t.Fatalf("产物不得再出现 umount /cdrom（无效修复）:\n%s", uefiText)
	}
	if strings.Contains(uefiText, "ptable: mbr") {
		t.Fatalf("UEFI 产物不得出现 ptable: mbr:\n%s", uefiText)
	}

	// 自检函数本身：把产物改坏后必须报 T-139。
	plan, err := BuildPartitionPlan(profileConfig{TargetOS: "ubuntu", Firmware: "uefi",
		PartitionMode: PartitionAutoPlain}, FamilyUbuntuAuto, FirmwareUEFI)
	if err != nil {
		t.Fatalf("构造 UEFI 计划失败: %v", err)
	}
	lines := autoinstallPlanStorageLines(plan)
	if err := validateAutoinstallStorage(plan, lines); err != nil {
		t.Fatalf("正常 UEFI 产物不应报错: %v", err)
	}
	bad := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.TrimSpace(line) == "grub_device: true" && strings.Contains(strings.Join(bad, "\n"), "id: part-esp") {
			continue // 去掉 ESP 的 grub_device
		}
		bad = append(bad, line)
	}
	if err := validateAutoinstallStorage(plan, bad); AsCode(err) != CodePartitionCurtinStorage {
		t.Fatalf("ESP 缺 grub_device 应 T-139，实际 err=%v", err)
	}
	mbrLines := append([]string{"        ptable: mbr"}, lines...)
	if err := validateAutoinstallStorage(plan, mbrLines); AsCode(err) != CodePartitionCurtinStorage {
		t.Fatalf("ptable: mbr 应 T-139，实际 err=%v", err)
	}
	// swap 只 format 不 mount（旧缺陷）必须被自检拦下。
	noSwap := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.TrimSpace(line) == "path: swap" {
			continue
		}
		noSwap = append(noSwap, line)
	}
	if err := validateAutoinstallStorage(plan, noSwap); AsCode(err) != CodePartitionCurtinStorage {
		t.Fatalf("swap 缺 path: swap 应 T-139，实际 err=%v", err)
	}

	// advanced 片段自带 ptable: mbr 时同样拒绝。
	adv := `{"__fmt":"profile","target_os":"ubuntu","partition_mode":"advanced",` +
		`"custom_storage":"storage:\n  config:\n    - ptable: mbr",` +
		`"root_password":"Auto!2345"}`
	if _, err := renderProfileAnswer([]byte(adv), profileVars()); AsCode(err) != CodePartitionCurtinStorage {
		t.Fatalf("advanced 片段 ptable: mbr 应 T-139，实际 err=%v", err)
	}
}

// 非 /24：模板显式 netmask 必须进入四种应答格式；旧 body 无 netmask 时仍 /24。
func TestRenderProfileAnswer_NetmaskByFormat(t *testing.T) {
	kick := `{"__fmt":"profile","target_os":"kylin","hostname":"n1","ip_mode":"static",` +
		`"static_ip":"192.168.16.5","netmask":"255.255.252.0","gateway":"192.168.16.1",` +
		`"dns":"192.168.16.1","root_password":"Net!2345"}`
	assertRenderedLines(t, mustRenderProfile(t, []byte(kick)), []string{
		"network --bootproto=static --ip=192.168.16.5 --gateway=192.168.16.1 " +
			"--nameserver=192.168.16.1 --netmask=255.255.252.0 --hostname=oob-node",
	}, "Net!2345")

	auto := `{"__fmt":"profile","target_os":"ubuntu","ip_mode":"static",` +
		`"static_ip":"192.168.16.5","netmask":"255.255.252.0","gateway":"192.168.16.1",` +
		`"dns":"192.168.16.1","hostname":"u1","root_password":"Net!2345"}`
	assertRenderedLines(t, mustRenderProfile(t, []byte(auto)), []string{
		"          - 192.168.16.5/22",
	}, "Net!2345")

	seed := `{"__fmt":"profile","target_os":"ubuntu","answer_format":"preseed","ip_mode":"static",` +
		`"static_ip":"192.168.16.5","netmask":"255.255.252.0","gateway":"192.168.16.1",` +
		`"dns":"192.168.16.1","hostname":"d1","root_password":"Net!2345"}`
	assertRenderedLines(t, mustRenderProfile(t, []byte(seed)), []string{
		"d-i netcfg/get_netmask string 255.255.252.0",
	}, "Net!2345")

	win := `{"__fmt":"profile","target_os":"windows","ip_mode":"static",` +
		`"static_ip":"192.168.16.5","netmask":"255.255.252.0","gateway":"192.168.16.1",` +
		`"dns":"192.168.16.1","hostname":"w1","root_password":"Net!2345"}`
	assertRenderedLines(t, mustRenderProfile(t, []byte(win)), []string{
		`<IpAddress Address="192.168.16.5/22"/>`,
	}, "Net!2345")

	// 旧 body 没有 netmask：仍按 /24；若调用方给了准入掩码，则用它。
	legacy := `{"__fmt":"profile","target_os":"kylin","hostname":"n1","ip_mode":"static",` +
		`"static_ip":"192.168.16.5","gateway":"192.168.16.1","dns":"192.168.16.1",` +
		`"root_password":"Net!2345"}`
	assertRenderedLines(t, mustRenderProfile(t, []byte(legacy)), []string{
		"--netmask=255.255.255.0",
	}, "Net!2345")

	vars := profileVars()
	vars["netmask"] = "255.255.252.0"
	got, err := renderProfileAnswer([]byte(legacy), vars)
	if err != nil {
		t.Fatalf("准入掩码回退渲染失败: %v", err)
	}
	if !strings.Contains(string(got), "--netmask=255.255.252.0") {
		t.Fatalf("模板未填掩码时应采用准入掩码:\n%s", got)
	}
}

func TestRenderProfileAnswer_RejectsInvalidNetmask(t *testing.T) {
	for _, mask := range []string{"24", "255.0.255.0", "0.0.0.0", "255.255.255.255", "255.255.255.00", "255.255.255.128/25"} {
		body := `{"__fmt":"profile","target_os":"kylin","hostname":"n1","ip_mode":"static",` +
			`"static_ip":"192.168.16.5","netmask":"` + mask + `","gateway":"192.168.16.1",` +
			`"dns":"192.168.16.1","root_password":"Net!2345"}`
		if _, err := renderProfileAnswer([]byte(body), profileVars()); err == nil || AsCode(err) != CodeTemplate {
			t.Errorf("非法掩码 %q 应返回 T-79，实际 err=%v", mask, err)
		}
	}
}

func TestRenderProfileAnswer_DebianPreseed(t *testing.T) {
	body := []byte(`{"__fmt":"profile","target_os":"debian",` +
		`"ip_mode":"static","static_ip":"192.168.17.222","netmask":"255.255.252.0",` +
		`"gateway":"192.168.17.2","dns":"192.168.17.2","hostname":"deb-node",` +
		`"timezone":"Asia/Shanghai","desktop":"none","root_password":"Deb!2345"}`)
	text := assertRenderedLines(t, mustRenderProfile(t, body), []string{
		"d-i debian-installer/locale string en_US.UTF-8",
		"d-i netcfg/get_ipaddress string 192.168.17.222",
		"d-i netcfg/get_netmask string 255.255.252.0",
		"d-i mirror/http/hostname string 192.168.17.5:8081",
		"d-i mirror/http/directory string /iso/abcdefabcdef/",
		"d-i debian-installer/allow_unauthenticated boolean false",
		"d-i debian-installer/keymap string us",
		"d-i keyboard-configuration/xkb-keymap select us",
		"d-i netcfg/hostname string oob-node",
		"d-i apt-setup/use_mirror boolean false",
		"d-i apt-setup/local0/repository string http://192.168.17.5:8081/iso/abcdefabcdef/ bookworm main",
		"d-i apt-setup/local0/key string http://192.168.17.5:8081/iso/abcdefabcdef/oob-repo-key.asc",
		"d-i grub-installer/bootdev string /dev/sda",
		"d-i grub-installer/only_debian boolean true",
		"tasksel tasksel/first multiselect standard",
		"d-i pkgsel/include string openssh-server",
	}, "Deb!2345")
	// late_command 现在是「回写主机名 + 静态网络兜底」的复合行（B7-c），
	// 整行内容随地址/DNS 变化，这里只锁前缀与关键片段。
	if !strings.Contains(text, "d-i preseed/late_command string in-target sh -c 'echo oob-node > /etc/hostname; hostname oob-node;") {
		t.Fatalf("Debian preseed 的 late_command 必须以主机名回写开头:\n%s", text)
	}
	if !strings.Contains(text, "/usr/share/keyrings/archive.gpg") ||
		!strings.Contains(text, "oob-repo-key.gpg") {
		t.Fatalf("Debian preseed 必须把二进制公钥注入安装器 archive.gpg（否则 net-retriever 报 No public key）:\n%s", text)
	}
	for _, bad := range []string{"ubuntu-desktop", "casper", "subiquity", "inst.ks"} {
		if strings.Contains(text, bad) {
			t.Fatalf("Debian preseed 不应包含 Ubuntu/RHEL 专属内容 %q:\n%s", bad, text)
		}
	}

	// 桌面模式用 Debian task，不得出现 ubuntu-desktop。
	desktop := []byte(`{"__fmt":"profile","target_os":"debian","desktop":"debian-desktop",` +
		`"root_password":"Deb!2345"}`)
	assertRenderedLines(t, mustRenderProfile(t, desktop), []string{
		"tasksel tasksel/first multiselect standard, desktop",
	}, "Deb!2345")

	// Debian 只有 preseed；显式写 autoinstall 必须 T-79，而不是静默落回 kickstart。
	bad := []byte(`{"__fmt":"profile","target_os":"debian","answer_format":"autoinstall",` +
		`"root_password":"Deb!2345"}`)
	if _, err := renderProfileAnswer(bad, profileVars()); AsCode(err) != CodeTemplate {
		t.Fatalf("Debian+autoinstall 应返回 T-79，实际 %v", err)
	}
}

func TestRenderProfileAnswer_Preseed(t *testing.T) {
	body := []byte(`{"__fmt":"profile","target_os":"ubuntu","answer_format":"preseed",` +
		`"ip_mode":"static","static_ip":"192.168.17.222","gateway":"192.168.17.2",` +
		`"dns":"192.168.17.2","hostname":"deb-node","timezone":"Asia/Shanghai",` +
		`"lvm":false,"root_password":"Seed!2345"}`)
	text := assertRenderedLines(t, mustRenderProfile(t, body), []string{
		"d-i time/zone string Asia/Shanghai",
		"d-i clock-setup/ntp boolean false",
		"d-i netcfg/get_hostname string oob-node",
		"d-i netcfg/disable_autoconfig boolean true",
		"d-i netcfg/get_ipaddress string 192.168.17.222",
		"d-i netcfg/confirm_static boolean true",
		"d-i passwd/root-password-crypted password $6$",
		"d-i partman-auto/method string regular",
		"d-i partman-auto/choose_recipe select oob-plan",
		"d-i partman/confirm_nooverwrite boolean true",
		"d-i finish-install/reboot_in_progress note",
	}, "Seed!2345")
	if !strings.Contains(text, "partman-auto/expert_recipe string") {
		t.Fatalf("preseed 应输出计划序列化的 expert_recipe:\n%s", text)
	}

	// DHCP + LVM 变体。
	body = []byte(`{"__fmt":"profile","target_os":"ubuntu","answer_format":"preseed",` +
		`"lvm":true,"root_password":"Seed!2345"}`)
	assertRenderedLines(t, mustRenderProfile(t, body), []string{
		"d-i netcfg/choose_interface select auto",
		"d-i partman-auto/method string lvm",
	}, "Seed!2345")
}

// valueAfter 从 startMark 之后取 open/close 之间的内容（避开 <MetaData> 的同名标签）。
func valueAfter(t *testing.T, s, startMark, open, close string) string {
	t.Helper()
	k := strings.Index(s, startMark)
	if k < 0 {
		t.Fatalf("缺标记 %q", startMark)
	}
	i := k
	if open == "" {
		i += len(startMark)
	} else {
		j := strings.Index(s[k:], open)
		if j < 0 {
			t.Fatalf("标记 %q 后缺 %q", startMark, open)
		}
		i += j + len(open)
	}
	j := strings.Index(s[i:], close)
	if j < 0 {
		t.Fatalf("缺闭合标记 %q", close)
	}
	return s[i : i+j]
}

func assertWinPassComplex(t *testing.T, p string) {
	t.Helper()
	if len(p) != 16 {
		t.Fatalf("随机口令长度应为 16，实际 %d: %q", len(p), p)
	}
	for _, class := range []string{winPassLower, winPassUpper, winPassDigit, winPassSymbol} {
		if !strings.ContainsAny(p, class) {
			t.Fatalf("随机口令缺字符类别 %q: %q", class, p)
		}
	}
	if strings.ContainsAny(p, "&<>\"'%^!") {
		t.Fatalf("随机口令含 XML/cmd 需转义字符: %q", p)
	}
}

func TestWithWinProductKey_InjectsOnce(t *testing.T) {
	const key = "W3GGN-FT8W3-Y4M27-J84CP-Q3VJ9"
	body := []byte(`{"__fmt":"profile","target_os":"windows","root_password":"W!2345"}`)
	out, err := withWinProductKey(body, key)
	if err != nil {
		t.Fatalf("注入产品密钥失败: %v", err)
	}
	text := assertRenderedLines(t, mustRenderProfile(t, out), []string{
		"<ComputerName>",
	}, "W!2345")
	// DISM 路线应答不再有 windowsPE 段/MetaData/InstallFrom；产品密钥不落应答，
	// 只由 install.bat 的 dism /Set-ProductKey 离线写入（见 install_test.go）。
	for _, forbidden := range []string{"<MetaData", "windowsPE", "InstallFrom", "ImageInstall", "AcceptEula", "ProductKey"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("有产品密钥时产物不得含 %q:\n%s", forbidden, text)
		}
	}
	// 注入后的 body 带归一化裸值（25 位无连字符），由 install.bat 渲染成 5 组写盘；
	// 应答文件本身一处都不出现密钥（见上）。
	if !strings.Contains(string(out), strings.ReplaceAll(key, "-", "")) {
		t.Fatalf("注入后的 body 应含归一化密钥")
	}
}

func TestWithWinProductKey_RejectsAmbiguousAndInvalid(t *testing.T) {
	const good = "W3GGN-FT8W3-Y4M27-J84CP-Q3VJ9"
	cases := []struct {
		name string
		body []byte
		key  string
	}{
		{"body已含同名键", []byte(`{"__fmt":"profile","target_os":"windows","product_key":"X"}`), good},
		{"body已含大写同名键", []byte(`{"__fmt":"profile","target_os":"windows","PRODUCT_KEY":"X"}`), good},
		{"密钥位数不足", []byte(`{"__fmt":"profile","target_os":"windows"}`), "W3GGN-FT8W3"},
		{"密钥含非法字符", []byte(`{"__fmt":"profile","target_os":"windows"}`), "W3GGN-FT8W3-Y4M27-J84CP-Q3VJ@"},
		{"非profile正文", []byte("install\n"), good},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := withWinProductKey(tc.body, tc.key); err == nil || AsCode(err) != CodeTemplate {
				t.Fatalf("%s 应返回 T-79，实际 err=%v", tc.name, err)
			}
		})
	}
}

func TestRenderProfileAnswer_Unattend(t *testing.T) {
	// 非法 hostname（含空格/!）、未知时区、lvm/root_size 均应对 Windows 无效；
	// 表单明文口令必须完全不进产物。
	body := []byte(`{"__fmt":"profile","target_os":"windows",` +
		`"hostname":"bad host!","timezone":"Europe/Berlin","ip_mode":"dhcp",` +
		`"lvm":true,"root_size":"50","root_password":"Win!Plain123"}`)
	text := assertRenderedLines(t, mustRenderProfile(t, body), []string{
		`<?xml version="1.0" encoding="utf-8"?>`,
		`<unattend xmlns="urn:schemas-microsoft-com:unattend" xmlns:wcm="http://schemas.microsoft.com/WMIConfig/2002/State" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">`,
		`<settings pass="specialize">`,
		`<settings pass="oobeSystem">`,
		"<ComputerName>oob-node</ComputerName>",
		"<TimeZone>China Standard Time</TimeZone>",
		"outside the whitelist",
		"<HideEULAPage>true</HideEULAPage>",
		"<HideOnlineAccountScreens>true</HideOnlineAccountScreens>",
		"<HideLocalAccountScreen>true</HideLocalAccountScreen>",
		"<ProtectYourPC>3</ProtectYourPC>",
		"<NetworkLocation>Work</NetworkLocation>",
		"<AdministratorPassword>",
		"<PlainText>true</PlainText>",
		"<CommandLine>cmd.exe /c net user Administrator ",
		`cmd.exe /c del /f /q C:\Windows\Panther\Unattend.xml`,
		"admin password is NOT preset from the form",
	}, "Win!Plain123")
	// DISM 路线：windowsPE 段整段删除，产物只剩 specialize + oobeSystem。
	for _, forbidden := range []string{
		"windowsPE", "ImageInstall", "InstallFrom", "AcceptEula", "MetaData",
		"InstallTo", "FullName", "Organization", "<Path>", "/IMAGE/",
		"SkipMachineOOBE", "SkipUserOOBE", "/home", "logvol",
	} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("unattend 不应含 %q:\n%s", forbidden, text)
		}
	}
	// 无产品密钥时不得输出 ProductKey 节点。
	if strings.Contains(text, "<ProductKey>") {
		t.Fatalf("无密钥应答不得含 ProductKey:\n%s", text)
	}
	initial := valueAfter(t, text, "<AdministratorPassword>", "<Value>", "</Value>")
	rotate := valueAfter(t, text, "cmd.exe /c net user Administrator ", "", "</CommandLine>")
	assertWinPassComplex(t, initial)
	assertWinPassComplex(t, rotate)
	if initial == rotate {
		t.Fatal("一次性口令与首登轮换口令不得相同")
	}

	// 静态网络 + 合法 hostname + Asia/Shanghai 映射。
	body = []byte(`{"__fmt":"profile","target_os":"windows",` +
		`"hostname":"WIN-NODE01","timezone":"Asia/Shanghai","ip_mode":"static",` +
		`"static_ip":"192.168.17.222","gateway":"192.168.17.2","dns":"192.168.17.2",` +
		`"root_password":"Win!Plain123"}`)
	text = assertRenderedLines(t, mustRenderProfile(t, body), []string{
		"<ComputerName>oob-node</ComputerName>",
		"<TimeZone>China Standard Time</TimeZone>",
		`<IpAddress Address="192.168.17.222/24"/>`,
		"<NextHopAddress>192.168.17.2</NextHopAddress>",
		"<DNSServerSearchOrder>",
		"192.168.17.2</IpAddress>",
	}, "Win!Plain123")
	if strings.Contains(text, "outside the whitelist") {
		t.Fatalf("Asia/Shanghai 不应触发时区降级注释:\n%s", text)
	}
}

func TestRenderProfileAnswer_RejectsInvalidExtendedFields(t *testing.T) {
	cases := []struct {
		name, body string
	}{
		{"非法 target_os", `{"__fmt":"profile","target_os":"solaris","root_password":"pw"}`},
		{"root_size 非数字", `{"__fmt":"profile","root_size":"12a","root_password":"pw"}`},
		{"boot_size 超限", `{"__fmt":"profile","boot_size":"65537","root_password":"pw"}`},
		{"swap_size 负数", `{"__fmt":"profile","swap_size":"-1","root_password":"pw"}`},
		{"home_size 小数", `{"__fmt":"profile","home_size":"1.5","root_password":"pw"}`},
		{"非法 answer_format", `{"__fmt":"profile","answer_format":"bogus","root_password":"pw"}`},
		{"lvm 类型错误", `{"__fmt":"profile","lvm":"true","root_password":"pw"}`},
		// v4 C4：windows 目标夹带 Linux 专属分区字段不再报错，改为忽略 + 诊断；
		// 该场景的产物一致性断言见 TestQA_WindowsIgnoresLinuxOnlyFields。
	}
	for _, tc := range cases {
		_, err := renderProfileAnswer([]byte(tc.body), profileVars())
		if err == nil || AsCode(err) != CodeTemplate {
			t.Fatalf("%s 应返回 T-79，实际 err=%v", tc.name, err)
		}
	}
}

func TestRenderProfileAnswer_LegacyBodiesZeroRegression(t *testing.T) {
	// 旧 profile body（无 target_os / 无新分区字段）仍是 kickstart + autopart。
	body := []byte(`{"__fmt":"profile","root_password":"Legacy!2345"}`)
	text := assertRenderedLines(t, mustRenderProfile(t, body), []string{
		"part /boot --fstype=xfs --size=1024", "timezone UTC --utc", "@core", "rootpw --iscrypted $6$",
	}, "Legacy!2345")
	if !strings.HasPrefix(text, "# OOB-M1 结构化装机配置模板生成的 kickstart") {
		t.Fatalf("旧 profile body 应走 kickstart:\n%s", text)
	}
	tpl, flag := profileRenderKind(body)
	if tpl != "kickstart" || flag != "inst.ks" {
		t.Fatalf("旧 body 模板分派回归: %s / %s", tpl, flag)
	}
	if tpl, flag = profileRenderKind([]byte("lang en_US.UTF-8\nrootpw --plaintext @@ROOT_PASSWORD@@")); tpl != "kickstart" || flag != "inst.ks" {
		t.Fatalf("老纯文本 body 模板分派回归: %s / %s", tpl, flag)
	}

	// 新分区字段出现后，custom_part 绝不再作为分区来源（即便内容是注入串）。
	body = []byte(`{"__fmt":"profile","root_size":"10",` +
		`"custom_part":"part / @@INSTALL_URL@@","root_password":"New!2345"}`)
	text = assertRenderedLines(t, mustRenderProfile(t, body), []string{
		"part / --fstype=xfs --size=10240 --grow",
	}, "New!2345")
	if strings.Contains(text, "@@") || strings.Contains(text, "part / @@") {
		t.Fatalf("custom_part 不得进入新 body 产物:\n%s", text)
	}
}

func TestPrepareInstall_ProfileFormatExtensionsAndMenuFlags(t *testing.T) {
	cases := []struct {
		name, osType, body, answerSuffix, flag string
	}{
		{"windows→xml", "windows",
			`{"__fmt":"profile","target_os":"windows","root_password":"W!2345","product_key":"N69G4-B89J2-4G8F4-WWYCC-J464C"}`,
			".xml", "imgargs wimboot quiet"},
		// Ubuntu autoinstall 走 cloud-init 目录布局：user-data + meta-data，
		// autoinstall 是独立内核 flag 而非 key=value（与 RHEL dracut 菜单不同）。
		{"ubuntu autoinstall", "ubuntu",
			`{"__fmt":"profile","target_os":"ubuntu","root_password":"U!2345"}`,
			"/user-data", " autoinstall ds=nocloud-net;s="},
		{"ubuntu preseed", "ubuntu",
			`{"__fmt":"profile","target_os":"ubuntu","answer_format":"preseed","root_password":"U!2345"}`,
			".seed", "preseed/url="},
		{"旧 profile→ks", "kylin",
			`{"__fmt":"profile","root_password":"K!2345"}`,
			".ks", "inst.ks="},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, dir, m := newInstallService(t)
			putInstallBaseArtifacts(t, dir, m)
			in := defaultInstallInput()
			in.OSType, in.AnswerBody = tc.osType, tc.body
			plan, err := s.PrepareInstall(in)
			if err != nil {
				t.Fatalf("PrepareInstall 失败: %v", err)
			}
			if !strings.HasSuffix(plan.AnswerName, tc.answerSuffix) {
				t.Fatalf("应答名应以 %s 结尾，实际 %s", tc.answerSuffix, plan.AnswerName)
			}
			if tc.osType == "windows" {
				// Windows 已切 wimboot 引导链（templates/install_menu_windows.txt）：
				// 没有 vmlinuz，installImgargsLine 不适用；直接断言 wimboot 菜单标志。
				if !strings.Contains(plan.Preview, tc.flag) ||
					!strings.Contains(plan.Preview, "kernel http://") ||
					!strings.Contains(plan.Preview, "initrd http://") {
					t.Fatalf("Windows wimboot 菜单链不符（缺 %q）:\n%s", tc.flag, plan.Preview)
				}
			} else {
				line := installImgargsLine(t, plan.Preview)
				if !strings.Contains(line, tc.flag) {
					t.Fatalf("菜单缺 %q: %s", tc.flag, line)
				}
			}
			answer := readInstallArtifact(t, dir, plan.AnswerName)
			if err := assertNoPlaceholder([]byte(answer)); err != nil {
				t.Fatalf("落盘产物残留占位符: %v", err)
			}
			if strings.Contains(answer, "W!2345") || strings.Contains(answer, "U!2345") || strings.Contains(answer, "K!2345") {
				t.Fatalf("明文口令落盘: %s", answer)
			}
		})
	}
}

func mustRenderProfile(t *testing.T, body []byte) []byte {
	t.Helper()
	got, err := renderProfileAnswer(body, profileVars())
	if err != nil {
		t.Fatalf("renderProfileAnswer 失败: %v\nbody=%s", err, body)
	}
	return got
}

// TestWindowsRandomPassword_NeverLooksLikePlaceholder 钉死 Windows 一键装机偶发
// T-79 的根因：'@@' 是 @@KEY@@ 占位符标记，随机口令若含 '@'，相邻两个 '@' 会被
// renderProfileAnswer 末尾的 assertNoPlaceholder 误判为「未替换占位符」→ CodeTemplate。
// ① 白盒守护字母表（确定性，不靠抽样命中）；② 端到端抽样；③ 口令强度不回退。
func TestWindowsRandomPassword_NeverLooksLikePlaceholder(t *testing.T) {
	for name, alphabet := range map[string]string{
		"winPassSymbol": winPassSymbol,
		"winPassAll":    winPassAll,
	} {
		if strings.Contains(alphabet, "@") {
			t.Fatalf("%s 不得含 '@'：随机口令出现相邻两个 '@' 会被 assertNoPlaceholder 判为占位符并归一 T-79", name)
		}
	}

	const windowsBody = `{"__fmt":"profile","target_os":"windows","root_password":"W!2345"}`
	const samples = 300
	for i := 0; i < samples; i++ {
		got, err := renderProfileAnswer([]byte(windowsBody), profileVars())
		if err != nil {
			t.Fatalf("第 %d/%d 次 Windows 应答渲染失败: %v（T-79 多半是随机口令再次引入 '@'）", i+1, samples, err)
		}
		if strings.Contains(string(got), "@@") {
			t.Fatalf("第 %d/%d 次 Windows 应答含占位符标记 '@@'（随机口令污染产物）", i+1, samples)
		}
	}

	pwd, err := randomWindowsPassword()
	if err != nil {
		t.Fatalf("randomWindowsPassword: %v", err)
	}
	if len(pwd) != 16 {
		t.Fatalf("随机口令长度应为 16，实际 %d", len(pwd))
	}
	for _, class := range []string{winPassLower, winPassUpper, winPassDigit, winPassSymbol} {
		if !strings.ContainsAny(pwd, class) {
			t.Fatalf("随机口令未覆盖必需字符类 %q: %s", class, pwd)
		}
	}
}

func TestPrepareInstall_LegacyAnswerBodyAndDefaultTemplateRegression(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)

	// 老纯文本 answer body：沿用 substitute(full)，不产生 $6$ 密文。
	legacyIn := defaultInstallInput()
	legacyIn.AnswerBody = "# legacy\n@@HOSTNAME@@\n"
	legacyPlan, err := s.PrepareInstall(legacyIn)
	if err != nil {
		t.Fatal(err)
	}
	legacyAnswer := readInstallArtifact(t, dir, legacyPlan.AnswerName)
	if !strings.Contains(legacyAnswer, "# legacy\nnode-01\n") || strings.Contains(legacyAnswer, "$6$") {
		t.Fatalf("老纯文本 body 回归失败: %q", legacyAnswer)
	}

	// AnswerBody 零值：走原默认模板（既有黄金行为不变）。
	defIn := defaultInstallInput()
	defPlan, err := s.PrepareInstall(defIn)
	if err != nil {
		t.Fatal(err)
	}
	defAnswer := readInstallArtifact(t, dir, defPlan.AnswerName)
	if !strings.Contains(defAnswer, "rootpw --plaintext @@ROOT_PASSWORD@@") {
		// 默认模板渲染后 ROOT_PASSWORD 应被固定占位文本替换，绝不再是 @@ 占位符。
		if !strings.Contains(defAnswer, "rootpw --plaintext __SET_BY_ADMIN__") {
			t.Fatalf("默认模板渲染回归失败: %q", defAnswer)
		}
	}
	if strings.Contains(defAnswer, "$6$") {
		t.Fatal("默认模板路径不得引入 SHA512-crypt 密文")
	}
}

// ---- 桌面按 target_os 联动：白名单扩展 + OS 匹配 fail-closed ----

func TestRenderProfileAnswer_DesktopByTargetOS(t *testing.T) {
	cases := []struct {
		name, targetOS, desktop, want string
	}{
		{"麒麟+UKUI", "kylin", "ukui", "@^kylin-desktop-environment"},
		{"UOS+UKUI", "uos", "ukui", "@^workstation-product-environment"},
		{"CentOS+GNOME", "centos-rhel", "gnome", "@^gnome-desktop-environment"},
		{"麒麟+无桌面", "kylin", "none", "@core"},
		{"Ubuntu+无桌面", "ubuntu", "none", "@core"}, // autoinstall 不含 @core，仅验证 none 不报错
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"__fmt":"profile","target_os":"` + tc.targetOS + `",` +
				`"desktop":"` + tc.desktop + `","root_password":"Desk!2345"}`)
			got := mustRenderProfile(t, body)
			if tc.targetOS == "ubuntu" {
				// autoinstall 是 YAML，不含 @core；只断言 none 不注入 packages 且不报错。
				if strings.Contains(string(got), "packages:") {
					t.Fatalf("none 不应注入 packages:\n%s", got)
				}
				return
			}
			text := assertRenderedLines(t, got, []string{tc.want}, "Desk!2345")
			if tc.want != "@core" && strings.Contains(text, "@core") {
				t.Fatalf("选了桌面却仍装 @core:\n%s", text)
			}
		})
	}
}

func TestRenderProfileAnswer_DesktopOSMismatchRejected(t *testing.T) {
	cases := []struct {
		name, targetOS, desktop string
	}{
		{"麒麟+GNOME", "kylin", "gnome"},
		{"UOS+GNOME", "uos", "gnome"},
		{"CentOS+UKUI", "centos-rhel", "ukui"},
		{"Ubuntu+UKUI", "ubuntu", "ukui"},
		{"Ubuntu+GNOME", "ubuntu", "gnome"},
		{"麒麟+UbuntuDesktop", "kylin", "ubuntu-desktop"},
		// v4 C4：Windows 目标夹带 desktop 属 Linux 专属字段，按忽略处理（不再 T-79），
		// 产物一致性断言见 TestQA_WindowsIgnoresLinuxOnlyFields。
		{"非法桌面值", "kylin", "xfce"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"__fmt":"profile","target_os":"` + tc.targetOS + `",` +
				`"desktop":"` + tc.desktop + `","root_password":"Bad!2345"}`)
			if _, err := renderProfileAnswer(body, profileVars()); err == nil || AsCode(err) != CodeTemplate {
				t.Fatalf("%s 应返回 T-79，实际 err=%v", tc.name, err)
			}
		})
	}
}

// 固化 NFS 仓库装机的实机结论：subiquity 会把 autoinstall 的 network 段 apply
// 到正在运行的 live 系统，而 NFS root 就挂在这张网卡上。一旦写了 set-name，
// netplan 会给该网卡改名，客户端内核 NFS 随即整体挂起——服务端连接仍处于
// Established 却零流量，guest 内连 ps/pgrep 都跑不完（这两个二进制本身要从
// NFS root 分页加载）。因此渲染结果中不得出现 set-name。
func TestRenderProfileAnswer_AutoinstallNetworkNoSetName(t *testing.T) {
	body := []byte(`{"__fmt":"profile","target_os":"ubuntu","desktop":"none",` +
		`"hostname":"ubuntu-node","root_password":"Auto!2345"}`)
	text := string(mustRenderProfile(t, body))
	if strings.Contains(text, "set-name") {
		t.Fatalf("network 段不得出现 set-name（会改名承载 NFS root 的网卡）:\n%s", text)
	}
	if !strings.Contains(text, "      net0:") {
		t.Fatalf("network 段应使用 net0 键，实际:\n%s", text)
	}
	if !strings.Contains(text, "        dhcp4: true\n") {
		t.Fatalf("dhcp 模式应输出 dhcp4: true:\n%s", text)
	}
}

// 固化 apt 源策略（2026-11-21 实机定稿）：
//   - 最小 server（desktop=none）：锁 file:/cdrom，完全离线可装。不锁本地时
//     Mirror 阶段会把源换成官方 geo mirror，curtin 的 apt 在无外网环境里卡死。
//   - 桌面模式（desktop=ubuntu-desktop）：不得锁本地。server ISO 的 pool 只含
//     server 包，ubuntu-desktop 及其依赖树不在其中，锁到 file:/cdrom 必然装失败。
func TestRenderProfileAnswer_AptSourceByDesktop(t *testing.T) {
	render := func(desktop string) string {
		body := []byte(`{"__fmt":"profile","target_os":"ubuntu","answer_format":"autoinstall",` +
			`"desktop":"` + desktop + `","hostname":"h","root_password":"Auto!2345"}`)
		return string(mustRenderProfile(t, body))
	}

	minimal := render("none")
	if !strings.Contains(minimal, "    geoip: false\n") {
		t.Fatalf("desktop=none 应关闭 geoip:\n%s", minimal)
	}
	if !strings.Contains(minimal, `        uri: "file:/cdrom"`) {
		t.Fatalf("desktop=none 必须锁本地介质源 file:/cdrom:\n%s", minimal)
	}

	desktop := render("ubuntu-desktop")
	if strings.Contains(desktop, "file:/cdrom") {
		t.Fatalf("desktop=ubuntu-desktop 不得锁本地介质（pool 不含桌面包）:\n%s", desktop)
	}
	if !strings.Contains(desktop, "    geoip: false\n") {
		t.Fatalf("桌面模式仍应关闭 geoip:\n%s", desktop)
	}
}

func TestRenderProfileAnswer_AutoinstallDesktopInjectsPackages(t *testing.T) {
	body := []byte(`{"__fmt":"profile","target_os":"ubuntu","desktop":"ubuntu-desktop",` +
		`"hostname":"ubuntu-node","root_password":"Auto!2345"}`)
	text := assertRenderedLines(t, mustRenderProfile(t, body), []string{
		"#cloud-config\nautoinstall:\n",
		"  packages:\n",
		"    - ubuntu-desktop\n",
	}, "Auto!2345")
	// packages 必须在顶层 autoinstall 映射（2 空格缩进），不得嵌进 identity/network。
	if strings.Contains(text, "    packages:") || strings.Contains(text, "      packages:") {
		t.Fatalf("packages 段缩进错误，不在顶层 autoinstall:\n%s", text)
	}

	// desktop=none：逐字保持既有输出，不出现 packages 段（零回归）。
	body = []byte(`{"__fmt":"profile","target_os":"ubuntu","desktop":"none",` +
		`"hostname":"ubuntu-node","root_password":"Auto!2345"}`)
	text = assertRenderedLines(t, mustRenderProfile(t, body), []string{
		"#cloud-config\nautoinstall:\n", "  shutdown: reboot\n",
	}, "Auto!2345")
	if strings.Contains(text, "packages") || strings.Contains(text, "ubuntu-desktop") {
		t.Fatalf("desktop=none 不得注入 packages 段:\n%s", text)
	}
}

// TestRenderProfileAnswer_AutoinstallAdvancedKeepsYAMLNesting 守住 advanced 片段的
// 相对缩进：片段是 subiquity storage 的 YAML，config 列表项内的 id/match 必须比
// “- type:” 更深；早期逐行 TrimSpace 会把它们顶到 storage 同级，schema 直接不合法。
func TestRenderProfileAnswer_AutoinstallAdvancedKeepsYAMLNesting(t *testing.T) {
	frag := "config:\n  - type: disk\n    id: disk0\n    match:\n      size: largest\n" +
		"  - type: partition\n    id: part-root\n    device: disk0\n    size: -1\n" +
		"  - type: format\n    id: fmt-root\n    volume: part-root\n    fstype: ext4\n" +
		"  - type: mount\n    id: mount-root\n    device: fmt-root\n    path: /"
	body := []byte(`{"__fmt":"profile","target_os":"ubuntu","firmware":"bios",` +
		`"partition_mode":"advanced","hostname":"adv-node","root_password":"Auto!2345",` +
		`"custom_storage":` + strconv.Quote(frag) + `}`)
	text := assertRenderedLines(t, mustRenderProfile(t, body), []string{
		"  storage:\n",
		"    config:\n",
		"    - type: disk\n",
		"      id: disk0\n",
		"      match:\n",
		"        size: largest\n",
		"    - type: mount\n",
		"      device: fmt-root\n",
		"      path: /\n",
		"  shutdown: reboot\n",
	}, "Auto!2345")
	// 反证：顶层 id / match 顶格到 storage 级即视为缩进丢失。
	for _, bad := range []string{"\n    id: disk0\n", "\n    match:\n", "\n    size: largest\n"} {
		if strings.Contains(text, bad) {
			t.Fatalf("advanced 片段缩进被抹平（%q 落在 storage 同级）:\n%s", bad, text)
		}
	}
}

// ---- 进程内 HMAC 重启失配豁免 ----
// 说明：本轮只获准修改 3 个后端文件，manifest_test.go 由其它 worker 负责，
// 因此把这两条用例放在同 package 的本文件；复用 helpers_test.go / manifest_test.go
// 的 bytes32 / macWithKey / validItem / writeManifest 测试基建，不改动那些文件。

func TestManifest_GeneratedHMACExemptAfterRestart(t *testing.T) {
	dir := t.TempDir()
	body := []byte("# OOB-M1 generated answer after restart\n")
	// 用「另一把密钥」签名，模拟服务重启后进程内随机密钥变化导致的必然失配。
	wrongMAC := hex.EncodeToString(macWithKey(bytes32(0x99), body))
	rel := "generated/answer/kickstart-abc123.ks"
	item := validItem(rel, "answer", sha256Bytes(body))
	item.HMACSHA256 = wrongMAC
	writeManifest(t, dir, 1, []ManifestItem{item})
	if err := os.MkdirAll(filepath.Join(dir, "generated", "answer"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(rel)), body, 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := LoadManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	m.SetHMACKey(bytes32(0x11)) // 与签名密钥不同 —— 重启场景

	res, err := m.VerifyAll(dir)
	if err != nil || !res.OK || res.Code != "" {
		t.Fatalf("generated 产物应豁免进程内 HMAC: err=%v res=%+v", err, res)
	}
	if len(res.Items) != 1 || res.Items[0].VerifyStatus != "校验通过" {
		t.Fatalf("状态应为校验通过: %+v", res.Items)
	}
	// 分发前 readArtifact 同样放行（SHA256 仍匹配）。
	if err := m.VerifyArtifact(dir, rel); err != nil {
		t.Fatalf("generated 产物分发前应放行: %v", err)
	}

	// 但 SHA256 绝不能被豁免：篡改文件后仍必须判失败。
	if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(rel)), []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	res2, err2 := m.VerifyAll(dir)
	if err2 == nil || res2.OK || res2.Code != CodeManifest || res2.Items[0].VerifyStatus != "校验失败" {
		t.Fatalf("SHA256 不符必须失败: err=%v res=%+v", err2, res2)
	}
}

func TestManifest_NonGeneratedHMACStillEnforced(t *testing.T) {
	dir := t.TempDir()
	body := []byte("#!ipxe\necho external source\n")
	wrongMAC := hex.EncodeToString(macWithKey(bytes32(0x99), body))
	rel := "script/signed.ipxe"
	item := validItem(rel, "script", sha256Bytes(body))
	item.Source = "upstream" // 非自研产物，不适用重启豁免
	item.HMACSHA256 = wrongMAC
	writeManifest(t, dir, 1, []ManifestItem{item})
	if err := os.MkdirAll(filepath.Join(dir, "script"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(rel)), body, 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := LoadManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	m.SetHMACKey(bytes32(0x11))

	res, err := m.VerifyAll(dir)
	if err == nil || res.OK || res.Code != CodeDistIntegrity || res.Items[0].VerifyStatus != "校验失败" {
		t.Fatalf("非 generated 产物的 HMAC 分支必须仍生效: err=%v res=%+v", err, res)
	}
	if err := m.VerifyArtifact(dir, rel); err == nil {
		t.Fatal("非 generated 产物 HMAC 失配时分发前校验必须失败")
	}
}

// ---- Windows 应答文件自定义磁盘分区（win_partition_mode / win_partitions）----

// winProfileBody 生成带 Windows 分区字段的 profile body（测试夹具，
// 与前端 JSON.stringify 同形；mode 为空表示缺字段，parts 为 nil 表示缺字段）。
func winProfileBody(t *testing.T, mode string, parts []winPartition) []byte {
	t.Helper()
	m := map[string]interface{}{
		"__fmt":         "profile",
		"target_os":     "windows",
		"hostname":      "WIN-NODE01",
		"timezone":      "Asia/Shanghai",
		"ip_mode":       "dhcp",
		"root_password": "Win!Plain123",
	}
	if mode != "" {
		m["win_partition_mode"] = mode
	}
	if parts != nil {
		m["win_partitions"] = parts
	}
	body, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// mustWinProfileConfig 用与应答渲染完全相同的解析口径（parseProfileConfig）把
// windows profile body 转成配置，供 diskpart 侧断言与应答侧断言共用同一份输入。
func mustWinProfileConfig(t *testing.T, body []byte) profileConfig {
	t.Helper()
	c, err := parseProfileConfig(body, profileVars())
	if err != nil {
		t.Fatalf("parseProfileConfig 失败: %v\nbody=%s", err, body)
	}
	return c
}

// UEFI auto 三分区黄金基线（diskpart 逐行脚本，CRLF）。
// 分区已从应答的 DiskConfiguration 搬到 diskpart：只有先建好可写盘，才能把
// install.wim 下载到 C:\sources 再交给 setup。
const wantDiskpartUEFIAuto = "select disk 0\r\n" +
	"clean\r\n" +
	"convert gpt\r\n" +
	"create partition efi size=100\r\n" +
	"format fs=fat32 quick\r\n" +
	"assign letter=S\r\n" +
	"create partition msr size=128\r\n" +
	"create partition primary\r\n" +
	"format fs=ntfs quick label=\"Windows\"\r\n" +
	"assign letter=C\r\n" +
	"exit\r\n"

// BIOS 单主分区黄金基线：MBR + active。
const wantDiskpartBIOSAuto = "select disk 0\r\n" +
	"clean\r\n" +
	"convert mbr\r\n" +
	"create partition primary\r\n" +
	"active\r\n" +
	"format fs=ntfs quick label=\"Windows\"\r\n" +
	"assign letter=C\r\n" +
	"exit\r\n"

// UEFI custom 两分区（200GB 系统 + 0=用满剩余数据盘）黄金基线。
const wantDiskpartUEFICustom = "select disk 0\r\n" +
	"clean\r\n" +
	"convert gpt\r\n" +
	"create partition efi size=100\r\n" +
	"format fs=fat32 quick\r\n" +
	"assign letter=S\r\n" +
	"create partition msr size=128\r\n" +
	"create partition primary size=204800\r\n" +
	"format fs=ntfs quick label=\"Windows\"\r\n" +
	"assign letter=C\r\n" +
	"create partition primary\r\n" +
	"format fs=ntfs quick label=\"Data\"\r\n" +
	"assign letter=D\r\n" +
	"exit\r\n"

func TestRenderProfileAnswer_UnattendAutoPartitionsZeroRegression(t *testing.T) {
	for _, tc := range []struct {
		name  string
		mode  string
		parts []winPartition
	}{
		{"缺字段", "", nil},
		{"显式auto", "auto", nil},
		{"auto忽略夹带的脏数组", "auto", []winPartition{{Type: "bogus", Letter: "@@"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := winProfileBody(t, tc.mode, tc.parts)
			text := string(assertRenderedLines(t, mustRenderProfile(t, body), []string{
				`<settings pass="specialize">`,
				`<settings pass="oobeSystem">`,
			}, "Win!Plain123"))
			// 分区已改由 diskpart 完成：应答里不得再出现 DiskConfiguration 及其子元素，
			// 也不再声明 InstallTo/InstallFrom（DISM 路线由 install.bat 选卷落盘）。
			for _, forbidden := range []string{
				"<DiskConfiguration>", "<WillWipeDisk>", "<CreatePartitions>", "<ModifyPartitions>",
				"InstallTo", "ImageInstall", "InstallFrom", "windowsPE",
			} {
				if strings.Contains(text, forbidden) {
					t.Fatalf("应答不得再包含 %q（分区由 diskpart 负责）:\n%s", forbidden, text)
				}
			}
			if got := string(renderWindowsDiskpart(mustWinProfileConfig(t, body), "uefi")); got != wantDiskpartUEFIAuto {
				t.Fatalf("UEFI auto 分区脚本必须逐字节零回归:\n got=%q\nwant=%q", got, wantDiskpartUEFIAuto)
			}
		})
	}
}

func TestRenderProfileAnswer_UnattendCustomPartitions(t *testing.T) {
	parts := []winPartition{
		{Type: "primary", SizeGB: "200", FS: "ntfs", Letter: "C", Label: "Windows"},
		{Type: "primary", SizeGB: "0", FS: "ntfs", Letter: "D", Label: "Data"},
	}
	body := winProfileBody(t, "custom", parts)
	text := string(assertRenderedLines(t, mustRenderProfile(t, body), []string{
		`<settings pass="specialize">`,
		`<settings pass="oobeSystem">`,
	}, "Win!Plain123"))
	c := mustWinProfileConfig(t, body)
	if got := string(renderWindowsDiskpart(c, "uefi")); got != wantDiskpartUEFICustom {
		t.Fatalf("custom 分区脚本不符:\n got=%q\nwant=%q", got, wantDiskpartUEFICustom)
	}
	// custom+BIOS：MBR 主分区，首个 active，无 ESP/MSR。
	bios := strings.ToLower(string(renderWindowsDiskpart(c, "bios")))
	if bios == "" {
		t.Fatal("custom+BIOS 应生成 diskpart 脚本")
	}
	for _, want := range []string{"convert mbr", "active", `label="windows"`, `label="data"`, "letter=c", "letter=d"} {
		if !strings.Contains(bios, want) {
			t.Fatalf("custom+BIOS diskpart 缺 %q:\n%s", want, bios)
		}
	}
	if n := strings.Count(bios, "create partition pri"); n != 2 {
		t.Fatalf("custom 两个主分区应生成两条创建语句，得到 %d:\n%s", n, bios)
	}
	if strings.Contains(bios, "create partition efi") || strings.Contains(bios, "msr") {
		t.Fatalf("BIOS 不应出现 ESP/MSR:\n%s", bios)
	}
	plan, err := BuildPartitionPlan(c, FamilyWindows, FirmwareBIOS)
	if err != nil {
		t.Fatalf("custom+BIOS 应能出计划: %v", err)
	}
	if plan.Table != "mbr" || !hasPartFlag(plan.Partitions[0], "active") {
		t.Fatalf("custom+BIOS 计划应为 mbr 且首个主分区 active: %+v", plan)
	}
	// 新字段不得破坏 assertNoPlaceholder（assertRenderedLines 已断言）与随机口令链路。
	if strings.Contains(text, "@@") || strings.Contains(text, "Win!Plain123") {
		t.Fatalf("占位符或明文口令污染产物:\n%s", text)
	}
	initial := valueAfter(t, text, "<AdministratorPassword>", "<Value>", "</Value>")
	rotate := valueAfter(t, text, "cmd.exe /c net user Administrator ", "", "</CommandLine>")
	assertWinPassComplex(t, initial)
	assertWinPassComplex(t, rotate)
	if initial == rotate {
		t.Fatal("custom 模式下一次性口令与轮换口令仍须不同")
	}
}

// xmlAncestorChain 用 encoding/xml token 栈返回指定元素首次出现时的祖先链（不含自身）。
// 用途：证明某节点真实嵌在声明的父组件内，而非仅在文本里相邻出现——字符串 Contains
// 无法区分「组件直接子元素」与「嵌套子元素」。
func xmlAncestorChain(t *testing.T, text, wantLocal string) []string {
	t.Helper()
	dec := xml.NewDecoder(strings.NewReader(text))
	var stack []string
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("应答文件 XML 非法: %v\n%s", err, text)
		}
		switch el := tok.(type) {
		case xml.StartElement:
			if el.Name.Local == wantLocal {
				return append([]string(nil), stack...)
			}
			stack = append(stack, el.Name.Local)
		case xml.EndElement:
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		}
	}
	return nil
}

// TestRenderProfileAnswer_UnattendNoProductKey 钉死「密钥不进应答文件」：
// Microsoft-Windows-Shell-Setup\ProductKey 在 Server 2019 上不被接受，会让首启
// setup 把整份 specialize 应答判为无效（0x80220006，安装直接中止）。密钥只走
// install.bat 的 dism /Set-ProductKey 离线写入；渲染结果里必须一处都不出现。
func TestRenderProfileAnswer_UnattendNoProductKey(t *testing.T) {
	const key = "W3GGN-FT8W3-Y4M27-J84CP-Q3VJ9"
	in, err := withWinProductKey(winProfileBody(t, "", nil), key)
	if err != nil {
		t.Fatalf("注入产品密钥失败: %v", err)
	}
	text := string(mustRenderProfile(t, in))
	if strings.Contains(text, "ProductKey") || strings.Contains(text, key) ||
		strings.Contains(text, "W3GGNFT8W3Y4M27J84CPQ3VJ9") {
		t.Fatalf("应答文件不得出现产品密钥（改由 dism /Set-ProductKey 注入）:\n%s", text)
	}
}

func TestRenderProfileAnswer_UnattendRecoveryPartition(t *testing.T) {
	parts := []winPartition{
		{Type: "primary", SizeGB: "80", FS: "ntfs", Letter: "C", Label: "Windows"},
		{Type: "recovery", SizeGB: "20", FS: "ntfs", Letter: "", Label: "WinRE"},
	}
	body := winProfileBody(t, "custom", parts)
	text := string(mustRenderProfile(t, body))
	if strings.Contains(text, "<WillWipeDisk>") || strings.Contains(text, "<CreatePartition") {
		t.Fatalf("应答不得再声明分区（由 diskpart 负责）:\n%s", text)
	}
	c := mustWinProfileConfig(t, body)
	diskpart := string(renderWindowsDiskpart(c, "uefi"))
	for _, want := range []string{
		"create partition primary size=81920\r\n", // 80 GB 系统分区
		"create partition primary size=20480\r\n", // 20 GB 恢复分区
		"set id=27\r\n", // recovery 类型 GUID
	} {
		if !strings.Contains(diskpart, want) {
			t.Fatalf("diskpart 缺 %q:\n%s", want, diskpart)
		}
	}
	// recovery 不得分配盘符、不得格式化、不得带卷标（FS 与 Label 即使给了也忽略）。
	for _, forbidden := range []string{"assign letter=E", `label="WinRE"`} {
		if strings.Contains(diskpart, forbidden) {
			t.Fatalf("recovery 不应输出 %q:\n%s", forbidden, diskpart)
		}
	}
	// UEFI 布局必须恰好两个盘符：ESP 的 S:（bcdboot /s S: /f UEFI 要用）与
	// 系统分区的 C:；数据/恢复分区一律不分配盘符。
	if n := strings.Count(diskpart, "assign letter="); n != 2 {
		t.Fatalf("UEFI 布局应只有 ESP(S:) 与系统分区(C:) 两个盘符，实际 %d 处:\n%s", n, diskpart)
	}
	for _, want := range []string{"assign letter=S\r\n", "assign letter=C\r\n"} {
		if !strings.Contains(diskpart, want) {
			t.Fatalf("UEFI 布局缺 %q:\n%s", want, diskpart)
		}
	}
}

func TestRenderProfileAnswer_UnattendCustomRejectsInjectionAndBadLayout(t *testing.T) {
	valid := winPartition{Type: "primary", SizeGB: "10", FS: "ntfs", Letter: "C", Label: "Windows"}
	with := func(mut func(*winPartition)) []winPartition {
		p := valid
		mut(&p)
		return []winPartition{p}
	}
	cases := []struct {
		name  string
		mode  string
		parts []winPartition
	}{
		{"mode 非法", "bogus", []winPartition{valid}},
		{"空数组", "custom", []winPartition{}},
		{"缺字段数组", "custom", nil},
		{"超过126", "custom", func() []winPartition {
			parts := make([]winPartition, 127)
			for i := range parts {
				parts[i] = valid
			}
			return parts
		}()},
		{"第0项非primary", "custom", with(func(p *winPartition) { p.Type = "recovery"; p.Letter = "" })},
		{"第0项缺盘符", "custom", with(func(p *winPartition) { p.Letter = "" })},
		{"非法Type", "custom", with(func(p *winPartition) { p.Type = "logical" })},
		{"非法FS", "custom", with(func(p *winPartition) { p.FS = "ext4" })},
		{"盘符带冒号", "custom", with(func(p *winPartition) { p.Letter = "C:" })},
		{"盘符小写", "custom", with(func(p *winPartition) { p.Letter = "c" })},
		{"盘符多字符", "custom", with(func(p *winPartition) { p.Letter = "CD" })},
		{"recovery带盘符", "custom", []winPartition{valid, {Type: "recovery", SizeGB: "1", Letter: "E"}}},
		{"Label含XML元字符", "custom", with(func(p *winPartition) { p.Label = `A&B<C>D"E'F` })},
		{"Label含@@", "custom", with(func(p *winPartition) { p.Label = "Win@@INPUT@@" })},
		{"Label含花括号", "custom", with(func(p *winPartition) { p.Label = "{{bad}}" })},
		{"Label含换行", "custom", with(func(p *winPartition) { p.Label = "Windows\nrm -rf /" })},
		{"Label超32", "custom", with(func(p *winPartition) { p.Label = strings.Repeat("A", 33) })},
		{"size脏值字母", "custom", with(func(p *winPartition) { p.SizeGB = "12a" })},
		{"size脏值小数", "custom", with(func(p *winPartition) { p.SizeGB = "1.5" })},
		{"size负数", "custom", with(func(p *winPartition) { p.SizeGB = "-1" })},
		{"size超限", "custom", with(func(p *winPartition) { p.SizeGB = "65537" })},
		{"多个Extend", "custom", []winPartition{
			{Type: "primary", SizeGB: "0", FS: "ntfs", Letter: "C"},
			{Type: "primary", SizeGB: "0", FS: "ntfs", Letter: "D"},
		}},
		{"Extend非最后项", "custom", []winPartition{
			{Type: "primary", SizeGB: "0", FS: "ntfs", Letter: "C"}, valid,
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := renderProfileAnswer(winProfileBody(t, tc.mode, tc.parts), profileVars())
			if err == nil || AsCode(err) != CodeTemplate {
				t.Fatalf("%s 应返回 T-79，实际 err=%v", tc.name, err)
			}
		})
	}
}

func TestRenderProfileAnswer_WinCustomIgnoredForNonWindows(t *testing.T) {
	// 非 windows 的 body 即使携带 custom 模式与数组，也不参与校验/渲染。
	body := []byte(`{"__fmt":"profile","target_os":"kylin","root_password":"K!2345",` +
		`"win_partition_mode":"custom","win_partitions":[{"type":"bogus"}]}`)
	text := assertRenderedLines(t, mustRenderProfile(t, body), []string{
		"part /boot --fstype=xfs --size=1024", "@core", "rootpw --iscrypted $6$",
	}, "K!2345")
	if strings.Contains(text, "<unattend") || strings.Contains(text, "bogus") {
		t.Fatalf("非 windows 不得消费 win_partitions:\n%s", text)
	}
}

// ---- Windows 镜像版本指定（win_image_mode / win_image_key / win_source_path）----

// winImageProfileBody 生成带镜像版本字段的 Windows profile body（测试夹具）。
// fields 为 nil 表示三字段全省略，用于零回归基线。
func winImageProfileBody(t *testing.T, fields map[string]string) []byte {
	t.Helper()
	m := map[string]interface{}{
		"__fmt":         "profile",
		"target_os":     "windows",
		"hostname":      "WIN-NODE01",
		"timezone":      "Asia/Shanghai",
		"ip_mode":       "dhcp",
		"root_password": "Win!Plain123",
	}
	for k, v := range fields {
		m[k] = v
	}
	body, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestRenderProfileAnswer_WinImageFieldsZeroRegression(t *testing.T) {
	// 三字段全省略：应答不含任何选卷节点；选卷口径在 install.bat（index 空回退 1）。
	text := assertRenderedLines(t, mustRenderProfile(t, winImageProfileBody(t, nil)), []string{
		`<settings pass="specialize">`, `<settings pass="oobeSystem">`,
	}, "Win!Plain123")
	for _, forbidden := range []string{
		"/IMAGE/", "MetaData", "InstallFrom", "ImageInstall", "<Path>", "windowsPE",
	} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("默认应答不得含 %q:\n%s", forbidden, text)
		}
	}
	c := mustWinProfileConfig(t, winImageProfileBody(t, nil))
	if c.WinImageMode != "index" || c.WinImageKey != "" || c.WinSourcePath != "" {
		t.Fatalf("默认配置应为 index/空键/空源路径: %+v", c)
	}
}

func TestRenderProfileAnswer_WinImageIndexParsed(t *testing.T) {
	body := winImageProfileBody(t, map[string]string{
		"win_image_mode": "index", "win_image_key": "2",
	})
	text := assertRenderedLines(t, mustRenderProfile(t, body), nil, "Win!Plain123")
	if strings.Contains(text, "/IMAGE/") || strings.Contains(text, "MetaData") {
		t.Fatalf("index 选卷口径在 install.bat，应答不得含选卷节点:\n%s", text)
	}
	c := mustWinProfileConfig(t, body)
	if c.WinImageMode != "index" || c.WinImageKey != "2" {
		t.Fatalf("index 配置解析不符: %+v", c)
	}
}

func TestRenderProfileAnswer_WinImageNameParsed(t *testing.T) {
	const imgName = "Windows Server 2012 R2 SERVERSTANDARD"
	body := winImageProfileBody(t, map[string]string{
		"win_image_mode": "name", "win_image_key": imgName,
	})
	text := assertRenderedLines(t, mustRenderProfile(t, body), nil, "Win!Plain123")
	if strings.Contains(text, "/IMAGE/") || strings.Contains(text, "MetaData") {
		t.Fatalf("name 选卷口径在 install.bat，应答不得含选卷节点:\n%s", text)
	}
	c := mustWinProfileConfig(t, body)
	if c.WinImageMode != "name" || c.WinImageKey != imgName {
		t.Fatalf("name 配置解析不符: %+v", c)
	}
}

func TestRenderProfileAnswer_WinSourcePathAccepted(t *testing.T) {
	body := winImageProfileBody(t, map[string]string{"win_source_path": "sources/custom.wim"})
	if _, err := renderProfileAnswer(body, profileVars()); err != nil {
		t.Fatalf("介质内相对 WIM 路径应通过校验: %v", err)
	}
	c := mustWinProfileConfig(t, body)
	if c.WinSourcePath != "sources/custom.wim" {
		t.Fatalf("WinSourcePath 解析不符: %+v", c)
	}
}

func TestRenderProfileAnswer_WinImageFieldsRejectInvalid(t *testing.T) {
	cases := []struct {
		name   string
		fields map[string]string
	}{
		{"name含XML元字符", map[string]string{"win_image_mode": "name", "win_image_key": "Windows <Server>"}},
		{"name含引号", map[string]string{"win_image_mode": "name", "win_image_key": `Srv"STD`}},
		{"name为空", map[string]string{"win_image_mode": "name"}},
		{"name含感叹号", map[string]string{"win_image_mode": "name", "win_image_key": "Srv!STD"}},
		{"name含百分号", map[string]string{"win_image_mode": "name", "win_image_key": "Srv%STD"}},
		{"name含脱字符", map[string]string{"win_image_mode": "name", "win_image_key": "Srv^STD"}},
		{"name含管道符", map[string]string{"win_image_mode": "name", "win_image_key": "Srv|STD"}},
		{"index含字母", map[string]string{"win_image_mode": "index", "win_image_key": "2a"}},
		{"index含空格", map[string]string{"win_image_mode": "index", "win_image_key": "1 2"}},
		{"非法mode", map[string]string{"win_image_mode": "guid"}},
		{"path路径穿越", map[string]string{"win_source_path": "../x.wim"}},
		{"path盘符绝对路径", map[string]string{"win_source_path": `C:\x.wim`}},
		{"path非wim后缀", map[string]string{"win_source_path": "x.iso"}},
		{"path含&", map[string]string{"win_source_path": `sources/a&b.wim`}},
		{"path含换行", map[string]string{"win_source_path": "sources/a\n.wim"}},
		{"path反斜杠", map[string]string{"win_source_path": `sources\a.wim`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := renderProfileAnswer(winImageProfileBody(t, tc.fields), profileVars())
			if err == nil || AsCode(err) != CodeTemplate {
				t.Fatalf("%s 应返回 T-79，实际 err=%v", tc.name, err)
			}
		})
	}
}

func TestRenderProfileAnswer_WinImageFieldsIgnoredForNonWindows(t *testing.T) {
	// 非 windows body 夹带脏镜像字段：不校验、不进产物（零回归）。
	body := []byte(`{"__fmt":"profile","target_os":"kylin","root_password":"K!2345",` +
		`"win_image_mode":"bogus","win_image_key":"<evil>","win_source_path":"&bad"}`)
	text := assertRenderedLines(t, mustRenderProfile(t, body), []string{
		"part /boot --fstype=xfs --size=1024", "@core", "rootpw --iscrypted $6$",
	}, "K!2345")
	if strings.Contains(text, "evil") || strings.Contains(text, "bad") {
		t.Fatalf("非 windows 不得消费镜像版本字段:\n%s", text)
	}
}

// ---- Windows 管理员口令（win_admin_password）：模板给定即写入，且不再首登轮换 ----

func TestRenderProfileAnswer_UnattendAdminPasswordFromForm(t *testing.T) {
	body := []byte(`{"__fmt":"profile","target_os":"windows","hostname":"win-node",` +
		`"win_admin_password":"Oob!2345Aa"}`)
	out, err := renderProfileAnswer(body, profileVars())
	if err != nil {
		t.Fatalf("带 win_admin_password 应渲染成功: %v", err)
	}
	s := string(out)
	if !strings.Contains(s, "<Value>Oob!2345Aa</Value>") {
		t.Fatalf("AdministratorPassword 必须取模板口令:\n%s", s)
	}
	if strings.Contains(s, "net user Administrator") {
		t.Fatalf("给了模板口令就不得再首登轮换:\n%s", s)
	}
	// 应答文件仍要在首登后删除，避免明文口令留在盘上。
	if !strings.Contains(s, `del /f /q C:\Windows\Panther\Unattend.xml`) {
		t.Fatalf("首登命令必须保留删除应答文件: %s", s)
	}
	if !strings.Contains(s, "<Order>1</Order>") {
		t.Fatalf("无轮换时删除命令应为 Order 1:\n%s", s)
	}
	if !strings.Contains(s, "win_admin_password") {
		t.Fatalf("注释应说明口令来源，便于现场核对:\n%s", s)
	}
}

func TestRenderProfileAnswer_UnattendNoAdminPasswordKeepsRotation(t *testing.T) {
	body := []byte(`{"__fmt":"profile","target_os":"windows","hostname":"win-node"}`)
	out, err := renderProfileAnswer(body, profileVars())
	if err != nil {
		t.Fatalf("空口令应保持旧行为: %v", err)
	}
	s := string(out)
	if !strings.Contains(s, "net user Administrator") {
		t.Fatalf("空口令时仍应首登轮换（零回归）:\n%s", s)
	}
	if strings.Contains(s, "win_admin_password") {
		t.Fatalf("空口令时不得出现模板口令注释:\n%s", s)
	}
}

func TestRenderProfileAnswer_UnattendAdminPasswordRejects(t *testing.T) {
	bad := []string{
		"short7!",                     // 少于 8 位
		"has@pass1",                   // 含 @
		"中文密码12345",               // 非 ASCII
		" leading1",                   // 首空格
		strings.Repeat("a", 65),       // 超长
		"tab\tinpass",                 // 控制字符
	}
	for _, pw := range bad {
		body, _ := jsonMarshalProfile(map[string]string{
			"__fmt": "profile", "target_os": "windows", "win_admin_password": pw,
		})
		if _, err := renderProfileAnswer(body, profileVars()); AsCode(err) != CodeTemplate {
			t.Errorf("非法 Windows 口令 %q 必须 T-79，得到 %v", pw, err)
		}
	}
}

// TestDebianPreseed_StaticNetworkFallbacks 锁定 B7-c 的两条修法同时存在：
// preseed/url 网络预置下 netcfg 在预置文件加载前已跑完，静态项既不会自动
// 生效，也不会落盘（真机 syslog 是 "Writing DHCP stanza for ens192"）。
// ① preseed/run 让 d-i 重跑 netcfg（官方安装手册 B.4.3 给的办法）；
// ② late_command 在安装收尾按预置值覆写 interfaces / resolv.conf（兜底，
//    不依赖 netcfg 的分支判断）。
func TestDebianPreseed_StaticNetworkFallbacks(t *testing.T) {
	staticBody := []byte(`{"__fmt":"profile","target_os":"debian","ip_mode":"static",` +
		`"static_ip":"192.168.17.143","netmask":"255.255.255.0","gateway":"192.168.17.1",` +
		`"dns":"223.5.5.5","hostname":"deb-gen","root_password":"D2345"}`)
	out, err := renderProfileAnswer(staticBody, profileVars())
	if err != nil {
		t.Fatalf("Debian 静态 preseed 渲染失败: %v", err)
	}
	text := string(out)
	for _, want := range []string{
		"d-i netcfg/choose_interface select auto",
		"d-i preseed/run string http://192.168.17.5:8081/boot/preseed-netcfg-rerun.sh",
		// 接口名必须跳过 loopback 行：上一版取了第一个 ^iface 行（= lo），
		// 真机装出 `iface lo inet static`，目标系统开机没网。
		"n=$(grep ^iface /etc/network/interfaces | grep -v loopback | head -n1); set -- $n; n=$2",
		"iface %s inet static",
		"address 192.168.17.143",
		"netmask 255.255.255.0",
		"gateway 192.168.17.1",
		"echo nameserver 223.5.5.5 > /etc/resolv.conf",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("Debian 静态 preseed 缺 %q:\n%s", want, text)
		}
	}

	// DHCP 方案：不得引入 preseed/run 与静态兜底，避免安装中多一次断网。
	dhcpBody := []byte(`{"__fmt":"profile","target_os":"debian","ip_mode":"dhcp",` +
		`"hostname":"deb-gen","root_password":"D2345"}`)
	outDHCP, err := renderProfileAnswer(dhcpBody, profileVars())
	if err != nil {
		t.Fatalf("Debian DHCP preseed 渲染失败: %v", err)
	}
	textDHCP := string(outDHCP)
	for _, banned := range []string{"preseed/run", "inet static"} {
		if strings.Contains(textDHCP, banned) {
			t.Fatalf("Debian DHCP preseed 不应含 %q:\n%s", banned, textDHCP)
		}
	}
}
