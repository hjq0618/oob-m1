package pxe

// tftp.go —— RFC1350 TFTP 只读状态机（DEC-M4-01 / DEC-M4-02）。
//
// 取舍：默认 512B 块，支持 RFC2347/2348/2349 选项协商（OACK：blksize/tsize）；
// 不支持 WRQ（数据面只读）；每会话独立 TID socket；块重传上限 5、每块 1s
// deadline；会话数上限 32。
//
// 为什么必须支持 OACK：VMware / 主流 UEFI 固件的 PXE 客户端发 RRQ 时带
// blksize=1468、tsize=0，服务端若不回 OACK 而直接按 512B 发 DATA，固件会
// 判定传输不合规并中止（VMware 侧表现为 "Status upon boot failure: No Media"
// 后回 Boot Manager）。BIOS 的 undionly.kpxe 链路不请求选项，所以历史测试没
// 暴露这条缺口。
// 清单外 / .. / 绝对路径 / 符号链接逃逸 → TFTP ERROR 报文（T-73 诊断口径），
// 绝不读取清单外文件；分发前完整性不符 → 拒绝分发（T-86 口径）。

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	tftpBlockSize    = 512
	tftpMaxBlockSize = 1468 // UEFI 固件常用值，超过部分固件会拒绝
	maxRetransmit    = 5
	tftpAckTimeout   = time.Second
	maxTFTPSessions  = 32
	maxTFTPPacket    = 1500 // ≥ 协商 blksize 上限 + 4B DATA 头

	opRRQ   uint16 = 1
	opWRQ   uint16 = 2
	opDATA  uint16 = 3
	opACK   uint16 = 4
	opERROR uint16 = 5
	opOACK  uint16 = 6

	errCodeNotFound uint16 = 1
	errCodeAccess   uint16 = 2
	errCodeDisk     uint16 = 3
	errCodeIllegal  uint16 = 4
)

var (
	errTFTPReject  = errors.New("pxe: tftp artifact rejected")
	errTFTPTimeout = errors.New("pxe: tftp retransmit exhausted")
)

// ---- 报文编解码 ----

func buildRRQ(name, mode string) []byte {
	b := make([]byte, 2, 2+len(name)+1+len(mode)+1)
	binary.BigEndian.PutUint16(b[0:2], opRRQ)
	b = append(b, []byte(name)...)
	b = append(b, 0)
	b = append(b, []byte(mode)...)
	b = append(b, 0)
	return b
}

// parseRRQ 解析 RRQ/WRQ：opcode 2B + name\0 + mode\0（必须完整收敛）。
func parseRRQ(b []byte) (op uint16, name, mode string, err error) {
	if len(b) < 6 {
		return 0, "", "", errMalformedDHCP
	}
	op = binary.BigEndian.Uint16(b[0:2])
	if op != opRRQ && op != opWRQ {
		return 0, "", "", errMalformedDHCP
	}
	rest := b[2:]
	i := indexByte(rest, 0)
	if i < 0 {
		return 0, "", "", errMalformedDHCP
	}
	name = string(rest[:i])
	rest = rest[i+1:]
	j := indexByte(rest, 0)
	if j < 0 {
		return 0, "", "", errMalformedDHCP
	}
	mode = string(rest[:j])
	if name == "" || mode == "" {
		return 0, "", "", errMalformedDHCP
	}
	return op, name, mode, nil
}

func indexByte(b []byte, c byte) int {
	for i, x := range b {
		if x == c {
			return i
		}
	}
	return -1
}

func buildData(block uint16, data []byte) []byte {
	b := make([]byte, 4, 4+len(data))
	binary.BigEndian.PutUint16(b[0:2], opDATA)
	binary.BigEndian.PutUint16(b[2:4], block)
	return append(b, data...)
}

func buildAck(block uint16) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint16(b[0:2], opACK)
	binary.BigEndian.PutUint16(b[2:4], block)
	return b
}

func buildTFTPError(code uint16, msg string) []byte {
	b := make([]byte, 4, 4+len(msg)+1)
	binary.BigEndian.PutUint16(b[0:2], opERROR)
	binary.BigEndian.PutUint16(b[2:4], code)
	b = append(b, []byte(msg)...)
	b = append(b, 0)
	return b
}

func parseAck(b []byte) (uint16, bool) {
	if len(b) != 4 || binary.BigEndian.Uint16(b[0:2]) != opACK {
		return 0, false
	}
	return binary.BigEndian.Uint16(b[2:4]), true
}

// ---- RFC2347 选项协商（只实现 blksize / tsize 两项）----

func buildOACK(pairs []string) []byte {
	b := make([]byte, 2, 2+len(pairs)*8)
	binary.BigEndian.PutUint16(b[0:2], opOACK)
	for _, s := range pairs {
		b = append(b, []byte(s)...)
		b = append(b, 0)
	}
	return b
}

// parseTFTPOptions 解析 RRQ 尾部选项对（name\0mode\0key\0value\0...）。
// 无选项返回 nil（老行为，按 512B 直传、不回 OACK）。
func parseTFTPOptions(b []byte) map[string]string {
	if len(b) < 6 {
		return nil
	}
	rest := b[2:]
	i := indexByte(rest, 0)
	if i < 0 {
		return nil
	}
	rest = rest[i+1:] // 跳过 name
	j := indexByte(rest, 0)
	if j < 0 {
		return nil
	}
	rest = rest[j+1:] // 跳过 mode
	out := make(map[string]string, 4)
	for len(rest) > 0 {
		k := indexByte(rest, 0)
		if k < 0 {
			break
		}
		key := strings.ToLower(string(rest[:k]))
		rest = rest[k+1:]
		v := indexByte(rest, 0)
		if v < 0 {
			break
		}
		out[key] = string(rest[:v])
		rest = rest[v+1:]
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// tftpOpts 是本端接受的协商结果。
type tftpOpts struct {
	ack       bool // 是否回 OACK（客户端提了任一我们认识的选项）
	blockSize int  // 协商后的块大小（ack=false 时恒为 tftpBlockSize）
	tsize     bool // 是否在 OACK 里回报文件大小
}

// negotiateTFTPOpts 只接受 blksize（512..tftpMaxBlockSize）与 tsize（仅作回报）。
// timeout/netascii 等其余选项不回报：按 RFC2347，未回报的选项按客户端默认处理。
func negotiateTFTPOpts(m map[string]string) tftpOpts {
	o := tftpOpts{blockSize: tftpBlockSize}
	if m == nil {
		return o
	}
	if v, ok := m["tsize"]; ok {
		o.ack = true
		_ = v // 客户端恒发 0（下载）；大小由服务端在 OACK 里回报
		o.tsize = true
	}
	if v, ok := m["blksize"]; ok {
		o.ack = true
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil || n < tftpBlockSize {
			n = tftpBlockSize
		}
		if n > tftpMaxBlockSize {
			n = tftpMaxBlockSize
		}
		o.blockSize = n
	}
	return o
}

// ---- 清单解析（TFTP / HTTP 共用，绝不 os.Open 用户路径）----

// resolveArtifact 按清单精确 name 查表 → 分发前完整性校验 → 返回只读文件句柄。
// 任何失败都返回错误，调用方按协议语义回 ERROR/404（不产生 Web Toast）。
func (s *Service) resolveArtifact(name string) (io.ReadCloser, string, int64, error) {
	clean, ok := safeManifestName(name)
	if !ok {
		return nil, "", 0, errArtifactName
	}
	m, err := s.ensureManifest()
	if err != nil {
		return nil, "", 0, err
	}
	it, ok := m.Lookup(clean)
	if !ok {
		return nil, "", 0, errArtifactMissing
	}
	p, err := m.artifactPath(clean)
	if err != nil {
		return nil, "", 0, err
	}
	info, err := os.Lstat(p)
	if err != nil {
		return nil, "", 0, errArtifactMissing
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, "", 0, errArtifactSymlink
	}
	s.mu.RLock()
	max := s.cfg.ISOMaxBytes
	s.mu.RUnlock()
	if max > 0 && info.Size() > max {
		return nil, "", 0, errTooLarge
	}
	// 分发前校验：SHA256 与清单一致；脚本/应答类另校验 HMAC 签名。
	// repodata/repo-package 例外：每次 GET 全量读盘算哈希会让 Anaconda 下载
	// 3.6GB IO 翻倍；这些文件由导入落盘摘要 + Anaconda 的 repomd checksum /
	// RPM 签名保证完整性。上面的 Lstat 符号链接 / 普通文件 / 大小上限仍保留。
	if it.ExpectedSHA256 != "" && !skipDistributionHashKind(it.Kind) {
		sum, e := sha256File(p)
		if e != nil || !artifactSHA256Matches(it, sum) {
			s.diag.Inc(DiagDistIntegrity)
			return nil, "", 0, errArtifactHash
		}
	}
	if it.HMACSHA256 != "" {
		b, e := readLimitedFile(p, max)
		mac, he := hexDecode(it.HMACSHA256)
		if e != nil || he != nil || !s.verify(b, mac) {
			s.diag.Inc(DiagDistIntegrity)
			return nil, "", 0, errArtifactHMAC
		}
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, "", 0, errArtifactMissing
	}
	return f, mimeFor(clean), info.Size(), nil
}

func readLimitedFile(p string, max int64) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readLimited(f, max)
}

// handleRRQ 返回默认 512B 分块通道（PRD §11.2 可测缝）。
// 清单外 / 路径非法 → error；不落盘、不缓存。
func (s *Service) handleRRQ(addr net.Addr, name, mode string) (<-chan []byte, error) {
	ch, _, err := s.handleRRQBlock(addr, name, mode, tftpBlockSize)
	return ch, err
}

// handleRRQBlock 同 handleRRQ，按协商后的 blockSize 分块（OACK 协商成功后调用），
// 同时返回文件字节数供 OACK 回报 tsize。
func (s *Service) handleRRQBlock(addr net.Addr, name, mode string, blockSize int) (<-chan []byte, int64, error) {
	_ = addr // 不记录来源地址（脱敏）
	if m := strings.ToLower(strings.TrimSpace(mode)); m != "octet" && m != "netascii" {
		return nil, 0, errTFTPReject
	}
	if blockSize < tftpBlockSize || blockSize > tftpMaxBlockSize {
		blockSize = tftpBlockSize
	}
	rc, _, size, err := s.resolveArtifact(name)
	if err != nil {
		return nil, 0, err
	}
	ch := make(chan []byte)
	go func() {
		defer close(ch)
		defer rc.Close()
		buf := make([]byte, blockSize)
		for {
			n, e := io.ReadFull(rc, buf)
			if n > 0 {
				select {
				case ch <- append([]byte(nil), buf[:n]...):
				case <-time.After(5 * time.Second):
					return // 消费方消失，避免 goroutine 泄漏
				}
			}
			if e == io.EOF || e == io.ErrUnexpectedEOF || n < blockSize {
				return
			}
			if e != nil {
				return
			}
		}
	}()
	return ch, size, nil
}

// tftpStageForName 按 RRQ 资源名映射到可观测引导阶段；不属于引导链关键件时返回空串。
// boot/<mac>.ipxe 是本机专用 chain（脚本已下发）；GPL 引导镜像（kpxe/efi/wimboot）
// 归「引导文件已分发」。
func tftpStageForName(name string) Stage {
	if _, ok := chainTargetMAC(name); ok {
		return StageScript
	}
	lower := strings.ToLower(name)
	switch {
	case strings.HasSuffix(lower, ".kpxe"), strings.HasSuffix(lower, ".efi"),
		strings.Contains(lower, "wimboot"), strings.Contains(lower, "undionly"),
		strings.Contains(lower, "ipxe"):
		return StageBootFile
	}
	return ""
}

// serveTFTP 主 goroutine：收 RRQ，为每个会话起独立 TID + 独立 goroutine（wg 跟踪）。
func (s *Service) serveTFTP(ctx context.Context, pc net.PacketConn) error {
	buf := make([]byte, maxTFTPPacket)
	for {
		select {
		case <-ctx.Done():
			return nil
		default:
		}
		if err := pc.SetReadDeadline(time.Now().Add(500 * time.Millisecond)); err != nil {
			_ = err
		}
		n, addr, err := pc.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			return err
		}
		op, name, mode, perr := parseRRQ(append([]byte(nil), buf[:n]...))
		if perr != nil {
			s.diag.Inc(DiagTFTPReject)
			continue
		}
		opts := negotiateTFTPOpts(parseTFTPOptions(buf[:n]))
		if op == opWRQ {
			// 数据面只读：绝不实现 WRQ。
			_, _ = pc.WriteTo(buildTFTPError(errCodeAccess, "read only"), addr)
			s.diag.Inc(DiagTFTPReject)
			continue
		}
		if !s.acquireSession() {
			_, _ = pc.WriteTo(buildTFTPError(errCodeDisk, "busy"), addr)
			continue
		}
		// Add 必须与 stopListeners→waitAll 的 Wait 串行：置停用标志后不再新开会话，
		// 否则 Add 与 Wait 并发会 panic / 漏等。标志与 Add 同处 tftpMu 临界区。
		s.tftpMu.Lock()
		if s.stoppingTFTP {
			s.tftpMu.Unlock()
			s.releaseSession()
			_, _ = pc.WriteTo(buildTFTPError(errCodeDisk, "busy"), addr)
			continue
		}
		s.tftpWG.Add(1)
		s.tftpMu.Unlock()
		go func(a net.Addr, reqName, reqMode string, o tftpOpts) {
			defer s.tftpWG.Done()
			defer s.releaseSession()
			s.runTFTPSession(ctx, a, reqName, reqMode, o)
		}(addr, name, mode, opts)
	}
}

func (s *Service) acquireSession() bool {
	for {
		cur := atomic.LoadInt32(&s.tftpSessions)
		if cur >= maxTFTPSessions {
			return false
		}
		if atomic.CompareAndSwapInt32(&s.tftpSessions, cur, cur+1) {
			return true
		}
	}
}

func (s *Service) releaseSession() { atomic.AddInt32(&s.tftpSessions, -1) }

// runTFTPSession 创建独立 TID socket 并驱动一次 RRQ 传输。
func (s *Service) runTFTPSession(ctx context.Context, addr net.Addr, name, mode string, opts tftpOpts) {
	tid, err := s.newTFTPTID()
	if err != nil {
		s.diag.Inc(DiagTFTPReject)
		return
	}
	defer tid.Close()
	blocks, size, err := s.handleRRQBlock(addr, name, mode, opts.blockSize)
	if err != nil {
		s.diag.Inc(DiagTFTPReject)
		_, _ = tid.WriteTo(buildTFTPError(errCodeNotFound, "not in manifest"), addr)
		return
	}
	// F-05：TFTP 下发引导器 / 本机专用 chain 时按 MAC / 来源 IP 推进任务阶段。
	// 找不到匹配任务静默跳过；阶段幂等、只前进不后退。
	if stage := tftpStageForName(name); stage != "" {
		if mac, ok := chainTargetMAC(name); ok {
			s.ObserveByMAC(mac, string(stage))
		}
		if ua, ok := addr.(*net.UDPAddr); ok {
			s.ObserveByIP(ua.IP.String(), string(stage))
		}
	}
	var oack []byte
	if opts.ack {
		pairs := []string{"blksize", strconv.Itoa(opts.blockSize)}
		if opts.tsize {
			pairs = append(pairs, "tsize", strconv.FormatInt(size, 10))
		}
		oack = buildOACK(pairs)
	}
	// 取证用：UEFI 固件下若 RRQ 落在 undionly.kpxe，说明 Option 93 判错。
	slog.Info("tftp rrq", "name", name, "blksize", opts.blockSize, "oack", opts.ack, "size", size)
	if err := serveTFTPTransferOpts(ctx, tid, addr, blocks, opts.blockSize, oack, s.diag); err != nil {
		s.diag.Inc(DiagTFTPTimeout)
	}
}

// serveTFTPTransfer 是纯状态机（可直接用内存 PacketConn 单测）：
// DATA(块号递增) → 等 ACK → 末块 <blockSize 结束；重传耗尽 → 终止会话。
func serveTFTPTransfer(ctx context.Context, tid net.PacketConn, addr net.Addr, blocks <-chan []byte, diag *Diag) error {
	return serveTFTPTransferOpts(ctx, tid, addr, blocks, tftpBlockSize, nil, diag)
}

// serveTFTPTransferOpts 在 serveTFTPTransfer 之上补 OACK 握手：
// 协商成功时先发 OACK 并等 ACK(0)，再按协商块大小发 DATA。
func serveTFTPTransferOpts(ctx context.Context, tid net.PacketConn, addr net.Addr, blocks <-chan []byte, blockSize int, oack []byte, diag *Diag) error {
	if blockSize < tftpBlockSize || blockSize > tftpMaxBlockSize {
		blockSize = tftpBlockSize
	}
	if len(oack) > 0 {
		var acked bool
		for attempt := 0; attempt < maxRetransmit; attempt++ {
			select {
			case <-ctx.Done():
				return ctx.Err()
			default:
			}
			_ = tid.SetWriteDeadline(time.Now().Add(tftpAckTimeout))
			if _, err := tid.WriteTo(oack, addr); err != nil {
				return err
			}
			got, ok := readTFTPSmall(tid, 0)
			if ok && got == 0 {
				acked = true
				break
			}
		}
		if !acked {
			if diag != nil {
				diag.Inc(DiagTFTPTimeout)
			}
			return errTFTPTimeout
		}
	}
	block := uint16(1)
	for data := range blocks {
		packet := buildData(block, data)
		var acked bool
		for attempt := 0; attempt < maxRetransmit; attempt++ {
			select {
			case <-ctx.Done():
				return ctx.Err()
			default:
			}
			_ = tid.SetWriteDeadline(time.Now().Add(tftpAckTimeout))
			if _, err := tid.WriteTo(packet, addr); err != nil {
				return err
			}
			got, ok := readTFTPSmall(tid, block)
			if ok && got == block {
				acked = true
				break
			}
			// 错块/非法 ACK：继续重传当前块（有界）
		}
		if !acked {
			if diag != nil {
				diag.Inc(DiagTFTPTimeout)
			}
			return errTFTPTimeout
		}
		if len(data) < blockSize {
			return nil // 末块已被 ACK，传输完成
		}
		block++
	}
	return nil // 空文件：无 DATA，正常结束
}

// readTFTPSmall 读一个 ACK/ERROR 小包（1s deadline），返回 ACK 块号。
// want 仅用于语义标注：ERROR 报文会返回 ok=false 让上层按超时计。
func readTFTPSmall(tid net.PacketConn, want uint16) (uint16, bool) {
	_ = want
	buf := make([]byte, 64)
	_ = tid.SetReadDeadline(time.Now().Add(tftpAckTimeout))
	n, _, err := tid.ReadFrom(buf)
	if err != nil {
		return 0, false
	}
	return parseAck(buf[:n])
}
