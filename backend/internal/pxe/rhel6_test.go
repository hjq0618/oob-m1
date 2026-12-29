package pxe

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

// legacyBzImage 造一个 RHEL6 世代 vmlinuz 的头部：EB 05 短跳开头、无 MZ/PE、
// 0x1FE 处 55 AA、0x202 处 "HdrS"、0x206 处 setup_version=10。
func legacyBzImage() []byte {
	b := make([]byte, 0x240)
	b[0], b[1] = 0xEB, 0x05
	copy(b[0x202:0x206], "HdrS")
	b[0x1FE], b[0x1FF] = 0x55, 0xAA
	b[0x206] = 10
	return b
}

func TestIsKernelImage_LegacyBzImage(t *testing.T) {
	b := legacyBzImage()
	if !isKernelImage(bytes.NewReader(b), 0, int64(len(b))) {
		t.Fatal("传统 bzImage（HdrS + 55AA）必须被识别为内核")
	}
	// 去掉 HdrS → 不是内核
	c := legacyBzImage()
	c[0x202] = 'X'
	if isKernelImage(bytes.NewReader(c), 0, int64(len(c))) {
		t.Fatal("无 HdrS 不能被当成内核")
	}
	// 去掉 55AA → 不是内核
	d := legacyBzImage()
	d[0x1FE] = 0
	if isKernelImage(bytes.NewReader(d), 0, int64(len(d))) {
		t.Fatal("无 55AA 引导签名不能被当成内核")
	}
	// setup_version 过低 → 不是内核
	e := legacyBzImage()
	e[0x206] = 2
	if isKernelImage(bytes.NewReader(e), 0, int64(len(e))) {
		t.Fatal("setup_version<10 不能被当成内核")
	}
}

func TestParseTreeInfoRepositories(t *testing.T) {
	data := []byte(`[header]
version = 6.10
arch = x86_64
family = Oracle Linux Server
packagedir = Packages
variants = Server
variant = Server

[variant-Server]
addons = ResilientStorage,HighAvailability
repository = Server/repodata
identity = Server/Server.cert
`)
	got := parseTreeInfoRepositories(data)
	if len(got) != 1 || len(got[0]) != 2 || got[0][0] != "Server" || got[0][1] != "repodata" {
		t.Fatalf("解析 variant 仓库失败: %v", got)
	}
	// packagedir 不是仓库目录，不得被误当成回退路径。
	for _, segs := range got {
		if segs[0] == "Packages" {
			t.Fatalf("packagedir 不应进入仓库回退路径: %v", segs)
		}
	}
	// 越界/穿越值被拒绝。
	bad := parseTreeInfoRepositories([]byte("repository = ../etc\nrepository = /abs/repodata\n"))
	if len(bad) != 0 {
		t.Fatalf("不安全路径必须被拒绝: %v", bad)
	}
}

// TestInstallMenuRHEL6 校验 RHEL6 菜单模板存在且使用 anaconda 13 的参数名。
func TestInstallMenuRHEL6(t *testing.T) {
	tpl, ok := templateText("install_menu_rhel6.txt")
	if !ok {
		t.Fatal("install_menu_rhel6.txt 缺失")
	}
	for _, want := range []string{
		"repo=@@INSTALL_URL@@",
		"stage2=@@INSTALL_URL@@images/install.img",
		"@@KS_FLAG@@=@@BASE_URL@@@@ANSWER@@",
		"choose --default local",
	} {
		if !strings.Contains(tpl, want) {
			t.Errorf("模板缺少 %q", want)
		}
	}
	if strings.Contains(tpl, "inst.repo=") || strings.Contains(tpl, "inst.stage2=") {
		t.Error("RHEL6 模板不得出现 inst.repo/inst.stage2（anaconda 13 不认）")
	}
	if _, err := os.Stat("templates/install_menu_rhel6.txt"); err != nil {
		t.Fatal(err)
	}
}
