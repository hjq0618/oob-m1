package pxe

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// CentOS 7 的 type1 基础卷是 8.3 截断名：.treeinfo → _TREEINF.;1，
// LiveOS/squashfs.img → SQUASHFS.IMG;1。这两项以前被白名单丢掉，导致导入后
// 既没有 treeinfo 也没有 stage2，安装器在 "Starting installer" 处必然失败。
func TestSafeArtifactNameCentOS7Aliases(t *testing.T) {
	cases := map[string]string{
		"_TREEINF.;1":    ".treeinfo",
		".TREEINFO;1":    ".treeinfo",
		"TREEINFO;1":     ".treeinfo",
		"SQUASHFS.IMG;1": "squashfs.img",
		"INSTALL.IMG;1":  "install.img",
	}
	for in, want := range cases {
		got, ok := safeArtifactName(in)
		if !ok || got != want {
			t.Fatalf("safeArtifactName(%q)=%q,%v，期望 %q,true", in, got, ok, want)
		}
	}
	// 不能因为兼容 8.3 别名就放宽到任意名字
	for _, in := range []string{"_DISCINF.;1", "TRANS.TBL;1", "README.;1"} {
		if _, ok := safeArtifactName(in); ok {
			t.Fatalf("safeArtifactName(%q) 不应通过", in)
		}
	}
	if k := artifactKind("squashfs.img"); k != "stage2" {
		t.Fatalf("squashfs.img 应归 stage2，实际 %q", k)
	}
}

// CentOS 7 的 GNOME 只有 group `gnome-desktop`，没有 environment
// `gnome-desktop-environment`；版本 7.x 必须渲染成 group，否则 anaconda 报找不到组。
func TestKickstartGNOMEGroupByVersion(t *testing.T) {
	body := []byte(`{"__fmt":"profile","target_os":"centos-rhel","desktop":"gnome","root_password":"C!23456"}`)
	vars7 := profileVars()
	vars7["os_version"] = "7.9"
	out7, err := renderProfileAnswer(body, vars7)
	if err != nil {
		t.Fatalf("CentOS7 渲染失败: %v", err)
	}
	text7 := string(out7)
	if !containsLine(text7, "@gnome-desktop\n") || containsLine(text7, "@^gnome-desktop-environment") {
		t.Fatalf("CentOS 7 应使用 group gnome-desktop:\n%s", text7)
	}

	vars8 := profileVars()
	vars8["os_version"] = "8.5"
	out8, err := renderProfileAnswer(body, vars8)
	if err != nil {
		t.Fatalf("CentOS8 渲染失败: %v", err)
	}
	text8 := string(out8)
	if !containsLine(text8, "@^gnome-desktop-environment\n") {
		t.Fatalf("CentOS 8 应使用 environment gnome-desktop-environment:\n%s", text8)
	}
}

func TestKickstartGNOMEDesktopRuntime(t *testing.T) {
	body := []byte(`{"__fmt":"profile","target_os":"centos-rhel","desktop":"gnome","root_password":"C!23456"}`)
	vars := profileVars()
	vars["os_version"] = "7.9"
	out, err := renderProfileAnswer(body, vars)
	if err != nil {
		t.Fatalf("CentOS7 渲染失败: %v", err)
	}
	text := string(out)
	// @gnome-desktop 组在 CentOS 7 不含 X 服务端，实测装完 gdm 报
	// "/usr/bin/X (No such file or directory)"，桌面不可用。
	for _, pkg := range []string{"xorg-x11-server-Xorg\n", "xorg-x11-xinit\n", "xorg-x11-drivers\n"} {
		if !containsLine(text, pkg) {
			t.Fatalf("CentOS 7 桌面装机缺 %q（gdm 起不来）:\n%s", pkg, text)
		}
	}
	// kickstart 的 `graphical` 只改安装过程界面，不改系统 default.target；
	// 不落 graphical.target 的话重启只会进文本登录。
	if !strings.Contains(text, "systemctl set-default graphical.target") {
		t.Fatalf("桌面装机未把 default.target 设为 graphical:\n%s", text)
	}
	// chroot 里 systemd 不是 PID 1，systemctl set-default 可能被拒；必须同时落一条软链。
	if !strings.Contains(text, "ln -sfn /lib/systemd/system/graphical.target /etc/systemd/system/default.target") {
		t.Fatalf("缺 default.target 软链兜底（chroot 内 systemctl 可能拒绝）:\n%s", text)
	}
	// BIOS 装机没有 ESP，不应去碰 EFI/BOOT；/boot/efi 守卫必须仍在。
	if !strings.Contains(text, "if [ -d /boot/efi/EFI ]; then") {
		t.Fatalf("缺 /boot/efi 守卫，BIOS 链路会被 UEFI 段影响:\n%s", text)
	}
}

func containsLine(s, line string) bool {
	for i := 0; i+len(line) <= len(s); i++ {
		if s[i:i+len(line)] == line && (i == 0 || s[i-1] == '\n') {
			return true
		}
	}
	return false
}

// CentOS 7 的 Anaconda/yum 会按 primary.xml 的 <rpm:header-range> 发单区间
// Range 请求（现场 "bytes=1384-29955"），只取 RPM 头部读取包元数据。
// 若数据面忽略 Range 回 200 全量，客户端会因拿到超预期正文而中止连接
// （现场每次仅发出 128KB 即 RST），yum 判定下载失败并无限重试，
// 最终 "Error populating transaction" 装机失败。本组用例锁住单区间语义。
func TestParseByteRange(t *testing.T) {
	const size = 778292
	cases := []struct {
		name    string
		header  string
		want    byteRange
		present bool
		ok      bool
	}{
		{"约定头部区间", "bytes=1384-29955", byteRange{1384, 28572}, true, true},
		{"到文件尾", "bytes=778000-", byteRange{778000, 292}, true, true},
		{"末 N 字节", "bytes=-1024", byteRange{777268, 1024}, true, true},
		{"末 N 字节超过文件", "bytes=-999999", byteRange{0, size}, true, true},
		{"末尾越界被收敛", "bytes=777000-9999999", byteRange{777000, 1292}, true, true},
		{"起点越界", "bytes=778292-778400", byteRange{}, true, false},
		{"区间反向", "bytes=300-100", byteRange{}, true, false},
		{"单位非 bytes", "items=0-10", byteRange{}, false, false},
		{"多区间不支持", "bytes=0-1,5-9", byteRange{}, false, false},
		{"无 Range", "", byteRange{}, false, false},
	}
	for _, c := range cases {
		got, present, ok := parseByteRange(c.header, size)
		if present != c.present || ok != c.ok || (ok && got != c.want) {
			t.Fatalf("%s: parseByteRange(%q)=%+v,%v,%v，期望 %+v,%v,%v",
				c.name, c.header, got, present, ok, c.want, c.present, c.ok)
		}
	}
}

// Joliet 目录项名上限 64 字符，CentOS 7 DVD 的 Packages/ 里有 22 个长名 RPM
// 被截断（连 .rpm 尾缀都掉了）。anaconda 按 primary.xml 的 <location href>
// 取全名会 404，yum 反复重试后报 "Error populating transaction"。
// 本用例锁住"截断名 → 真实名"的还原规则：前缀唯一命中才算，歧义宁可不改。
func TestMatchTruncatedPackageNames(t *testing.T) {
	reals := []string{
		"gnome-shell-extension-horizontal-workspaces-3.28.1-17.el7_9.noarch.rpm",
		"plymouth-plugin-two-step-0.8.9-0.34.20140113.el7.centos.x86_64.rpm",
		"texlive-collection-basic-svn26314.0-45.20130427_r30134.el7.noarch.rpm",
		"texlive-collection-latex-svn25030.0-45.20130427_r30134.el7.noarch.rpm",
		"kernel-3.10.0-1160.el7.x86_64.rpm",
		"kernel-devel-3.10.0-1160.el7.x86_64.rpm",
	}
	shorts := []string{
		"gnome-shell-extension-horizontal-workspaces-3.28.1-17.el7_9.noar",
		"plymouth-plugin-two-step-0.8.9-0.34.20140113.el7.centos.x86_64.r",
		"texlive-collection-basic-svn26314.0-45.20130427_r30134.el7.noarc",
		"kernel-3.10.0-1160.el7.x86_64.rpm", // 精确命中，不应被改写
		"kernel",                            // 前缀有歧义（kernel / kernel-devel），必须放弃
		"nothing-matches-this-",
	}
	got := matchTruncatedPackageNames(shorts, reals)
	want := map[string]string{
		"gnome-shell-extension-horizontal-workspaces-3.28.1-17.el7_9.noar": "gnome-shell-extension-horizontal-workspaces-3.28.1-17.el7_9.noarch.rpm",
		"plymouth-plugin-two-step-0.8.9-0.34.20140113.el7.centos.x86_64.r": "plymouth-plugin-two-step-0.8.9-0.34.20140113.el7.centos.x86_64.rpm",
		"texlive-collection-basic-svn26314.0-45.20130427_r30134.el7.noarc": "texlive-collection-basic-svn26314.0-45.20130427_r30134.el7.noarch.rpm",
	}
	if len(got) != len(want) {
		t.Fatalf("还原条目数 = %d，期望 %d：%v", len(got), len(want), got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("%q → %q，期望 %q", k, got[k], v)
		}
	}
	if _, ok := got["kernel"]; ok {
		t.Fatal("前缀歧义（kernel / kernel-devel）不得改写")
	}
	if _, ok := got["kernel-3.10.0-1160.el7.x86_64.rpm"]; ok {
		t.Fatal("精确命中的名字不应出现在改写表")
	}
}

// 单区间 GET 必须回 206 + Content-Range，正文恰好是该区间字节（不多发整包）。
// UEFI 装完后必须留下 EFI/BOOT 标准回退引导文件：现场 VMware EFI 在 NVRAM
// 启动项失效时停在上电菜单等人工回车，有了 BOOTX64.EFI 才会自动进 GRUB。
func TestKickstartUEFIFallbackBootloader(t *testing.T) {
	body := []byte(`{"__fmt":"profile","target_os":"centos-rhel","desktop":"gnome","root_password":"C!23456"}`)
	vars := profileVars()
	vars["os_version"] = "7.9"
	out, err := renderProfileAnswer(body, vars)
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	text := string(out)
	for _, want := range []string{
		"if [ -d /boot/efi/EFI ]; then",
		"mkdir -p /boot/efi/EFI/BOOT",
		"shimx64.efi) dst=BOOTX64.EFI",
		`cp -f "$src" "/boot/efi/EFI/BOOT/$dst"`,
		"if command -v efibootmgr >/dev/null 2>&1; then",
		`efi_loader='\EFI\redhat\grub.efi'`,
		`efibootmgr -c -l "$efi_loader" -L 'OOB-M1 Linux'`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("kickstart 缺少 UEFI 回退引导片段 %q:\n%s", want, text)
		}
	}
	// %post 必须仍以 %end 收尾，且回退段落位于 %post 内
	postIdx := strings.Index(text, "%post\n")
	endIdx := strings.LastIndex(text, "%end")
	if postIdx < 0 || endIdx < postIdx {
		t.Fatalf("kickstart 的 %%post/%%end 结构异常:\n%s", text)
	}
	if strings.Index(text, "BOOTX64.EFI") > endIdx {
		t.Fatal("回退引导片段必须写在 kickstart 的 post 段内")
	}
}
func TestRangeRequestReturnsPartialContent(t *testing.T) {
	s, data, _ := newLargeArtifactService(t, 64*1024)
	r := httptest.NewRequest(http.MethodGet, "/iso/d8b2af057a37/vmlinuz", nil)
	r.Header.Set("Range", "bytes=1384-29955")
	w := httptest.NewRecorder()
	s.assetHandler(w, r)
	if w.Code != http.StatusPartialContent {
		t.Fatalf("Range GET 应 206，得到 %d", w.Code)
	}
	const wantLen = 29955 - 1384 + 1
	if got := w.Header().Get("Content-Range"); got != "bytes 1384-29955/65536" {
		t.Fatalf("Content-Range = %q", got)
	}
	if got := w.Header().Get("Content-Length"); got != "28572" {
		t.Fatalf("Content-Length = %q，期望 %d", got, wantLen)
	}
	if w.Body.Len() != wantLen {
		t.Fatalf("正文长度 = %d，期望 %d", w.Body.Len(), wantLen)
	}
	if !bytes.Equal(w.Body.Bytes(), data[1384:29956]) {
		t.Fatal("206 正文与源文件对应区间不一致")
	}

	// 起点越界 → 416 + Content-Range: bytes */size
	r2 := httptest.NewRequest(http.MethodGet, "/iso/d8b2af057a37/vmlinuz", nil)
	r2.Header.Set("Range", "bytes=65536-70000")
	w2 := httptest.NewRecorder()
	s.assetHandler(w2, r2)
	if w2.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("越界 Range 应 416，得到 %d", w2.Code)
	}
	if got := w2.Header().Get("Content-Range"); got != "bytes */65536" {
		t.Fatalf("416 Content-Range = %q", got)
	}
}
