package pxe

// ubuntu_ram_test.go —— Ubuntu casper 内存门槛（P0-B 修订）回归测试。
// 守护三件事：ISO 大小必须从真实落盘文件读取（不猜）、门槛按 2×ISO 向上取整、
// 菜单与告警必须把数字透出给现场；缺介质时不伪造数字。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// putSparseISO 用 Truncate 造一个指定长度的稀疏 ISO（不写数据，NTFS 上不占簇），
// 并按 ImportISO 的口径登记为 kind=iso-image。专门给「按大小算门槛」的用例用，
// 避免为了测一个数字去写 6 GB 真数据。
func putSparseISO(t *testing.T, dir string, m *Manifest, name string, size int64) {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("建目录失败: %v", err)
	}
	f, err := os.Create(full)
	if err != nil {
		t.Fatalf("建稀疏 ISO 失败: %v", err)
	}
	if err := f.Truncate(size); err != nil {
		_ = f.Close()
		t.Fatalf("设置稀疏 ISO 长度失败: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("关闭稀疏 ISO 失败: %v", err)
	}
	if err := m.AddOrUpdate(ManifestItem{
		Name: name, Arch: "any", Version: "1", License: "test", Source: "test",
		ExpectedSHA256: strings.Repeat("a", 64), Kind: "iso-image",
		Present: true, VerifyStatus: "测试夹具",
	}); err != nil {
		t.Fatalf("登记稀疏 ISO 失败: %v", err)
	}
}

// TestUbuntuISOBytesReadsRealSize 守护「读真实文件大小」：稀疏 1.2 GB 应返回
// 约 1.2 GB，且绝不因为 manifest 没写 Size 就返回 0/ok=false。
func TestUbuntuISOBytesReadsRealSize(t *testing.T) {
	dir := t.TempDir()
	it := ManifestItem{
		Name: "iso/abcdefabcdef/big.iso", Kind: "iso-image", Present: true,
		ExpectedSHA256: strings.Repeat("a", 64),
	}
	m := &Manifest{Version: 1, dir: dir, Items: []ManifestItem{it}}
	const size = int64(1200) << 20
	putSparseISO(t, dir, m, it.Name, size)

	got, ok := ubuntuISOBytes(m, dir)
	if !ok || got != size {
		t.Fatalf("ISO 大小应读到 %d 且 ok=true，得到 %d / %v", size, got, ok)
	}

	// 文件被删后必须回到「未知」，不许沿用上次数字。
	if err := os.Remove(filepath.Join(dir, filepath.FromSlash(it.Name))); err != nil {
		t.Fatalf("删除夹具失败: %v", err)
	}
	if _, ok := ubuntuISOBytes(m, dir); ok {
		t.Fatal("ISO 不存在时必须返回 ok=false")
	}
}

// TestPrepareInstall_UbuntuRAMRequirementWarns 是本轮 P0-B 的核心断言：
// 1.2 GB ISO → 门槛 ceil(2×1.2)=3 GB 必须同时出现在 warnings 与菜单 echo 里。
func TestPrepareInstall_UbuntuRAMRequirementWarns(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)
	const isoName = "iso/abcdefabcdef/big.iso"
	putSparseISO(t, dir, m, isoName, int64(1200)<<20)

	in := defaultInstallInput()
	in.AnswerBody = ubuntuProfileBody("Auto!2345")
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("PrepareInstall 失败: %v", err)
	}
	if !plan.RepoReady {
		t.Fatal("有真实 ISO 时 RepoReady 应为 true")
	}

	if plan.ISOBytes != int64(1200)<<20 || plan.RequiredRAMBytes != int64(3)<<30 {
		t.Fatalf("门槛应为 ISO 1.2 GB / 需 3 GB，得到 %d / %d", plan.ISOBytes, plan.RequiredRAMBytes)
	}
	if !strings.Contains(plan.Summary, "目标机内存需 ≥ 3 GB") {
		t.Fatalf("Summary 必须给出内存门槛，实际: %s", plan.Summary)
	}
	// 既有 W4 契约：有整盘 ISO 时不追加“安装源缺失/内存不足”类告警；
	// P3 起 U 格固定带“未完整机验收”与容量未声明的方案级告警，不算安装源告警。
	for _, w := range plan.Warnings {
		if strings.Contains(w, "目标机内存需") || strings.Contains(w, "安装源") {
			t.Fatalf("有 ISO 时不应追加安装源/内存告警: %v", plan.Warnings)
		}
	}

	menu := readInstallArtifact(t, dir, plan.MenuName)
	if !strings.Contains(menu, "echo Target RAM must be at least 3 GB") {
		t.Fatalf("菜单进入安装分支前必须 echo 内存门槛:\n%s", menu)
	}
	if strings.Contains(menu, "@@") {
		t.Fatalf("菜单不得残留占位符:\n%s", menu)
	}
	// 内存门槛是「告知」，不能顺手改掉安装源或引入 24.04 不支持的老参数。
	if !strings.Contains(installImgargsLine(t, menu), "url=http://192.168.10.5:8081/"+isoName) ||
		strings.Contains(menu, "fetch=") || strings.Contains(menu, "netboot=http") {
		t.Fatalf("Ubuntu 菜单安装源口径被改坏:\n%s", menu)
	}
}

// TestPrepareInstall_UbuntuRAMNoteUnknownWhenISOMissing：缺介质时门槛是「未知」，
// 既不阻断备料（仍落 4 个产物），也不编一个数字。
func TestPrepareInstall_UbuntuRAMNoteUnknownWhenISOMissing(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)

	in := defaultInstallInput()
	in.AnswerBody = ubuntuProfileBody("Auto!2345")
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("缺 ISO 时 Ubuntu 备料仍应成功: %v", err)
	}
	for _, w := range plan.Warnings {
		if strings.Contains(w, "目标机内存需") {
			t.Fatalf("缺 ISO 时不得编造内存门槛: %v", plan.Warnings)
		}
	}
	if plan.RequiredRAMBytes != 0 || strings.Contains(plan.Summary, "目标机内存需") {
		t.Fatalf("缺 ISO 时门槛字段/Summary 必须为 0 且不出现数字，得到 %d / %s",
			plan.RequiredRAMBytes, plan.Summary)
	}
	menu := readInstallArtifact(t, dir, plan.MenuName)
	if !strings.Contains(menu, "requirement unknown") {
		t.Fatalf("缺 ISO 时菜单应如实写 unknown:\n%s", menu)
	}
	if len(plan.Registered) != 7 {
		t.Fatalf("缺 ISO 时 P3 双份答案/菜单仍需落盘 7 个产物（2×user-data/meta-data+2 menu+chain），得到 %v", plan.Registered)
	}
}
