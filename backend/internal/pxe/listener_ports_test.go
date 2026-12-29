package pxe

// listener_ports_test.go —— 现场「完全 DHCP」修复的可观测性回归测试。
//
// 覆盖：
//   ① standalone + 低位端口 67：DHCP PacketConn 绑 0.0.0.0（才能收到
//      255.255.255.255 广播），TFTP 仍绑 cfg.Bind，其它模式/高位端口维持原样；
//   ② 启用失败原因（端口 + 原始错误 + 67/69 排障提示）由 LastStartError() 可读，
//      状态机不变（失败仍回 StateDisabled + T-71），启用成功后清空；
//   ③ ImportISO 额外原子落盘整盘 ISO、以 kind="iso-image" + 真实 SHA256 登记
//      manifest（重启可加载），且经 httpserver 的 /iso/<sha12>/<basename>.iso 取回 200。
//
// 全部使用注入缝 / httptest / 合成 ISO：零真实端口绑定、零真实版权介质。

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// standaloneTestConfig 复刻现场：192.168.17.1 网卡 + DHCP 67 / TFTP 69 / HTTP 8081。
func standaloneTestConfig(dir string) PXEConfig {
	c := DefaultConfig()
	c.Bind = "192.168.17.1"
	c.NextServer = "192.168.17.1"
	c.DHCPPort, c.TFTPPort, c.HTTPPort = 67, 69, 8081
	c.DHCPMode = "standalone"
	c.AssetDir = dir
	return c
}

// TestOpenPacketConn_StandalonePrivilegedPortBindsWildcard 用「地址探针 + 既有
// packetConnFn 注入缝」断言绑定地址，测试期间绝不真的占用 67/69。
func TestOpenPacketConn_StandalonePrivilegedPortBindsWildcard(t *testing.T) {
	cases := []struct {
		name     string
		mode     string
		dhcpPort int
		tftpPort int
		wantDHCP string
		wantTFTP string
	}{
		{"standalone_privileged_67", "standalone", 67, 69, "0.0.0.0:67", "192.168.17.1:69"},
		{"standalone_high_6767", "standalone", 6767, 6969, "192.168.17.1:6767", "192.168.17.1:6969"},
		{"proxy_privileged_67", "proxy", 67, 69, "0.0.0.0:67", "192.168.17.1:69"},
		{"off_privileged_67", "off", 67, 69, "192.168.17.1:67", "192.168.17.1:69"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := standaloneTestConfig(t.TempDir())
			cfg.DHCPMode = tc.mode
			cfg.DHCPPort, cfg.TFTPPort = tc.dhcpPort, tc.tftpPort
			s := NewService(nil, nil, nil, nil, cfg)

			// 注入缝语义不变：一旦注入，openPacketConn 不创建任何真实 socket。
			s.SetListenerForTest(func(kind string) (net.PacketConn, error) {
				return newMemPacketConn(), nil
			})
			got := map[string]string{}
			s.packetConnAddrFn = func(kind, addr string) { got[kind] = addr }

			for _, kind := range []string{"dhcp", "tftp"} {
				pc, err := s.openPacketConn(kind)
				if err != nil {
					t.Fatalf("openPacketConn(%q) 失败: %v", kind, err)
				}
				_ = pc.Close()
			}

			if got["dhcp"] != tc.wantDHCP {
				t.Fatalf("DHCP 绑定地址 = %q，期望 %q", got["dhcp"], tc.wantDHCP)
			}
			if got["tftp"] != tc.wantTFTP {
				t.Fatalf("TFTP 绑定地址 = %q，期望 %q（TFTP 是单播 RRQ，须保持 cfg.Bind）",
					got["tftp"], tc.wantTFTP)
			}
			if tc.name == "standalone_privileged_67" || tc.name == "proxy_privileged_67" {
				if !strings.Contains(got["dhcp"], "0.0.0.0") {
					t.Fatalf("%s：standalone/proxy + 67 时 DHCP 必须绑 0.0.0.0 才能收到 255.255.255.255 广播", tc.name)
				}
				if strings.Contains(got["tftp"], "0.0.0.0") {
					t.Fatal("TFTP 不得被通配绑定（单播 RRQ，保持 cfg.Bind）")
				}
			} else if strings.Contains(got["dhcp"], "0.0.0.0") {
				t.Fatalf("off 模式 / 高位端口不得改动既有绑定地址: %q", got["dhcp"])
			}
		})
	}
}

// TestLastStartError_FailureVisibleAndClearedOnSuccess 验证三处监听任一失败时
// 失败态可观测，且不改动既有状态机 / 错误码；再次成功启用后清空。
func TestLastStartError_FailureVisibleAndClearedOnSuccess(t *testing.T) {
	for _, tc := range []struct{ kind, port string }{
		{"dhcp", "67"}, {"tftp", "69"}, {"http", "8081"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			t.Setenv(EnvOptIn, "1")
			dir := t.TempDir()
			s := NewService(nil, nil, nil, nil, DefaultConfig())
			k := newListenerKit()
			installKit(s, k)
			cfg := standaloneTestConfig(dir)

			// 初始态：从未失败，返回空串。
			if got := s.LastStartError(); got != "" {
				t.Fatalf("初始 LastStartError 应为空，得到 %q", got)
			}

			k.fail[tc.kind] = true
			if _, err := s.Enable(cfg, ConfirmEnable); AsCode(err) != CodeStartFail {
				t.Fatalf("%s 注入失败应仍归一 T-71，得到 %q", tc.kind, AsCode(err))
			}
			st, _ := s.Status()
			if st.State != string(StateDisabled) || st.ListenerSummary != "未监听" {
				t.Fatalf("失败后状态机必须回到已停用 + 未监听: %+v", st)
			}

			msg := s.LastStartError()
			if msg == "" {
				t.Fatal("启用失败后 LastStartError 不得为空（失败态必须可观测）")
			}
			for _, want := range []string{
				tc.port, "原始错误", "injected", "67/69",
				"不需要管理员权限", "特权端口", "VMnet1", "本地 DHCP",
				"二者只能择一", "T-71", "防火墙",
			} {
				if !strings.Contains(msg, want) {
					t.Errorf("LastStartError 缺少 %q: %s", want, msg)
				}
			}
			// 事实口径回归护栏：旧文案「Windows 需管理员权限 / 停用 VMnetDHCP」
			// 已被现场实测否定，绝不允许回流到失败诊断里。
			for _, banned := range []string{
				"以管理员身份运行", "请确认以管理员", "并停用 VMware VMnetDHCP",
			} {
				if strings.Contains(msg, banned) {
					t.Errorf("LastStartError 含已废弃的旧事实 %q: %s", banned, msg)
				}
			}

			// 排障后重试成功：lastStartErr 必须清空。
			delete(k.fail, tc.kind)
			if _, err := s.Enable(cfg, ConfirmEnable); err != nil {
				t.Fatalf("重试启用失败: %v", err)
			}
			if got := s.LastStartError(); got != "" {
				t.Fatalf("成功启用后 LastStartError 应清空，得到 %q", got)
			}
			_ = s.Shutdown(context.Background())
		})
	}
}

// TestImportISO_WholeImageRegisteredAndHTTPServable 证明「整盘 ISO 落盘 →
// 真实 SHA256 登记 → 重启可加载 → /iso/ 前缀 HTTP 200 取回」闭环。
func TestImportISO_WholeImageRegisteredAndHTTPServable(t *testing.T) {
	img := buildSyntheticISO(t, map[string][]byte{
		"VMLINUZ.;1": fakeELF64Kernel("PXE-KERNEL-BODY"),
		"INITRD.;1":  []byte("PXE-INITRD-BODY"),
	}, false)

	srcDir := t.TempDir()
	srcPath := filepath.Join(srcDir, "SP3.iso")
	if err := os.WriteFile(srcPath, img, 0o600); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.AssetDir = dir
	s := NewService(nil, nil, nil, nil, cfg)
	m := &Manifest{Version: 1, dir: dir}
	s.SetManifestForTest(m)

	res, err := s.ImportISO(ISOInput{Path: srcPath})
	if err != nil || !res.OK || len(res.Artifacts) != 2 {
		t.Fatalf("ImportISO 应成功且仍只返回 2 个 kernel/initrd 产物: err=%v res=%+v", err, res)
	}
	// ISO 条目不再被 ISOList 过滤（页面需逐项展示/删除整盘安装源）：
	// 2 个 kernel/initrd 提取产物 + 1 个整盘 iso-image = 3 项；
	// ImportResult.Artifacts 仍只含 2 个提取产物，二者口径刻意不同。
	if list, lerr := s.ISOList(); lerr != nil || len(list) != 3 {
		t.Fatalf("ISOList 应列出 2 提取产物 + 1 整盘 ISO: err=%v n=%d", lerr, len(list))
	}

	sum := sha256.Sum256(img)
	wantSHA := hex.EncodeToString(sum[:])
	var item *ManifestItem
	for i := range m.Items {
		if m.Items[i].Kind == "iso-image" {
			item = &m.Items[i]
			break
		}
	}
	if item == nil {
		t.Fatalf("manifest 缺少 kind=\"iso-image\" 条目: %+v", m.Items)
	}
	if want := "iso/" + wantSHA[:12] + "/SP3.iso"; item.Name != want {
		t.Fatalf("ISO 清单名 = %q，期望 %q", item.Name, want)
	}
	if path.Ext(item.Name) != ".iso" {
		t.Fatalf("ISO 清单名须以 .iso 结尾: %q", item.Name)
	}
	if item.ExpectedSHA256 != wantSHA {
		t.Fatalf("expected_sha256 = %q，期望真实 SHA256 %q", item.ExpectedSHA256, wantSHA)
	}
	if item.ExpectedSHA256 == strings.Repeat("0", 64) {
		t.Fatal("绝不允许 64 个 0 的占位哈希")
	}
	if item.HMACSHA256 != "" {
		t.Fatal("运行期 ISO 产物不得写 HMAC（进程内密钥重启即失效）")
	}
	if !item.Present || item.Size != int64(len(img)) {
		t.Fatalf("ISO 条目 Present/Size 不符: %+v", *item)
	}

	// 落盘文件内容 + 真实摘要校验。
	full := filepath.Join(dir, filepath.FromSlash(item.Name))
	gotSHA, serr := sha256File(full)
	if serr != nil || gotSHA != wantSHA {
		t.Fatalf("落盘 ISO 摘要不符: err=%v got=%q want=%q", serr, gotSHA, wantSHA)
	}
	info, serr := os.Lstat(full)
	if serr != nil || info.Size() != int64(len(img)) ||
		info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		t.Fatalf("落盘 ISO 必须是普通文件且长度一致: err=%v info=%v", serr, info)
	}

	// 重启稳定性：磁盘 manifest.json 必须能被 LoadManifest 重新加载。
	m2, lerr := LoadManifest(dir)
	if lerr != nil {
		t.Fatalf("persistBestEffort 后的 manifest.json 无法重新加载: %v", lerr)
	}
	reloaded, ok := m2.Lookup(item.Name)
	if !ok || reloaded.Kind != "iso-image" || reloaded.ExpectedSHA256 != wantSHA {
		t.Fatalf("重载后 ISO 条目丢失/失真: ok=%v item=%+v", ok, reloaded)
	}

	// httpserver：/iso/ 前缀 + 分发前 SHA256 fail-closed → 200 且正文逐字节一致。
	r := httptest.NewRequest(http.MethodGet, "/"+item.Name, nil)
	w := httptest.NewRecorder()
	s.newResourceMux().ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /%s 应 200，得到 %d body=%q", item.Name, w.Code, w.Body.String())
	}
	if !bytes.Equal(w.Body.Bytes(), img) {
		t.Fatalf("HTTP 正文与整盘 ISO 不一致: got=%d want=%d", w.Body.Len(), len(img))
	}
	if got := w.Header().Get("Content-Length"); got != strconv.Itoa(len(img)) {
		t.Fatalf("Content-Length = %q，期望 %d", got, len(img))
	}
	if got := w.Header().Get("Content-Type"); got != "application/octet-stream" {
		t.Fatalf("Content-Type = %q，期望 application/octet-stream", got)
	}

	// 篡改落盘 ISO → 分发前 fail-closed 404（绝不回显篡改内容）。
	if err := os.WriteFile(full, []byte("TAMPERED"), 0o600); err != nil {
		t.Fatal(err)
	}
	w2 := httptest.NewRecorder()
	s.newResourceMux().ServeHTTP(w2, httptest.NewRequest(http.MethodGet, "/"+item.Name, nil))
	if w2.Code != http.StatusNotFound || strings.Contains(w2.Body.String(), "TAMPERED") {
		t.Fatalf("摘要不符必须 404 且不回显内容: code=%d body=%q", w2.Code, w2.Body.String())
	}
}

// TestImportISO_DataInputNeverUsesDisplayName 守住 viewmodel 契约：
// ISOInput.Name 仅为展示标注，绝不成为落盘文件名（既有单测亦断言此点）。
func TestImportISO_DataInputNeverUsesDisplayName(t *testing.T) {
	img := buildSyntheticISO(t, map[string][]byte{
		"VMLINUZ.;1": fakeELF64Kernel("K"), "INITRD.;1": []byte("I"),
	}, false)
	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.AssetDir = dir
	s := NewService(nil, nil, nil, nil, cfg)
	m := &Manifest{Version: 1, dir: dir}
	s.SetManifestForTest(m)

	if _, err := s.ImportISO(ISOInput{Data: img, Name: "../installer.iso"}); err != nil {
		t.Fatalf("Data 输入应可导入: %v", err)
	}
	var isoName string
	for _, it := range m.Items {
		if it.Kind == "iso-image" {
			isoName = it.Name
		}
	}
	if isoName == "" || !strings.HasSuffix(isoName, "/image.iso") {
		t.Fatalf("Data 输入落盘名应为固定中性 image.iso，得到 %q", isoName)
	}
	if _, ok := safeManifestName(isoName); !ok {
		t.Fatalf("ISO 清单名必须是安全相对路径: %q", isoName)
	}
	found := false
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Name() == "installer.iso" {
			found = true
		}
		return nil
	})
	if found {
		t.Fatal("ISOInput.Name 不得成为落盘文件名")
	}
}

// TestDeleteISOResource 验证单资源删除的清单/落盘一致性、白名单前缀边界与
// 「删空后可直接重新导入」的空态口径。
// 删除整盘 ISO 时必须一并清掉 NFS 仓库副本。repo/ 下的整树导出不登记清单条目，
// 只靠清单联删会把它整棵留下——一份 server ISO 就是 3.73 GB 的孤儿。
func TestDeleteISOResourceRemovesRepoSnapshot(t *testing.T) {
	s, dir, m := newInstallService(t)
	const sha = "cccccccccccc"
	const isoName = "iso/" + sha + "/image.iso"
	putArtifact(t, dir, m, isoName, "iso-image", []byte("ISO-BODY"), true)

	// 造一份整树副本：casper/ 下必须有 squashfs 层，否则不算就绪仓库形态
	repoCas := filepath.Join(dir, "repo", sha, "casper")
	if err := os.MkdirAll(repoCas, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoCas, "minimal.squashfs"), []byte("hsqs"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "repo", sha, "pool"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "repo", sha, "pool", "a.deb"), []byte("deb"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := s.DeleteISOResource(isoName); err != nil {
		t.Fatalf("删除整盘 ISO 应成功: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "repo", sha)); !os.IsNotExist(err) {
		t.Fatalf("删除整盘 ISO 后仓库副本应被清掉，实际 err=%v", err)
	}
	// repo/ 随之变空，应一并清掉（否则会留一个空壳目录）
	if _, err := os.Stat(filepath.Join(dir, "repo")); !os.IsNotExist(err) {
		t.Fatalf("repo/ 已空时应一并清理，实际 err=%v", err)
	}
	// 其它 sha12 的仓库不得被误删
	const other = "eeeeeeeeeeee"
	if err := os.MkdirAll(filepath.Join(dir, "repo", other, "casper"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "repo", other)); err != nil {
		t.Fatalf("其它 sha12 的仓库不得被误删: %v", err)
	}
}

func TestDeleteISOResource(t *testing.T) {
	s, dir, m := newInstallService(t)

	const kernelName = "iso/aaaaaaaaaaaa/vmlinuz"
	const initrdName = "iso/bbbbbbbbbbbb/initrd.img"
	const isoName = "iso/cccccccccccc/image.iso"
	putArtifact(t, dir, m, kernelName, "kernel", []byte("KERNEL-BODY"), true)
	putArtifact(t, dir, m, initrdName, "initrd", []byte("INITRD-BODY"), true)
	putArtifact(t, dir, m, isoName, "iso-image", []byte("ISO-DISK-BODY"), true)

	// 1) kernel：条目 + 落盘文件同时消失，空的 sha12 父目录被清理，其它条目不动。
	if err := s.DeleteISOResource(kernelName); err != nil {
		t.Fatalf("删除 kernel 应成功: %v", err)
	}
	if _, ok := m.Lookup(kernelName); ok {
		t.Fatal("删除后清单仍留有 kernel 条目")
	}
	if _, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(kernelName))); !os.IsNotExist(err) {
		t.Fatalf("删除后落盘 kernel 文件仍存在: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "iso", "aaaaaaaaaaaa")); !os.IsNotExist(err) {
		t.Fatalf("空的 sha12 父目录未被清理: %v", err)
	}
	if _, ok := m.Lookup(initrdName); !ok {
		t.Fatal("删除 kernel 不应影响 initrd")
	}
	if _, ok := m.Lookup(isoName); !ok {
		t.Fatal("删除 kernel 不应影响 iso-image")
	}

	// 2) 越权前缀：boot/ 只读资源即使登记也不许删（防误删引导器）。
	const loaderName = "boot/undionly.kpxe"
	putArtifact(t, dir, m, loaderName, "gpl_binary", []byte("LOADER"), true)
	if err := s.DeleteISOResource(loaderName); AsCode(err) != CodeManifest {
		t.Fatalf("非 iso/ 前缀必须归一 CodeManifest: %v", err)
	}
	if _, ok := m.Lookup(loaderName); !ok {
		t.Fatal("越权删除不得移除 boot/ 清单条目")
	}

	// 3) 非法路径 / 不存在的项 → 统一归一 CodeManifest，绝不外泄路径。
	for _, bad := range []string{"", "../etc/passwd", "iso/../boot/x", "iso/not-exists/vmlinuz"} {
		if err := s.DeleteISOResource(bad); AsCode(err) != CodeManifest {
			t.Fatalf("非法 name %q 应归一 CodeManifest: %v", bad, err)
		}
	}

	// 4) 整盘 iso-image 可删除（安装源可整体重建）。
	if err := s.DeleteISOResource(isoName); err != nil {
		t.Fatalf("删除 iso-image 应成功: %v", err)
	}
	if _, ok := m.Lookup(isoName); ok {
		t.Fatal("删除后清单仍留有 iso-image 条目")
	}
	if _, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(isoName))); !os.IsNotExist(err) {
		t.Fatalf("删除后落盘 iso-image 文件仍存在: %v", err)
	}

	// 5) ISOList 三类口径 + RelName；删空后回到空态（可重新导入）。
	list, err := s.ISOList()
	if err != nil || len(list) != 1 || list[0].RelName != initrdName {
		t.Fatalf("ISOList 应剩 1 个 initrd 且带 RelName: err=%v list=%+v", err, list)
	}
	if err := s.DeleteISOResource(initrdName); err != nil {
		t.Fatalf("删除 initrd 应成功: %v", err)
	}
	list, err = s.ISOList()
	if err != nil || len(list) != 0 {
		t.Fatalf("删空后 ISOList 应为空态: err=%v n=%d", err, len(list))
	}
}
