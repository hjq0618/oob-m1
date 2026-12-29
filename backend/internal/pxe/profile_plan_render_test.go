package pxe

import (
	"strings"
	"testing"
)

func renderWithFirmware(t *testing.T, body, firmware string) string {
	t.Helper()
	out, err := renderProfileAnswer([]byte(body), varsWith(map[string]string{"firmware": firmware}))
	if err != nil {
		t.Fatalf("渲染失败 firmware=%s: %v", firmware, err)
	}
	return string(out)
}

func TestPlanRender_KickstartUEFIHasESPAndNoAutopart(t *testing.T) {
	body := `{"__fmt":"profile","target_os":"kylin","partition_mode":"auto_plain",` +
		`"firmware":"uefi","disk_size_gb":32,"root_password":"K!2345"}`
	got := renderWithFirmware(t, body, "uefi")
	for _, want := range []string{
		"part /boot/efi --fstype=efi --size=512",
		"part /boot --fstype=xfs --size=1024",
		"part / --fstype=xfs --grow",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("UEFI kickstart 缺 %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "autopart") {
		t.Fatalf("UEFI kickstart 不得再调用 autopart:\n%s", got)
	}
}

func TestPlanRender_KickstartBIOSHasNoESP(t *testing.T) {
	body := `{"__fmt":"profile","target_os":"kylin","partition_mode":"auto_plain",` +
		`"firmware":"bios","disk_size_gb":32,"root_password":"K!2345"}`
	got := renderWithFirmware(t, body, "bios")
	if strings.Contains(got, "part /boot/efi") {
		t.Fatalf("BIOS kickstart 不得有 ESP 分区:\n%s", got)
	}
	if !strings.Contains(got, "part / --fstype=xfs --grow") {
		t.Fatalf("BIOS root 应 grow:\n%s", got)
	}
}

func TestPlanRender_PreseedUEFIRecipe(t *testing.T) {
	body := `{"__fmt":"profile","target_os":"ubuntu","answer_format":"preseed",` +
		`"partition_mode":"auto_plain","firmware":"uefi","disk_size_gb":32,` +
		`"root_password":"P!2345"}`
	got := renderWithFirmware(t, body, "uefi")
	for _, want := range []string{
		"oob-plan ::",
		"mountpoint{ /boot/efi }",
		"method{ efi }",
		"mountpoint{ /boot }",
		"mountpoint{ / }",
		"$primary{ }",
		"$bootable{ }",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("UEFI preseed recipe 缺 %q:\n%s", want, got)
		}
	}
	// partman 只接受「每个物理分区都标 primary、且仅一个 bootable」的配方。
	if n := strings.Count(got, "$bootable{ }"); n != 1 {
		t.Fatalf("preseed recipe 只允许一个 bootable，实际 %d:\n%s", n, got)
	}
	if n := strings.Count(got, "$primary{ }"); n != 4 {
		t.Fatalf("ESP+/boot+swap+root 四个物理分区都需 primary，实际 %d:\n%s", n, got)
	}
	// 续行符只能出现在 recipe 内部：紧挨下一个 d-i 问题的那一行必须收尾，
	// 否则整段 d-i 键会被吞进 expert_recipe 字符串（症状 No root file system）。
	lines := strings.Split(got, "\n")
	for i, ln := range lines {
		if strings.HasPrefix(strings.TrimSpace(ln), "d-i partman/confirm_write_new_label") {
			prev := strings.TrimSpace(lines[i-1])
			if strings.HasSuffix(prev, "\\") {
				t.Fatalf("expert_recipe 最后一行不得带续行符:\n%s", got)
			}
		}
	}
	// disk/choose_recipe 是独立配置项，带续行符会把后续配方并进 disk 值，
	// partman 静默回落到默认 recipe（没有独立 /boot、swap 尺寸不对）。
	for i, ln := range lines {
		if !strings.HasPrefix(strings.TrimSpace(ln), "d-i partman-auto/disk string") {
			continue
		}
		if strings.HasSuffix(strings.TrimSpace(ln), "\\") {
			t.Fatalf("partman-auto/disk 不得带续行符:\n%s", got)
		}
		next := strings.TrimSpace(lines[i+1])
		if !strings.HasPrefix(next, "d-i partman-auto/choose_recipe select oob-plan") {
			t.Fatalf("disk 的下一行必须是 choose_recipe，实际 %q:\n%s", next, got)
		}
		if strings.HasSuffix(next, "\\") {
			t.Fatalf("partman-auto/choose_recipe 不得带续行符:\n%s", got)
		}
	}
}

func TestPlanRender_AutoinstallUEFIOnlyESPFlaggedBoot(t *testing.T) {
	body := `{"__fmt":"profile","target_os":"ubuntu","partition_mode":"auto_plain",` +
		`"firmware":"uefi","disk_size_gb":32,"root_password":"A!2345"}`
	got := renderWithFirmware(t, body, "uefi")
	if !strings.Contains(got, "path: /boot/efi") || !strings.Contains(got, "fstype: fat32") {
		t.Fatalf("UEFI autoinstall 必须有 ESP:\n%s", got)
	}
	if n := strings.Count(got, "flag: boot"); n != 1 {
		t.Fatalf("UEFI autoinstall 只允许 ESP 一个 boot 标记，实际 %d:\n%s", n, got)
	}
	if strings.Contains(got, "      name: direct") || strings.Contains(got, "      name: lvm") {
		t.Fatalf("不得再交给 subiquity layout:\n%s", got)
	}
}

func TestPlanRender_AutoinstallLVMRootIsGrow(t *testing.T) {
	body := `{"__fmt":"profile","target_os":"ubuntu","partition_mode":"auto_lvm",` +
		`"firmware":"bios","disk_size_gb":32,"root_password":"A!2345"}`
	got := renderWithFirmware(t, body, "bios")
	if !strings.Contains(got, "type: lvm_volgroup") || !strings.Contains(got, "id: lv-root") {
		t.Fatalf("LVM 应输出 vg/root LV:\n%s", got)
	}
	if !strings.Contains(got, "size: -1") {
		t.Fatalf("root LV 应 grow 到 -1:\n%s", got)
	}
}
