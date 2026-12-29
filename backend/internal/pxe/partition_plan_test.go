package pxe

import (
	"strings"
	"testing"
)

func TestValidateCapabilityTable(t *testing.T) {
	if err := ValidateCapabilityTable(); err != nil {
		t.Fatalf("能力表自洽校验失败: %v", err)
	}
	if len(partitionCapabilities) < 30 {
		t.Fatalf("能力表行数过少: %d", len(partitionCapabilities))
	}
	if got := len(CapabilityDebt()); got == 0 {
		t.Fatal("U 欠账不应为空")
	}
}

// TestPartitionPlanMatrix 穷举 族 × 模式 × 固件，断言状态到错误码 / 产物的映射。
func TestPartitionPlanMatrix(t *testing.T) {
	type famCase struct {
		family string
		gen    string
		modes  []string
		set    func(c *profileConfig, mode string)
	}
	linuxSet := func(c *profileConfig, mode string) { c.PartitionMode = mode }
	cases := []famCase{
		{FamilyEl7Plus, GenEl7Plus, []string{PartitionAutoPlain, PartitionAutoLVM, PartitionCustomPlain, PartitionAdvanced}, linuxSet},
		{FamilyEl6, GenEl6, []string{PartitionAutoPlain, PartitionAutoLVM, PartitionCustomPlain, PartitionAdvanced}, linuxSet},
		{FamilyDebianPreseed, GenDebian, []string{PartitionAutoPlain, PartitionAutoLVM, PartitionCustomPlain, PartitionAdvanced}, linuxSet},
		{FamilyUbuntuPreseed, GenUbuntu, []string{PartitionAutoPlain, PartitionAutoLVM, PartitionCustomPlain, PartitionAdvanced}, linuxSet},
		{FamilyUbuntuAuto, GenUbuntu, []string{PartitionAutoPlain, PartitionAutoLVM, PartitionCustomPlain, PartitionAdvanced}, linuxSet},
		{FamilySuseAutoYaST, GenLeap156, []string{PartitionAutoPlain, PartitionAutoLVM, PartitionCustomPlain, PartitionAdvanced}, linuxSet},
		{FamilyWindows, GenWindows, []string{WinModeAuto, WinModeCustom, PartitionAutoLVM, PartitionAdvanced}, func(c *profileConfig, mode string) {
			if mode == WinModeCustom {
				c.WinPartitionMode = WinModeCustom
				c.WinPartitions = []winPartition{{Type: "primary", SizeGB: "0", FS: "ntfs"}}
				return
			}
			c.PartitionMode = mode
		}},
	}
	fws := []Firmware{FirmwareBIOS, FirmwareUEFI}
	for _, fc := range cases {
		for _, mode := range fc.modes {
			for _, fw := range fws {
				name := fc.family + "/" + mode + "/" + string(fw)
				t.Run(name, func(t *testing.T) {
					var c profileConfig
					fc.set(&c, mode)
					cp, ok := LookupCapability(fc.family, fc.gen, mode, fw)
					if !ok {
						// 表未定义的组合必须 T-136，不能悄悄放行。
						_, err := BuildPartitionPlan(c, fc.family, fw)
						if AsCode(err) != CodePartitionUndefined {
							t.Fatalf("未定义组合应 T-136，得到 %v（plan=%+v）", err, cp)
						}
						return
					}
					plan, err := BuildPartitionPlan(c, fc.family, fw)
					switch cp.State {
					case CapUnsupported:
						if AsCode(err) != CodePartitionUnsupported {
							t.Fatalf("X 应 T-130，得到 %v", err)
						}
					case CapUnimplemented:
						if AsCode(err) != CodePartitionUnimplemented {
							t.Fatalf("N 应 T-131，得到 %v", err)
						}
					case CapUnverified:
						if err != nil {
							t.Fatalf("U 必须放行，得到 %v", err)
						}
						if !hasWarning(plan, "尚未完成整机验收") {
							t.Fatalf("U 必须带验证欠账告警: %+v", plan.Warnings)
						}
					case CapVerified:
						if err != nil {
							t.Fatalf("V 应放行: %v", err)
						}
					}
					if err == nil && plan.Mode != PartitionAdvanced {
						if verr := ValidatePartitionPlan(plan, c, 0); verr != nil {
							t.Fatalf("产物自校验失败: %v plan=%+v", verr, plan)
						}
					}
				})
			}
		}
	}
}

func hasWarning(p PartitionPlan, sub string) bool {
	for _, w := range p.Warnings {
		if strings.Contains(w, sub) {
			return true
		}
	}
	return false
}


func hasPartFlag(p PartitionSpec, flag string) bool {
	for _, f := range p.Flags {
		if f == flag {
			return true
		}
	}
	return false
}

func TestBuildPartitionPlansAuto(t *testing.T) {
	// 普通族 auto：两份产物，BIOS=mbr，UEFI=gpt+ESP。
	c := profileConfig{PartitionMode: PartitionAutoPlain}
	plans, err := BuildPartitionPlans(c, FamilyEl7Plus)
	if err != nil || len(plans) != 2 {
		t.Fatalf("auto 应出两份: %v %d", err, len(plans))
	}
	if plans[0].Firmware != FirmwareBIOS || plans[0].Table != "mbr" || plans[0].Bootloader.Location != "mbr" {
		t.Fatalf("BIOS 计划错误: %+v", plans[0])
	}
	if plans[1].Firmware != FirmwareUEFI || plans[1].Table != "gpt" || plans[1].Bootloader.Location != "esp" {
		t.Fatalf("UEFI 计划错误: %+v", plans[1])
	}
	esp := findRole(plans[1], RoleESP)
	if esp == nil || esp.SizeMB != espSizeMB || esp.Mount != "/boot/efi" || esp.FS != "vfat" {
		t.Fatalf("ESP 必须是 512MB vfat /boot/efi: %+v", esp)
	}
	// advanced + auto：不可推断，必须 T-133，且不得“出一份赌另一份”。
	c = profileConfig{PartitionMode: PartitionAdvanced}
	if _, err := BuildPartitionPlans(c, FamilyEl7Plus); AsCode(err) != CodePartitionAdvancedAuto {
		t.Fatalf("advanced+auto 应 T-133，得到 %v", err)
	}
	// el6 的 UEFI 是 N：auto 整体报 T-131，不能只给 BIOS 一份。
	c = profileConfig{PartitionMode: PartitionAutoPlain}
	if _, err := BuildPartitionPlans(c, FamilyEl6); AsCode(err) != CodePartitionUnimplemented {
		t.Fatalf("el6 auto 应 T-131，得到 %v", err)
	}
	// Windows custom：BIOS 走 MBR 主分区（首个 active），UEFI 走 GPT+ESP，两侧都能出计划。
	c = profileConfig{WinPartitionMode: WinModeCustom, WinPartitions: []winPartition{{Type: "primary", SizeGB: "0", FS: "ntfs"}}}
	plans, err = BuildPartitionPlans(c, FamilyWindows)
	if err != nil || len(plans) != 2 {
		t.Fatalf("Windows custom 应出两份: %v %d", err, len(plans))
	}
	if plans[0].Firmware != FirmwareBIOS || plans[0].Table != "mbr" || plans[0].Bootloader.Location != "mbr" {
		t.Fatalf("Windows custom BIOS 计划错误: %+v", plans[0])
	}
	if len(plans[0].Partitions) != 1 || !hasPartFlag(plans[0].Partitions[0], "active") {
		t.Fatalf("Windows custom BIOS 首个主分区必须 active: %+v", plans[0].Partitions)
	}
	if findRole(plans[1], RoleESP) == nil {
		t.Fatalf("Windows custom UEFI 应有 ESP: %+v", plans[1].Partitions)
	}
	// MBR 主分区槽位只有 4 个：超过必须备料阶段 T-140，而不是让 diskpart 在 clean 之后才炸。
	c = profileConfig{WinPartitionMode: WinModeCustom, WinPartitions: []winPartition{
		{Type: "primary", SizeGB: "10", FS: "ntfs"},
		{Type: "primary", SizeGB: "10", FS: "ntfs"},
		{Type: "primary", SizeGB: "10", FS: "ntfs"},
		{Type: "primary", SizeGB: "10", FS: "ntfs"},
		{Type: "primary", SizeGB: "0", FS: "ntfs"},
	}}
	if _, err := BuildPartitionPlan(c, FamilyWindows, FirmwareBIOS); AsCode(err) != CodePartitionGeometry {
		t.Fatalf("5 个主分区应 T-140，得到 %v", err)
	}
}

func findRole(p PartitionPlan, role PartRole) *PartitionSpec {
	for i := range p.Partitions {
		if p.Partitions[i].Role == role {
			return &p.Partitions[i]
		}
	}
	return nil
}

func TestPartitionPlanGeometry(t *testing.T) {
	// SUSE BIOS：无 ESP，/boot 4096，swap 2048，root grow。
	c := profileConfig{PartitionMode: PartitionAutoPlain}
	p, err := BuildPartitionPlan(c, FamilySuseAutoYaST, FirmwareBIOS)
	if err != nil {
		t.Fatal(err)
	}
	if findRole(p, RoleESP) != nil {
		t.Fatalf("BIOS 不应有 ESP: %+v", p.Partitions)
	}
	if b := findRole(p, RoleBoot); b == nil || b.SizeMB != suseBootMB {
		t.Fatalf("/boot 应为 4096MB: %+v", b)
	}
	if s := findRole(p, RoleSwap); s == nil || s.SizeMB != defaultSwap {
		t.Fatalf("swap 应为 2048MB: %+v", s)
	}
	if r := findRole(p, RoleRoot); r == nil || r.SizeMB != 0 {
		t.Fatalf("root 必须 grow: %+v", r)
	}
	// SUSE UEFI：ESP + /boot + swap + root，编号连续，只有一个 grow。
	p, err = BuildPartitionPlan(c, FamilySuseAutoYaST, FirmwareUEFI)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Partitions) != 4 {
		t.Fatalf("UEFI 应有 4 个分区: %+v", p.Partitions)
	}
	grow := 0
	for i, part := range p.Partitions {
		if part.Number != i+1 {
			t.Fatalf("分区号不连续: %+v", p.Partitions)
		}
		if part.SizeMB == 0 {
			grow++
		}
	}
	if grow != 1 {
		t.Fatalf("只允许一个 grow，实际 %d", grow)
	}
	// el7+ LVM：物理 PV grow + LV root grow + swap LV。
	c = profileConfig{PartitionMode: PartitionAutoLVM}
	p, err = BuildPartitionPlan(c, FamilyEl7Plus, FirmwareBIOS)
	if err != nil {
		t.Fatal(err)
	}
	if p.VG != "vg0" || len(p.LVs) < 2 {
		t.Fatalf("LVM 计划缺 VG/LV: %+v", p)
	}
	if pv := findRole(p, RolePV); pv == nil || pv.SizeMB != 0 || pv.FS != "lvm" {
		t.Fatalf("PV 必须 grow 且 FS=lvm: %+v", pv)
	}
	// Windows auto：BIOS 单 NTFS 主分区 + active；UEFI 是 ESP+MSR+主分区。
	c = profileConfig{}
	p, err = BuildPartitionPlan(c, FamilyWindows, FirmwareBIOS)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Partitions) != 1 || p.Partitions[0].FS != "ntfs" || len(p.Partitions[0].Flags) == 0 || p.Partitions[0].Flags[0] != "active" {
		t.Fatalf("Windows BIOS 应为单个 active NTFS: %+v", p.Partitions)
	}
	p, err = BuildPartitionPlan(c, FamilyWindows, FirmwareUEFI)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Partitions) != 3 || findRole(p, RoleESP) == nil || findRole(p, RoleMSR) == nil {
		t.Fatalf("Windows UEFI 应为 ESP+MSR+主分区: %+v", p.Partitions)
	}
}

func TestRequireVerifiedAndCapacity(t *testing.T) {
	// 台账已 V 的格（KS7-AP-B）在严格开关下必须放行——这正是“台账 V 而产品仍拦”的回归点。
	c := profileConfig{PartitionMode: PartitionAutoPlain, RequireVerified: true}
	if _, err := BuildPartitionPlan(c, FamilyEl7Plus, FirmwareBIOS); err != nil {
		t.Fatalf("台账已 V 的 KS7-AP-B 在 require_verified 下应放行，得到 %v", err)
	}
	// 尚未验证的格仍应拦成 T-132。样本直接从能力表里取一行 U，
	// 避免写死某一格——台账推进会让写死的样本变成 V 而误报（P4 逐格验收时反复发生）。
	var unverified *Capability
	for i := range partitionCapabilities {
		cap := partitionCapabilities[i]
		if cap.State == CapUnverified && cap.Generation == GenEl7Plus && cap.Family == FamilyEl7Plus {
			unverified = &partitionCapabilities[i]
			break
		}
	}
	if unverified == nil {
		t.Skip("el7+ 列已无 U 格，require_verified 的 T-132 分支无样本")
	}
	c.PartitionMode = unverified.Mode
	if _, err := BuildPartitionPlan(c, FamilyEl7Plus, unverified.Firmware); AsCode(err) != CodePartitionUnverified {
		t.Fatalf("require_verified 应把 U 格（%s/%s）拦成 T-132，得到 %v", unverified.Mode, unverified.Firmware, err)
	}
	// N 不受 require_verified 影响，仍是 T-131。
	c.PartitionMode = PartitionAutoLVM
	if _, err := BuildPartitionPlan(c, FamilySuseAutoYaST, FirmwareBIOS); err == nil {
		t.Fatal("SUSE auto_lvm 应 T-131")
	} else if AsCode(err) != CodePartitionUnimplemented {
		t.Fatalf("N 仍应 T-131，得到 %v", err)
	}
	// 容量：SUSE 最小 20GB，8GB 盘必须 T-134。
	c = profileConfig{PartitionMode: PartitionAutoPlain, DiskSizeGB: 8}
	if _, err := BuildPartitionPlan(c, FamilySuseAutoYaST, FirmwareBIOS); AsCode(err) != CodePartitionCapacity {
		t.Fatalf("SUSE 8GB 应 T-134，得到 %v", err)
	}
	c.DiskSizeGB = 32
	if _, err := BuildPartitionPlan(c, FamilySuseAutoYaST, FirmwareBIOS); err != nil {
		t.Fatalf("SUSE 32GB 应放行: %v", err)
	}
	// 未声明容量：放行 + 告警，不阻断。
	c = profileConfig{PartitionMode: PartitionAutoPlain}
	p, err := BuildPartitionPlan(c, FamilySuseAutoYaST, FirmwareBIOS)
	if err != nil {
		t.Fatal(err)
	}
	if !hasWarning(p, "未声明盘容量") {
		t.Fatalf("未声明容量必须告警: %+v", p.Warnings)
	}
	// Windows 最小 40GB。
	c = profileConfig{DiskSizeGB: 32}
	if _, err := BuildPartitionPlan(c, FamilyWindows, FirmwareUEFI); AsCode(err) != CodePartitionCapacity {
		t.Fatalf("Windows 32GB 应 T-134，得到 %v", err)
	}
}

func TestParseProfileFirmwareFields(t *testing.T) {
	base := `{"__fmt":"profile","target_os":"ubuntu","answer_format":"autoinstall",` +
		`"partition_mode":"auto_plain","root_password":"Oob!2345"}`
	c, err := parseProfileConfig([]byte(base), profileVars())
	if err != nil {
		t.Fatal(err)
	}
	if c.Firmware != string(FirmwareAuto) || c.DiskSizeGB != 0 || c.RequireVerified {
		t.Fatalf("缺省应为 auto/0/false: %+v", c)
	}
	body := `{"__fmt":"profile","target_os":"ubuntu","answer_format":"autoinstall",` +
		`"partition_mode":"auto_plain","root_password":"Oob!2345",` +
		`"firmware":"bios","disk_size_gb":16,"require_verified":true}`
	c, err = parseProfileConfig([]byte(body), profileVars())
	if err != nil {
		t.Fatal(err)
	}
	if c.Firmware != "bios" || c.DiskSizeGB != 16 || !c.RequireVerified {
		t.Fatalf("firmware/disk_size_gb/require_verified 未解析: %+v", c)
	}
	for _, bad := range []string{
		`{"__fmt":"profile","target_os":"ubuntu","answer_format":"autoinstall","root_password":"Oob!2345","firmware":"efi"}`,
		`{"__fmt":"profile","target_os":"ubuntu","answer_format":"autoinstall","root_password":"Oob!2345","disk_size_gb":-1}`,
	} {
		if _, err := parseProfileConfig([]byte(bad), profileVars()); AsCode(err) != CodeTemplate {
			t.Fatalf("非法 firmware/容量应 T-79: %v body=%s", err, bad)
		}
	}
}

// TestCapacityCoversLVAndUndeclaredTotal 锁住两条容量口径：
//  1) 声明了 disk_size_gb 时，LVM 的 LV 固定尺寸必须计入容量（否则 root=40GB on 32GB 会放行）；
//  2) 未声明容量时，告警必须给出固定占用合计，而不是只说“按 grow 生成”。
func TestCapacityCoversLVAndUndeclaredTotal(t *testing.T) {
	// custom_plain + LVM：boot 2 + swap 4 + home 8 + root 40 = 54GB > 32GB。
	c := profileConfig{PartitionMode: PartitionCustomPlain, LVM: true, DiskSizeGB: 32,
		BootSize: 2, SwapSize: 4, HomeSize: 8, RootSize: 40}
	if _, err := BuildPartitionPlan(c, FamilyUbuntuAuto, FirmwareBIOS); AsCode(err) != CodePartitionCapacity {
		t.Fatalf("LVM 固定 LV 合计 54GB 超过 32GB 盘应 T-134，得到 %v", err)
	}
	c.RootSize = 14 // 2+4+8+14 = 28GB，可以放下。
	if _, err := BuildPartitionPlan(c, FamilyUbuntuAuto, FirmwareBIOS); err != nil {
		t.Fatalf("28GB 几何应放行: %v", err)
	}

	// custom_plain 直分区：2+4+8+20 = 34GB > 32GB（整机首轮失败的形状）。
	c = profileConfig{PartitionMode: PartitionCustomPlain, DiskSizeGB: 32,
		BootSize: 2, SwapSize: 4, HomeSize: 8, RootSize: 20}
	if _, err := BuildPartitionPlan(c, FamilyUbuntuAuto, FirmwareBIOS); AsCode(err) != CodePartitionCapacity {
		t.Fatalf("直分区 34GB 超过 32GB 盘应 T-134，得到 %v", err)
	}

	// 未声明容量：放行，但告警要带出 34816MiB 这个实际占用。
	c.DiskSizeGB = 0
	p, err := BuildPartitionPlan(c, FamilyUbuntuAuto, FirmwareBIOS)
	if err != nil {
		t.Fatalf("未声明容量不应阻断: %v", err)
	}
	if !hasWarning(p, "34816MiB") {
		t.Fatalf("未声明容量告警必须给出固定占用合计: %+v", p.Warnings)
	}
}

// TestParseProfileDiskSizeAcceptsString 表单序列化把 disk_size_gb 给成字符串，
// 手写 body / 接口调用给数字；两种都必须落到同一个 int，空串=未声明。
func TestParseProfileDiskSizeAcceptsString(t *testing.T) {
	cases := []struct {
		frag string
		want int
	}{
		{`"disk_size_gb":"32"`, 32},
		{`"disk_size_gb":32`, 32},
		{`"disk_size_gb":""`, 0},
	}
	for _, tc := range cases {
		body := `{"__fmt":"profile","target_os":"ubuntu","answer_format":"autoinstall",` +
			`"partition_mode":"auto_plain","root_password":"Oob!2345",` + tc.frag + `}`
		c, err := parseProfileConfig([]byte(body), profileVars())
		if err != nil {
			t.Fatalf("%s 解析失败: %v", tc.frag, err)
		}
		if c.DiskSizeGB != tc.want {
			t.Fatalf("%s 应为 %d，得到 %d", tc.frag, tc.want, c.DiskSizeGB)
		}
	}
	if _, err := parseProfileConfig([]byte(`{"__fmt":"profile","target_os":"ubuntu","answer_format":"autoinstall","root_password":"Oob!2345","disk_size_gb":"abc"}`), profileVars()); AsCode(err) != CodeTemplate {
		t.Fatalf("非数字容量应 T-79，得到 %v", err)
	}
}
