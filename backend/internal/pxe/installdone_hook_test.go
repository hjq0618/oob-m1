package pxe

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const hookTestURL = "http://192.168.17.1:8081/iso/6f0d388af9f8/"

// 自建纯文本 kickstart 没有回执 → 必须补 %post ... %end，且幂等。
func TestEnsureInstallDoneHook_KickstartRaw(t *testing.T) {
	body := []byte("install\nlang zh_CN.UTF-8\nrootpw --plaintext x\nreboot\n")
	got := ensureInstallDoneHook(body, "kickstart", "00:0c:29:aa:bb:03", hookTestURL)
	s := string(got)
	if !strings.Contains(s, "%post") || !strings.Contains(s, installDonePath) || !strings.Contains(s, "%end") {
		t.Fatalf("kickstart 产物未补回执: %s", s)
	}
	if !strings.Contains(s, "mac=000c29aabb03") {
		t.Fatalf("回执 MAC 未归一: %s", s)
	}
	// 幂等：再补一次不应出现第二段 %post。
	again := string(ensureInstallDoneHook(got, "kickstart", "00:0c:29:aa:bb:03", hookTestURL))
	if strings.Count(again, "%post") != 1 {
		t.Fatalf("回执段被重复注入: %d", strings.Count(again, "%post"))
	}
	if again != s {
		t.Fatal("幂等调用改变了产物")
	}
}

// 已带内置回执（profile 渲染结果）→ 原样返回，不重复追加。
func TestEnsureInstallDoneHook_AlreadyHasHook(t *testing.T) {
	body := []byte("%post\n(curl -fsS '" + hookTestURL + "pxe/install/done?mac=000c29aabb03' >/dev/null 2>&1) || true\n%end\n")
	got := string(ensureInstallDoneHook(body, "kickstart", "00:0c:29:aa:bb:03", hookTestURL))
	if got != string(body) {
		t.Fatalf("已有回执时应原样返回，得到:\n%s", got)
	}
}

// preseed 走 late_command，不能出现 %post。
func TestEnsureInstallDoneHook_Preseed(t *testing.T) {
	body := []byte("d-i debian-installer/locale string zh_CN.UTF-8\nd-i grub-installer/only_debian boolean true\n")
	got := string(ensureInstallDoneHook(body, "preseed", "000c29aabb03", hookTestURL))
	if !strings.Contains(got, "d-i preseed/late_command string") {
		t.Fatalf("preseed 未补 late_command: %s", got)
	}
	if strings.Contains(got, "%post") {
		t.Fatalf("preseed 不应出现 %%post: %s", got)
	}
	if !strings.Contains(got, installDonePath+"?mac=000c29aabb03") {
		t.Fatalf("preseed 回执地址不完整: %s", got)
	}
	again := string(ensureInstallDoneHook([]byte(got), "preseed", "000c29aabb03", hookTestURL))
	if strings.Count(again, installDonePath) != 1 {
		t.Fatalf("preseed 回执被重复注入: %d", strings.Count(again, installDonePath))
	}
}

// 不满足注入条件时绝不改动产物：无 MAC、安装源不是 http(s)、族不在覆盖范围。
func TestEnsureInstallDoneHook_Noop(t *testing.T) {
	body := []byte("install\nreboot\n")
	cases := []struct {
		name string
		kind string
		mac  string
		url  string
	}{
		{"空族", "", "000c29aabb03", hookTestURL},
		{"无MAC", "kickstart", "", hookTestURL},
		{"相对URL", "kickstart", "000c29aabb03", "/iso/6f0d388af9f8/"},
		{"非http scheme", "kickstart", "000c29aabb03", "ftp://192.168.17.1/iso/"},
	}
	for _, c := range cases {
		if got := string(ensureInstallDoneHook(body, c.kind, c.mac, c.url)); got != string(body) {
			t.Fatalf("%s: 不应改动产物，得到 %s", c.name, got)
		}
	}
}

// 端到端落到产物：自建纯文本 kickstart 模板经 PrepareInstall 落盘的应答文件
// 必须带完成回执（这是 t3 那类「自定义模板」实际走的路径）。
func TestPrepareInstall_RawAnswerGetsInstallDoneHook(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)

	in := defaultInstallInput()
	in.TargetOS = "kylin"
	in.Template = "kickstart"
	in.MAC = "00:0c:29:aa:bb:03"
	in.AnswerBody = "install\nlang zh_CN.UTF-8\nrootpw --plaintext x\nreboot\n" // 自建纯文本，无回执
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("备料失败: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(plan.AnswerName)))
	if err != nil {
		t.Fatalf("读应答产物失败: %v", err)
	}
	body := string(raw)
	if !strings.Contains(body, installDonePath+"?mac=000c29aabb03") {
		t.Fatalf("落盘应答缺完成回执: %s", body)
	}
	if strings.Count(body, "%post") != 1 {
		t.Fatalf("回执段数量异常: %d", strings.Count(body, "%post"))
	}
}

// preseed 已有 late_command（内置 Debian 模板会回写 hostname）→ 必须并入同一行，
// 不能新增第二个同名键（d-i 是单值键，后写会覆盖前写）。
func TestEnsureInstallDoneHook_PreseedMergesExistingLateCommand(t *testing.T) {
	body := []byte("d-i preseed/late_command string in-target sh -c 'echo node-01 > /etc/hostname; hostname node-01'\n")
	got := string(ensureInstallDoneHook(body, "preseed", "000c29aabb03", hookTestURL))
	if strings.Count(got, "d-i preseed/late_command string") != 1 {
		t.Fatalf("late_command 键被写重: %s", got)
	}
	if !strings.Contains(got, "echo node-01 > /etc/hostname") {
		t.Fatalf("原有 hostname 回写丢失: %s", got)
	}
	if !strings.Contains(got, installDonePath+"?mac=000c29aabb03") {
		t.Fatalf("回执未并入: %s", got)
	}
	again := string(ensureInstallDoneHook([]byte(got), "preseed", "000c29aabb03", hookTestURL))
	if again != got {
		t.Fatalf("幂等调用改变了产物:\n%s", again)
	}
}

// Windows：完成信号只能由 WinPE 脚本打（应答里没有 %post 可挂），必须在重启之前。
func TestWindowsInstallBAT_Receipt(t *testing.T) {
	url := "http://192.168.17.1:8081/iso/6f0d388af9f8/sources/install.wim"
	withMAC := string(renderWindowsInstallBATDrivers(url, 0, "index", "1", nil, "00:0c:29:aa:bb:03", "http://192.168.17.1:8081", "", ""))
	if !strings.Contains(withMAC, installDonePath+"?mac=000c29aabb03") {
		t.Fatalf("带 MAC 的 Windows install.bat 缺完成回执")
	}
	fi := strings.Index(withMAC, installDonePath)
	ri := strings.Index(withMAC, "install finished, rebooting")
	if fi < 0 || ri < 0 || fi > ri {
		t.Fatalf("回执必须在重启之前（receipt=%d reboot=%d）", fi, ri)
	}
	without := string(renderWindowsInstallBATDrivers(url, 0, "index", "1", nil, "", "", "", ""))
	if strings.Contains(without, installDonePath) {
		t.Fatalf("无 MAC 时不应写回执（会打不通还拖慢装机）")
	}
}

// 族判定：kickstart / preseed / autoyast / autoinstall 都补，Windows 不补。
func TestInstallDoneHookKind(t *testing.T) {
	cases := []struct {
		name          string
		os            string
		autoinstall   bool
		preseedTarget bool
		suse          bool
		want          string
	}{
		{"kylin", "kylin", false, false, false, "kickstart"},
		{"centos", "centos-rhel", false, false, false, "kickstart"},
		{"debian", "debian", false, true, false, "preseed"},
		{"windows", "windows", false, false, false, ""},
		{"suse", "suse", false, false, true, "autoyast"},
		{"ubuntu-autoinstall", "ubuntu", true, false, false, "autoinstall"},
	}
	for _, c := range cases {
		if got := installDoneHookKind(c.os, c.autoinstall, c.preseedTarget, c.suse); got != c.want {
			t.Fatalf("%s: kind=%q，期望 %q", c.name, got, c.want)
		}
	}
}

// AutoYaST：必须写进 <scripts><post-scripts> 列表，且排在 <software> 之前
// （profile.rng 是字母顺序 sequence，元素乱序 YaST 会整份拒绝）。
func TestEnsureInstallDoneHook_AutoYaST(t *testing.T) {
	body := []byte(`<profile xmlns="http://www.suse.com/1.0/yast2ns" xmlns:config="http://www.suse.com/1.0/configns">
  <software>
    <patterns config:type="list">
      <pattern>enhanced_base</pattern>
    </patterns>
  </software>
  <timezone>
    <timezone>Asia/Shanghai</timezone>
  </timezone>
  <users config:type="list">
    <user><username>root</username></user>
  </users>
</profile>
`)
	got := string(ensureInstallDoneHook(body, "autoyast", "00:0c:29:aa:bb:03", hookTestURL))
	if !strings.Contains(got, "<post-scripts") || !strings.Contains(got, "<source><![CDATA[") {
		t.Fatalf("AutoYaST 未写入 post-scripts: %s", got)
	}
	if !strings.Contains(got, installDonePath+"?mac=000c29aabb03") {
		t.Fatalf("AutoYaST 回执地址缺失: %s", got)
	}
	si := strings.Index(got, "<scripts>")
	sw := strings.Index(got, "<software>")
	if si < 0 || sw < 0 || si > sw {
		t.Fatalf("scripts 必须排在 software 之前（scripts=%d software=%d）", si, sw)
	}
	if strings.Count(got, "<scripts>") != 1 {
		t.Fatalf("scripts 段重复: %d", strings.Count(got, "<scripts>"))
	}
	again := string(ensureInstallDoneHook([]byte(got), "autoyast", "00:0c:29:aa:bb:03", hookTestURL))
	if again != got {
		t.Fatalf("幂等调用改变了 AutoYaST 产物")
	}

	// 已存在 post-scripts（自建模板）→ 并入既有列表，不新建 <scripts>。
	existing := []byte(`<profile>
  <scripts>
    <post-scripts config:type="list">
      <script><filename>old.sh</filename><source><![CDATA[echo old]]></source></script>
    </post-scripts>
  </scripts>
</profile>
`)
	g2 := string(ensureInstallDoneHook(existing, "autoyast", "000c29aabb03", hookTestURL))
	if strings.Count(g2, "<scripts>") != 1 || !strings.Contains(g2, "old.sh") {
		t.Fatalf("已有 scripts 时被破坏: %s", g2)
	}
	if !strings.Contains(g2, "oob-install-done.sh") {
		t.Fatalf("未并入既有 post-scripts: %s", g2)
	}
}

// cloud-init autoinstall：追加到 late-commands 列表里，缩进与既有项一致；
// 没有 late-commands 节时在 autoinstall: 下新建。
func TestEnsureInstallDoneHook_Autoinstall(t *testing.T) {
	body := []byte(`#cloud-config
autoinstall:
  version: 1
  identity:
    hostname: node-01
  late-commands:
    - echo "OOB-M4 autoinstall handoff" > /target/var/log/oob-m4-handoff
`)
	got := string(ensureInstallDoneHook(body, "autoinstall", "00:0c:29:aa:bb:03", hookTestURL))
	if strings.Count(got, "late-commands:") != 1 {
		t.Fatalf("late-commands 节被写重: %s", got)
	}
	if !strings.Contains(got, installDonePath+"?mac=000c29aabb03") {
		t.Fatalf("autoinstall 回执缺失: %s", got)
	}
	// 新增项必须是 4 空格缩进的列表项，且排在原有项之后。
	idxOld := strings.Index(got, "autoinstall handoff")
	idxNew := strings.Index(got, installDonePath)
	if idxOld < 0 || idxNew < 0 || idxNew < idxOld {
		t.Fatalf("新项未排在既有 late-commands 之后: %s", got)
	}
	if !strings.Contains(got, "\n    - sh -c ") {
		t.Fatalf("列表项缩进不符合 4 空格约定: %s", got)
	}
	again := string(ensureInstallDoneHook([]byte(got), "autoinstall", "000c29aabb03", hookTestURL))
	if again != got {
		t.Fatalf("幂等调用改变了 autoinstall 产物")
	}

	// 无 late-commands 节 → 在 autoinstall: 下补一节。
	plain := []byte("autoinstall:\n  version: 1\n  identity:\n    hostname: n1\n")
	g2 := string(ensureInstallDoneHook(plain, "autoinstall", "000c29aabb03", hookTestURL))
	if !strings.Contains(g2, "  late-commands:\n    - sh -c ") {
		t.Fatalf("缺少 late-commands 时未补节: %s", g2)
	}
}
