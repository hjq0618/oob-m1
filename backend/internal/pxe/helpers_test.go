package pxe

// helpers_test.go —— 离线自测共享基建：内存 PacketConn / 假 Listener /
// 可控监听工厂 / 合成 ISO9660 镜像 / 黄金快照工具。
// 全部零真机、零真实端口绑定、零真实版权介质、零 GPL 二进制。

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// bytes32 构造 32B 确定性测试密钥（仅用于离线自测，绝不用于生产）。
func bytes32(fill byte) []byte {
	b := make([]byte, hmacKeyLen)
	for i := range b {
		b[i] = fill
	}
	return b
}

// macWithKey 用指定密钥计算 HMAC-SHA256（测试侧独立实现，验证 Service/manifest 互操作）。
func macWithKey(key, data []byte) []byte {
	m := hmac.New(sha256.New, key)
	_, _ = m.Write(data)
	return m.Sum(nil)
}

type testAddr string

func (a testAddr) Network() string { return "udp" }
func (a testAddr) String() string  { return string(a) }

var loopbackAddr net.Addr = testAddr("127.0.0.1:9999")

// memTimeout 模拟 net.Error 超时（用于 TFTP 重传耗尽）。
type memTimeout struct{}

func (memTimeout) Error() string   { return "i/o timeout" }
func (memTimeout) Timeout() bool   { return true }
func (memTimeout) Temporary() bool { return true }

type memPacket struct {
	data []byte
	addr net.Addr
}

// memPacketConn 是 net.PacketConn 的内存实现（注入缝）。
type memPacketConn struct {
	incoming chan memPacket
	closed   chan struct{}
	once     sync.Once
	mu       sync.Mutex
	out      []memPacket
	readErr  error // 非 nil 且无待收包时返回（模拟超时）
}

func newMemPacketConn() *memPacketConn {
	return &memPacketConn{
		incoming: make(chan memPacket, 64),
		closed:   make(chan struct{}),
	}
}

func (c *memPacketConn) feed(data []byte) {
	c.incoming <- memPacket{data: append([]byte(nil), data...), addr: loopbackAddr}
}

func (c *memPacketConn) feedFrom(data []byte, addr net.Addr) {
	c.incoming <- memPacket{data: append([]byte(nil), data...), addr: addr}
}

// setReadErr 注入「无待收包时」返回的读错误（模拟 TFTP 对端无 ACK → 超时重传）。
func (c *memPacketConn) setReadErr(err error) {
	c.mu.Lock()
	c.readErr = err
	c.mu.Unlock()
}

func (c *memPacketConn) sent() []memPacket {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]memPacket(nil), c.out...)
}

func (c *memPacketConn) isClosed() bool {
	select {
	case <-c.closed:
		return true
	default:
		return false
	}
}

func (c *memPacketConn) ReadFrom(b []byte) (int, net.Addr, error) {
	select {
	case p := <-c.incoming:
		return copy(b, p.data), p.addr, nil
	default:
	}
	c.mu.Lock()
	re := c.readErr
	c.mu.Unlock()
	if re != nil {
		return 0, nil, re
	}
	select {
	case p := <-c.incoming:
		return copy(b, p.data), p.addr, nil
	case <-c.closed:
		return 0, nil, net.ErrClosed
	}
}

func (c *memPacketConn) WriteTo(b []byte, addr net.Addr) (int, error) {
	select {
	case <-c.closed:
		return 0, net.ErrClosed
	default:
	}
	c.mu.Lock()
	c.out = append(c.out, memPacket{data: append([]byte(nil), b...), addr: addr})
	c.mu.Unlock()
	return len(b), nil
}

func (c *memPacketConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return nil
}
func (c *memPacketConn) LocalAddr() net.Addr              { return loopbackAddr }
func (c *memPacketConn) SetDeadline(time.Time) error      { return nil }
func (c *memPacketConn) SetReadDeadline(time.Time) error  { return nil }
func (c *memPacketConn) SetWriteDeadline(time.Time) error { return nil }

var _ net.PacketConn = (*memPacketConn)(nil)

// fakeListener 是 net.Listener 的内存实现（Accept 阻塞至 Close）。
type fakeListener struct {
	addr   net.Addr
	closed chan struct{}
	once   sync.Once
}

func newFakeListener(addr string) *fakeListener {
	return &fakeListener{addr: testAddr(addr), closed: make(chan struct{})}
}

func (l *fakeListener) Accept() (net.Conn, error) {
	<-l.closed
	return nil, net.ErrClosed
}
func (l *fakeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}
func (l *fakeListener) Addr() net.Addr { return l.addr }
func (l *fakeListener) isClosed() bool {
	select {
	case <-l.closed:
		return true
	default:
		return false
	}
}

var _ net.Listener = (*fakeListener)(nil)

// listenerKit 是可控监听工厂：记录创建顺序、可注入任一监听失败。
type listenerKit struct {
	mu       sync.Mutex
	calls    []string
	fail     map[string]bool
	dhcp     *memPacketConn
	tftp     *memPacketConn
	http     *fakeListener
	nfs      *fakeListener
	tidCount int
}

func newListenerKit() *listenerKit {
	return &listenerKit{fail: make(map[string]bool)}
}

func (k *listenerKit) packet(kind string) (net.PacketConn, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.calls = append(k.calls, kind)
	if k.fail[kind] {
		return nil, errors.New("injected bind failure")
	}
	c := newMemPacketConn()
	if kind == "dhcp" {
		k.dhcp = c
	} else {
		k.tftp = c
	}
	return c, nil
}

func (k *listenerKit) httpLn(addr string) (net.Listener, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.calls = append(k.calls, "http")
	if k.fail["http"] {
		return nil, errors.New("injected listen failure")
	}
	l := newFakeListener(addr)
	k.http = l
	return l, nil
}

func (k *listenerKit) nfsLn(addr string) (net.Listener, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.calls = append(k.calls, "nfs")
	if k.fail["nfs"] {
		return nil, errors.New("injected listen failure")
	}
	l := newFakeListener(addr)
	k.nfs = l
	return l, nil
}

func (k *listenerKit) tid() (net.PacketConn, error) {
	k.mu.Lock()
	k.tidCount++
	k.mu.Unlock()
	return newMemPacketConn(), nil
}

func (k *listenerKit) snapshot() ([]string, *memPacketConn, *memPacketConn, *fakeListener) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]string(nil), k.calls...), k.dhcp, k.tftp, k.http
}

func installKit(s *Service, k *listenerKit) {
	s.SetListenerForTest(k.packet)
	s.SetHTTPListenerForTest(k.httpLn)
	s.SetNFSListenerForTest(k.nfsLn)
	s.SetNFSAuxForTest(func() error { return nil })
	s.SetTFTPTIDForTest(k.tid)
}

// validTestConfig 构造可用于 Enable 的合法配置（回环仅用于协议自测）。
func validTestConfig(ports [3]int, assetDir string) PXEConfig {
	c := DefaultConfig()
	c.Bind = "127.0.0.1"
	c.DHCPPort, c.TFTPPort, c.HTTPPort = ports[0], ports[1], ports[2]
	c.NextServer = "127.0.0.1"
	c.AssetDir = assetDir
	c.DHCPMode = "off"
	return c
}

// freePorts 取 3 个当前空闲的高位端口（不实际绑定持久 socket）。
func freePorts(t *testing.T, n int) [3]int {
	t.Helper()
	var out [3]int
	seen := map[int]bool{}
	for i := 0; i < n; {
		pc, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		p := pc.LocalAddr().(*net.UDPAddr).Port
		_ = pc.Close()
		if p == mainWebPort || seen[p] {
			continue
		}
		seen[p] = true
		out[i] = p
		i++
	}
	return out
}

// ---- 合成 ISO9660（不含任何真实版权介质）----

func isoDirRecord(extent, length uint32, isDir bool, id string) []byte {
	idLen := len(id)
	L := 33 + idLen
	if L%2 == 1 {
		L++ // 目录记录长度必须为偶数
	}
	rec := make([]byte, L)
	rec[0] = byte(L)
	binary.LittleEndian.PutUint32(rec[2:6], extent)
	binary.BigEndian.PutUint32(rec[6:10], extent)
	binary.LittleEndian.PutUint32(rec[10:14], length)
	binary.BigEndian.PutUint32(rec[14:18], length)
	if isDir {
		rec[25] = 0x02
	}
	binary.LittleEndian.PutUint16(rec[28:30], 1)
	binary.BigEndian.PutUint16(rec[30:32], 1)
	rec[32] = byte(idLen)
	copy(rec[33:], id)
	return rec
}

// buildSyntheticISO 构造最小 ISO9660：16 系统扇区 + PVD(16) + 路径表(17)
// + 根目录(18) + 数据扇区。files 里的名字为 ISO 内文件标识。
// 额外支持 nested=true：把内核放进子目录（验证递归，有界深度）。
func buildSyntheticISO(t *testing.T, files map[string][]byte, nested bool) []byte {
	t.Helper()
	const sectors = 24
	img := make([]byte, sectors*isoSector)

	// PVD @ sector 16
	pvd := img[isoPVDOffset : isoPVDOffset+isoSector]
	pvd[0] = 1
	copy(pvd[1:6], "CD001")
	pvd[6] = 1
	binary.LittleEndian.PutUint32(pvd[80:84], sectors)
	binary.BigEndian.PutUint32(pvd[84:88], sectors)
	binary.LittleEndian.PutUint16(pvd[128:130], isoSector)
	binary.BigEndian.PutUint16(pvd[130:132], isoSector)
	binary.LittleEndian.PutUint32(pvd[140:144], 17) // path table LBA
	copy(pvd[156:190], isoDirRecord(18, isoSector, true, "\x00"))
	pvd[881] = 1 // file structure version

	// 根目录区 @ sector 18
	root := img[18*isoSector : 19*isoSector]
	pos := 0
	appendRec := func(r []byte) {
		copy(root[pos:], r)
		pos += len(r)
	}
	appendRec(isoDirRecord(18, isoSector, true, "\x00")) // .
	appendRec(isoDirRecord(18, isoSector, true, "\x01")) // ..

	dataSector := uint32(20)
	// 固定顺序保证确定性
	names := []string{"VMLINUZ.;1", "INITRD.;1", "README.TXT;1", "../EVIL;1"}
	for _, n := range names {
		data, ok := files[n]
		if !ok {
			continue
		}
		if nested && (n == "VMLINUZ.;1" || n == "INITRD.;1") {
			continue // 子目录场景：内核记录放在 sector 22
		}
		copy(img[int(dataSector)*isoSector:], data)
		appendRec(isoDirRecord(dataSector, uint32(len(data)), false, n))
		dataSector++
	}
	if nested {
		// 子目录 ISO;1 指向 sector 22 的目录记录区
		appendRec(isoDirRecord(22, isoSector, true, "ISO"))
		sub := img[22*isoSector : 23*isoSector]
		p := 0
		copy(sub[p:], isoDirRecord(22, isoSector, true, "\x00"))
		p += len(isoDirRecord(22, isoSector, true, "\x00"))
		copy(sub[p:], isoDirRecord(18, isoSector, true, "\x01"))
		p += len(isoDirRecord(18, isoSector, true, "\x01"))
		for _, n := range []string{"VMLINUZ.;1", "INITRD.;1"} {
			if data, ok := files[n]; ok {
				copy(img[int(dataSector)*isoSector:], data)
				r := isoDirRecord(dataSector, uint32(len(data)), false, n)
				copy(sub[p:], r)
				p += len(r)
				dataSector++
			}
		}
	}
	return img
}

// ---- 黄金快照 ----

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	p := filepath.Join("testdata", name)
	if os.Getenv("PXE_UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("黄金快照 %s 缺失（用 PXE_UPDATE_GOLDEN=1 生成）: %v", name, err)
	}
	if !bytes.Equal(want, got) {
		t.Fatalf("黄金快照 %s 不一致\nwant(%d)=%q\ngot(%d)=%q",
			name, len(want), string(want), len(got), string(got))
	}
}

// waitFor 轮询条件（有界，避免 flaky 固定 sleep）。
func waitFor(d time.Duration, fn func() bool) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if fn() {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return fn()
}
