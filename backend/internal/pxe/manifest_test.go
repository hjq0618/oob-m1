package pxe

// manifest_test.go —— DEC-M4-03：清单结构合法性、存在性 / SHA256 / HMAC 三校验、
// GPL 二进制缺失「告警不阻断」、自研资源缺失/篡改「fail-closed」、路径白名单。
// 全部离线：t.TempDir + NewFakeManifest/自建清单，绝不触碰真实 GPL 二进制。

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func writeManifest(t *testing.T, dir string, version int, items []ManifestItem) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(struct {
		Version int            `json:"version"`
		Items   []ManifestItem `json:"items"`
	}{Version: version, Items: items})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, manifestFileName), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func validItem(name, kind, sha string) ManifestItem {
	return ManifestItem{
		Name: name, Arch: "any", Version: "1", License: "self", Source: "generated",
		ExpectedSHA256: sha, Kind: kind,
	}
}

func TestManifest_LoadValidatesStructure(t *testing.T) {
	dir := t.TempDir()
	sha := strings.Repeat("a", 64)
	good := []ManifestItem{
		validItem("script/a.ipxe", "script", sha),
		validItem("boot/undionly.kpxe", "gpl_binary", strings.Repeat("0", 64)),
	}
	writeManifest(t, dir, 1, good)
	m, err := LoadManifest(dir)
	if err != nil {
		t.Fatalf("合法清单应加载成功: %v", err)
	}
	if len(m.Items) != 2 || m.dir != dir {
		t.Fatalf("清单内容不符: %+v", m)
	}
	if _, ok := m.Lookup("script/a.ipxe"); !ok {
		t.Fatal("Lookup 应命中清单内精确名字")
	}
	if _, ok := m.Lookup("script/b.ipxe"); ok {
		t.Fatal("Lookup 不得命中清单外名字")
	}

	// 结构性非法项：逐个拒绝。
	badCases := map[string][]ManifestItem{
		"bad version":     {}, // 单独用 version=2 覆盖
		"duplicate name":  {validItem("script/a.ipxe", "script", sha), validItem("script/a.ipxe", "script", sha)},
		"bad name ..":     {validItem("../evil", "script", sha)},
		"abs name":        {validItem("/etc/passwd", "script", sha)},
		"backslash name":  {validItem("script\\evil", "script", sha)},
		"percent name":    {validItem("script/%2e%2e/evil", "script", sha)},
		"bad kind":        {validItem("script/a.ipxe", "firmware", sha)},
		"bad sha length":  {validItem("script/a.ipxe", "script", "abc")},
		"bad sha charset": {validItem("script/a.ipxe", "script", strings.Repeat("z", 64))},
		"bad hmac length": {func() ManifestItem {
			it := validItem("script/a.ipxe", "script", sha)
			it.HMACSHA256 = "ff"
			return it
		}()},
	}
	for name, items := range badCases {
		if name == "bad version" {
			continue
		}
		d := t.TempDir()
		writeManifest(t, d, 1, items)
		if _, err := LoadManifest(d); err == nil {
			t.Errorf("%s: 应判清单非法却加载成功", name)
		}
	}
	// version != 1
	d := t.TempDir()
	writeManifest(t, d, 2, good)
	if _, err := LoadManifest(d); err == nil {
		t.Fatal("version != 1 应判清单非法")
	}
	// 文件缺失 / 非法 JSON / 空 dir。
	if _, err := LoadManifest(t.TempDir()); err == nil {
		t.Fatal("缺 manifest.json 应判清单非法")
	}
	if _, err := LoadManifest(""); err == nil {
		t.Fatal("空 dir 应判清单非法")
	}
	d = t.TempDir()
	if err := os.WriteFile(filepath.Join(d, manifestFileName), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadManifest(d); err == nil {
		t.Fatal("非法 JSON 应判清单非法")
	}
}

func TestManifest_SafeNameWhitelist(t *testing.T) {
	good := []string{
		"boot/undionly.kpxe", "script/a.ipxe", "answer/x.ks",
		"kernel/default/vmlinuz", "initrd/default/initrd", "menu/m.cfg",
	}
	for _, n := range good {
		if c, ok := safeManifestName(n); !ok || c != n {
			t.Errorf("合法清单名被误拒: %q -> %q/%v", n, c, ok)
		}
	}
	bad := []string{
		"", "/etc/passwd", "../secret", "a/../b", "a/b/../../c", ".", "..",
		"boot\\evil", "boot/%2e%2e/evil", "boot/a/b/", "boot//a",
	}
	for _, n := range bad {
		if _, ok := safeManifestName(n); ok {
			t.Errorf("非法清单名未被拒绝: %q", n)
		}
	}
}

func TestManifest_VerifyAllGPLMissingTolerated(t *testing.T) {
	dir := t.TempDir()
	m := NewFakeManifest(dir) // script 就位 + GPL 二进制缺失（仅 manifest 项，无文件）
	res, err := m.VerifyAll(dir)
	if err == nil {
		t.Fatal("存在缺失项时应返回归一错误")
	}
	if !res.MissingGPL {
		t.Fatal("缺 GPL 引导镜像应标注 MissingGPL=true（T-77 告警，不阻断启用）")
	}
	if res.Code != CodeGPLMissing && res.Code != CodeManifest {
		t.Fatalf("首个命中码应为 T-77/T-76，得到 %q", res.Code)
	}
	// script 自研资源应校验通过（SHA256 与清单一致）。
	found := false
	for _, it := range res.Items {
		if it.Name == "script/fake.ipxe" {
			found = true
			if !it.Present || it.VerifyStatus != "校验通过" {
				t.Fatalf("自研脚本应校验通过: %+v", it)
			}
		}
		if it.Name == "boot/undionly.kpxe" {
			if it.Present {
				t.Fatal("GPL 二进制缺失不得伪造就位")
			}
		}
	}
	if !found {
		t.Fatal("结果缺 script/fake.ipxe 行")
	}
}

func TestManifest_TamperFailsClosed(t *testing.T) {
	dir := t.TempDir()
	m := NewFakeManifest(dir)
	p := filepath.Join(dir, "script", "fake.ipxe")
	orig, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	// 篡改内容 → SHA256 不符 → 分发前校验失败 / VerifyAll 校验失败。
	if err := os.WriteFile(p, append(orig, '#'), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.VerifyArtifact(dir, "script/fake.ipxe"); err == nil {
		t.Fatal("篡改后 SHA256 不符，分发前校验必须失败")
	}
	res, verr := m.VerifyAll(dir)
	if verr == nil {
		t.Fatal("篡改后 VerifyAll 必须返回错误")
	}
	if res.OK {
		t.Fatal("篡改后 VerifyAll.OK 必须为 false")
	}
	for _, it := range res.Items {
		if it.Name == "script/fake.ipxe" && it.VerifyStatus != "校验失败" {
			t.Fatalf("篡改项应标注校验失败: %+v", it)
		}
	}
}

func TestManifest_HMACVerifyAndReject(t *testing.T) {
	dir := t.TempDir()
	body := []byte("#!ipxe\necho signed\n")
	sha := sha256Bytes(body)
	key := bytes32(0x11)
	mac := macWithKey(key, body)
	item := validItem("script/signed.ipxe", "script", sha)
	item.HMACSHA256 = hex.EncodeToString(mac)
	writeManifest(t, dir, 1, []ManifestItem{item})
	if err := os.MkdirAll(filepath.Join(dir, "script"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "script", "signed.ipxe"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := LoadManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	// 未注入密钥 → HMAC 校验失败。
	if err := m.VerifyArtifact(dir, "script/signed.ipxe"); err == nil {
		t.Fatal("无密钥时 HMAC 校验必须失败")
	}
	m.SetHMACKey(key)
	if err := m.VerifyArtifact(dir, "script/signed.ipxe"); err != nil {
		t.Fatalf("注入正确密钥后 HMAC 应通过: %v", err)
	}
	res, err := m.VerifyAll(dir)
	if err != nil || !res.OK {
		t.Fatalf("全量校验应通过: err=%v res=%+v", err, res)
	}
	// 换密钥 → HMAC 不符 → 归一 T-86。
	m.SetHMACKey(bytes32(0x22))
	if err := m.VerifyArtifact(dir, "script/signed.ipxe"); err == nil {
		t.Fatal("错误密钥不得通过 HMAC 校验")
	}
	res2, err2 := m.VerifyAll(dir)
	if err2 == nil || res2.Code != CodeDistIntegrity {
		t.Fatalf("HMAC 不符应归一 T-86，得到 err=%v code=%q", err2, res2.Code)
	}
}

func TestManifest_SymlinkRejected(t *testing.T) {
	dir := t.TempDir()
	sha := strings.Repeat("b", 64)
	writeManifest(t, dir, 1, []ManifestItem{validItem("script/link.ipxe", "script", sha)})
	if err := os.MkdirAll(filepath.Join(dir, "script"), 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "outside.txt")
	if err := os.WriteFile(target, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "script", "link.ipxe")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("平台不支持符号链接，跳过: %v", err)
	}
	m, err := LoadManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.VerifyArtifact(dir, "script/link.ipxe"); err == nil {
		t.Fatal("符号链接资源必须被拒绝（不得读取清单外文件）")
	}
}

func TestManifest_AddOrUpdateAndSortedNames(t *testing.T) {
	dir := t.TempDir()
	writeManifest(t, dir, 1, nil)
	m, err := LoadManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.AddOrUpdate(validItem("script/b.ipxe", "script", strings.Repeat("c", 64))); err != nil {
		t.Fatal(err)
	}
	if err := m.AddOrUpdate(validItem("script/a.ipxe", "script", strings.Repeat("d", 64))); err != nil {
		t.Fatal(err)
	}
	if err := m.AddOrUpdate(validItem("../../evil", "script", strings.Repeat("d", 64))); err == nil {
		t.Fatal("非法名字不得加入清单")
	}
	if err := m.AddOrUpdate(validItem("script/c.ipxe", "firmware", strings.Repeat("d", 64))); err == nil {
		t.Fatal("非法 kind 不得加入清单")
	}
	names := m.sortedNames()
	if len(names) != 2 || names[0] != "script/a.ipxe" || names[1] != "script/b.ipxe" {
		t.Fatalf("sortedNames 不符: %v", names)
	}
	// 尽力持久化后重新加载仍可见（进程内视图 + manifest.json）。
	m2, err := LoadManifest(dir)
	if err != nil || len(m2.Items) != 2 {
		t.Fatalf("持久化后应可重新加载两项: err=%v items=%d", err, len(m2.Items))
	}
	// 进程内 Size/VerifyStatus 不得进入 JSON。
	raw, _ := os.ReadFile(filepath.Join(dir, manifestFileName))
	if strings.Contains(string(raw), "verify_status") || strings.Contains(string(raw), "\"Size\"") {
		t.Fatal("运行时字段不得写入 JSON")
	}
}

// ---- 启动自检轻量路径（iso-image 跳过哈希，其它 kind 不变） ----

// findEntry 按名字取校验结果行。
func findEntry(t *testing.T, res VerifyResult, name string) ResourceEntry {
	t.Helper()
	for _, it := range res.Items {
		if it.Name == name {
			return it
		}
	}
	t.Fatalf("校验结果缺条目 %q: %+v", name, res.Items)
	return ResourceEntry{}
}

func TestManifest_VerifyStartupSkipsISOSHA256(t *testing.T) {
	dir := t.TempDir()
	isoBody := []byte("FAKE-ISO-CONTENT-WITH-DELIBERATELY-WRONG-SHA256")
	stage2Body := []byte("hsqsFAKE-STAGE2-CONTENT-WITH-DELIBERATELY-WRONG-SHA256")
	scriptBody := []byte("#!ipxe\necho startup self check\n")
	if err := os.MkdirAll(filepath.Join(dir, "iso", "images"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "script"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "iso", "kylin.iso"), isoBody, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "iso", "images", "install.img"), stage2Body, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "script", "ok.ipxe"), scriptBody, 0o600); err != nil {
		t.Fatal(err)
	}
	// ISO 与 stage2 的 expected_sha256 故意写错：若轻量路径仍调用 sha256File，就会失败。
	writeManifest(t, dir, 1, []ManifestItem{
		validItem("iso/kylin.iso", "iso-image", strings.Repeat("f", 64)),
		validItem("iso/images/install.img", "stage2", strings.Repeat("e", 64)),
		validItem("script/ok.ipxe", "script", sha256Bytes(scriptBody)),
	})
	m, err := LoadManifest(dir)
	if err != nil {
		t.Fatal(err)
	}

	startup, serr := m.VerifyStartup(dir)
	if serr != nil || !startup.OK || startup.Code != "" {
		t.Fatalf("启动自检应视为通过: err=%v OK=%v Code=%q Summary=%q", serr, startup.OK, startup.Code, startup.Summary)
	}
	isoEntry := findEntry(t, startup, "iso/kylin.iso")
	if !isoEntry.Present || isoEntry.VerifyStatus != verifyStatusStartupISOSkipped {
		t.Fatalf("错摘要 ISO 在启动自检中应跳过哈希并标为就位: %+v", isoEntry)
	}
	if stageEntry := findEntry(t, startup, "iso/images/install.img"); !stageEntry.Present || stageEntry.VerifyStatus != verifyStatusStartupISOSkipped {
		t.Fatalf("大体积 stage2 在启动自检中应跳过哈希并标为就位: %+v", stageEntry)
	}
	if scriptEntry := findEntry(t, startup, "script/ok.ipxe"); scriptEntry.VerifyStatus != "校验通过" {
		t.Fatalf("非 ISO 项仍须完整校验且通过: %+v", scriptEntry)
	}

	// 同一份清单走 E-56 全量路径必须仍然拒绝错摘要 ISO。
	full, ferr := m.VerifyAll(dir)
	if ferr == nil || full.OK || full.Code != CodeManifest {
		t.Fatalf("VerifyAll 应对错摘要 ISO 报错: err=%v OK=%v Code=%q", ferr, full.OK, full.Code)
	}
	if e := findEntry(t, full, "iso/kylin.iso"); e.VerifyStatus != "校验失败" || !e.Present {
		t.Fatalf("VerifyAll 应将错摘要 ISO 标为校验失败: %+v", e)
	}
	if e := findEntry(t, full, "iso/images/install.img"); e.VerifyStatus != "校验失败" || !e.Present {
		t.Fatalf("VerifyAll 应将错摘要 stage2 标为校验失败: %+v", e)
	}
}

// TestManifest_VerifyStartupStage2NonRegularFailClosed 守住 stage2 跳过分支的
// 非普通文件判定：目录即便名字合法、摘要格式合法，也不能被当成可分发安装源。
func TestManifest_VerifyStartupStage2NonRegularFailClosed(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "iso", "images", "install.img"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeManifest(t, dir, 1, []ManifestItem{
		validItem("iso/images/install.img", "stage2", strings.Repeat("d", 64)),
	})
	m, err := LoadManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	res, verr := m.VerifyStartup(dir)
	if verr == nil || res.OK || res.Code != CodeManifest {
		t.Fatalf("stage2 为非普通文件时必须 fail-closed: err=%v OK=%v Code=%q", verr, res.OK, res.Code)
	}
	if e := findEntry(t, res, "iso/images/install.img"); e.VerifyStatus != "校验失败" || !e.Present {
		t.Fatalf("非普通文件 stage2 不得被跳过分支放行: %+v", e)
	}
}

func TestManifest_VerifyStartupISOMissingStillFailClosed(t *testing.T) {
	dir := t.TempDir()
	// 清单登记 ISO 但不落盘：缺失判定必须在轻量路径保留。
	writeManifest(t, dir, 1, []ManifestItem{
		validItem("iso/absent.iso", "iso-image", strings.Repeat("a", 64)),
	})
	m, err := LoadManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	res, verr := m.VerifyStartup(dir)
	if verr == nil || res.OK || res.Code != CodeManifest {
		t.Fatalf("启动自检中 ISO 缺失必须 fail-closed: err=%v OK=%v Code=%q", verr, res.OK, res.Code)
	}
	if e := findEntry(t, res, "iso/absent.iso"); e.Present || e.VerifyStatus != "缺失" {
		t.Fatalf("缺失 ISO 不得伪造就位: %+v", e)
	}

	// 符号链接 ISO 同样必须 fail-closed（Windows 无建链接权限时只跳过子测试）。
	t.Run("symlink", func(t *testing.T) {
		linkDir := t.TempDir()
		target := filepath.Join(linkDir, "outside.iso")
		if err := os.WriteFile(target, []byte("FAKE-ISO"), 0o600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(linkDir, "link.iso")
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("平台不支持符号链接，跳过: %v", err)
		}
		writeManifest(t, linkDir, 1, []ManifestItem{
			validItem("link.iso", "iso-image", strings.Repeat("a", 64)),
		})
		m2, err := LoadManifest(linkDir)
		if err != nil {
			t.Fatal(err)
		}
		res2, verr2 := m2.VerifyStartup(linkDir)
		if verr2 == nil || res2.OK || res2.Code != CodeManifest {
			t.Fatalf("符号链接 ISO 必须 fail-closed: err=%v OK=%v Code=%q", verr2, res2.OK, res2.Code)
		}
		if e := findEntry(t, res2, "link.iso"); e.Present || e.VerifyStatus != "缺失" {
			t.Fatalf("符号链接 ISO 不得伪造就位: %+v", e)
		}
	})
}

func TestManifest_VerifyStartupKeepsGPLFullChecks(t *testing.T) {
	dir := t.TempDir()
	zeros := strings.Repeat("0", 64)
	if err := os.MkdirAll(filepath.Join(dir, "boot"), 0o700); err != nil {
		t.Fatal(err)
	}
	// 全 0 占位 gpl_binary：落盘全 0 字节，但 SHA256 不可能等于 64 个 0。
	if err := os.WriteFile(filepath.Join(dir, "boot", "ipxe.efi"), make([]byte, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	writeManifest(t, dir, 1, []ManifestItem{
		validItem("boot/undionly.kpxe", "gpl_binary", zeros), // 缺失
		validItem("boot/ipxe.efi", "gpl_binary", zeros),      // 占位假绿
		validItem("iso/kylin.iso", "iso-image", strings.Repeat("b", 64)),
	})
	if err := os.MkdirAll(filepath.Join(dir, "iso"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "iso", "kylin.iso"), []byte("FAKE-ISO"), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := LoadManifest(dir)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		run  func(dir string) (VerifyResult, error)
	}{
		{"VerifyStartup", m.VerifyStartup},
		{"VerifyAll", m.VerifyAll},
	} {
		res, verr := tc.run(dir)
		if verr == nil {
			t.Fatalf("%s: GPL 缺失/占位不得返回成功", tc.name)
		}
		if !res.MissingGPL || res.OK || res.Code != CodeGPLMissing {
			t.Fatalf("%s: GPL 缺失/占位标注错误: MissingGPL=%v OK=%v Code=%q", tc.name, res.MissingGPL, res.OK, res.Code)
		}
		if e := findEntry(t, res, "boot/undionly.kpxe"); e.Present || e.VerifyStatus != "缺失" {
			t.Fatalf("%s: 缺失 GPL 不得伪造就位: %+v", tc.name, e)
		}
		if e := findEntry(t, res, "boot/ipxe.efi"); !e.Present || e.VerifyStatus == "校验通过" {
			t.Fatalf("%s: 全 0 占位 GPL 不得假绿: %+v", tc.name, e)
		}
	}
}

func TestManifest_VerifyAllUnchangedAfterVerifyStartup(t *testing.T) {
	dir := t.TempDir()
	scriptBody := []byte("#!ipxe\necho still full check\n")
	if err := os.MkdirAll(filepath.Join(dir, "script"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "script", "ok.ipxe"), scriptBody, 0o600); err != nil {
		t.Fatal(err)
	}
	writeManifest(t, dir, 1, []ManifestItem{
		validItem("script/ok.ipxe", "script", sha256Bytes(scriptBody)),
		validItem("iso/kylin.iso", "iso-image", strings.Repeat("c", 64)), // 未落盘 + 错摘要
	})
	m, err := LoadManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	before, beforeErr := m.VerifyAll(dir)
	_, _ = m.VerifyStartup(dir) // 会改写 it.VerifyStatus，不得污染后续全量校验
	after, afterErr := m.VerifyAll(dir)
	if !reflect.DeepEqual(before, after) || AsCode(beforeErr) != AsCode(afterErr) {
		t.Fatalf("VerifyAll 行为被启动自检污染: before=%+v/%v after=%+v/%v", before, beforeErr, after, afterErr)
	}
	if after.OK || after.Code != CodeManifest {
		t.Fatalf("VerifyAll 仍应对缺失 ISO fail-closed: OK=%v Code=%q", after.OK, after.Code)
	}
}

// ---- 批量登记（ImportISO 登记 2921 个 RPM 的性能命门）----

func TestManifest_AddOrUpdateBatchPersistsOnce(t *testing.T) {
	dir := t.TempDir()
	writeManifest(t, dir, 1, []ManifestItem{
		validItem("script/old.ipxe", "script", strings.Repeat("a", 64)),
	})
	m, err := LoadManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	before := m.persistCalls

	// 3000 个仓库项（真实 Packages 2921 项量级）+ 1 个同 name 覆盖项。
	items := make([]ManifestItem, 0, 3001)
	for i := 0; i < 3000; i++ {
		items = append(items, validItem(
			fmt.Sprintf("iso/abc123def456/Packages/pkg-%04d.rpm", i),
			"repo-package", strings.Repeat("b", 64)))
	}
	items = append(items, validItem("script/old.ipxe", "script", strings.Repeat("c", 64)))
	if err := m.AddOrUpdateBatch(items); err != nil {
		t.Fatalf("批量登记失败: %v", err)
	}
	if got := m.persistCalls - before; got != 1 {
		t.Fatalf("批量登记只应 persist 一次，实际 %d 次（逐项写盘会卡死导入）", got)
	}
	if len(m.Items) != 3001 {
		t.Fatalf("批量登记后应有 3001 项（3000 仓库 + 1 覆盖），得到 %d", len(m.Items))
	}
	if it, ok := m.Lookup("script/old.ipxe"); !ok || it.ExpectedSHA256 != strings.Repeat("c", 64) {
		t.Fatalf("同 name 覆盖未生效: ok=%v item=%+v", ok, it)
	}
	// 新 kind 必须能被 LoadManifest 放行，否则重启后整份清单 fail-closed。
	m2, err := LoadManifest(dir)
	if err != nil || len(m2.Items) != 3001 {
		t.Fatalf("批量持久化后应可重新加载: err=%v items=%d", err, len(m2.Items))
	}
	if _, ok := m2.Lookup("iso/abc123def456/Packages/pkg-2999.rpm"); !ok {
		t.Fatal("仓库项未被持久化")
	}

	// 任一项非法 → 整批拒绝、不写盘、进程内清单不变。
	before = m.persistCalls
	badBatch := []ManifestItem{
		validItem("iso/abc123def456/repodata/ok.xml", "repodata", strings.Repeat("d", 64)),
		validItem("../evil", "script", strings.Repeat("d", 64)),
	}
	if err := m.AddOrUpdateBatch(badBatch); err == nil {
		t.Fatal("含非法名字的批次必须整体拒绝")
	}
	if m.persistCalls != before {
		t.Fatal("整批拒绝不得写盘")
	}
	if _, ok := m.Lookup("iso/abc123def456/repodata/ok.xml"); ok {
		t.Fatal("整批拒绝不得留下部分登记项")
	}
	if err := m.AddOrUpdateBatch([]ManifestItem{
		validItem("iso/abc123def456/repodata/ok.xml", "bogus-kind", strings.Repeat("d", 64)),
	}); err == nil {
		t.Fatal("非法 kind 必须被拒绝")
	}
}

// TestManifest_VerifyStartupSkipsRepoHash 覆盖 repodata / repo-package 两类
// 启动自检跳过 SHA256（3.6GB + 2921 文件，否则 Enable 卡死），且保留
// 非普通文件 / 符号链接的 fail-closed，E-56 VerifyAll 仍完整校验。
func TestManifest_VerifyStartupSkipsRepoHash(t *testing.T) {
	dir := t.TempDir()
	const sha12 = "abc123def456"
	repomd := []byte("<repomd>fake</repomd>")
	rpm := []byte("FAKE-RPM-BODY")
	script := []byte("#!ipxe\necho repo startup\n")
	if err := os.MkdirAll(filepath.Join(dir, "iso", sha12, "repodata"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "iso", sha12, "Packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "script"), 0o700); err != nil {
		t.Fatal(err)
	}
	mdName := "iso/" + sha12 + "/repodata/repomd.xml"
	rpmName := "iso/" + sha12 + "/Packages/CUnit-2.1.3-23.ky10.x86_64.rpm"
	for name, body := range map[string][]byte{mdName: repomd, rpmName: rpm, "script/ok.ipxe": script} {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(name)), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// 仓库两项的 expected_sha256 故意写错：轻量路径若仍读盘算哈希必失败。
	writeManifest(t, dir, 1, []ManifestItem{
		validItem(mdName, "repodata", strings.Repeat("9", 64)),
		validItem(rpmName, "repo-package", strings.Repeat("8", 64)),
		validItem("script/ok.ipxe", "script", sha256Bytes(script)),
	})
	m, err := LoadManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	startup, serr := m.VerifyStartup(dir)
	if serr != nil || !startup.OK || startup.Code != "" {
		t.Fatalf("启动自检应跳过仓库哈希并视为通过: err=%v OK=%v Code=%q", serr, startup.OK, startup.Code)
	}
	for _, name := range []string{mdName, rpmName} {
		e := findEntry(t, startup, name)
		if !e.Present || e.VerifyStatus != verifyStatusStartupISOSkipped {
			t.Errorf("仓库项 %s 应标为跳过哈希且就位: %+v", name, e)
		}
	}
	if e := findEntry(t, startup, "script/ok.ipxe"); e.VerifyStatus != "校验通过" {
		t.Errorf("非仓库项仍须完整校验: %+v", e)
	}
	// E-56 全量校验仍必须对错摘要 fail-closed。
	full, ferr := m.VerifyAll(dir)
	if ferr == nil || full.OK || full.Code != CodeManifest {
		t.Fatalf("VerifyAll 应拒绝错摘要仓库项: err=%v OK=%v Code=%q", ferr, full.OK, full.Code)
	}
	for _, name := range []string{mdName, rpmName} {
		if e := findEntry(t, full, name); e.VerifyStatus != "校验失败" || !e.Present {
			t.Errorf("VerifyAll 应标错摘要仓库项为校验失败: %s %+v", name, e)
		}
	}
}

func TestManifest_VerifyStartupRepoNonRegularFailClosed(t *testing.T) {
	dir := t.TempDir()
	// 名字合法、摘要格式合法，但落盘是目录 → 不得被跳过分支放行。
	dirName := "iso/abc123def456/repodata/repomd.xml"
	if err := os.MkdirAll(filepath.Join(dir, filepath.FromSlash(dirName)), 0o700); err != nil {
		t.Fatal(err)
	}
	writeManifest(t, dir, 1, []ManifestItem{
		validItem(dirName, "repodata", strings.Repeat("a", 64)),
	})
	m, err := LoadManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	res, verr := m.VerifyStartup(dir)
	if verr == nil || res.OK || res.Code != CodeManifest {
		t.Fatalf("repodata 为非普通文件必须 fail-closed: err=%v OK=%v Code=%q", verr, res.OK, res.Code)
	}
	if e := findEntry(t, res, dirName); e.VerifyStatus != "校验失败" || !e.Present {
		t.Fatalf("非普通文件不得被跳过分支放行: %+v", e)
	}
}
