package pxe

// dhcp_standalone.go —— 真实 standalone DHCP（RFC 2131 子集，单台装机场景）。
//
// 与 proxyDHCP 的本质区别：standalone 由本工具自己承担地址分配，应答携带
// yiaddr + Option 1/3/6/51/58/59；proxy 分支（dhcp.go 的 BuildProxyReply）
// 恒 yiaddr=0、不含任何地址池选项，签名与行为一字不改。
//
// 冻结契约（其它 worker 按此调用，禁止改名/改签名）：
//   type TargetLease struct { IP, Gateway, Netmask, DNS, Hostname string; LeaseSec int }
//   func (s *Service) SetSingleTarget(t TargetLease) error
//   func (s *Service) ClearSingleTarget()
//   func (s *Service) buildStandaloneReply(req *DHCPMessage, cfg PXEConfig) ([]byte, error)
//
// 状态存放：service.go 由其它 worker 负责、本次不得改动，故用
// 「包级 sync.Map: *Service → *standaloneLeaseTable」+ 表内 sync.Mutex，
// 每个 Service 实例隔离，避免多实例 / 多用例互相串扰（防假绿）。

import (
	"encoding/binary"
	"errors"
	"log/slog"
	"net"
	"reflect"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

// standalone 专属 DHCP option 常量（刻意放在本文件，避免改 dhcp.go 常量区）。
const (
	optRouter    byte = 3  // RFC 2132 §3.5  router
	optDNS       byte = 6  // RFC 2132 §3.8  domain name server
	optLeaseTime byte = 51 // RFC 2132 §9.2  IP address lease time（uint32 大端，秒）
	optT1        byte = 58 // RFC 2132 §9.11 renewal (T1) time
	optT2        byte = 59 // RFC 2132 §9.12 rebinding (T2) time

	defaultStandaloneLeaseSec = 3600
	maxStandaloneLeaseSec     = 2147483647 // 上界，保证 uint32 不截断（约 68 年）

	// RFC 2131 §2：DHCP 头 Flags 最高位为 BROADCAST flag（客户端要求广播应答）。
	dhcpBroadcastFlag uint16 = 0x8000
)

// maxStandaloneLeaseEntries 是 standalone 租约表（byMAC）的表项上限，超限按
// 最久未使用（lastUsed 最旧）驱逐。standalone 是单台装机模型，一轮在租约远低于
// 此值；64 足以覆盖重登/重连残留的正常波动，又给异常 churn（反复请求、脏报文）
// 兜住内存上界。包级 var 而非硬编码字面量，便于测试下调与后续按部署规模调整。
var maxStandaloneLeaseEntries = 64

// errDHCPIgnored 是「报文合法但不应答」的哨兵：非 DISCOVER/REQUEST 报文、
// 未登记唯一保留地址、或该地址已被其它 MAC 占用。serveDHCP 据此静默
// continue，不计入 DiagDHCPMalformed（该口径只统计畸形报文）。
var errDHCPIgnored = errors.New("pxe: standalone dhcp message ignored")

// ---- A1：空 target_mac 首请求者认领钩子 ----

// ClaimHook 在 standalone 唯一保留地址被首个被接受的请求者认领时回调一次。
// 参数为 12 位小写十六进制 MAC（无分隔符）；由 A 路接线补生成 per-MAC chain
// 与把任务标记为「已认领」。本包只负责把钩子与状态给准，不实现回调业务。
type ClaimHook func(macHex string)

var (
	claimHookMu sync.Mutex
	claimHook   ClaimHook
)

// SetClaimHook 注册首请求者认领回调；传 nil 可清空。只登记钩子，不触发认领。
func SetClaimHook(h ClaimHook) {
	claimHookMu.Lock()
	claimHook = h
	claimHookMu.Unlock()
}

// snapshotClaimHook 取当前钩子快照（调用方据此在表锁内安全回调）。
func snapshotClaimHook() ClaimHook {
	claimHookMu.Lock()
	defer claimHookMu.Unlock()
	return claimHook
}

// 跳过原因（脱敏内部码，仅进日志 / 诊断计数 / 状态快照，绝不外显为 Toast 文案）。
// 与聚合码 DiagDHCPLeaseSkip 并存：聚合口径保持不变（既有用例继续断言它），
// 这里按原因拆分，回答「为什么跳过、被谁占用」。
const (
	leaseSkipNoReserved    = "no-reserved-target" // 未登记唯一保留目标
	leaseSkipMACMismatch   = "mac-mismatch"       // 请求 MAC 与登记 MAC 白名单不符
	leaseSkipAddrOccupied  = "address-occupied"   // 唯一保留地址已被另一 MAC 占用
	leaseSkipNotRegistered = "not-registered"     // 准入登记表中无此 MAC
	leaseSkipNoAdmission   = "no-admission"       // 准入表为空（fail-closed，谁都不应答）
	leaseSkipNoBootfile    = "no-bootfile"        // 按架构 / 准入无可用引导器
	leaseSkipMsgType       = "msg-type"           // 非 DISCOVER/REQUEST 报文
)

// 按原因拆分的脱敏诊断码（口径同 viewmodel.go 的 Diag* 常量：只记 code/count，
// 绝不含请求体 / 完整路径 / 用户输入值 / 凭据）。
const (
	DiagDHCPLeaseSkipNoReserved    = "E-PXE-DHCP-SKIP-NO-RESERVED"
	DiagDHCPLeaseSkipMACMismatch   = "E-PXE-DHCP-SKIP-MAC-MISMATCH"
	DiagDHCPLeaseSkipAddrOccupied  = "E-PXE-DHCP-SKIP-ADDR-OCCUPIED"
	DiagDHCPLeaseSkipNotRegistered = "E-PXE-DHCP-SKIP-NOT-REGISTERED"
	DiagDHCPLeaseSkipNoAdmission   = "E-PXE-DHCP-SKIP-NO-ADMISSION"
	DiagDHCPLeaseSkipNoBootfile    = "E-PXE-DHCP-SKIP-NO-BOOTFILE"
	DiagDHCPLeaseSkipMsgType       = "E-PXE-DHCP-SKIP-MSG-TYPE"
)

// leaseSkipDiagCode 把跳过原因映射到按原因诊断码；未登记的原因只记快照不拆计数。
var leaseSkipDiagCode = map[string]string{
	leaseSkipNoReserved:    DiagDHCPLeaseSkipNoReserved,
	leaseSkipMACMismatch:   DiagDHCPLeaseSkipMACMismatch,
	leaseSkipAddrOccupied:  DiagDHCPLeaseSkipAddrOccupied,
	leaseSkipNotRegistered: DiagDHCPLeaseSkipNotRegistered,
	leaseSkipNoAdmission:   DiagDHCPLeaseSkipNoAdmission,
	leaseSkipNoBootfile:    DiagDHCPLeaseSkipNoBootfile,
	leaseSkipMsgType:       DiagDHCPLeaseSkipMsgType,
}

// LeaseSkipInfo 是最近一次 standalone 租约跳过的脱敏快照，供状态展示 / 单测断言。
// MAC 只存后 4 位尾号（同既有 macTail 约定），不落完整 MAC；不含任何凭据。
type LeaseSkipInfo struct {
	Reason          string    // 见 leaseSkip* 常量；空 = 尚无跳过记录
	ReqMACTail      string    // 请求方 MAC 尾号（hex 后 4 位）
	OccupantMACTail string    // 占用方 MAC 尾号（仅 address-occupied 非空）
	ReservedIP      string    // 当时登记的保留 IP（与成功日志 yiaddr 同口径）
	At              time.Time // 跳过时间
}

// skipRecord 是表内最近一次跳过记录（受表锁保护）。
type skipRecord struct {
	reason       string
	reqMacTail   string
	occupantTail string
	reservedIP   string
	at           time.Time
}

// TargetLease 是「单台目标机」的唯一保留地址配置。
// Hostname 保留在 lease 中供上层装机模板 / 状态展示使用；本层不额外下发
// Option 12，保持与契约列明的 option 集合一致，不擅自扩大协议面。
type TargetLease struct {
	IP, Gateway, Netmask, DNS, Hostname string
	// MAC 非空时把唯一保留地址再锁到这台机器的 MAC 上：standalone 模式原来是
	// 「首个提问的 MAC 拿走地址」，网段内任一 PXE 机器都可能抢到它。
	MAC      string
	LeaseSec int
}

type standaloneLeaseEntry struct {
	lease    TargetLease
	expire   time.Time
	lastUsed time.Time // 最久未使用驱逐依据：最近一次取约/刷新时间
}

// evictRecord 是一次表项驱逐的脱敏记录（受表锁保护），供可观测性与单测断言。
type evictRecord struct {
	reason  string
	macTail string
	at      time.Time
}

// LeaseEvictInfo 是驱逐记录的脱敏快照（MAC 只留后 4 位尾号，同 macTail 约定）。
type LeaseEvictInfo struct {
	Reason  string
	MACTail string
	At      time.Time
}

// standaloneLeaseTable 是进程内 lease 表：
// key = chaddr(MAC 字节串 hex)，value = TargetLease + 过期时间。
// leaseHistoryEntry 是一次「IP 曾租给哪个 MAC」的历史记录（脱敏只存 MAC 键）。
// 与 byMAC 的现行租约分开保存：SetSingleTarget 换目标时会清空 byMAC（让位语义），
// 但历史必须留存——现场故障正是「上一轮把 .222 租给了另一台机器，那台机器还开着，
// 新目标机 dracut 直接报 Duplicate address 并无限重试」，需要在提交时就提示。
type leaseHistoryEntry struct {
	macKey string
	at     time.Time
}

type standaloneLeaseTable struct {
	mu            sync.Mutex
	legacy        *TargetLease                    // 已废弃：单目标保留地址（SetSingleTarget 登记，待 web 调用方清零后删除）
	reservedByMAC map[string]TargetLease          // macHex → 保留地址（多目标，由准入表投影，见 syncReservedFromTargets）
	byMAC         map[string]standaloneLeaseEntry // macHex → 已分配 lease
	history       map[string]leaseHistoryEntry    // IP → 最近一次租给过的 MAC（不随登记清空）
	lastSkip      *skipRecord                     // 最近一次跳过（可观测性，不参与准入）
	lastEvict     []evictRecord                   // 最近若干次容量驱逐（可观测性）
	claimed       bool                            // A1：legacy 单目标本轮是否已被首个请求者认领（只回调一次）
}

// standaloneTables 以 *Service 为 key 做实例隔离；生产只有一个 Service，
// 单测各用例独立 NewService 亦互不串扰。
var standaloneTables sync.Map // map[*Service]*standaloneLeaseTable

func standaloneTableFor(s *Service) *standaloneLeaseTable {
	if v, ok := standaloneTables.Load(s); ok {
		return v.(*standaloneLeaseTable)
	}
	fresh := &standaloneLeaseTable{
		reservedByMAC: make(map[string]TargetLease),
		byMAC:         make(map[string]standaloneLeaseEntry),
		history:       make(map[string]leaseHistoryEntry),
	}
	v, _ := standaloneTables.LoadOrStore(s, fresh)
	return v.(*standaloneLeaseTable)
}

// SetSingleTarget 校验后登记唯一保留地址。
//   - IP 必须是合法单播 IPv4 字面量（拒绝域名 / 通配 / unspecified / 组播 / IPv6）；
//   - Netmask 必须是高位连续 1 的合法 IPv4 掩码（点分十进制，非 CIDR 前缀长度）；
//   - Gateway / DNS 若提供必须是合法单播 IPv4；允许为空（应答时按契约回退）；
//   - LeaseSec<=0 归一为 3600，>maxStandaloneLeaseSec 收敛到上界。
//
// 重新登记语义（F-03 修复）：登记 = 开启新一轮装机，旧目标的全部 MAC↔IP 缓存
// 绑定一律让位。无论 IP / MAC 是否变化，都清空 byMAC：
//   - 同 IP 换 MAC：旧 MAC 不得再占着该地址，新登记的 (MAC, IP) 必须立刻拿到租约；
//   - 同 MAC 换 IP：旧 IP 绑定一并释放，不再被该 MAC 占用；
//   - 同目标幂等重登：被清的只是可重建的缓存绑定，reserved 保留，下次 DISCOVER
//     重新取约，不破坏同一轮内的复用。
//
// 准入语义不因此放宽：reserved.MAC 白名单与 BootTarget 准入判定一字未改。
func (s *Service) SetSingleTarget(t TargetLease) error {
	norm, err := normalizeTargetLease(t)
	if err != nil {
		return err
	}
	tbl := standaloneTableFor(s)
	tbl.mu.Lock()
	defer tbl.mu.Unlock()
	tbl.purgeExpiredLocked(time.Now()) // 登记读点：先清过期残留，再整表让位
	tbl.byMAC = make(map[string]standaloneLeaseEntry)
	tbl.legacy = &norm
	// A1：新一轮装机复位认领位；登记已带 MAC 时视为已绑定，不再触发首请求者认领。
	tbl.claimed = normalizeMACKey(norm.MAC) != ""
	return nil
}

// ClearSingleTarget 清空保留地址与全部 lease 绑定（停用 / 换目标时必须调用）。
func (s *Service) ClearSingleTarget() {
	tbl := standaloneTableFor(s)
	tbl.mu.Lock()
	defer tbl.mu.Unlock()
	tbl.legacy = nil
	tbl.byMAC = make(map[string]standaloneLeaseEntry)
	tbl.claimed = false
}

// hasReservedTarget 报告 standalone 是否登记了保留地址（多目标投影或 legacy 单目标任一存在）。
// 它是 standalone 的准入凭证（与 BootTarget 登记表并列，二者任一非空即视为有目标）。
func (s *Service) hasReservedTarget() bool {
	s.syncReservedFromTargets()
	tbl := standaloneTableFor(s)
	tbl.mu.Lock()
	defer tbl.mu.Unlock()
	return tbl.legacy != nil || len(tbl.reservedByMAC) > 0
}

// syncReservedFromTargets 把准入表里「带 IP 的每一台」投影成按 MAC 的保留地址表。
//
// 准入表是唯一事实源：登记即占用、删除即释放，因此这里不做任何增量维护，
// 每次整体重建（上限 30 条，代价可忽略），从根上避免「两套状态打架」。
// 校验不在这里做：IP / 掩码 / 网关的合法性早由 SetBootTarget 拦掉（T-85）。
func (s *Service) syncReservedFromTargets() {
	res := make(map[string]TargetLease)
	s.targetsMu.RLock()
	for key, t := range s.targets {
		if strings.TrimSpace(t.IP) == "" {
			continue
		}
		mask := strings.TrimSpace(t.Netmask)
		if mask == "" {
			mask = "255.255.255.0"
		}
		res[key] = TargetLease{
			IP:      t.IP,
			Netmask: mask,
			Gateway: strings.TrimSpace(t.Gateway),
			MAC:     t.MAC,
		}
	}
	s.targetsMu.RUnlock()
	tbl := standaloneTableFor(s)
	tbl.mu.Lock()
	tbl.reservedByMAC = res
	tbl.mu.Unlock()
}

// adoptSoleBootTargetAsReserved 是 legacy 单目标兜底：standalone 尚无保留地址、而准入表
// 恰好只有一台目标时，把它采纳为唯一保留地址（多目标场景已由 syncReservedFromTargets
// 统一覆盖，本函数只为兼容旧的单目标链路保留）。
func (s *Service) adoptSoleBootTargetAsReserved() {
	s.syncReservedFromTargets()
	if s.hasReservedTarget() {
		return
	}
	t, ok := s.soleBootTarget()
	if !ok || t.IP == "" {
		return
	}
	// 一键装机的 target_mac/netmask 允许留空：掩码空白按 /24 兜底（现场单网段装机
	// 的默认形态），网关留空让应答回退到 server 自身。
	mask := strings.TrimSpace(t.Netmask)
	if mask == "" {
		mask = "255.255.255.0"
	}
	lease, err := normalizeTargetLease(TargetLease{
		IP: t.IP, Netmask: mask, Gateway: t.Gateway, MAC: t.MAC,
	})
	if err != nil {
		// 采纳失败不致命：仍按原语义「无保留地址 → 不应答」，但要留痕便于现场定位。
		slog.Warn("standalone adopt sole boot target failed", "mac_tail", macTail(macKey(t.MAC)), "ip", t.IP, "err", err)
		return
	}
	tbl := standaloneTableFor(s)
	tbl.mu.Lock()
	defer tbl.mu.Unlock()
	if tbl.legacy != nil {
		return
	}
	tbl.legacy = &lease
	tbl.claimed = normalizeMACKey(lease.MAC) != ""
}

// clearLeaseForMAC 撤销「某一个 MAC」的地址绑定（ReleaseTarget 的租约侧）。
// reserved.MAC 命中该 MAC 时保留地址一起撤销（此时已经没有服务对象，留着只会让
// 下一台机器撞上「保留地址已被占用」）；否则只删该 MAC 的已分配条目。
func (s *Service) clearLeaseForMAC(macHex string) {
	key := macKey(macHex)
	if key == "" {
		return
	}
	tbl := standaloneTableFor(s)
	tbl.mu.Lock()
	defer tbl.mu.Unlock()
	// 多目标：该 MAC 的保留地址随准入一起撤销；已分配的 lease 也一并清掉。
	delete(tbl.reservedByMAC, key)
	delete(tbl.byMAC, key)
	if tbl.legacy != nil && normalizeMACKey(tbl.legacy.MAC) == key {
		tbl.legacy = nil
		tbl.byMAC = make(map[string]standaloneLeaseEntry)
		tbl.claimed = false
		return
	}
	delete(tbl.byMAC, key)
}

// purgeExpiredLocked 清扫过期条目；口径与 acquire 既有判断完全一致：
// !now.Before(e.expire) 即过期，TTL 沿用 reserved.LeaseSec 归一化结果，
// 不新增第二套时间基准或过期规则。调用方持有 tbl.mu。
func (tbl *standaloneLeaseTable) purgeExpiredLocked(now time.Time) {
	for k, e := range tbl.byMAC {
		if !now.Before(e.expire) {
			delete(tbl.byMAC, k)
		}
	}
}

// enforceCapLocked 表项上限兜底：超限按 lastUsed 最旧驱逐。当前 reserved 目标的
// 条目（reserved.MAC 匹配，或持有 reserved.IP）受保护，绝不驱逐。返回被驱逐键。
// 调用方持有 tbl.mu。
func (tbl *standaloneLeaseTable) enforceCapLocked() []string {
	if len(tbl.byMAC) <= maxStandaloneLeaseEntries {
		return nil
	}
	reservedKey := ""
	reservedIP := ""
	if tbl.legacy != nil {
		reservedKey = normalizeMACKey(tbl.legacy.MAC)
		reservedIP = tbl.legacy.IP
	}
	type cand struct {
		key      string
		lastUsed time.Time
	}
	var cands []cand
	for k, e := range tbl.byMAC {
		if (reservedKey != "" && k == reservedKey) || (reservedIP != "" && e.lease.IP == reservedIP) {
			continue // 保护当前 reserved 目标
		}
		cands = append(cands, cand{k, e.lastUsed})
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].lastUsed.Before(cands[j].lastUsed) })
	var evicted []string
	for len(tbl.byMAC) > maxStandaloneLeaseEntries && len(cands) > 0 {
		c := cands[0]
		cands = cands[1:]
		delete(tbl.byMAC, c.key)
		evicted = append(evicted, c.key)
	}
	return evicted
}

// sweepLocked 一次读点上的「过期清扫 + 上限兜底」，返回被驱逐键。调用方持有 tbl.mu。
func (tbl *standaloneLeaseTable) sweepLocked(now time.Time) []string {
	tbl.purgeExpiredLocked(now)
	return tbl.enforceCapLocked()
}

// recordEvictionsLocked 把驱逐键写入最近驱逐快照（脱敏，只留 MAC 尾号），
// 快照只留最近 16 条。调用方持有 tbl.mu。
func (tbl *standaloneLeaseTable) recordEvictionsLocked(keys []string) {
	if len(keys) == 0 {
		return
	}
	at := time.Now()
	for _, k := range keys {
		tbl.lastEvict = append(tbl.lastEvict, evictRecord{reason: "capacity", macTail: macTail(k), at: at})
	}
	if len(tbl.lastEvict) > 16 {
		tbl.lastEvict = tbl.lastEvict[len(tbl.lastEvict)-16:]
	}
}

// emitEvictLogs 逐条打驱逐结构化日志（MAC 只打尾号 4 位）。
func emitEvictLogs(keys []string) {
	for _, k := range keys {
		slog.Info("standalone lease evict",
			"reason", "capacity",
			"mac_tail", macTail(k),
			"limit", maxStandaloneLeaseEntries,
		)
	}
}

// PurgeExpired 读点触发的过期租约清扫 + 上限驱逐入口。无后台 goroutine/reaper：
// 清扫挂在登记 / 取租约 / 状态快照三类读点上，配合表项上限兜底（见 fix_B.md 第二轮
// 章节对「为何无常驻任务仍满足过期租约不残留」的说明）。
// now 为时间基准（测试可注入）；生产调用传 time.Now()。
func (s *Service) PurgeExpired(now time.Time) {
	tbl := standaloneTableFor(s)
	tbl.mu.Lock()
	evicted := tbl.sweepLocked(now)
	tbl.recordEvictionsLocked(evicted)
	tbl.mu.Unlock()
	emitEvictLogs(evicted)
}

// LastLeaseEvictions 返回最近容量驱逐记录的脱敏快照（只读副本）。
func (s *Service) LastLeaseEvictions() []LeaseEvictInfo {
	tbl := standaloneTableFor(s)
	tbl.mu.Lock()
	defer tbl.mu.Unlock()
	out := make([]LeaseEvictInfo, 0, len(tbl.lastEvict))
	for _, r := range tbl.lastEvict {
		out = append(out, LeaseEvictInfo{Reason: r.reason, MACTail: r.macTail, At: r.at})
	}
	return out
}

// normalizeTargetLease 做白名单式校验与归一化，非法一律 T-85（脱敏，不回显输入值）。
func normalizeTargetLease(t TargetLease) (TargetLease, error) {
	out := TargetLease{
		IP:       strings.TrimSpace(t.IP),
		Gateway:  strings.TrimSpace(t.Gateway),
		Netmask:  strings.TrimSpace(t.Netmask),
		DNS:      strings.TrimSpace(t.DNS),
		Hostname: strings.TrimSpace(t.Hostname),
		LeaseSec: t.LeaseSec,
	}
	if mac, _, err := normalizeMAC(t.MAC); err != nil {
		return TargetLease{}, err
	} else {
		out.MAC = mac
	}
	if !isUnicastV4(out.IP) {
		return TargetLease{}, NewErr(CodeConfig)
	}
	if _, ok := parseIPv4Mask(out.Netmask); !ok {
		return TargetLease{}, NewErr(CodeConfig)
	}
	if out.Gateway != "" && !isUnicastV4(out.Gateway) {
		return TargetLease{}, NewErr(CodeConfig)
	}
	if out.DNS != "" && !isUnicastV4(out.DNS) {
		return TargetLease{}, NewErr(CodeConfig)
	}
	if out.LeaseSec <= 0 {
		out.LeaseSec = defaultStandaloneLeaseSec
	} else if out.LeaseSec > maxStandaloneLeaseSec {
		out.LeaseSec = maxStandaloneLeaseSec
	}
	return out, nil
}

// isUnicastV4 严格校验单播 IPv4 字面量（禁域名 / 通配 / 组播 / unspecified）。
func isUnicastV4(s string) bool {
	ip := net.ParseIP(s)
	if ip == nil {
		return false
	}
	v4 := ip.To4()
	return v4 != nil && !ip.IsUnspecified() && !ip.IsMulticast()
}

// hostV4 返回可直接写入 DHCP option 的 4 字节地址；非法返回 nil。
func hostV4(s string) []byte {
	ip := net.ParseIP(s)
	if ip == nil {
		return nil
	}
	v4 := ip.To4()
	if v4 == nil || ip.IsUnspecified() || ip.IsMulticast() {
		return nil
	}
	return append([]byte(nil), v4...)
}

// parseIPv4Mask 校验点分十进制掩码：按位取反后必须是低位连续 1（2^k-1）。
// 例如 255.255.255.0 → ^m=0x000000FF 合法；255.0.255.0 → ^m 不连续，拒绝。
func parseIPv4Mask(s string) ([]byte, bool) {
	ip := net.ParseIP(s)
	if ip == nil {
		return nil, false
	}
	v4 := ip.To4()
	if len(v4) != 4 {
		return nil, false
	}
	m := binary.BigEndian.Uint32(v4)
	inv := ^m
	if inv&(inv+1) != 0 {
		return nil, false
	}
	return append([]byte(nil), v4...), true
}

// standaloneMACKey 取 chaddr 前 6 字节的 hex 作为 lease key（与 BootTarget 的键同口径）。
func standaloneMACKey(m *DHCPMessage) string {
	return chaddrHex(m)
}

// acquireStandaloneLease 保留既有契约 (TargetLease, bool)，供既有调用方 / 单测使用；
// 跳过原因与占用方细节由 acquireStandaloneLeaseEx 提供。
func (s *Service) acquireStandaloneLease(req *DHCPMessage) (TargetLease, bool) {
	lease, reason, _, _ := s.acquireStandaloneLeaseEx(req)
	return lease, reason == ""
}

// acquireStandaloneLeaseEx 在锁内完成「过期回收 → 同 MAC 复用 → 首个 MAC 分配」。
// 返回值：分配成功时 reason 为空；否则 reason 为跳过原因，occupantKey 为占用方
// MAC 键（仅 address-occupied 非空），reservedIP 为当时登记的保留 IP。
// 唯一保留地址语义不变：IP 已被其它 MAC 占用时不分配，绝不误分配第二台。
func (s *Service) acquireStandaloneLeaseEx(req *DHCPMessage) (lease TargetLease, reason, occupantKey, reservedIP string) {
	// 多目标：先把准入表投影成「MAC → 保留地址」，随后按请求方 MAC 取自己那条。
	// 这条路径是主力；下面的 legacy 单目标分支只为旧调用方兼容保留。
	s.syncReservedFromTargets()
	// 兜底：从 proxy 切换过来时网页「保存」不会调用 SetSingleTarget，准入表里可能已有
	// 唯一一台目标却没有保留地址。此时把该目标采纳为保留地址，避免「表里有它却不应答」。
	s.adoptSoleBootTargetAsReserved()
	tbl := standaloneTableFor(s)
	tbl.mu.Lock()
	defer tbl.mu.Unlock()
	key := standaloneMACKey(req)
	now := time.Now()

	if rl, ok := tbl.reservedByMAC[key]; ok {
		// 读点清扫：过期回收 + 上限兜底（口径同 PurgeExpired，无第二套过期规则）。
		evicted := tbl.sweepLocked(now)
		tbl.recordEvictionsLocked(evicted)
		emitEvictLogs(evicted)
		secs := rl.LeaseSec
		if secs <= 0 {
			secs = defaultStandaloneLeaseSec
		}
		dur := time.Duration(secs) * time.Second
		reservedIP = rl.IP
		if e, hit := tbl.byMAC[key]; hit {
			// 同一 MAC 重连：复用同一 IP，刷新参数与过期时间。
			e.lease = rl
			e.expire = now.Add(dur)
			e.lastUsed = now
			tbl.byMAC[key] = e
			tbl.rememberOccupantLocked(reservedIP, key, now)
			return e.lease, "", "", reservedIP
		}
		// 地址已被别的 MAC 短暂租走（异常残留时才可能）：不抢，记录占用方。
		for k, e := range tbl.byMAC {
			if e.lease.IP == reservedIP && k != key {
				return TargetLease{}, leaseSkipAddrOccupied, k, reservedIP
			}
		}
		tbl.byMAC[key] = standaloneLeaseEntry{lease: rl, expire: now.Add(dur), lastUsed: now}
		tbl.rememberOccupantLocked(reservedIP, key, now)
		if extra := tbl.enforceCapLocked(); len(extra) > 0 {
			tbl.recordEvictionsLocked(extra)
			emitEvictLogs(extra)
		}
		return rl, "", "", reservedIP
	}

	if tbl.legacy == nil {
		return TargetLease{}, leaseSkipNoReserved, "", ""
	}
	legacy := tbl.legacy
	reservedIP = legacy.IP
	secs := legacy.LeaseSec
	if secs <= 0 {
		secs = defaultStandaloneLeaseSec
	}
	dur := time.Duration(secs) * time.Second
	// 读点清扫：过期回收 + 上限兜底（口径同 PurgeExpired，无第二套过期规则）。
	evicted := tbl.sweepLocked(now)
	tbl.recordEvictionsLocked(evicted)
	emitEvictLogs(evicted)
	// MAC 白名单：登记了 MAC 时只服务这台，避免网段内其它 PXE 机器先抢到唯一地址。
	if tbl.legacy.MAC != "" {
		if want := normalizeMACKey(tbl.legacy.MAC); want != "" && key != want {
			// 白名单不符：不存在「占用方」，occupantKey 留空；原因与请求方尾号已可定位。
			return TargetLease{}, leaseSkipMACMismatch, "", reservedIP
		}
	}
	if e, ok := tbl.byMAC[key]; ok {
		// 同一 MAC 重连：复用同一 IP，并刷新为最新参数、过期时间与最近使用时间。
		e.lease = *tbl.legacy
		e.expire = now.Add(dur)
		e.lastUsed = now
		tbl.byMAC[key] = e
		tbl.rememberOccupantLocked(reservedIP, key, now)
		return e.lease, "", "", reservedIP
	}
	// 唯一保留地址只服务一台：已被别的 MAC 占用 → 不分配。
	for k, e := range tbl.byMAC {
		if e.lease.IP == reservedIP {
			return TargetLease{}, leaseSkipAddrOccupied, k, reservedIP
		}
	}
	// A1：reserved.MAC 为空（未填 target_mac）时，第一个被接受的请求者认领唯一
	// 保留地址：把 reserved.MAC 写为该 MAC，只回调一次钩子；之后按「只应答该 MAC」
	// 口径。已有 reserved.MAC 或本轮已认领过，行为完全不变。
	claimNow := tbl.legacy.MAC == "" && !tbl.claimed
	if claimNow {
		tbl.legacy.MAC = key
		tbl.claimed = true
	}
	lease = *tbl.legacy
	tbl.byMAC[key] = standaloneLeaseEntry{lease: lease, expire: now.Add(dur), lastUsed: now}
	tbl.rememberOccupantLocked(reservedIP, key, now)
	// 新条目入账后再次兜底上限；被驱逐的只可能是非 reserved 的旧残留。
	if extra := tbl.enforceCapLocked(); len(extra) > 0 {
		tbl.recordEvictionsLocked(extra)
		evicted = append(evicted, extra...)
	}
	emitEvictLogs(evicted)
	if claimNow {
		if h := snapshotClaimHook(); h != nil {
			h(key)
		}
	}
	return lease, "", "", reservedIP
}

// recentOccupantWindow 是「IP 曾租给谁」的保留窗口：窗口内的历史占用视为可能仍在线。
// 现场口径：另一台 PXE 机器拿到地址后 reboot 回本机系统仍持有该 IP，dracut 的
// Duplicate address 检测只认「现在有没有人在用」，因此几分钟到一两小时内都算风险。
const recentOccupantWindow = 2 * time.Hour

// rememberOccupantLocked 记录某 IP 最近一次租给的 MAC。调用方持有 tbl.mu。
func (tbl *standaloneLeaseTable) rememberOccupantLocked(ip, macKey string, now time.Time) {
	if ip == "" || macKey == "" {
		return
	}
	if tbl.history == nil {
		tbl.history = make(map[string]leaseHistoryEntry)
	}
	tbl.history[ip] = leaseHistoryEntry{macKey: macKey, at: now}
}

// RecentOccupantMACTail 返回某 IP 在 recentOccupantWindow 内最近一次租给过的 MAC 尾号。
// 只回尾号（脱敏口径同 macTail），供提交前告警使用；无记录或已过窗口返回 ok=false。
func (s *Service) RecentOccupantMACTail(ip string) (tail string, ok bool) {
	if ip == "" {
		return "", false
	}
	tbl := standaloneTableFor(s)
	tbl.mu.Lock()
	defer tbl.mu.Unlock()
	h, found := tbl.history[ip]
	if !found {
		return "", false
	}
	if time.Since(h.at) > recentOccupantWindow {
		delete(tbl.history, ip)
		return "", false
	}
	return macTail(h.macKey), true
}

// reservedLeaseIP 只读当前登记的保留 IP（无登记时返回空串）。
func reservedLeaseIP(s *Service) string {
	tbl := standaloneTableFor(s)
	tbl.mu.Lock()
	defer tbl.mu.Unlock()
	if tbl.legacy == nil {
		return ""
	}
	return tbl.legacy.IP
}

// standaloneClaimOpen 报告当前唯一保留地址是否处于「监听模式」：已登记保留
// 地址、但未绑定具体 MAC，且本轮尚未被认领。
//
// 该状态下「首个被接受的请求者认领保留地址」是项目 v4 明确的产品语义
// （见 v4_stage1_test.go / v4_stage2_test.go 锁定），不是缺陷。
// F-05 的根因正在于：准入检查排在认领逻辑之前，历史装机的残留登记项让
// 监听模式永远不可达（客户端拿不到 DHCP 应答 → PXE-E67 → PXE-E39）。
// 本函数只读状态、不做决策，供调用方判定「本次请求是否还有认领机会」。
func standaloneClaimOpen(s *Service) bool {
	tbl := standaloneTableFor(s)
	tbl.mu.Lock()
	defer tbl.mu.Unlock()
	if tbl.legacy == nil {
		return false
	}
	return tbl.legacy.MAC == "" && !tbl.claimed
}

// recordLeaseSkip 记录一次跳过：写最近跳过快照、按原因计诊断码、打结构化日志。
// 全部脱敏：MAC 只留后 4 位尾号（同既有 macTail 约定）；reservedIP 与成功日志
// yiaddr 同口径；不含凭据 / 请求体 / 完整路径。
func (s *Service) recordLeaseSkip(reason, reqKey, occupantKey, reservedIP string) {
	tbl := standaloneTableFor(s)
	tbl.mu.Lock()
	tbl.lastSkip = &skipRecord{
		reason:       reason,
		reqMacTail:   macTail(reqKey),
		occupantTail: macTail(occupantKey),
		reservedIP:   reservedIP,
		at:           time.Now(),
	}
	tbl.mu.Unlock()
	if code, ok := leaseSkipDiagCode[reason]; ok {
		s.diag.Inc(code)
	}
	slog.Info("standalone lease skip",
		"reason", reason,
		"mac_tail", macTail(reqKey),
		"occupant_tail", macTail(occupantKey),
		"reserved_ip", reservedIP,
	)
}

// LastLeaseSkip 返回最近一次 standalone 租约跳过的脱敏快照；无记录时 Reason 为空。
// 仅供可观测性展示 / 单测断言，不参与准入判定。
func (s *Service) LastLeaseSkip() LeaseSkipInfo {
	tbl := standaloneTableFor(s)
	tbl.mu.Lock()
	// 状态快照读点：顺带做过期清扫 + 上限兜底（同 PurgeExpired 口径）。
	evicted := tbl.sweepLocked(time.Now())
	tbl.recordEvictionsLocked(evicted)
	var snap LeaseSkipInfo
	if tbl.lastSkip != nil {
		r := *tbl.lastSkip
		snap = LeaseSkipInfo{
			Reason:          r.reason,
			ReqMACTail:      r.reqMacTail,
			OccupantMACTail: r.occupantTail,
			ReservedIP:      r.reservedIP,
			At:              r.at,
		}
	}
	tbl.mu.Unlock()
	emitEvictLogs(evicted)
	return snap
}

// buildStandaloneReply 构造完整 DHCP OFFER/ACK（含 yiaddr + 地址池选项）。
// DISCOVER(1)→OFFER(2)，REQUEST(3)→ACK(5)，其它 MsgType 返回 errDHCPIgnored。
// 应答头沿用 BuildProxyReply 写法（magic cookie、xid/chaddr/giaddr 回显、
// file/sname），仅把 yiaddr 设为保留 IP、siaddr 设为 cfg.Bind，并补齐地址类 option。
func (s *Service) buildStandaloneReply(req *DHCPMessage, cfg PXEConfig) ([]byte, error) {
	if req == nil {
		return nil, errMalformedDHCP
	}
	mt := req.MsgType()
	if mt != dhcpDiscover && mt != dhcpRequest {
		s.recordLeaseSkip(leaseSkipMsgType, chaddrHex(req), "", reservedLeaseIP(s))
		return nil, errDHCPIgnored
	}
	reqKey := chaddrHex(req)
	// MAC 准入先于租约分配：未登记的 MAC 直接不应答，避免先占掉唯一保留地址
	// 再被拒（那样真目标机反而拿不到地址）。
	//
	// F-05 例外：standalone 监听模式（唯一保留地址未绑定 MAC）且存在「监听中
	// (未认领)」的装机任务时，不得在此抢先拒绝。v4 契约规定该模式由首个请求者
	// 认领，而认领链路在 acquireStandaloneLeaseEx 内部（claimNow → ClaimHook →
	// ClaimByMAC 补登记准入 + 落盘 per-MAC chain）。历史装机的残留登记项会让
	// hasBootTargets() 恒为真，未登记 MAC 在此被拒 → 客户端拿不到 DHCP 应答
	// （PXE-E67）→ 随后拿不到引导文件（PXE-E39），认领路径永远走不到。
	// 没有待认领任务时没有认领的意义，仍按准入拒绝（不放宽）。
	claimOpen := standaloneClaimOpen(s) && s.hasUnclaimedInstallTask()
	if s.hasBootTargets() && !claimOpen {
		if _, ok := s.BootTargetFor(reqKey); !ok {
			s.recordLeaseSkip(leaseSkipNotRegistered, reqKey, "", reservedLeaseIP(s))
			return nil, errDHCPIgnored
		}
	}
	lease, reason, occupantKey, reservedIP := s.acquireStandaloneLeaseEx(req)
	if reason != "" {
		// 未登记保留地址 / MAC 白名单不符 / 唯一地址已被占用：记录原因后不响应。
		s.recordLeaseSkip(reason, reqKey, occupantKey, reservedIP)
		return nil, errDHCPIgnored
	}

	// Option 66 与 iPXE chain URI 的 host：与 proxy 分支一致用 EffectiveNextServer。
	next := net.ParseIP(cfg.EffectiveNextServer())
	if next == nil {
		return nil, NewErr(CodeConfig)
	}
	nextV4 := next.To4()
	if nextV4 == nil {
		return nil, NewErr(CodeConfig) // standalone 仅支持 IPv4 字面量
	}
	// siaddr / Option 54 = cfg.Bind（DHCP server 自身）；Bind 非法时回退 next-server。
	bindV4 := hostV4(cfg.Bind)
	if bindV4 == nil {
		bindV4 = append([]byte(nil), nextV4...)
	}
	ipV4 := hostV4(lease.IP)
	if ipV4 == nil {
		return nil, NewErr(CodeConfig)
	}
	maskV4, ok := parseIPv4Mask(lease.Netmask)
	if !ok {
		return nil, NewErr(CodeConfig)
	}
	gwV4 := hostV4(lease.Gateway)
	if gwV4 == nil {
		gwV4 = append([]byte(nil), bindV4...) // 网关缺省回退 server 自身
	}
	dnsV4 := hostV4(lease.DNS)
	if dnsV4 == nil {
		dnsV4 = append([]byte(nil), gwV4...) // 契约：DNS 为空则回退 Gateway
	}
	secs := lease.LeaseSec
	if secs <= 0 {
		secs = defaultStandaloneLeaseSec
	} else if secs > maxStandaloneLeaseSec {
		secs = maxStandaloneLeaseSec
	}

	// Option 67 分流与 proxy 分支（dhcp.go:231-240）逐字一致：
	// iPXE 二次请求下发 HTTP chain URI，否则按 Option 93 选 TFTP 引导器。
	bootfile, ok := s.bootfileFor(req, cfg, nextV4)
	if !ok {
		reason := leaseSkipNoBootfile
		if !s.hasBootTargets() && !s.hasReservedTarget() {
			// 准入表为空（且无保留目标）→ fail-closed（不分配地址也不下发引导链）。
			reason = leaseSkipNoAdmission
		}
		s.recordLeaseSkip(reason, reqKey, "", reservedIP)
		return nil, errDHCPIgnored
	}

	slog.Info("standalone lease reply",
		"mac_tail", macTail(chaddrHex(req)),
		"ipxe", req.IsIPXE(),
		"yiaddr", lease.IP,
		"netmask", lease.Netmask,
		"gw", lease.Gateway,
		"dns", lease.DNS,
		"bootfile", bootfile,
	)

	reply := make([]byte, bootpFixedLen+4)
	reply[0] = opBootReply
	reply[1] = req.HType
	reply[2] = req.HLen
	reply[3] = req.Hops
	binary.BigEndian.PutUint32(reply[4:8], req.XID)
	binary.BigEndian.PutUint16(reply[8:10], req.Secs)
	binary.BigEndian.PutUint16(reply[10:12], req.Flags)
	copy(reply[12:16], req.CIAddr[:]) // ciaddr 原样
	copy(reply[16:20], ipV4)          // yiaddr = 唯一保留 IP（standalone 关键差异）
	copy(reply[20:24], bindV4)        // siaddr = cfg.Bind
	copy(reply[24:28], req.GIAddr[:]) // giaddr 原样（relay 场景）
	copy(reply[28:44], req.CHAddr[:]) // chaddr 原样
	// sname(44:108) 保持全 0，与 proxy 分支一致。
	copy(reply[108:236], []byte(bootfile))
	binary.BigEndian.PutUint32(reply[236:240], magicCookie)

	msgType := dhcpOffer
	if mt == dhcpRequest {
		msgType = dhcpAck
	}
	u32 := func(v uint32) []byte {
		b := make([]byte, 4)
		binary.BigEndian.PutUint32(b, v)
		return b
	}
	// 按 code 升序排列（RFC 2131 对 TLV 顺序无要求，升序仅为可读性）。
	opts := []Option{
		{Code: optSubnetMask, Data: append([]byte(nil), maskV4...)},
		{Code: optRouter, Data: append([]byte(nil), gwV4...)},
		{Code: optDNS, Data: append([]byte(nil), dnsV4...)},
		// PXE DISCOVERY_CONTROL=0x08（bit3）：直接用已下发的 bootfile 下载，
		// 不做 boot server 发现，避免 Intel ROM 报 PXE-E77（旧值 0x03 禁用
		// 广播+多播发现却无 subopt 8 列表）。尾字节 255 = 封装结束。
		{Code: optVendorPXE, Data: []byte{6, 1, 8, 255}},
		{Code: optLeaseTime, Data: u32(uint32(secs))},
		{Code: optMsgType, Data: []byte{msgType}},
		{Code: optServerID, Data: append([]byte(nil), bindV4...)},
		{Code: optT1, Data: u32(uint32(int64(secs) / 2))},
		{Code: optT2, Data: u32(uint32(int64(secs) * 7 / 8))},
		{Code: optClassID, Data: []byte("PXEClient")},
		{Code: optTFTPServer, Data: []byte(nextV4.String())},
		{Code: optBootfile, Data: []byte(bootfile)},
	}
	if guid, ok := req.Option(optGUID); ok && len(guid) > 0 {
		opts = append(opts, Option{Code: optGUID, Data: append([]byte(nil), guid...)})
	}
	reply = append(reply, EncodeOptions(opts...)...)
	return reply, nil
}

// needsBroadcastTarget 判断 standalone 应答是否需要广播目标（判定语义保持不变；
// 具体广播目标地址由 sendStandaloneBroadcast 决定，不再硬编码受限广播）。
// 触发条件（RFC 2131 §4.1）：DHCP 头 BROADCAST flag 置位，或源 IP 未指定
// ——真机 PXE ROM 尚无 IP，DISCOVER 从 0.0.0.0:68 发往 255.255.255.255:67，
// ReadFrom 返回的源地址是未指定地址，直接回该地址到不了目标机。
func needsBroadcastTarget(m *DHCPMessage, src net.Addr) bool {
	if m != nil && m.Flags&dhcpBroadcastFlag != 0 {
		return true
	}
	if ua, ok := src.(*net.UDPAddr); ok && ua != nil && ua.IP != nil {
		return ua.IP.IsUnspecified()
	}
	return false
}

// replyOption 从 DHCP 报文的选项区（固定头 236B + magic cookie 4B 之后）读取首个
// 匹配 code 的 TLV。轻量扫描：Pad(0)/End(255) 单字节，其余 code+len+data；
// 截断一律视为未找到。只用于已构造好的 reply，不解析请求。
func replyOption(reply []byte, code byte) ([]byte, bool) {
	if len(reply) < bootpFixedLen+4 {
		return nil, false
	}
	opts := reply[bootpFixedLen+4:]
	for i := 0; i < len(opts); {
		c := opts[i]
		i++
		if c == optEnd {
			break
		}
		if c == optPad {
			continue
		}
		if i >= len(opts) {
			return nil, false
		}
		n := int(opts[i])
		i++
		if i+n > len(opts) {
			return nil, false
		}
		if c == code {
			return append([]byte(nil), opts[i:i+n]...), true
		}
		i += n
	}
	return nil, false
}

// directedBroadcastFromReply 从已构造好的 standalone reply 直接解析子网定向广播：
// yiaddr = reply[16:20]（4 字节大端，必须是合法单播 IPv4，排除 0.0.0.0 /
// 255.255.255.255 / 组播）；netmask = 选项区 optSubnetMask，复用 parseIPv4Mask
// 校验为高位连续 1 的合法掩码；结果为 ip | ^mask。任一步失败返回 (nil, false)，
// 由发送方安全退化到原受限广播路径。
//
// 纯函数：不读 lease 表、不调用 acquireStandaloneLease，零状态副作用；
// serveDHCP 无需改 buildStandaloneReply 签名。
//
// 背景：Windows 对受限广播 255.255.255.255 按路由表选出站网卡，默认路由指向
// WLAN 时应答从错误网卡发出，VMnet1 上的 PXE 客户端收不到（现场 PXE-E51）。
// 定向广播目标 IP 落在租约子网内，OS 据此匹配直连网卡，从正确接口发出。
func directedBroadcastFromReply(reply []byte) (net.IP, bool) {
	if len(reply) < 20 {
		return nil, false
	}
	ipV4 := net.IPv4(reply[16], reply[17], reply[18], reply[19])
	if ipV4.Equal(net.IPv4bcast) || !isUnicastV4(ipV4.String()) {
		return nil, false
	}
	maskBytes, ok := replyOption(reply, optSubnetMask)
	if !ok || len(maskBytes) != net.IPv4len {
		return nil, false
	}
	maskStr := net.IPv4(maskBytes[0], maskBytes[1], maskBytes[2], maskBytes[3]).String()
	maskV4, ok := parseIPv4Mask(maskStr)
	if !ok || len(maskV4) != net.IPv4len {
		return nil, false
	}
	bc := binary.BigEndian.Uint32(ipV4.To4()) | ^binary.BigEndian.Uint32(maskV4)
	out := make(net.IP, net.IPv4len)
	binary.BigEndian.PutUint32(out, bc)
	return out, true
}

// sendStandaloneBroadcast 按「定向广播 → 单播 yiaddr → 受限广播 → 原 addr」顺序
// 发送 standalone 广播应答：优先定向广播（修 Windows 选错网卡）；定向解析失败或
// WriteTo 失败时依次降级，仅四级全失败才计 DiagDHCPWriteFail（保留既有诊断语义）。
// yiaddr 取自 reply 固定头 [16:20]（buildStandaloneReply 已写入保留 IP）。
func (s *Service) sendStandaloneBroadcast(pc net.PacketConn, reply []byte, addr net.Addr) {
	targets := make([]net.Addr, 0, 4)
	if directed, ok := directedBroadcastFromReply(reply); ok {
		targets = append(targets, &net.UDPAddr{IP: directed, Port: 68})
	}
	if len(reply) >= 20 {
		yiaddr := net.IPv4(reply[16], reply[17], reply[18], reply[19])
		targets = append(targets, &net.UDPAddr{IP: yiaddr, Port: 68})
	}
	// 兜底：原受限广播，最后再回投原 addr（保持既有行为）。
	targets = append(targets, &net.UDPAddr{IP: net.IPv4bcast, Port: 68})
	if addr != nil {
		targets = append(targets, addr)
	}
	for _, dst := range targets {
		if _, werr := pc.WriteTo(reply, dst); werr == nil {
			return // 任一成功即止
		}
	}
	s.diag.Inc(DiagDHCPWriteFail)
}

// enableBroadcast 尽力为 UDP socket 打开 SO_BROADCAST（真机广播 OFFER 必需）。
//
// 跨平台说明：syscall.SetsockoptInt 首参在 unix 是 int、在 windows 是
// syscall.Handle，直接写 int(fd) 会在 windows/amd64 编译失败；本包要求单个
// 文件同时通过 linux / windows 的 vet（CGO_ENABLED=0 交叉编译）。这里取函数值
// 后用 reflect 按真实签名转换 fd，编译期不绑定首参类型，运行时两平台都调用到
// 正确的 syscall。等价效果：
//
//	unix:    syscall.SetsockoptInt(int(fd), SOL_SOCKET, SO_BROADCAST, 1)
//	windows: syscall.SetsockoptInt(syscall.Handle(fd), SOL_SOCKET, SO_BROADCAST, 1)
//
// best-effort：注入的内存 PacketConn 不是 *net.UDPConn → 直接安全跳过；
// SyscallConn / Control / setsockopt 任一失败都不阻断 DHCP 主循环、绝不 panic。
func enableBroadcast(pc net.PacketConn) {
	// 兜底：绝不让 best-effort 的 socket 选项设置影响 serveDHCP。
	defer func() { _ = recover() }()
	udp, ok := pc.(*net.UDPConn)
	if !ok || udp == nil {
		return
	}
	rc, err := udp.SyscallConn()
	if err != nil || rc == nil {
		return
	}
	_ = rc.Control(func(fd uintptr) {
		defer func() { _ = recover() }()
		fn := reflect.ValueOf(syscall.SetsockoptInt)
		if !fn.IsValid() || fn.Kind() != reflect.Func || fn.Type().NumIn() != 4 {
			return
		}
		_ = fn.Call([]reflect.Value{
			reflect.ValueOf(fd).Convert(fn.Type().In(0)),
			reflect.ValueOf(int(syscall.SOL_SOCKET)),
			reflect.ValueOf(int(syscall.SO_BROADCAST)),
			reflect.ValueOf(1),
		})
	})
}
