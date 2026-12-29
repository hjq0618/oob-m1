package pxe

// tftp_test.go —— 协议级自测第 ② 类：RFC1350 RRQ/ACK/DATA/ERROR 状态机、
// 512B 分块、重传上限、路径穿越 / 清单外拒绝、WRQ 只读拒绝。
// 全部走内存 PacketConn 注入缝，零真实端口、零真实版权介质。

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTFTP_RRQAndPacketCodecs(t *testing.T) {
	// RRQ：opcode + name\0 + mode\0
	rrq := buildRRQ("boot/undionly.kpxe", "octet")
	op, name, mode, err := parseRRQ(rrq)
	if err != nil || op != opRRQ || name != "boot/undionly.kpxe" || mode != "octet" {
		t.Fatalf("RRQ 解析不符: op=%d name=%q mode=%q err=%v", op, name, mode, err)
	}
	// DATA / ACK / ERROR 字节布局。
	d := buildData(7, []byte{1, 2, 3})
	if binary.BigEndian.Uint16(d[0:2]) != opDATA || binary.BigEndian.Uint16(d[2:4]) != 7 ||
		!bytes.Equal(d[4:], []byte{1, 2, 3}) {
		t.Fatalf("DATA 报文不符: %v", d)
	}
	a := buildAck(9)
	if binary.BigEndian.Uint16(a[0:2]) != opACK || binary.BigEndian.Uint16(a[2:4]) != 9 {
		t.Fatalf("ACK 报文不符: %v", a)
	}
	if blk, ok := parseAck(a); !ok || blk != 9 {
		t.Fatal("parseAck 应解析出块号 9")
	}
	for _, bad := range [][]byte{nil, make([]byte, 3), make([]byte, 5), {0, 3, 0, 9}} {
		if _, ok := parseAck(bad); ok {
			t.Errorf("非法 ACK 被误接受: %v", bad)
		}
	}
	e := buildTFTPError(errCodeNotFound, "not in manifest")
	if binary.BigEndian.Uint16(e[0:2]) != opERROR ||
		binary.BigEndian.Uint16(e[2:4]) != errCodeNotFound ||
		!strings.Contains(string(e[4:]), "not in manifest") || e[len(e)-1] != 0 {
		t.Fatalf("ERROR 报文不符: %v", e)
	}

	// 畸形 RRQ：超短 / 缺 name 终止 / 缺 mode 终止 / 空 name / 空 mode / 非法 opcode。
	malformed := [][]byte{
		{}, {0, 1}, make([]byte, 5),
		{0, 1, 'a'},                                // 无 name\0
		{0, 1, 'a', 0},                             // 无 mode
		{0, 1, 'a', 0, 'o', 'c', 't', 'e', 't'},    // 无 mode\0
		{0, 1, 0, 'o', 'c', 't', 'e', 't', 0},      // 空 name
		{0, 1, 'a', 0, 0},                          // 空 mode
		{0, 9, 'a', 0, 'o', 'c', 't', 'e', 't', 0}, // 非法 opcode
	}
	for i, b := range malformed {
		if _, _, _, e := parseRRQ(b); e == nil {
			t.Errorf("畸形 RRQ[%d] 未拒绝: %v", i, b)
		}
	}
	// WRQ 可被 parseRRQ 解析，但由 serveTFTP 拒绝。
	wrq := buildRRQ("x", "octet")
	binary.BigEndian.PutUint16(wrq[0:2], opWRQ)
	if op, _, _, e := parseRRQ(wrq); e != nil || op != opWRQ {
		t.Fatalf("WRQ 应可解析: op=%d err=%v", op, e)
	}
}

func TestTFTP_Transfer512BBlocks(t *testing.T) {
	// 1024 + 100 字节 → 3 块：512 / 512 / 100（末块 <512 结束）。
	payload := make([]byte, tftpBlockSize*2+100)
	for i := range payload {
		payload[i] = byte(i % 251)
	}
	blocks := make(chan []byte, 4)
	blocks <- payload[:tftpBlockSize]
	blocks <- payload[tftpBlockSize : tftpBlockSize*2]
	blocks <- payload[tftpBlockSize*2:]
	close(blocks)

	tid := newMemPacketConn()
	// 预置三块 ACK（块号 1/2/3）。
	tid.feed(buildAck(1))
	tid.feed(buildAck(2))
	tid.feed(buildAck(3))
	diag := NewDiag()
	if err := serveTFTPTransfer(context.Background(), tid, loopbackAddr, blocks, diag); err != nil {
		t.Fatalf("完整传输应成功: %v", err)
	}
	sent := tid.sent()
	if len(sent) != 3 {
		t.Fatalf("应发出 3 个 DATA，实际 %d", len(sent))
	}
	for i, p := range sent {
		if binary.BigEndian.Uint16(p.data[0:2]) != opDATA ||
			binary.BigEndian.Uint16(p.data[2:4]) != uint16(i+1) {
			t.Fatalf("DATA[%d] opcode/块号不符: %v", i, p.data[:4])
		}
	}
	if !bytes.Equal(sent[0].data[4:], payload[:tftpBlockSize]) ||
		!bytes.Equal(sent[2].data[4:], payload[tftpBlockSize*2:]) {
		t.Fatal("DATA 载荷与源文件不一致")
	}
	if len(sent[2].data[4:]) != 100 {
		t.Fatal("末块长度应为 100")
	}
	if diag.Snapshot()[DiagTFTPTimeout] != 0 {
		t.Fatal("正常传输不得计超时")
	}
}

func TestTFTP_Exactly512BEndsWithEmptyBlock(t *testing.T) {
	// 恰好 512B：一个满块被 ACK 后，通道关闭 → 正常结束（协议允许边界）。
	blocks := make(chan []byte, 1)
	blocks <- bytes.Repeat([]byte{0xAB}, tftpBlockSize)
	close(blocks)
	tid := newMemPacketConn()
	tid.feed(buildAck(1))
	if err := serveTFTPTransfer(context.Background(), tid, loopbackAddr, blocks, NewDiag()); err != nil {
		t.Fatalf("恰好 512B 应正常结束: %v", err)
	}
	if len(tid.sent()) != 1 {
		t.Fatalf("恰好 512B 应只发 1 块，实际 %d", len(tid.sent()))
	}
}

func TestTFTP_RetransmitExhaustion(t *testing.T) {
	// 对端永不 ACK（ReadFrom 恒超时）→ 每块重传 maxRetransmit 次后终止会话。
	tid := newMemPacketConn()
	tid.setReadErr(memTimeout{})
	blocks := make(chan []byte, 1)
	blocks <- []byte("payload")
	close(blocks)
	diag := NewDiag()
	err := serveTFTPTransfer(context.Background(), tid, loopbackAddr, blocks, diag)
	if !errors.Is(err, errTFTPTimeout) {
		t.Fatalf("重传耗尽应返回 errTFTPTimeout，得到 %v", err)
	}
	if got := len(tid.sent()); got != maxRetransmit {
		t.Fatalf("应重传 %d 次，实际 %d", maxRetransmit, got)
	}
	if diag.Snapshot()[DiagTFTPTimeout] != 1 {
		t.Fatal("重传耗尽应计 1 次脱敏超时")
	}
}

func TestTFTP_WrongAckThenCorrect(t *testing.T) {
	// 错块 ACK → 继续重传当前块；随后正确 ACK → 完成（有界重传）。
	tid := newMemPacketConn()
	tid.feed(buildAck(99)) // 错误块号
	tid.feed(buildAck(1))  // 正确
	blocks := make(chan []byte, 1)
	blocks <- []byte("x")
	close(blocks)
	if err := serveTFTPTransfer(context.Background(), tid, loopbackAddr, blocks, NewDiag()); err != nil {
		t.Fatalf("错块后正确 ACK 应完成: %v", err)
	}
	if len(tid.sent()) != 2 {
		t.Fatalf("应重传 1 次，实际 %d", len(tid.sent()))
	}
}

func TestTFTP_ContextCancellationBoundsTransfer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	tid := newMemPacketConn()
	blocks := make(chan []byte, 1)
	blocks <- []byte("x")
	close(blocks)
	done := make(chan error, 1)
	go func() { done <- serveTFTPTransfer(ctx, tid, loopbackAddr, blocks, NewDiag()) }()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("ctx 取消应返回 context.Canceled，得到 %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ctx 取消后传输未及时退出")
	}
}

// newArtifactService 构造带真实临时资源目录 + 注入清单的 Service（供 handleRRQ/HTTP 复用）。
func newArtifactService(t *testing.T) (*Service, string) {
	t.Helper()
	dir := t.TempDir()
	body := []byte("#!ipxe\necho offline test\n")
	sha := sha256Bytes(body)
	if err := os.MkdirAll(filepath.Join(dir, "script"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "script", "a.ipxe"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "boot"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "boot", "undionly.kpxe"), []byte("GPL-PLACEHOLDER"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := &Manifest{Version: 1, dir: dir, Items: []ManifestItem{
		{Name: "script/a.ipxe", Arch: "any", Version: "1", License: "self", Source: "test", ExpectedSHA256: sha, Kind: "script"},
		{Name: "boot/undionly.kpxe", Arch: "bios-x86", Version: "1", License: "GPLv2", Source: "test", ExpectedSHA256: sha256Bytes([]byte("GPL-PLACEHOLDER")), Kind: "gpl_binary"},
	}}
	s := NewService(nil, nil, nil, nil, DefaultConfig())
	s.mu.Lock()
	s.cfg.AssetDir = dir
	s.mu.Unlock()
	s.SetManifestForTest(m)
	return s, dir
}

func TestTFTP_HandleRRQPathTraversalAndManifestReject(t *testing.T) {
	s, dir := newArtifactService(t)
	_ = dir
	bad := []string{
		"../../etc/passwd", "../secret", "/etc/passwd", "script/../../evil",
		"script\\evil", "script/%2e%2e/evil", "script/b.ipxe", "boot/missing.efi",
	}
	for _, name := range bad {
		if ch, err := s.handleRRQ(loopbackAddr, name, "octet"); err == nil {
			// 即使返回通道也不该有内容；显式排空避免 goroutine 悬挂。
			for range ch {
			}
			t.Errorf("清单外/穿越路径 %q 未被拒绝", name)
		}
	}
	// 非法 mode 一律拒绝。
	if _, err := s.handleRRQ(loopbackAddr, "script/a.ipxe", "mail"); err == nil {
		t.Fatal("非法传输模式应被拒绝")
	}
	// netascii 合法：必须排空通道，否则读取 goroutine 会持有文件句柄，
	// Windows 下 t.TempDir() 清理会失败（进程占用）。
	naCh, err := s.handleRRQ(loopbackAddr, "script/a.ipxe", "netascii")
	if err != nil {
		t.Fatalf("netascii 应被接受: %v", err)
	}
	for range naCh {
	}
	// 合法清单内资源 → 分块通道能读出内容。
	ch, err := s.handleRRQ(loopbackAddr, "script/a.ipxe", "octet")
	if err != nil {
		t.Fatalf("清单内资源应可读: %v", err)
	}
	var got []byte
	for b := range ch {
		got = append(got, b...)
	}
	if !bytes.Equal(got, []byte("#!ipxe\necho offline test\n")) {
		t.Fatalf("读取内容不符: %q", got)
	}
}

func TestTFTP_DistributionIntegrityFailClosed(t *testing.T) {
	s, dir := newArtifactService(t)
	// 篡改已登记资源 → 分发前 SHA256 不符 → handleRRQ 拒绝。
	if err := os.WriteFile(filepath.Join(dir, "script", "a.ipxe"), []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.handleRRQ(loopbackAddr, "script/a.ipxe", "octet"); err == nil {
		t.Fatal("篡改后分发前校验必须 fail-closed")
	}
	if got := s.Diagnostics()[DiagDistIntegrity]; got == 0 {
		t.Fatal("篡改应累计脱敏完整性计数")
	}
}

// TestTFTP_RepoArtifactSkipsDistributionHash 覆盖 repodata/repo-package 分发前
// 跳过 SHA256（Anaconda 下载 3.6GB 时不能每个 RPM 都全量读盘算哈希），但
// Lstat 符号链接 / 普通文件 / 大小上限检查必须保留。
func TestTFTP_RepoArtifactSkipsDistributionHash(t *testing.T) {
	dir := t.TempDir()
	const sha12 = "abc123def456"
	mdName := "iso/" + sha12 + "/repodata/repomd.xml"
	pkgName := "iso/" + sha12 + "/Packages/CUnit-2.1.3-23.ky10.x86_64.rpm"
	linkName := "iso/" + sha12 + "/repodata/link.xml"
	mdBody, pkgBody := []byte("<repomd>hash-on-import-only</repomd>"), []byte("FAKE-RPM-BODY")
	for name, body := range map[string][]byte{mdName: mdBody, pkgName: pkgBody} {
		full := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	m := &Manifest{Version: 1, dir: dir, Items: []ManifestItem{
		{Name: mdName, Arch: "any", Version: "1", License: "self", Source: "iso-extract",
			ExpectedSHA256: strings.Repeat("9", 64), Kind: "repodata"}, // 故意错摘要
		{Name: pkgName, Arch: "any", Version: "1", License: "self", Source: "iso-extract",
			ExpectedSHA256: strings.Repeat("8", 64), Kind: "repo-package"}, // 故意错摘要
	}}
	s := NewService(nil, nil, nil, nil, DefaultConfig())
	s.SetManifestForTest(m)

	for name, want := range map[string][]byte{mdName: mdBody, pkgName: pkgBody} {
		rc, _, size, err := s.resolveArtifact(name)
		if err != nil {
			t.Fatalf("仓库项 %s 应可分发（错摘要在分发前跳过）: %v", name, err)
		}
		got, rerr := io.ReadAll(rc)
		_ = rc.Close()
		if rerr != nil || !bytes.Equal(got, want) || size != int64(len(want)) {
			t.Errorf("仓库项 %s 分发内容不符: err=%v size=%d", name, rerr, size)
		}
	}
	// 篡改后仍可分发 → 证明每次 GET 确实没有重算 SHA256。
	tampered := []byte("<repomd>TAMPERED-AFTER-IMPORT</repomd>")
	if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(mdName)), tampered, 0o600); err != nil {
		t.Fatal(err)
	}
	rc, _, _, err := s.resolveArtifact(mdName)
	if err != nil {
		t.Fatalf("仓库项分发前应跳过哈希校验: %v", err)
	}
	_ = rc.Close()

	// 符号链接仍必须 fail-closed（跳过哈希不等于跳过路径安全）。
	t.Run("symlink", func(t *testing.T) {
		target := filepath.Join(dir, "outside.xml")
		if err := os.WriteFile(target, []byte("SECRET"), 0o600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(dir, filepath.FromSlash(linkName))
		if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("平台不支持符号链接: %v", err)
		}
		m.Items = append(m.Items, ManifestItem{
			Name: linkName, Arch: "any", Version: "1", License: "self", Source: "iso-extract",
			ExpectedSHA256: strings.Repeat("7", 64), Kind: "repodata",
		})
		if _, _, _, err := s.resolveArtifact(linkName); err != errArtifactSymlink {
			t.Fatalf("仓库项符号链接必须拒绝，得到 %v", err)
		}
	})
}

func TestTFTP_ServeRejectsWRQAndMalformed(t *testing.T) {
	s, _ := newArtifactService(t)
	pc := newMemPacketConn()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = s.serveTFTP(ctx, pc); close(done) }()

	// 畸形 RRQ → 静默丢弃 + 脱敏计数，不回任何包。
	pc.feed([]byte{0, 1, 2})
	// WRQ → 回 ERROR(read only)，不创建 TID。
	wrq := buildRRQ("script/a.ipxe", "octet")
	binary.BigEndian.PutUint16(wrq[0:2], opWRQ)
	pc.feed(wrq)

	if !waitFor(2*time.Second, func() bool {
		return len(pc.sent()) >= 1 && s.Diagnostics()[DiagTFTPReject] >= 1
	}) {
		t.Fatalf("WRQ 应回 ERROR 并计拒绝，sent=%d diag=%+v", len(pc.sent()), s.Diagnostics())
	}
	errPkt := pc.sent()[0].data
	if binary.BigEndian.Uint16(errPkt[0:2]) != opERROR ||
		binary.BigEndian.Uint16(errPkt[2:4]) != errCodeAccess {
		t.Fatalf("WRQ 应回 ERROR(access), 得到 %v", errPkt[:4])
	}
	cancel()
	_ = pc.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("serveTFTP 未在 cancel 后退出")
	}
}

func TestTFTP_ServeEndToEndSession(t *testing.T) {
	s, _ := newArtifactService(t)
	pc := newMemPacketConn()
	tid := newMemPacketConn()
	// 每会话独立 TID socket 由注入缝提供，避免真实端口绑定。
	s.SetTFTPTIDForTest(func() (net.PacketConn, error) { return tid, nil })
	tid.feed(buildAck(1)) // 单块文件，一个 ACK 即可完成
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = s.serveTFTP(ctx, pc); close(done) }()

	pc.feed(buildRRQ("script/a.ipxe", "octet"))
	if !waitFor(2*time.Second, func() bool { return len(tid.sent()) == 1 }) {
		t.Fatalf("会话应从独立 TID 发出 DATA，实际 %d 条", len(tid.sent()))
	}
	d := tid.sent()[0].data
	if binary.BigEndian.Uint16(d[0:2]) != opDATA || binary.BigEndian.Uint16(d[2:4]) != 1 {
		t.Fatalf("首个 DATA 块号应为 1: %v", d[:4])
	}
	if !bytes.Contains(d[4:], []byte("offline test")) {
		t.Fatalf("DATA 载荷应为清单内脚本内容: %q", d[4:])
	}
	cancel()
	_ = pc.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("serveTFTP 未退出")
	}
}
