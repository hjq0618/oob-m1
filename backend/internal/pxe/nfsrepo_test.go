package pxe

// nfsrepo_test.go —— casper NFS 仓库与引导参数的回归用例。
//
// 覆盖三条契约：
//  1. CasperNFSArgs 必须是 casper 能解析的 netboot=nfs + nfsroot 形式，且带
//     nfsvers=3/port/mountport（我们的服务端是 NFSv3、固定端口、无 rpcbind）；
//  2. CasperRepoReady 只在 <AssetDir>/repo/<sha12>/casper/filesystem.squashfs
//     真实存在且非空时返回 true；
//  3. 仓库目录不完整（只建了目录、文件为空）时不得误判为就绪，否则菜单会
//     指向一个挂不上的 NFS 源。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCasperNFSArgs(t *testing.T) {
	got := CasperNFSArgs("192.168.17.1", "c2e6f4dc37ac", 20549)
	for _, want := range []string{
		"netboot=nfs",
		"nfsroot=192.168.17.1:/c2e6f4dc37ac",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("NFS 参数缺 %q: %q", want, got)
		}
	}
	// 实机取证（2026-11-21）：nfsroot 里的 ",选项" 会被 klibc nfsmount 当成导出
	// 路径发给 MOUNT MNT（只有第一个冒号被用来切 server），服务端只能回 No such
	// file or directory。协议与端口必须交给 portmap(111) 协商。
	if strings.Contains(got, ",") {
		t.Errorf("nfsroot 不得带逗号选项（会被当路径）: %q", got)
	}
	for _, bad := range []string{"nfsvers=", "proto=", "port=", "mountport="} {
		if strings.Contains(got, bad) {
			t.Errorf("nfsroot 不得内嵌 %q（端口交给 portmap 协商）: %q", bad, got)
		}
	}
	// 复合占位符校验禁用的字符一个都不能出现（否则 renderCompositeKeys fail-closed）
	for _, bad := range []string{";", "'", "\"", "$", "&", "|", "%"} {
		if strings.Contains(got, bad) {
			t.Errorf("NFS 参数含禁用字符 %q: %q", bad, got)
		}
	}
	if err := validateCompositeValue("INSTALL_SOURCE_ARGS", got); err != nil {
		t.Errorf("NFS 参数未通过复合校验: %v (%q)", err, got)
	}
}

func TestCasperRepoReady(t *testing.T) {
	assetDir := t.TempDir()
	const sha = "c2e6f4dc37ac"
	root := filepath.Join(RepoBaseDir(assetDir), sha)

	if _, ok := CasperRepoReady(assetDir, sha); ok {
		t.Fatal("仓库尚未建时应为未就绪")
	}
	if err := os.MkdirAll(filepath.Join(root, "casper"), 0o755); err != nil {
		t.Fatal(err)
	}
	// 空文件不算就绪
	sq := filepath.Join(root, "casper", "filesystem.squashfs")
	if err := os.WriteFile(sq, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := CasperRepoReady(assetDir, sha); ok {
		t.Fatal("零字节 squashfs 不应算就绪")
	}
	if err := os.WriteFile(sq, []byte("hsqs"), 0o644); err != nil {
		t.Fatal(err)
	}
	repo, ok := CasperRepoReady(assetDir, sha)
	if !ok {
		t.Fatal("真实非空 squashfs 应算就绪")
	}
	if repo.SHA12 != sha || repo.Bytes != 4 {
		t.Errorf("仓库元数据不符: %+v", repo)
	}
	// 空 sha12 一律不就绪
	if _, ok := CasperRepoReady(assetDir, ""); ok {
		t.Error("空 sha12 不应就绪")
	}
}

func TestPrepareCasperRepoRejectsBadInput(t *testing.T) {
	if _, err := PrepareCasperRepo("", t.TempDir(), "c2e6f4dc37ac", 1<<30); err == nil {
		t.Error("空 ISO 路径应报错")
	}
	if _, err := PrepareCasperRepo(filepath.Join(t.TempDir(), "nope.iso"), t.TempDir(), "c2e6f4dc37ac", 1<<30); err == nil {
		t.Error("不存在的 ISO 应报错")
	}
	if _, err := PrepareCasperRepo("x.iso", t.TempDir(), "", 1<<30); err == nil {
		t.Error("空 sha12 应报错")
	}
}

// 固化 2026-11-21 实机结论：NFS 仓库装机的默认内核参数必须随菜单下发，
// 否则运维只靠 OOB_PXE_EXTRA_CMDLINE 手工追加，漏一条就装不完。
// 同时钉死「绝不 mask systemd-networkd」——subiquity 的 netplan apply 依赖它。
func TestCasperNFSMaskArgs(t *testing.T) {
	got := CasperNFSArgs("192.168.17.1", "5a01a049ff03", 2049) + " " + casperNFSMaskArgs
	for _, want := range []string{
		"netboot=nfs nfsroot=192.168.17.1:/5a01a049ff03",
		"systemd.mask=NetworkManager.service",
		"systemd.mask=NetworkManager-wait-online.service",
		"systemd.mask=casper-md5check.service",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("缺少 %q，实际 %q", want, got)
		}
	}
	if strings.Contains(got, "systemd-networkd") {
		t.Errorf("不得 mask systemd-networkd（netplan apply 依赖它），实际 %q", got)
	}
	// 整段要能进 INSTALL_SOURCE_ARGS 复合值（含 = 与空格是合法的）。
	if err := validateCompositeValue("INSTALL_SOURCE_ARGS", got); err != nil {
		t.Errorf("默认内核参数不应触发复合值校验失败: %v", err)
	}
}

// 介质根的 autoinstall.yaml 必须按本次下发内容同步覆盖，且不得带
// #cloud-config 首行（介质根不按 cloud-config 数据源解析）。
func TestWriteRepoAutoinstall(t *testing.T) {
	assetDir := t.TempDir()
	sha12 := "5a01a049ff03"
	dir := filepath.Join(assetDir, "repo", sha12)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(dir, "autoinstall.yaml")

	// 预置一份“历史残留”，验证会被覆盖而不是并存。
	if err := os.WriteFile(dest, []byte("autoinstall:\n  packages:\n    - ubuntu-desktop\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	answer := []byte("#cloud-config\nautoinstall:\n  version: 1\n  locale: en_US.UTF-8\n")
	if err := writeRepoAutoinstall(assetDir, sha12, answer); err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	text := string(got)
	if strings.Contains(text, "#cloud-config") {
		t.Errorf("介质根不应保留 #cloud-config 首行:\n%s", text)
	}
	if !strings.HasPrefix(text, "autoinstall:") || !strings.Contains(text, "locale: en_US.UTF-8") {
		t.Errorf("内容应为本次下发答案:\n%s", text)
	}
	if strings.Contains(text, "ubuntu-desktop") {
		t.Errorf("历史残留未被覆盖:\n%s", text)
	}

	// 非 autoinstall 产物（如 kickstart / preseed）不得写进介质根。
	if err := writeRepoAutoinstall(assetDir, sha12, []byte("lang en_US.UTF-8\n")); err != nil {
		t.Fatalf("非 autoinstall 应静默跳过: %v", err)
	}

	// 非法 sha12 一律不写，避免把外部输入拼进路径（路径穿越）。
	before, _ := os.ReadFile(dest)
	if err := writeRepoAutoinstall(assetDir, "../../evil", answer); err != nil {
		t.Fatalf("非法 sha12 应静默跳过: %v", err)
	}
	after, _ := os.ReadFile(dest)
	if string(before) != string(after) {
		t.Error("非法 sha12 不得改动已有答案")
	}
	if _, err := os.Stat(filepath.Join(assetDir, "repo", "evil")); !os.IsNotExist(err) {
		t.Error("非法 sha12 不得创建目录")
	}
}

// CasperRepo.Bytes 必须报整树占用，而不是最大 squashfs 层的大小。
// 只报层大小时，3.73 GB 的 server ISO 整树会被说成 776 MB，运维据此估
// AssetDir 空间必然偏差（本轮实机就是 930 文件 / 3.73 GB vs 776 MB）。
func TestCasperRepoReadyBytesIsTreeTotal(t *testing.T) {
	assetDir := t.TempDir()
	const sha = "dddddddddddd"
	root := filepath.Join(assetDir, "repo", sha)
	if err := os.MkdirAll(filepath.Join(root, "casper"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "pool"), 0o755); err != nil {
		t.Fatal(err)
	}
	// 层 10 字节，另有 5 字节的 pool 文件：整树应为 15。
	if err := os.WriteFile(filepath.Join(root, "casper", "minimal.squashfs"), []byte("0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "pool", "a.deb"), []byte("12345"), 0o644); err != nil {
		t.Fatal(err)
	}

	repo, ok := CasperRepoReady(assetDir, sha)
	if !ok {
		t.Fatal("非空 squashfs 层应判就绪")
	}
	if repo.Bytes != 15 {
		t.Fatalf("Bytes 应为整树总字节 15，实际 %d（若为 10 说明仍只报层大小）", repo.Bytes)
	}
	if repo.Squashfs != filepath.Join(root, "casper", "minimal.squashfs") {
		t.Fatalf("Squashfs 应指向最大层，实际 %q", repo.Squashfs)
	}
}
