package pxe

// menu_default_test.go —— 认领-监听链路菜单默认项的回归测试。
//
// 真机缺陷：一键装机未填 target_mac（监听/认领模式）时，菜单是按「无 MAC」
// 渲染的，默认项是 local；机器被认领后菜单不重写，上电 30 秒超时自动落本地盘，
// 空盘 BIOS sanboot 必失败，现场表现 Operating System not found。
// 认领时必须把默认项切到安装项，否则「一键装机」等于没装。

import (
	"strings"
	"testing"
)

func TestFlipMenuDefaultToInstall(t *testing.T) {
	s, dir, m := newInstallService(t)
	const menuName = "menu/flip.ipxe.cfg"
	baseMenu := "#!ipxe\nmenu OOB-M1: kylin\nitem local Boot from local disk\n" +
		"item linux_install Install kylin - ERASES TARGET DISK\n" +
		"choose --default local --timeout 3000 selected || goto local\n"
	if _, err := s.writeRegistered(menuName, []byte(baseMenu), "menu"); err != nil {
		t.Fatalf("写入菜单失败: %v", err)
	}

	if err := s.flipMenuDefaultToInstall(menuName, "kylin"); err != nil {
		t.Fatalf("切默认项失败: %v", err)
	}
	got := string(readInstallArtifact(t, dir, menuName))
	if strings.Contains(got, "choose --default local") {
		t.Fatalf("默认项应已切到安装项:\n%s", got)
	}
	if !strings.Contains(got, "choose --default linux_install") {
		t.Fatalf("默认项应为 linux_install:\n%s", got)
	}

	// Windows 族的安装项名不同，必须切到 win_install 而不是 linux_install。
	if _, err := s.writeRegistered(menuName, []byte(baseMenu), "menu"); err != nil {
		t.Fatalf("重写菜单失败: %v", err)
	}
	if err := s.flipMenuDefaultToInstall(menuName, "windows"); err != nil {
		t.Fatalf("Windows 切默认项失败: %v", err)
	}
	winBody := string(readInstallArtifact(t, dir, menuName))
	if !strings.Contains(winBody, "choose --default win_install") {
		t.Fatalf("Windows 菜单默认项应为 win_install:\n%s", winBody)
	}

	// 自定义正文没有该写法时必须原样返回（不猜测、不破坏用户模板）。
	const custom = "#!ipxe\necho custom menu\n"
	if _, err := s.writeRegistered(menuName, []byte(custom), "menu"); err != nil {
		t.Fatalf("写入自定义菜单失败: %v", err)
	}
	if err := s.flipMenuDefaultToInstall(menuName, "kylin"); err != nil {
		t.Fatalf("自定义菜单不应报错: %v", err)
	}
	if body := string(readInstallArtifact(t, dir, menuName)); body != custom {
		t.Fatalf("自定义菜单被改动:\n%s", body)
	}

	// 非法菜单名必须拒绝（防目录穿越）。
	if err := s.flipMenuDefaultToInstall("menu/../oob-m1.db", "kylin"); err == nil {
		t.Fatal("非法菜单名应报错")
	}
	_ = m
}
