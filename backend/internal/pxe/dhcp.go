package pxe

// dhcp.go —— BOOTP/DHCP 报文编解码与 proxyDHCP 应答（DEC-M4-01 / RFC2131 子集）。
//
// 取舍（架构 §2.2）：默认 off；proxy 只补 Option 60/66/67/43/97 与 siaddr/file，
// 绝不分配 yiaddr、不含 lease/地址池（避免与现网 DHCP 抢池）；
// 畸形/截断报文静默丢弃 + 脱敏计数，不 panic、不回 Toast。

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"log/slog"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// macTail 取 MAC hex 的后 4 位用于日志关联（不落完整 MAC）。
func macTail(v string) string {
	if len(v) <= 4 {
		return v
	}
	return v[len(v)-4:]
}

const (
	magicCookie   = 0x63825363
	bootpFixedLen = 236
	maxDHCPPacket = 2048
	opBootRequest = 1
	opBootReply   = 2

	optPad        byte = 0
	optSubnetMask byte = 1
	optMsgType    byte = 53
	optServerID   byte = 54
	optClassID    byte = 60
	optTFTPServer byte = 66
	optBootfile   byte = 67
	optClientArch byte = 93
	optGUID       byte = 97
	optUserClass  byte = 77 // RFC 3004 user-class；iPXE 二次 DHCP 携带 "iPXE"
	optEnd        byte = 255
	optVendorPXE  byte = 43

	dhcpDiscover byte = 1
	dhcpOffer    byte = 2
	dhcpRequest  byte = 3
	dhcpAck      byte = 5
)

// Option 是一条 DHCP TLV 选项。
type Option struct {
	Code byte
	Data []byte
}

// DHCPMessage 是解析后的 BOOTP 固定头 + 选项列表。
type DHCPMessage struct {
	Op     byte
	HType  byte
	HLen   byte
	Hops   byte
	XID    uint32
	Secs   uint16
	Flags  uint16
	CIAddr [4]byte
	YIAddr [4]byte
	SIAddr [4]byte
	GIAddr [4]byte
	CHAddr [16]byte
	SName  [64]byte
	File   [128]byte
	Opt    []Option
}

var errMalformedDHCP = errors.New("pxe: malformed dhcp packet")

// ---- A2：本次监听到的 DHCP 请求（环形 / 上限缓冲，按 MAC 聚合）----

// maxObservedRequests 是观测请求缓冲的表项上限；超过后按 LastAt 最旧淘汰，
// 与租约表上限同口径：单台装机场景一轮请求量很低，64 覆盖正常波动并兜住内存上界。
var maxObservedRequests = 64

// ObservedRequest 是一条按 MAC 聚合的观测请求快照（A2 对外契约，字段名/类型
// 不得更改；A 路前端按此消费）。MAC 为可直接展示的冒号形态完整 MAC。
type ObservedRequest struct {
	MAC      string
	FirstAt  time.Time
	LastAt   time.Time
	BootFile string // 请求里的 bootfile / option 67；没有则空串
	Count    int
}

type observedEntry struct {
	macHex   string
	bootFile string
	firstAt  time.Time
	lastAt   time.Time
	count    int
}

// observedByMAC 是包级进程内缓冲：生产单 Service；单测用 resetObservedRequestsForTest
// 隔离。独立 mutex，不与租约表 / 状态机锁耦合。
var (
	observedMu    sync.Mutex
	observedByMAC = map[string]observedEntry{}
)

// ObservedRequests 返回按 LastAt 倒序的监听到的 DHCP 请求，最多 64 条。
// 只读副本：调用方修改返回值不影响内部缓冲。
func ObservedRequests() []ObservedRequest {
	observedMu.Lock()
	defer observedMu.Unlock()
	out := make([]ObservedRequest, 0, len(observedByMAC))
	for _, e := range observedByMAC {
		out = append(out, ObservedRequest{
			MAC:      colonMAC(e.macHex),
			FirstAt:  e.firstAt,
			LastAt:   e.lastAt,
			BootFile: e.bootFile,
			Count:    e.count,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LastAt.After(out[j].LastAt) })
	return out
}

// recordObservedRequest 聚合一条观测请求；macHex 为空（畸形 chaddr）不记录。
// 同 MAC 累加 Count、刷新 LastAt；bootFile 非空时更新（保留最近一次可见的引导文件）。
func recordObservedRequest(macHex, bootFile string, at time.Time) {
	if macHex == "" {
		return
	}
	observedMu.Lock()
	defer observedMu.Unlock()
	e, ok := observedByMAC[macHex]
	if !ok {
		e = observedEntry{macHex: macHex, firstAt: at}
	}
	e.lastAt = at
	e.count++
	if bootFile != "" {
		e.bootFile = bootFile
	}
	observedByMAC[macHex] = e
	for len(observedByMAC) > maxObservedRequests {
		oldest, oldestAt := "", time.Time{}
		for k, v := range observedByMAC {
			if oldest == "" || v.lastAt.Before(oldestAt) {
				oldest, oldestAt = k, v.lastAt
			}
		}
		delete(observedByMAC, oldest)
	}
}

// resetObservedRequestsForTest 清空观测缓冲，仅供单测隔离使用（生产路径不调用）。
func resetObservedRequestsForTest() {
	observedMu.Lock()
	observedByMAC = map[string]observedEntry{}
	observedMu.Unlock()
}

// colonMAC 把 12 位小写 hex 转成冒号分隔的可展示 MAC；解码失败原样返回。
func colonMAC(hexMAC string) string {
	b, err := hex.DecodeString(hexMAC)
	if err != nil || len(b) != 6 {
		return hexMAC
	}
	return net.HardwareAddr(b).String()
}

// requestBootFile 取请求携带的 bootfile：优先 Option 67，其次固定头 File 字段；
// 去掉空白与尾部 NUL；都没有则空串。
func requestBootFile(m *DHCPMessage) string {
	if m == nil {
		return ""
	}
	if v, ok := m.Option(optBootfile); ok && len(v) > 0 {
		return strings.TrimSpace(string(v))
	}
	return strings.TrimRight(string(m.File[:]), "\x00 ")
}

// DiagNotApplicable 返回「当前模式下不适用」的诊断码映射（code → true）。
// B3：off 模式不绑定 DHCP 监听，DiagDHCPDroppedOff 恒为 0，后端显式标记为
// 不适用，供展示侧隐藏误导计数；计数器常量与快照字段保留以兼容老快照。
func (s *Service) DiagNotApplicable() map[string]bool {
	s.mu.RLock()
	mode := s.cfg.DHCPMode
	s.mu.RUnlock()
	out := map[string]bool{}
	if mode == "off" {
		out[DiagDHCPDroppedOff] = true
	}
	return out
}

// ParseDHCP 解析 BOOTP 固定头 + magic cookie + TLV 选项。
// 短报文 / cookie 不符 / 选项截断一律返回 errMalformedDHCP（调用方静默丢弃）。
func ParseDHCP(b []byte) (*DHCPMessage, error) {
	if len(b) < bootpFixedLen+4 {
		return nil, errMalformedDHCP
	}
	if binary.BigEndian.Uint32(b[bootpFixedLen:bootpFixedLen+4]) != magicCookie {
		return nil, errMalformedDHCP
	}
	m := &DHCPMessage{
		Op: b[0], HType: b[1], HLen: b[2], Hops: b[3],
		XID:   binary.BigEndian.Uint32(b[4:8]),
		Secs:  binary.BigEndian.Uint16(b[8:10]),
		Flags: binary.BigEndian.Uint16(b[10:12]),
	}
	copy(m.CIAddr[:], b[12:16])
	copy(m.YIAddr[:], b[16:20])
	copy(m.SIAddr[:], b[20:24])
	copy(m.GIAddr[:], b[24:28])
	copy(m.CHAddr[:], b[28:44])
	copy(m.SName[:], b[44:108])
	copy(m.File[:], b[108:236])

	opts := b[bootpFixedLen+4:]
	for i := 0; i < len(opts); {
		code := opts[i]
		i++
		if code == optEnd {
			break
		}
		if code == optPad {
			continue
		}
		if i >= len(opts) {
			return nil, errMalformedDHCP // 缺长度字节
		}
		n := int(opts[i])
		i++
		if i+n > len(opts) {
			return nil, errMalformedDHCP // 选项数据截断
		}
		data := append([]byte(nil), opts[i:i+n]...)
		i += n
		m.Opt = append(m.Opt, Option{Code: code, Data: data})
	}
	if m.Op != opBootRequest {
		return nil, errMalformedDHCP
	}
	return m, nil
}

// Option 返回首个匹配 code 的选项数据。
func (m *DHCPMessage) Option(code byte) ([]byte, bool) {
	if m == nil {
		return nil, false
	}
	for _, o := range m.Opt {
		if o.Code == code {
			return o.Data, true
		}
	}
	return nil, false
}

// MsgType 返回 Option 53 的报文类型（缺失 → 0）。
func (m *DHCPMessage) MsgType() byte {
	b, ok := m.Option(optMsgType)
	if !ok || len(b) != 1 {
		return 0
	}
	return b[0]
}

// IsPXEClient 判断 Option 60 的 Class ID 是否以 "PXEClient" 开头。
func (m *DHCPMessage) IsPXEClient() bool {
	b, ok := m.Option(optClassID)
	return ok && strings.HasPrefix(string(b), "PXEClient")
}

// IsIPXE 判断是否为 iPXE 加载后的二次 DHCP 请求：Option 77 user-class
// 转小写后包含 "ipxe" 即为真。用于把二次请求从 undionly.kpxe 回环中切出，
// 直接下发 HTTP chain URI（boot/boot.ipxe）。
func (m *DHCPMessage) IsIPXE() bool {
	b, ok := m.Option(optUserClass)
	return ok && strings.Contains(strings.ToLower(string(b)), "ipxe")
}

// ClientArch 返回 Option 93 的首个架构类型（大端 uint16，缺失 → 0 = BIOS x86）。
func (m *DHCPMessage) ClientArch() uint16 {
	b, ok := m.Option(optClientArch)
	if !ok || len(b) < 2 {
		return 0
	}
	return binary.BigEndian.Uint16(b[:2])
}

// EncodeOptions 把选项编码为 TLV 字节流并追加 255(end)。
// RFC 2131 §3.1：Pad(0)/End(255) 是单字节选项，不带长度字节；
// 其余选项为 code + len(1B) + data。
func EncodeOptions(opts ...Option) []byte {
	out := make([]byte, 0, 64)
	for _, o := range opts {
		switch o.Code {
		case optPad:
			out = append(out, optPad)
		case optEnd:
			out = append(out, optEnd)
		default:
			out = append(out, o.Code, byte(len(o.Data)&0xFF))
			out = append(out, o.Data...)
		}
	}
	return append(out, optEnd)
}

// proxyBootfile 按 Option 93 客户端架构选清单内引导文件（相对名，绝不拼用户路径）。
// 未知架构返回空串：旧行为兜底成 BIOS 版 undionly.kpxe，在 UEFI/ARM 机器上会被
// 固件当成非法映像而黑屏，用户只能进 BIOS 手改启动顺序 —— 比不应答更糟。宁可
// 不应答让固件回落到下一个启动项，也不下发不匹配的引导器。
func proxyBootfile(arch uint16) string {
	switch arch {
	case 0x00, 0x01: // BIOS x86 / PC98
		return "boot/undionly.kpxe"
	case 0x07, 0x09: // UEFI x64 / x86：用 snponly（复用固件 SNP 驱动）
		// 为什么不是 ipxe.efi：实测 VMware UEFI + e1000e 下，完整驱动版
		// ipxe.efi 能加载但接管不到网卡（无任何 DHCP/TFTP 请求发出），随即
		// 退到 autoexec.ipxe 失败并让固件报 "unexpected exception"。snponly
		// 只封装固件自己的 SNP 驱动，虚拟化/服务器网卡都可直接工作。
		// 现场若只备了 ipxe.efi（未随包 snponly.efi），bootfileFor 会回退。
		return "boot/snponly.efi"
	case 0x10: // UEFI x64 另一种编码
		return "boot/snponly.efi"
	case 0x0B, 0x0A: // ARM64 UEFI
		return "boot/ipxe-arm64.efi"
	default:
		return ""
	}
}

// BuildProxyReply 构造 proxyDHCP OFFER/ACK。
// 铁律：yiaddr 恒为 0、不含 Option 51(lease)/Option 1(subnet mask)/yiaddr 分配，
// 只补 siaddr / file / Option 53/54/60/66/67/43/97/255。
func BuildProxyReply(req *DHCPMessage, cfg PXEConfig) ([]byte, error) {
	return buildProxyReply(req, cfg, "")
}

// buildProxyReply 是 BuildProxyReply 的内部实现；bootfileOverride 非空时直接用它
// 作为下发的引导文件（登记过的目标机走 boot/<mac>.ipxe，否则维持原逻辑）。
func buildProxyReply(req *DHCPMessage, cfg PXEConfig, bootfileOverride string) ([]byte, error) {
	if req == nil {
		return nil, errMalformedDHCP
	}
	next := net.ParseIP(cfg.EffectiveNextServer())
	if next == nil {
		return nil, NewErr(CodeConfig) // Option 66 禁域名/非法地址
	}
	v4 := next.To4()
	if v4 == nil {
		return nil, NewErr(CodeConfig) // proxy 仅支持 IPv4 字面量
	}

	reply := make([]byte, bootpFixedLen+4)
	reply[0] = opBootReply
	reply[1] = req.HType
	reply[2] = req.HLen
	reply[3] = req.Hops
	binary.BigEndian.PutUint32(reply[4:8], req.XID)
	binary.BigEndian.PutUint16(reply[8:10], req.Secs)
	binary.BigEndian.PutUint16(reply[10:12], req.Flags)
	copy(reply[12:16], req.CIAddr[:]) // ciaddr 原样
	// yiaddr 保持全 0：proxy 不分配 IP
	copy(reply[20:24], v4)            // siaddr = next-server
	copy(reply[24:28], req.GIAddr[:]) // giaddr 原样（relay 场景）
	copy(reply[28:44], req.CHAddr[:]) // chaddr 原样
	// 首次 DHCP（网卡 PXE ROM）：下发架构匹配的 GPL 引导器（TFTP）。
	// 二次 DHCP（iPXE 已加载，Option 77 含 "iPXE"）：下发 HTTP chain URI，
	// 避免再次拿 undionly.kpxe 形成加载回环。
	var bootfile string
	if bootfileOverride != "" {
		bootfile = bootfileOverride
	} else if req.IsIPXE() {
		bootfile = "http://" + v4.String() + ":" + strconv.Itoa(cfg.HTTPPort) + "/boot/boot.ipxe"
	} else {
		bootfile = proxyBootfile(req.ClientArch())
		if bootfile == "" {
			// 未知/未识别架构：静默不应答（errDHCPIgnored），绝不下发错架构引导器。
			return nil, errDHCPIgnored
		}
	}
	copy(reply[108:236], []byte(bootfile))
	binary.BigEndian.PutUint32(reply[236:240], magicCookie)

	msgType := dhcpOffer
	if req.MsgType() == dhcpRequest {
		msgType = dhcpAck
	}
	opts := []Option{
		{Code: optMsgType, Data: []byte{msgType}},
		{Code: optServerID, Data: append([]byte(nil), v4...)},
		{Code: optClassID, Data: []byte("PXEClient")},
		{Code: optTFTPServer, Data: []byte(v4.String())},
		{Code: optBootfile, Data: []byte(bootfile)},
		// 最小 PXE vendor 封装：subopt 6(PXE_DISCOVERY_CONTROL)=0x08（bit3）——
		// 跳过 boot server 发现，直接用 DHCP 已提供的 bootfile 下载，避免 E77。
		// 旧值 0x03 会同时禁用广播/多播发现却不提供 subopt 8 服务器列表，
		// Intel PXE ROM 因此报 PXE-E77: Bad or missing discovery server list。
		// 尾字节 255 = vendor 封装结束。
		{Code: optVendorPXE, Data: []byte{6, 1, 8, 255}},
	}
	if guid, ok := req.Option(optGUID); ok && len(guid) > 0 {
		opts = append(opts, Option{Code: optGUID, Data: append([]byte(nil), guid...)})
	}
	reply = append(reply, EncodeOptions(opts...)...)
	return reply, nil
}

// serveDHCP 是单 goroutine 顺序读循环（proxyDHCP 无状态，避免泛洪放大）。
// 畸形/截断报文静默丢弃 + diag 脱敏计数；off 模式不响应。
func (s *Service) serveDHCP(ctx context.Context, pc net.PacketConn) error {
	// 真机广播 OFFER 需要 SO_BROADCAST；best-effort，内存 PacketConn 安全跳过。
	enableBroadcast(pc)
	buf := make([]byte, maxDHCPPacket)
	for {
		select {
		case <-ctx.Done():
			return nil
		default:
		}
		if err := pc.SetReadDeadline(time.Now().Add(500 * time.Millisecond)); err != nil {
			// 某些注入的 PacketConn 不实现 deadline；忽略即可（Close 仍可退出）
			_ = err
		}
		n, addr, err := pc.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue // 周期 deadline，用于观察 ctx
			}
			return err
		}
		if n > maxDHCPPacket {
			s.diag.Inc(DiagDHCPMalformed)
			continue
		}
		s.mu.RLock()
		mode := s.cfg.DHCPMode
		cfg := s.cfg
		s.mu.RUnlock()
		if mode == "off" {
			// B1：off 模式不创建 DHCP 监听，此分支生产不可达；保留兜底静默丢弃。
			// B3：不再累计 DiagDHCPDroppedOff（该计数在 off 下恒 0，由 DiagNotApplicable
			// 标记为不适用）；计数器常量保留以兼容老快照。
			continue
		}
		msg, perr := ParseDHCP(append([]byte(nil), buf[:n]...))
		// standalone 下跳过 IsPXEClient 闸：iPXE 二次请求与麒麟 SP3 anaconda
		// (network --bootproto=dhcp) 的普通 DISCOVER/REQUEST 可能不带 Option 60。
		// proxy / off 分支保持原判断；畸形 / 截断报文仍由 perr 在此拦下。
		// 安全性由 acquireStandaloneLease 保证：唯一保留地址只服务首个 MAC。
		if perr != nil || (mode != "standalone" && !msg.IsPXEClient()) {
			s.diag.Inc(DiagDHCPMalformed)
			continue
		}
		// 只计解析通过的 DISCOVER；畸形报文已在上方计入 DiagDHCPMalformed。
		// 与模式无关（proxy/standalone 都计），便于对比不同模式下的收包情况。
		if msg.MsgType() == dhcpDiscover {
			s.diag.Inc(DiagDHCPDiscoverRecv)
		}
		// A2 / D1：standalone 与 proxy 都把「解析通过且是 PXE 客户端」的请求写进观测缓冲，
		// 且必须在准入判断之前记录 —— 准入为空（fail-closed 不应答）时，这仍是现场
		// 唯一能看到新机器 MAC 的地方；否则就成了「想登记必须先知道 MAC、想知道 MAC
		// 必须先登记」的鸡生蛋。proxy 分支上方已按 IsPXEClient 过滤，不会记入普通 DHCP 请求。
		reqBootFile := requestBootFile(msg)
		recordObservedRequest(chaddrHex(msg), reqBootFile, time.Now())
		var reply []byte
		var berr error
		if mode == "standalone" {
			// 完全 DHCP：工具自己分配唯一保留地址（进程内 lease 表）。
			reply, berr = s.buildStandaloneReply(msg, cfg)
		} else {
			// proxy / 其它模式：先做 MAC 准入（登记表非空时只服务登记过的 MAC），
			// 再由 bootfileFor 决定下发哪个引导文件（登记机走自己的 boot/<mac>.ipxe）。
			var bootURI string
			if v4 := net.ParseIP(cfg.EffectiveNextServer()).To4(); v4 != nil {
				bf, ok := s.bootfileFor(msg, cfg, v4)
				if !ok {
					// F-05：记录可观测的跳过原因，而不是只计聚合码。准入表非空但
					// 请求方 MAC 未登记 → not-registered；其余（未知架构/无可用引导器）
					// → no-bootfile。诊断页与「最近一次跳过」快照据此透出明确原因。
					reason := leaseSkipNoBootfile
					if !s.hasBootTargets() && !s.hasReservedTarget() {
						// 准入表为空（且无保留目标）：fail-closed，谁都不应答。
						reason = leaseSkipNoAdmission
					} else if s.hasBootTargets() {
						if _, found := s.BootTargetFor(chaddrHex(msg)); !found {
							reason = leaseSkipNotRegistered
						}
					}
					s.recordLeaseSkip(reason, chaddrHex(msg), "", "")
					s.diag.Inc(DiagDHCPLeaseSkip)
					continue
				}
				bootURI = bf
			}
			reply, berr = buildProxyReply(msg, cfg, bootURI)
		}
		if berr != nil {
			// standalone 合法但不应答（非 DISCOVER/REQUEST、未登记保留地址、
			// 唯一地址已被占用）用哨兵静默跳过，不误计畸形报文。
			// 这里统一计入 DiagDHCPLeaseSkip，便于观察「进了包但没有 OFFER」。
			if errors.Is(berr, errDHCPIgnored) {
				if mode == "standalone" {
					s.diag.Inc(DiagDHCPLeaseSkip)
				}
			} else {
				s.diag.Inc(DiagDHCPMalformed)
			}
			continue
		}
		// 取证用：定位 UEFI 启动失败时，先看 arch/是否 iPXE（arch=0 说明固件没带
		// Option 93，会被 proxyBootfile 兜到 BIOS 引导器）。
		slog.Info("dhcp reply",
			"mode", mode,
			"mt", msg.MsgType(),
			"arch", msg.ClientArch(),
			"ipxe", msg.IsIPXE(),
			"mac_tail", macTail(chaddrHex(msg)),
		)
		// 观测已在准入判断之前统一记录（见上方），这里不再重复。
		_ = pc.SetWriteDeadline(time.Now().Add(time.Second))
		if mode != "standalone" {
			// proxy / 其它模式：原发送路径一字不改，不受广播逻辑影响。
			_, _ = pc.WriteTo(reply, addr)
			continue
		}
		if needsBroadcastTarget(msg, addr) {
			// 真机 PXE ROM 尚无 IP：需要广播应答。standalone 下改投「子网定向广播」
			// （yiaddr | ^netmask），让 Windows 按目标 IP 匹配直连网卡（VMnet1），
			// 避免受限广播 255.255.255.255 按默认路由从 WLAN 出去（现场 PXE-E51）。
			// needsBroadcastTarget 判定语义不变，仅改广播目标；四级降级见 helper。
			s.sendStandaloneBroadcast(pc, reply, addr)
			continue
		}
		// 源 IP 已指定且未要求广播：沿用原 addr 单播回包（与旧逻辑一致）。
		_, _ = pc.WriteTo(reply, addr)
	}
}
