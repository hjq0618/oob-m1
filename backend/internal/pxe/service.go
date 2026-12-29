package pxe

// service.go —— Service 结构、生命周期、双闸门状态机、并发编排、优雅关闭。
//
// DEC-M4-02 关键红线：
//   - NewService 构造期绝不创建任何 listener；进程启动恒「已停用」；
//   - 只有 Enable(cfg, confirm) 且 OOB_PXE_OPTIN=1 且 confirm=="1" 才启用；
//   - 三监听任一失败 → 全回滚（关已开的、wg.Wait、state 回已停用、T-71）；
//   - Shutdown(ctx) 幂等、有界、未启用态 no-op；
//   - 主 Web 的 config.Addr / HostAllowlist / Router 零改动（本包不 import web/config）。

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"oob-m1/internal/asset"
	"oob-m1/internal/ipmi"
	"oob-m1/internal/redfish"
)

const shutdownBound = 5 * time.Second

// listener 下标：0=DHCP(UDP) 1=TFTP(UDP) 2=HTTP(TCP)。
const (
	lnDHCP = 0
	lnTFTP = 1
	lnHTTP = 2
	lnNFS  = 3
)

// Service 是 M4 数据面 + 管理面编排的唯一入口；web 层只依赖 pxeOps 窄接口。
type Service struct {
	opMu sync.Mutex   // 序列化 Enable/Disable/Start/Stop/Shutdown（生命周期互斥）
	mu   sync.RWMutex // 保护 state / cfg / tasks / listeners / hmacKey / dispatcher / manifest

	state State
	cfg   PXEConfig
	// lastStartErr 是最近一次启用失败的可读原因（受 mu 保护），仅供可观测性展示：
	// 不参与状态机判定、不改变任何既有错误码。启用成功后清空。
	lastStartErr string
	listeners    [4]io.Closer
	wg           sync.WaitGroup // 三个协议 goroutine
	tftpWG       sync.WaitGroup // TFTP 会话 goroutine（与 wg 分离，避免 Wait/Add 并发误用）
	tftpMu       sync.Mutex     // 保护 stoppingTFTP + tftpWG.Add/Wait 的先后顺序
	stoppingTFTP bool           // 停用中：禁止再 Add 新会话（消除 Add 与 Wait 并发误用）
	taskSeq      uint64
	// tftpSessions 用 atomic 访问（对齐 int32，放在结构体前部避免 32 位平台问题）。
	tftpSessions int32
	tasks        map[string]*Task
	hmacKey      []byte
	manifest     *Manifest
	diag         *Diag
	dispatcher   BootPort
	cancel       context.CancelFunc

	// runtimeOptIn 是页面可切换的运行期总闸（默认 false，env 仍是权威总闸）。
	// 用 atomic.Bool 而非受 mu 保护的普通 bool：optInAllowed() 会被
	// statusInternal()（已持 mu.RLock）等路径调用，独立原子量避免嵌套锁死锁。
	runtimeOptIn atomic.Bool

	// 准入表为空时一律 fail-closed（谁问都不应答）：「通用引导」开关已下线，
	// 没有登记目标就不对外提供服务，避免停用/取消后准入归零变成全网开放。
	// 唯一例外是 standalone 的保留目标本身（它已按保留地址 + MAC 白名单卡口）。

	// targetsMu / targets 是「装机目标登记表」（MAC → 该机专用引导链）。
	// 独立锁：serveDHCP 只读它、PrepareInstall 只写它，避免与 cfg/state 的 mu
	// 形成锁序耦合。只存内存，见 boottarget.go 的口径说明。
	targetsMu sync.RWMutex
	targets   map[string]BootTarget

	// doneTargets 是「装机完成回执」用的 MAC → 资产/协议登记表（见 installdone.go）。
	// 由 doneTargetsMu 保护，懒初始化；只存内存。
	doneTargets map[string]installTarget

	// installFinishDelay 覆盖「回执 → 硬复位」的等待（仅单测用，0 表示用默认常量）。
	installFinishDelay time.Duration

	// isoImportMu 串行化 ISO 导入：同一进程内重复提交（连点/重发）排队进入，
	// 避免两次并发解析同一介质互相覆写 sha12 目录与清单条目（F-04 重复导入保护）。
	isoImportMu sync.Mutex

	// driverMu 串行化驱动库写操作（上传落地 / 整包软删 / 校验时间刷新），
	// 避免两次上传同名包互相覆盖或与删除交错。
	driverMu sync.Mutex

	// 依赖（只读）：assets/store 用于白名单投影；ipmi/redfish 仅供 Dispatcher。
	// 本包绝不 import internal/cred、绝不调用 Decrypt / CredentialOf。
	db      *sql.DB
	assets  *asset.Service
	ipmi    *ipmi.Service
	redfish *redfish.Service

	// 可测性注入缝（生产路径恒为 nil，走真实 stdlib listener）。
	packetConnFn   func(kind string) (net.PacketConn, error)
	httpListenerFn func(addr string) (net.Listener, error)
	nfsListenerFn  func(addr string) (net.Listener, error)
	// nfsAuxFn 是仅用于单测的注入缝：NFS 辅助通道（UDP NFS + portmap/111）
	// 会在测试进程里真的绑 111 与端口，必须能替换成 no-op。
	nfsAuxFn        func() error
	tftpTIDFn       func() (net.PacketConn, error)
	manifestForTest *Manifest
	// packetConnAddrFn 是仅用于离线自测的「地址探针」（生产恒 nil）：
	// 在真正 ListenPacket / 调用 packetConnFn 之前接收 (kind, addr)，
	// 让单测在不占用 67/69 真实端口的前提下断言绑定地址。
	// 不改变 packetConnFn 的原有语义（注入时仍恒不创建真实 socket）。
	packetConnAddrFn func(kind, addr string)
}

// NewService 构造 pxe 服务。构造期绝不创建 listener（fail-closed）。
// cfg 中的 HMACKey（env 覆盖值）会被移入 Service.hmacKey 并从 cfg 清空。
func NewService(db *sql.DB, assets *asset.Service, i *ipmi.Service, r *redfish.Service, cfg PXEConfig) *Service {
	s := &Service{
		state: StateDisabled,
		cfg:   cfg,
		tasks: make(map[string]*Task),
		diag:  NewDiag(),
		db:    db, assets: assets, ipmi: i, redfish: r,
	}
	s.dispatcher = NewBootDispatcher(i, r)
	_ = s.initHMACKey() // crypto/rand 32B 进程内存；失败时 hmacKey 为空，生成操作会拒绝
	// 数据面配置落盘：env 优先，盘值逐字段做环境适配（换机器/网段后不合法项回默认）。
	s.applyPersistedConfig()
	return s
}

// preflightLowPorts 显式验证 67/69 是否空闲（仅 standalone / proxy 的低位端口）。
// 探测方式与真实监听一致：绑 0.0.0.0:<port>，立刻关闭。失败信息里带端口与原始错误，
// 供页面「最近一次启动失败原因」直接展示（不插值任何用户输入）。
func preflightLowPorts(cfg PXEConfig) error {
	if cfg.DHCPMode != "standalone" && cfg.DHCPMode != "proxy" {
		return nil
	}
	for _, p := range []int{cfg.DHCPPort, cfg.TFTPPort} {
		if p > 1023 {
			continue
		}
		pc, err := net.ListenPacket("udp", net.JoinHostPort("0.0.0.0", strconv.Itoa(p)))
		if err != nil {
			return fmt.Errorf("UDP %d 已被占用或不可绑定（proxy/standalone 需要该端口空闲）: %w", p, err)
		}
		_ = pc.Close()
	}
	return nil
}

// ---- 状态读取 ----

func (s *Service) snapshotConfig() PXEConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

func (s *Service) statusInternal() ServiceStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return ServiceStatus{
		State:           string(s.state),
		DHCPMode:        s.cfg.DHCPMode,
		OptIn:           s.optInAllowed(),
		ListenerSummary: s.listenerSummaryLocked(),
	}
}

// listenerSummaryLocked 从「实际已打开的监听集合」派生摘要，而不是按配置期望值
// 拼装：off 模式不创建 DHCP 监听时，摘要不得再出现 67/dhcp（B1）。调用方持 mu。
func (s *Service) listenerSummaryLocked() string {
	if s.state != StateRunning {
		return "未监听"
	}
	var parts []string
	if s.listeners[lnDHCP] != nil {
		parts = append(parts, s.cfg.Bind+":"+strconv.Itoa(s.cfg.DHCPPort)+"(dhcp)")
	}
	if s.listeners[lnTFTP] != nil {
		parts = append(parts, s.cfg.Bind+":"+strconv.Itoa(s.cfg.TFTPPort)+"(tftp)")
	}
	if s.listeners[lnHTTP] != nil {
		parts = append(parts, s.cfg.Bind+":"+strconv.Itoa(s.cfg.HTTPPort)+"(http)")
	}
	if s.listeners[lnNFS] != nil {
		parts = append(parts, s.cfg.Bind+":"+strconv.Itoa(s.cfg.NFSPort)+"(nfs)")
	}
	if len(parts) == 0 {
		return "未监听"
	}
	return strings.Join(parts, " ")
}

// LastStartError 返回最近一次启用失败的可读原因（中文，含端口、原始错误与
// 67/69 排障提示）；启用成功后为空串。web 层只读展示（E-53 状态卡）。
//
// 该字段纯粹是可观测性旁路：不新增状态枚举、不改变状态机、不改变任何既有
// 错误码；失败时 Enable/Start 仍归一返回 T-71 / T-85，行为与改造前一致。
func (s *Service) LastStartError() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.lastStartErr
}

func (s *Service) setLastStartErr(msg string) {
	s.mu.Lock()
	s.lastStartErr = msg
	s.mu.Unlock()
}

// startFailureText 生成失败态可读文案：具体端口 + 原始错误 + 67/69 排障提示。
// 只拼接协议/端口/绑定地址与 error 文本，绝不含凭据、用户输入原文或 BMC 原文。
//
// 现场事实口径（与 web / frontend 一致）：
//   - Windows 无 1024 以下特权端口限制，绑定 UDP 67/69 不需要管理员权限；
//   - VMnetDHCP 服务 Running 不等于占用 UDP 67；VMnet1 本地 DHCP 关闭后该网段
//     没有外部 DHCP 兜底，地址必须由本工具自行分配；
//   - 若重新开启 VMnet1 的 VMware DHCP 会占用 UDP 67 并与本工具冲突（T-71），
//     二者只能择一；被拦截时检查 Windows 防火墙 UDP 67/68/69 入站规则。
func startFailureText(proto string, port int, addr string, cause error) string {
	return fmt.Sprintf(
		"PXE 启用失败：%s 监听端口 %d（绑定地址 %s）未能启动，原始错误：%v；"+
			"排障：Windows 无 1024 以下特权端口限制，绑定 UDP 67/69 不需要管理员权限；"+
			"请保持 VMnet1 本地 DHCP 关闭（VMnetDHCP 服务 Running 不等于占用 UDP 67，"+
			"VMnet1 无外部 DHCP 兜底、地址须由本工具自行分配）；"+
			"若重新开启 VMnet1 的 VMware DHCP 会占用 UDP 67 与本工具冲突导致 T-71，二者只能择一；"+
			"如被拦截请检查 Windows 防火墙 UDP 67/68/69 入站规则",
		proto, port, addr, cause)
}

// requireEnabled 是生成/联动类操作的前置 opt-in 校验（未启用 → T-70）。
func (s *Service) requireEnabled() error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.state != StateRunning {
		return NewErr(CodeDisabled)
	}
	return nil
}

// optInAllowed 是「能否启用」的唯一判据：env 总闸（进程级权威）或页面
// 运行期总闸任一为真即可。默认 runtimeOptIn=false 时行为与改造前完全一致。
func (s *Service) optInAllowed() bool {
	return OptInFromEnv() || s.runtimeOptIn.Load()
}

// OptInEnabled 回显总闸当前是否放行（供控制台展示「启用总闸」开关状态）。
func (s *Service) OptInEnabled() bool { return s.optInAllowed() }

// SetOptIn 是页面可切换的运行期总闸（双闸门语义不变）：
//   - confirm != ConfirmEnable：返回当前状态 + T-70，绝不改动任何状态；
//   - on=true：仅置运行期放行位，绝不自动起监听（仍须 Enable(cfg,"1") 二次确认）；
//   - on=false：立即 stopListeners（幂等），总闸关闭必须停监听；
//   - 不在持 mu 时调用 stopListeners / statusInternal（避免嵌套锁死锁）。
func (s *Service) SetOptIn(on bool, confirm string) (ServiceStatus, error) {
	if confirm != ConfirmEnable {
		return s.statusInternal(), NewErr(CodeDisabled)
	}
	s.runtimeOptIn.Store(on)
	if !on {
		_ = s.stopListeners(context.Background())
	}
	return s.statusInternal(), nil
}

// ---- 监听工厂（含注入缝）----

// packetConnAddr 计算 UDP 监听绑定地址（纯函数，便于离线自测）。
//
// 现场「完全 DHCP」修复：PXE 网卡 ROM 只向 255.255.255.255 广播 DHCP Discover，
// 绑定到具体单播 IP（如 192.168.17.1）收不到二层广播。因此需要真实 DHCP 交互的
// 模式（standalone / proxy）在使用低位端口（≤1023，典型为 67）时，DHCP 的
// PacketConn 必须绑 0.0.0.0:<port>，由内核把广播包投递到该 socket；应答仍按
// 各自口径构造（standalone 单目标租约 / proxy 不分配地址），不受绑定地址影响。
//
// TFTP 是客户端已知 next-server 后的单播 RRQ，保持绑 cfg.Bind（可避免与本机
// 其它 TFTP 服务争抢通配地址）；off 模式与高位端口一律维持改造前行为。
func packetConnAddr(kind string, cfg PXEConfig) string {
	bind := cfg.Bind
	port := cfg.DHCPPort
	switch kind {
	case "tftp":
		port = cfg.TFTPPort
	case "dhcp":
		if (cfg.DHCPMode == "standalone" || cfg.DHCPMode == "proxy") && port <= 1023 {
			bind = "0.0.0.0"
		}
	}
	return net.JoinHostPort(bind, strconv.Itoa(port))
}

func (s *Service) openPacketConn(kind string) (net.PacketConn, error) {
	s.mu.RLock()
	fn := s.packetConnFn
	probe := s.packetConnAddrFn
	cfg := s.cfg
	s.mu.RUnlock()

	addr := packetConnAddr(kind, cfg)
	if probe != nil {
		probe(kind, addr)
	}
	if fn != nil {
		return fn(kind)
	}
	pc, err := net.ListenPacket("udp", addr)
	if err != nil {
		// 67/69 绑定失败常见于 VMnet1 的 VMware DHCP 占用端口，或 Windows
		// 防火墙拦截入站 UDP（Windows 无特权端口限制，不需要提权）：
		// 带上协议 / 端口 / 绑定地址与原始 err，保证失败可诊断。
		return nil, fmt.Errorf("pxe: %s UDP 监听端口 %d（绑定地址 %s）失败: %w",
			kind, portOf(kind, cfg), addr, err)
	}
	return pc, nil
}

// portOf 返回 kind 对应的端口（与 packetConnAddr 口径一致）。
func portOf(kind string, cfg PXEConfig) int {
	if kind == "tftp" {
		return cfg.TFTPPort
	}
	return cfg.DHCPPort
}

func (s *Service) openHTTPListener() (net.Listener, error) {
	s.mu.RLock()
	fn := s.httpListenerFn
	cfg := s.cfg
	s.mu.RUnlock()
	addr := net.JoinHostPort(cfg.Bind, strconv.Itoa(cfg.HTTPPort))
	if fn != nil {
		return fn(addr)
	}
	return net.Listen("tcp", addr)
}

// openNFSListener 创建 NFS 通道的 TCP listener；单测可注入假 listener。
func (s *Service) openNFSListener() (net.Listener, error) {
	s.mu.RLock()
	fn := s.nfsListenerFn
	cfg := s.cfg
	s.mu.RUnlock()
	addr := net.JoinHostPort(cfg.Bind, strconv.Itoa(cfg.NFSPort))
	if fn != nil {
		return fn(addr)
	}
	return net.Listen("tcp", addr)
}

// openNFSAux 绑定 NFS 辅助通道（UDP NFS + portmap）；单测可注入替换。
func (s *Service) openNFSAux(srv *NFSv3Server) error {
	s.mu.RLock()
	fn := s.nfsAuxFn
	s.mu.RUnlock()
	if fn != nil {
		return fn()
	}
	return srv.OpenAux()
}

func (s *Service) newTFTPTID() (net.PacketConn, error) {
	s.mu.RLock()
	fn := s.tftpTIDFn
	bind := s.cfg.Bind
	s.mu.RUnlock()
	if fn != nil {
		return fn()
	}
	return net.ListenPacket("udp", net.JoinHostPort(bind, "0"))
}

// ---- 生命周期 ----

// Start 是底层启动原语；仍校验进程级 env 总闸（fail-closed 不逃逸）。
// 二次确认（confirm）由 Enable 负责；web 只调用 Enable，不直接调用 Start。
func (s *Service) Start() error {
	if !s.optInAllowed() {
		return NewErr(CodeDisabled)
	}
	return s.startListeners()
}

// Stop 关闭三监听（幂等）。web 只调用 Disable（含二次确认语义）。
func (s *Service) Stop() error { return s.stopListeners(context.Background()) }

// startListeners 依次创建 DHCP/TFTP/HTTP 三监听；任一失败全回滚 → T-71。
// 失败时把「具体端口 + 原始错误 + 67/69 排障提示」写入 lastStartErr，让停用态
// 的失败原因可观测；状态机与既有错误码完全不变。成功启用时清空 lastStartErr。
func (s *Service) startListeners() error {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	s.mu.RLock()
	st := s.state
	cfg := s.cfg
	s.mu.RUnlock()
	if st == StateRunning {
		return nil // 重复 Enable 幂等：不双启动
	}
	if st == StateEnabling || st == StateDisabling {
		s.setLastStartErr(startFailureText("DHCP/TFTP/HTTP", cfg.DHCPPort,
			"服务处于启用/停用过渡态", fmt.Errorf("状态 %v 不允许重复启动", st)))
		return NewErr(CodeStartFail)
	}
	if err := s.initHMACKey(); err != nil {
		s.setLastStartErr(startFailureText("HMAC 密钥初始化", cfg.DHCPPort,
			"进程内密钥不可用", err))
		return err
	}
	s.mu.Lock()
	s.state = StateEnabling
	s.mu.Unlock()

	if err := cfg.Validate(); err != nil {
		s.mu.Lock()
		s.state = StateDisabled
		s.lastStartErr = startFailureText("配置校验(T-85)", cfg.DHCPPort,
			packetConnAddr("dhcp", cfg), err)
		s.mu.Unlock()
		return err // T-85（配置非法）
	}

	dhcpAddr := packetConnAddr("dhcp", cfg)
	tftpAddr := packetConnAddr("tftp", cfg)
	httpAddr := net.JoinHostPort(cfg.Bind, strconv.Itoa(cfg.HTTPPort))

	// B1：off 模式不提供 DHCP 服务，不绑定 UDP/67；TFTP/HTTP/NFS 全部保留。
	// 该判定只影响「是否创建 DHCP 监听」，不放宽任何准入/应答语义。
	dhcpEnabled := cfg.DHCPMode != "off"

	var opened [4]io.Closer
	rollback := func() {
		for _, c := range opened {
			if c != nil {
				_ = c.Close()
			}
		}
		s.diag.Inc(DiagListenerRollback)
		s.mu.Lock()
		s.state = StateDisabled
		s.listeners = [4]io.Closer{}
		s.mu.Unlock()
	}

	var dhcpPC net.PacketConn
	if dhcpEnabled {
		var err error
		dhcpPC, err = s.openPacketConn("dhcp")
		if err != nil {
			rollback()
			s.setLastStartErr(startFailureText("DHCP(UDP)", cfg.DHCPPort, dhcpAddr, err))
			return NewErr(CodeStartFail)
		}
		opened[lnDHCP] = dhcpPC
	}
	tftpPC, err := s.openPacketConn("tftp")
	if err != nil {
		rollback()
		s.setLastStartErr(startFailureText("TFTP(UDP)", cfg.TFTPPort, tftpAddr, err))
		return NewErr(CodeStartFail)
	}
	opened[lnTFTP] = tftpPC
	httpLN, err := s.openHTTPListener()
	if err != nil {
		rollback()
		s.setLastStartErr(startFailureText("HTTP(TCP)", cfg.HTTPPort, httpAddr, err))
		return NewErr(CodeStartFail)
	}
	opened[lnHTTP] = httpLN

	// ④ 只读 NFSv3 仓库（casper netboot=nfs）：导出 <AssetDir>/repo，
	// 目标机按 /<sha12> 挂载 casper/filesystem.squashfs，不再下载整盘 ISO。
	// 用高位端口（默认 20549）避免与系统 NFS(2049)/rpcbind(111) 冲突；客户端
	// 通过 nfsroot 的 port=/mountport= 直连，不需要 rpcbind。失败即整体回滚，
	// 避免出现「菜单指向 NFS 但服务没起来」的半启用态。
	nfsAddr := net.JoinHostPort(cfg.Bind, strconv.Itoa(cfg.NFSPort))
	repoRoot := RepoBaseDir(cfg.AssetDir)
	if err := os.MkdirAll(repoRoot, 0o755); err != nil {
		rollback()
		s.setLastStartErr(startFailureText("NFS 仓库目录", cfg.NFSPort, repoRoot, err))
		return NewErr(CodeStartFail)
	}
	nfsSrv, nfsErr := NewNFSv3Server(repoRoot, nfsAddr)
	if nfsErr != nil {
		rollback()
		s.setLastStartErr(startFailureText("NFS(TCP)", cfg.NFSPort, nfsAddr, nfsErr))
		return NewErr(CodeStartFail)
	}
	nfsLN, nfsErr := s.openNFSListener()
	if nfsErr != nil {
		rollback()
		s.setLastStartErr(startFailureText("NFS(TCP)", cfg.NFSPort, nfsAddr, nfsErr))
		return NewErr(CodeStartFail)
	}
	if err := nfsSrv.ServeListener(nfsLN); err != nil {
		_ = nfsLN.Close()
		rollback()
		s.setLastStartErr(startFailureText("NFS(TCP)", cfg.NFSPort, nfsAddr, err))
		return NewErr(CodeStartFail)
	}
	opened[lnNFS] = nfsSrv // Close 会关闭内部 listener

	// ⑤ NFS 辅助通道：UDP <NFSPort>（内核 NFS 客户端可能走 UDP）与 TCP+UDP 111
	// （portmap）。2026-11-21 实机抓包确认：Ubuntu casper 的 klibc nfsmount 即使
	// 收到 port= 也会先向 111 发 GETPORT，缺 111 时 mount 立刻 "Connection refused"。
	nfsSrv.PortmapPort = cfg.NFSPort
	if err := s.openNFSAux(nfsSrv); err != nil {
		rollback()
		s.setLastStartErr(startFailureText("NFS(UDP)/portmap", 111, net.JoinHostPort(cfg.Bind, "111"), err))
		return NewErr(CodeStartFail)
	}

	ctx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	s.listeners = opened
	s.cancel = cancel
	s.state = StateRunning
	s.lastStartErr = "" // 成功启用：清空上一次失败态
	s.mu.Unlock()

	// 新一次启用：重新放行 TFTP 会话 Add（与 waitAll 的停用标志互斥）。
	s.tftpMu.Lock()
	s.stoppingTFTP = false
	s.tftpMu.Unlock()

	// 后台协议 goroutine：TFTP/HTTP/NFS 主通道/NFS 辅助通道恒启；DHCP 仅在
	// dhcpEnabled（非 off）时启动，off 模式不存在 DHCP 读循环。
	s.wg.Add(4)
	if dhcpPC != nil {
		s.wg.Add(1)
		go func() { defer s.wg.Done(); _ = s.serveDHCP(ctx, dhcpPC) }()
	}
	go func() { defer s.wg.Done(); _ = s.serveTFTP(ctx, tftpPC) }()
	go func() { defer s.wg.Done(); _ = s.serveHTTP(ctx, httpLN) }()
	go func() { defer s.wg.Done(); _ = nfsSrv.Serve() }()
	go func() { defer s.wg.Done(); _ = nfsSrv.ServeAux() }()
	// ctx.Done → 关闭全部 listener，保证 UDP ReadFrom / TCP Accept 及时退出。
	go func() {
		<-ctx.Done()
		for _, c := range opened {
			if c != nil {
				_ = c.Close()
			}
		}
	}()
	return nil
}

// stopListeners 关闭三监听 + cancel + 有界 wg.Wait；未启用态 no-op（幂等）。
func (s *Service) stopListeners(ctx context.Context) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.mu.RLock()
	running := s.state == StateRunning
	s.mu.RUnlock()
	if !running {
		s.mu.Lock()
		s.state = StateDisabled
		s.listeners = [4]io.Closer{}
		s.cancel = nil
		s.mu.Unlock()
		return nil
	}
	s.mu.Lock()
	s.state = StateDisabling
	cancel := s.cancel
	ls := s.listeners
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	for _, c := range ls {
		if c != nil {
			_ = c.Close()
		}
	}
	bound := shutdownBound
	if dl, ok := ctx.Deadline(); ok {
		if d := time.Until(dl); d > 0 && d < bound {
			bound = d
		}
	}
	s.waitAll(ctx, bound)
	s.mu.Lock()
	s.state = StateDisabled
	s.listeners = [4]io.Closer{}
	s.cancel = nil
	s.mu.Unlock()
	return nil
}

// waitAll 有界等待协议 goroutine + TFTP 会话；ctx 取消或超时即返回（不无限阻塞）。
// 先在 tftpMu 下置 stoppingTFTP，确保此后 serveTFTP 不再 tftpWG.Add，
// 消除「Wait 与 Add 并发」误用；已在途会话的 Add 都发生在本标志置位之前。
func (s *Service) waitAll(ctx context.Context, bound time.Duration) bool {
	s.tftpMu.Lock()
	s.stoppingTFTP = true
	s.tftpMu.Unlock()
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		s.tftpWG.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-ctx.Done():
		return false
	case <-time.After(bound):
		return false
	}
}

// Shutdown 幂等、有界、未启用态 no-op；退出时逐字节清零 HMAC 密钥（DEC-M4-05）。
func (s *Service) Shutdown(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	err := s.stopListeners(ctx)
	// 关闭工具 = 收工：③ 装机计划与 ④ 启动目标机一起清空（各台方案选择归零），否则下次
	// 打开工具还挂着上一轮的「待装」，现场会以为机器仍在排队。只清 plan_id，② 准入条目、
	// 资产、模板与产物都不动。幂等，且不依赖服务是否启停过。
	s.ClearAllPlans()
	s.wipeHMACKey()
	return err
}

// ---- pxeOps 生命周期方法 ----

// Enable 是 E-51 唯一对外启用入口：双闸门（env 总闸 + confirm 二次确认）。
// 首次 POST（confirm!="1"）不执行，返回当前状态供 web 渲染 #dialog-slot 确认片段。
func (s *Service) Enable(cfg PXEConfig, confirm string) (ServiceStatus, error) {
	start := time.Now()
	if confirm != ConfirmEnable {
		return s.statusInternal(), nil // 未完成二次确认：保持停用，零监听
	}
	if !s.optInAllowed() {
		s.diagLog("enable", "fail", CodeDisabled, start)
		return ServiceStatus{}, NewErr(CodeDisabled) // T-70
	}
	s.applyEnableConfig(cfg)
	// 保留地址只在内存里：进程重启后准入表还在（持久化），但保留地址会丢。standalone
	// 下若准入表恰好只有一台，启用时就把该目标采纳为保留地址，避免一重启就「表里有它、
	// 诊断却报未登记唯一保留目标」。
	s.mu.RLock()
	mode := s.cfg.DHCPMode
	s.mu.RUnlock()
	if mode == "standalone" {
		s.adoptSoleBootTargetAsReserved()
	}
	// D3：低位端口（67/69）启用前显式预检。bind 失败若拖到 startListeners 才会以
	// T-71 泛化报出，现场很难分辨「被既有 DHCP 占用」还是「防火墙/网卡错」；
	// 这里先探一次 0.0.0.0:<port>，把「端口已被占用」这件事说清楚（服务未运行时才探，
	// 否则会与自己的监听互斥；单测注入的假监听不探）。
	s.mu.RLock()
	running := s.state == StateRunning
	s.mu.RUnlock()
	if !running && s.packetConnFn == nil {
		if err := preflightLowPorts(cfg); err != nil {
			s.setLastStartErr(startFailureText("DHCP/TFTP 低位端口预检", cfg.DHCPPort, "端口占用预检失败", err))
			s.diagLog("enable", "fail", CodeStartFail, start)
			return ServiceStatus{}, NewErr(CodeStartFail)
		}
	}
	if err := s.startListeners(); err != nil {
		s.diagLog("enable", "fail", AsCode(err), start)
		return ServiceStatus{}, err
	}
	// E1：启用成功后、对外放行前先清过期租约；只清过期条目，不动任务登记、
	// 不动 reserved 条目（保护口径与 acquire 一致，PurgeExpired 只删 byMAC 过期项）。
	s.PurgeExpired(time.Now())
	// 启动自检：缺 GPL → T-77 告警但不阻断启用（A-PXE-07）；
	// 自研资源缺失/摘要不符在「分发前」由 resolveArtifact fail-closed 拦截。
	s.startupSelfCheck()
	s.lifecycleLog("service_enable", true)
	s.diagLog("enable", "ok", "ok", start)
	return s.statusInternal(), nil
}

// Disable 是 E-52 停用入口（二次确认）；已停用态幂等。
//
// 语义（D6「停用=收工」）：先停监听，再释放全部准入（登记表 + 专用 chain + 租约），
// 并把仍在推进的任务落「已终止(服务停用)」终态。这样「停用 → 重新启用」不会
// 悄悄接着装上一次那台机器；要恢复装机必须重新下发。
//
// 与「关总闸」严格区分：SetOptIn(false) 只停监听、保留全部状态（急停语义），
// 页面会如实回显保留的准入与任务。
// 审计落库由 web 中间件按路由统一派生（update/pxe_service），pxe 层补一条诊断日志。
func (s *Service) Disable(confirm string) (ServiceStatus, error) {
	start := time.Now()
	if confirm != ConfirmEnable {
		return s.statusInternal(), nil
	}
	if err := s.stopListeners(context.Background()); err != nil {
		s.diagLog("disable", "fail", AsCode(err), start)
		return ServiceStatus{}, err
	}
	// 停用 = 停监听 + 终止在跑的任务。终止任务会删掉各台本次装机的产物、归还地址，
	// 但**不清准入**：准入只由②准入清单增删，停用服务不代它做主（否则一键停服
	// 就等于把整张准入表清空，现场会误以为"资产也没了"）。
	s.AbortActiveTasks()
	// 停用只停监听、只终止在跑的任务：③ 装机计划与 ④ 启动目标机一律保留（现场只是先关
	// 监听，回头还要接着装）。清空 ③④ 是「关闭工具」的收工语义，放在 Shutdown 里做。
	s.lifecycleLog("service_disable", false)
	s.diagLog("disable", "ok", "ok", start)
	return s.statusInternal(), nil
}

// Status 是 pxeOps E-53：只读进程内状态机，恒不启动监听。
func (s *Service) Status() (ServiceStatus, error) { return s.statusInternal(), nil }

// Config 是 pxeOps E-54 回显：返回 HMACKey 恒为 nil 的安全副本。
func (s *Service) Config() (PXEConfig, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.Scrubbed(), nil
}

// SaveConfig 是 pxeOps E-54：校验 → 进程内保存（默认不跨重启持久化）。
// 绝不触碰主 Web 配置；外部传入的 HMACKey 一律丢弃（密钥只由 rand/env 生成）。
//
// 资源目录切换是「换根」而不是普通标量：导入落盘、manifest、HTTP/TFTP 与
// GPL seed 必须同时切到新根。历史上只替换 cfg.AssetDir，manifest 缓存仍带旧
// dir，导致 manifest.json 写回旧目录、新目录缺 boot/menu → T-81/T-77/404。
// 这里先把新根与清单预检好，再在锁内原子换 cfg+manifest，最后按新根幂等 seed。
func (s *Service) SaveConfig(cfg PXEConfig) error {
	cfg.HMACKey = nil
	cfg.OptIn = s.optInAllowed() // 总闸 = env 权威 || 页面运行期放行，不接受表单覆盖
	old := s.snapshotConfig()
	newDir := strings.TrimSpace(cfg.AssetDir)
	if newDir == "" {
		return NewErr(CodeConfig)
	}
	newAbs, err := filepath.Abs(newDir)
	if err != nil {
		return NewErr(CodeConfig)
	}
	oldAbs, aerr := filepath.Abs(strings.TrimSpace(old.AssetDir))
	if aerr != nil {
		oldAbs = strings.TrimSpace(old.AssetDir)
	}
	dirChanged := !strings.EqualFold(filepath.Clean(oldAbs), filepath.Clean(newAbs))
	var newManifest *Manifest
	if dirChanged {
		// 换根后旧任务的 per-MAC chain/menu 仍在旧根，取消/回收会找不到产物；
		// 先拒绝，要求现场终止活跃任务后再切，避免半迁移状态。
		if s.hasActiveTasks() {
			return NewErr(CodeConfig)
		}
		m, merr := s.prepareAssetRoot(newAbs)
		if merr != nil {
			return merr
		}
		newManifest = m
		cfg.AssetDir = newAbs
	}
	if err := cfg.Validate(); err != nil {
		return err // T-85
	}
	s.mu.Lock()
	s.cfg = cfg
	if dirChanged {
		// 必须丢弃旧缓存：Manifest 内部持有 dir，继续用会把新导入写回旧目录。
		s.manifest = newManifest
	}
	running := s.state == StateRunning
	s.mu.Unlock()
	// 配置已通过校验并生效：立即落盘（env 显式字段仍优先，下次启动按盘值恢复）。
	// 写在重建监听之前：配置保存与监听启动是两件事，端口被占不该让保存结果丢失。
	s.savePersistedConfig()
	setConfigSourceNote("配置来源：页面保存（已写入 " + pxeConfigFileName + "）")
	if dirChanged {
		// 新根初始化时只写了最小清单；随包 iPXE/wimboot 必须同根就位，
		// 否则下一次备料直接 T-77。Reseed 幂等，已有合法文件只跳过不覆盖。
		_, _ = s.ReseedBundledGPLAssets()
	}
	// standalone 且准入表恰好一台、却没有保留地址时（典型：先在 proxy 登记、再保存成
	// standalone），立刻把该目标采纳为保留地址，而不是等第一个 DHCP 请求来才发现不应答。
	if cfg.DHCPMode == "standalone" {
		s.adoptSoleBootTargetAsReserved()
	}
	// 服务已在运行：端口/网段等配置变更必须立刻生效（QA P1-5）。
	// 旧行为只改内存配置、不重建监听，导致页面显示 67/69 而实际仍监听 6767/6969。
	// 这里按「先停后启」重建监听；启动失败时由 web 层透出 LastStartError，绝不静默。
	if !running {
		return nil
	}
	if err := s.stopListeners(context.Background()); err != nil {
		return err
	}
	if err := s.startListeners(); err != nil {
		return err
	}
	s.startupSelfCheck()
	return nil
}

// prepareAssetRoot 在换根前验证新目录可写、生成/加载新清单，并绑定当前 HMAC 密钥。
// 失败时不改动任何运行时状态（调用方尚未写 cfg / manifest）。
func (s *Service) prepareAssetRoot(dir string) (*Manifest, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, NewErr(CodeConfig)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, NewErr(CodeConfig)
	}
	if err := EnsureDefaultManifest(dir); err != nil {
		return nil, NewErr(CodeManifest)
	}
	m, err := LoadManifest(dir)
	if err != nil {
		return nil, NewErr(CodeManifest)
	}
	s.mu.RLock()
	key := s.hmacKey
	s.mu.RUnlock()
	m.SetHMACKey(key)
	return m, nil
}

// hasActiveTasks 报告是否还有非终态任务。调用方不得持 s.mu。
func (s *Service) hasActiveTasks() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, t := range s.tasks {
		if t != nil && !isTerminalStage(t.Stage) {
			return true
		}
	}
	return false
}

// Console 是 pxeOps E-50：控制台恒可打开（未 opt-in 也展示「已停用」态）。
func (s *Service) Console() (ConsoleView, error) {
	st := s.statusInternal()
	s.mu.RLock()
	cfg := s.cfg.Scrubbed()
	nTasks := len(s.tasks)
	s.mu.RUnlock()
	resources, _ := s.Resources()
	return ConsoleView{
		Service:              st,
		Config:               cfg,
		ResourceCount:        len(resources),
		TaskCount:            nTasks,
		OptInEnabled:         s.optInAllowed(),
		ExposedHint:          "启用后将向内网提供 PXE 引导服务，仅限可信内网，启用前请评估暴露面",
		ProgressBoundaryHint: "本工具仅展示服务端可观测的引导阶段，不承诺 OS 内部安装进度",
	}, nil
}

// Resources 是 pxeOps E-55：清单只读投影（缺 GPL 明确标注，不伪造就位）。
func (s *Service) Resources() ([]ResourceEntry, error) {
	m, err := s.ensureManifest()
	if err != nil {
		return nil, NewErr(CodeManifest)
	}
	return m.entries(), nil
}

// Verify 是 pxeOps E-56：全量存在性 + SHA256 + HMAC 校验。
func (s *Service) Verify() (VerifyResult, error) {
	m, err := s.ensureManifest()
	if err != nil {
		return VerifyResult{Code: CodeManifest}, NewErr(CodeManifest)
	}
	s.mu.RLock()
	key := s.hmacKey
	dir := s.cfg.AssetDir
	s.mu.RUnlock()
	m.SetHMACKey(key)
	res, verr := m.VerifyAll(dir)
	if verr != nil {
		return res, verr
	}
	if !res.OK {
		return res, NewErr(res.Code)
	}
	return res, nil
}

// ---- 内部辅助 ----

// applyEnableConfig：E-51 未携带新配置时沿用当前配置（E-54 已保存 / Default）。
func (s *Service) applyEnableConfig(cfg PXEConfig) {
	if cfg.Bind == "" && cfg.DHCPPort == 0 && cfg.TFTPPort == 0 &&
		cfg.HTTPPort == 0 && cfg.DHCPMode == "" {
		return
	}
	s.mu.Lock()
	s.cfg = cfg
	s.cfg.HMACKey = nil
	s.cfg.OptIn = s.optInAllowed()
	s.mu.Unlock()
}

func (s *Service) startupSelfCheck() {
	m, err := s.ensureManifest()
	if err != nil {
		s.diag.Inc(DiagDistIntegrity)
		return
	}
	s.mu.RLock()
	key := s.hmacKey
	dir := s.cfg.AssetDir
	s.mu.RUnlock()
	m.SetHMACKey(key)
	// 启动自检只需诊断计数；整盘 ISO 跳过 SHA256 全量读盘，避免 Enable 卡顿。
	// E-56 手动 Verify 仍走 VerifyAll（见上方 Service.Verify），全量语义不变。
	res, _ := m.VerifyStartup(dir)
	if res.MissingGPL {
		s.diag.Inc("E-PXE-GPL-MISSING") // T-77 告警，不阻断启用
	}
	if res.Code == CodeManifest {
		s.diag.Inc(DiagDistIntegrity)
	}
	// F-06：准入表是进程内存态，重启后为空；上一轮残留的 per-MAC chain 若不回收，
	// 会在清单/磁盘上成为孤儿条目。启动自检时按当前准入表窄口回收一次（口径同
	// SetBootTarget/ClearBootTargets 的孤儿回收，只动 MAC 形态 chain，不动通用脚本）。
	s.reclaimOrphanBootChains()
}

// ensureManifest 惰性加载清单（进程内缓存，不落库）；注入缝优先。
func (s *Service) ensureManifest() (*Manifest, error) {
	s.mu.RLock()
	m := s.manifestForTest
	if m == nil {
		m = s.manifest
	}
	s.mu.RUnlock()
	if m != nil {
		return m, nil
	}
	s.mu.RLock()
	dir := s.cfg.AssetDir
	key := s.hmacKey
	s.mu.RUnlock()
	loaded, err := LoadManifest(dir)
	if err != nil {
		return nil, err
	}
	loaded.SetHMACKey(key)
	s.mu.Lock()
	if s.manifest == nil {
		s.manifest = loaded
	}
	m = s.manifest
	s.mu.Unlock()
	return m, nil
}

// diagLog 只记 action / result / code / duration_ms，绝不记用户输入/路径/密钥/BMC 原文。
func (s *Service) diagLog(action, result, code string, start time.Time) {
	slog.Info("pxe op",
		"action", action, "result", result, "code", code,
		"duration_ms", time.Since(start).Milliseconds())
}

// lifecycleLog 记录一次服务启用/停用的结构化诊断日志（E2）：op / enabled / 模式 / 时间。
// enabled=true 为启用、false 为停用，两态在日志层可区分。操作者由 web 审计中间件按
// 会话派生（session / unauthenticated-local），pxe 层不持有会话信息，故此处不伪造
// actor；审计落库走既有中间件路径，不在本包直连 audit。
func (s *Service) lifecycleLog(op string, enabled bool) {
	s.mu.RLock()
	mode := s.cfg.DHCPMode
	s.mu.RUnlock()
	slog.Info("pxe service lifecycle",
		"op", op,
		"enabled", enabled,
		"mode", mode,
		"at", time.Now().UTC().Format(time.RFC3339))
}
