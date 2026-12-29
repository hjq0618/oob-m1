package pxe

// boottarget.go —— 装机目标登记表（MAC 准入 + 每台机专用引导脚本索引）。
//
// 为什么需要它：proxy 模式下 DHCP 应答原本「谁问都答」，网段里任何一台机器
// PXE 启动都会拿到引导器与菜单。菜单默认项虽已改为本地硬盘启动，但只要有人
// 选了安装项（或旧固件缓存了选中项），就是一次不可撤销的格式化。
//
// 设计口径（三条，缺一不可）：
//  1) 登记表只在内存：装机是即时动作，产物（boot/<mac>.ipxe、menu/<stem>.ipxe.cfg）
//     已落盘进 manifest，重启后重新走一次一键装机重新登记即可。不做 DB 迁移，
//     避免为一个准入判断扩大爆炸半径。
//  2) 只有「登记表非空」时才启用准入过滤。从未登记过目标的部署保持原行为，
//     老现场升级后不会因为不知道该填谁的 MAC 而整段 PXE 失效。
//  3) 登记后按 MAC 下发该机专用 chain（boot/<mac12>.ipxe），因此两台机器同时
//     备料不会再互相覆写菜单。

import (
	"encoding/hex"
	"errors"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// localBootChainName / localBootChainBody 是「装机已完成」的回落引导：
// 目标机取到本机专用 chain 后（= 本轮安装已经开始），后续 PXE 请求一律下发它，
// 直接 sanboot 本地硬盘，既不重擦盘也不让人卡在菜单里。
const (
	localBootChainName = "boot/local.ipxe"
	// UEFI 下 sanboot 无效（只驱动 BIOS INT13），直接 exit 交回固件启动顺序。
	// 注意：iPXE 里 iseq 比较失败会终止整段脚本（返回 E2BIG，现场报文
	// "Could not boot image: Result too large (ipxe.org/46022001)"），
	// 必须用 || goto 把 BIOS 分支接住，否则 BIOS 机器连 sanboot 都走不到。
	localBootChainBody = "#!ipxe\niseq ${platform} efi || goto local_bios\nexit\n:local_bios\nsanboot --drive 0x80 || exit\n"
	// onceLocalGrace 是「chain 已取走 → 改下发 local.ipxe」之间的宽限窗口。
	// 取 chain 只说明引导开始，不代表装机已进入不可逆阶段；iPXE 的网络重试、
	// 人为重启都可能在同一台机上几秒内再次 DHCP（现场真机就是 chain 取走后
	// 立即重试，直接掉到本地盘、BIOS 报 Operating System not found）。
	// 30 分钟：覆盖 iPXE 重试、现场慢慢看菜单、失败后立刻复测；装完后即使
	// 仍在窗口内，菜单默认项就是本地硬盘（30 秒超时），最坏只是多等半分钟，
	// 而反过来提前掉到 local.ipxe 在空盘上必报 Operating System not found。
	onceLocalGrace = 30 * time.Minute
)

// BootTarget 是一台目标机的准入与引导映射。
type BootTarget struct {
	MAC       string // 规范化：aa:bb:cc:dd:ee:ff（小写冒号分隔）
	IP        string
	Netmask   string
	Gateway   string
	Hostname  string
	OSType    string
	OSVersion string
	MenuName  string // menu/<stem>.ipxe.cfg
	ChainName string // boot/<mac12>.ipxe（本机专用 chain）
	// Once 表示这条登记只用于一次装机：目标机成功取到专用 chain 后即视为
	// 已消费（Consumed），此后 DHCP 对同一 MAC 下发 localBootChainName。
	// 一键装机恒置 true —— 装完重启还被 PXE 拉去重装是实测暴露过的产品缺陷。
	Once bool
	// Consumed 只在 Once 项上使用，由 chain 成功分发后置位（见 consumeBootTargetChain）。
	Consumed bool
	// ConsumedAt 是 Consumed 置位时刻，用于 onceLocalGrace 宽限判断：
	// iPXE 取到 chain 后若因网络抖动重新 DHCP（现场实测会出现
	// 「Network unreachable / socket is not connected」后重试），
	// 宽限期内必须继续下发专用 chain，否则会立刻掉到 local.ipxe：
	// BIOS 下 sanboot 空盘失败 → 固件直接报 Operating System not found，
	// 装机还没开始就被自己的「一次性」语义挡住。
	ConsumedAt time.Time
	// AssetID / Protocol 是这台目标机对应的带外资产（0/空 = 无 BMC）。
	// 只用于装完后的「下一次性启动 → 硬盘」收尾，不参与菜单/DHCP 应答渲染。
	AssetID  int64
	Protocol string
	// PlanID 记录这台机器在「③装机计划」里选的是哪条一键装机方案（install_templates.id）。
	// 0 表示还没选方案（只有准入、没备料）；落库时一并保存，重启后仍能对上方案。
	PlanID int64
	// FirmwareSeen 是目标机首次取菜单/引导件时自报的平台（bios/uefi，P3）。
	// 只做审计与告警，绝不参与下一次几何决策。
	FirmwareSeen string
}

// ColonMAC 把 12 位小写 hex MAC 转成冒号分隔的可展示形态（web 展示层用）；
// 解码失败原样返回。与 dhcp.go 的内部 colonMAC 同口径，不另造格式化规则。
func ColonMAC(hexMAC string) string { return colonMAC(hexMAC) }

// normalizeMAC 校验并规范化用户填写的 MAC。
// 空串返回 ("", "", nil)：调用方据此走「老行为」（不登记、不下发专用 chain）。
// 只接受 6 字节单播 MAC（拒绝 EUI-64 / 组播 / 全零），避免拼出无法匹配的键。
func normalizeMAC(raw string) (macColon string, macHex string, err error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", "", nil
	}
	hw, perr := net.ParseMAC(v)
	if perr != nil {
		// Go 的 ParseMAC 不接受 12 位紧凑写法（001122334455），现场抄 MAC 时很常见。
		if b, ok := decodeCompactMAC(v); ok {
			hw, perr = b, nil
		}
	}
	if perr != nil || len(hw) != 6 {
		return "", "", NewErr(CodeConfig)
	}
	if hw[0]&0x01 != 0 {
		return "", "", NewErr(CodeConfig) // 组播位：绝不接受
	}
	allZero := true
	for _, b := range hw {
		if b != 0 {
			allZero = false
			break
		}
	}
	if allZero {
		return "", "", NewErr(CodeConfig)
	}
	return strings.ToLower(hw.String()), hex.EncodeToString(hw), nil
}

// SetBootTarget 校验并登记一台装机目标（幂等：同 MAC 覆盖；同 IP 换 MAC 重登时
// 驱逐持有该 IP 的旧 MAC 记录，见函数体内让位逻辑）。
func (s *Service) SetBootTarget(t BootTarget) error {
	macColon, macHex, err := normalizeMAC(t.MAC)
	if err != nil {
		return err
	}
	if macColon == "" {
		return NewErr(CodeConfig)
	}
	if !validIPv4(strings.TrimSpace(t.IP)) {
		return NewErr(CodeConfig)
	}
	mask := strings.TrimSpace(t.Netmask)
	if mask == "" {
		mask = "255.255.255.0"
	}
	if _, ok := parseIPv4Mask(mask); !ok {
		return NewErr(CodeConfig)
	}
	gw := strings.TrimSpace(t.Gateway)
	if gw != "" && !validIPv4(gw) {
		return NewErr(CodeConfig)
	}
	host := strings.TrimSpace(t.Hostname)
	if host == "" {
		host = "oob-node"
	}
	if !ipxeSafe(host) {
		return NewErr(CodeConfig)
	}
	// OSType / OSVersion / MenuName 允许为空：② 准入清单只登记身份（MAC / 期望 IP /
	// 主机名 / 资产），方案与产物要到 ③ 才确定。非空时仍按 iPXE 安全字符集校验，
	// 防止把换行 / 分号等注入进菜单正文。
	if t.OSType != "" && !ipxeSafe(t.OSType) {
		return NewErr(CodeConfig)
	}
	if t.OSVersion != "" && !ipxeSafe(t.OSVersion) {
		return NewErr(CodeConfig)
	}
	menuName := strings.TrimSpace(t.MenuName)
	if menuName == "" {
		// 默认按 per-MAC 菜单命名：产物未就绪时 DHCP 以 no-bootfile 跳过（不应答）。
		menuName = "menu/" + macHex + ".ipxe.cfg"
	}
	if !ipxeSafe(menuName) {
		return NewErr(CodeConfig)
	}
	norm := BootTarget{
		MAC:       macColon,
		IP:        strings.TrimSpace(t.IP),
		Netmask:   mask,
		Gateway:   gw,
		Hostname:  host,
		OSType:    t.OSType,
		OSVersion: t.OSVersion,
		MenuName:  menuName,
		ChainName: "boot/" + macHex + ".ipxe",
		Once:      t.Once,
		AssetID:   t.AssetID,
		Protocol:  t.Protocol,
		PlanID:    t.PlanID,
		// 重新登记即重新开始一轮（幂等覆盖，含把已消费状态清掉）。
		Consumed: false,
	}
	s.targetsMu.Lock()
	if s.targets == nil {
		s.targets = make(map[string]BootTarget)
	}
	// 同一 IP 槽位重新登记（典型：同 IP 换 MAC 重登，F-03 关联残留）：上一轮持有
	// 该 IP 的旧 MAC 准入/引导记录必须让位，避免旧 MAC 重登后仍能通过准入、取到
	// 自己的旧 chain。不同 IP 的并行批次目标不受影响（一台目标机对应一个地址）。
	var evicted []string
	for k, old := range s.targets {
		if old.IP == norm.IP && k != macHex {
			delete(s.targets, k)
			evicted = append(evicted, k)
		}
	}
	s.targets[macHex] = norm
	s.targetsMu.Unlock()
	// 让位的旧 MAC 同步从库里删掉，否则重启后被驱逐的机器又"活"回来。
	for _, k := range evicted {
		s.forgetTarget(k)
	}
	// 本次登记写库（best-effort，不阻断应答路径）。
	s.persistTarget(norm)
	// 同 IP 换 MAC 重登被驱逐的旧 MAC：其专用 chain 已不在准入表内，窄口回收磁盘残留。
	s.reclaimOrphanBootChains()
	// 同步登记「装机完成回执」目标：装完后该 MAC 回打 /pxe/install/done 时，
	// 本服务据此决定是否下发一次性 Hdd 覆盖（见 installdone.go）。
	s.RegisterInstallTarget(macHex, t.AssetID, t.Protocol)
	return nil
}

// BootTargetFor 按 MAC hex（12 位小写，无分隔符）查登记项。
func (s *Service) BootTargetFor(macHex string) (BootTarget, bool) {
	key := normalizeMACKey(macHex)
	if key == "" {
		return BootTarget{}, false
	}
	s.targetsMu.RLock()
	defer s.targetsMu.RUnlock()
	t, ok := s.targets[key]
	return t, ok
}

// hasBootTargets 表示是否已经登记过任何目标 —— 只有为真时才启用准入过滤。
func (s *Service) hasBootTargets() bool {
	s.targetsMu.RLock()
	defer s.targetsMu.RUnlock()
	return len(s.targets) > 0
}

// installCompletedFor 报告该 MAC 最近一次任务是否已进入「引导阶段完成(移交 OS)」。
// 用途：一次性装机消费 chain 后，完成回执一到就立刻停止下发装机 chain，不必等满
// onceLocalGrace —— 否则装完重启会命中菜单默认项（备料时已被改成安装项）而二次擦盘。
// 取「最近创建的任务」而不是任意一条：同 MAC 可能已有新的重装任务，新任务没装完时
// 不能沿用旧任务的 Done（那会把刚启动的重装直接掐掉）。
func (s *Service) installCompletedFor(macHex string) bool {
	macHex = normalizeMACKey(macHex)
	if macHex == "" {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var latest *Task
	for _, t := range s.tasks {
		if t == nil || t.MAC != macHex {
			continue
		}
		if latest == nil || t.CreatedAt.After(latest.CreatedAt) ||
			(t.CreatedAt.Equal(latest.CreatedAt) && t.ID > latest.ID) {
			latest = t
		}
	}
	return latest != nil && latest.Stage == StageDone
}

// soleBootTarget 返回准入表里唯一的一条目标（正好一条时 ok=true）。// 供 standalone 在「从 proxy 切过来、没走 SetSingleTarget」时把该目标当作保留地址，
// 避免「准入表里有机器、却因为没有保留地址而对它完全不应答」。
func (s *Service) soleBootTarget() (BootTarget, bool) {
	s.targetsMu.RLock()
	defer s.targetsMu.RUnlock()
	if len(s.targets) != 1 {
		return BootTarget{}, false
	}
	for _, t := range s.targets {
		return t, true
	}
	return BootTarget{}, false
}

// ── 0.4 结算：终止任务（动产物 + 动地址、不动准入）────────────────────

// targetArtifactNames 返回「这一台」本次装机的全部产物清单名：专用 chain 一份，
// menu/answer 以 MAC 为文件名主干（多目标 per-MAC 命名）。
func targetArtifactNames(macHex string) []string {
	key := macKey(macHex)
	if key == "" {
		return nil
	}
	return []string{
		"boot/" + key + ".ipxe",
		"menu/" + key + ".ipxe.cfg",
	}
}

// RemoveTargetArtifacts 删除某一台的专用 chain 与 per-MAC menu / answer 产物，
// 并从资源清单里摘掉对应条目；不动准入表、不动地址租约、不回收其它机器的产物。
//
// 为什么按 MAC 前缀扫 answer：应答文件扩展名随模板而变（ks/preseed/autoinstall/
// xml/bat…），名单里还有同目录的 cloud-init 子目录，不可能枚举全；统一以
// 「MAC 主干 + 后缀」匹配，命中即视为这一台的产物。删除是 best-effort：
// 单个文件失败只记日志，整体不回滚（半删也比留着过期产物指向旧机器安全）。
func (s *Service) RemoveTargetArtifacts(macHex string) int {
	key := macKey(macHex)
	if key == "" {
		return 0
	}
	names := targetArtifactNames(key)
	// answer 目录下以 MAC 为主干的文件（含子目录形态 answer/<mac>/）。
	answerDir := filepath.Join(s.cfg.AssetDir, "answer")
	if ents, err := os.ReadDir(answerDir); err == nil {
		for _, e := range ents {
			n := e.Name()
			base := strings.TrimSuffix(n, filepath.Ext(n))
			if base == key || strings.HasPrefix(n, key+".") {
				names = append(names, "answer/"+n)
			}
		}
	}
	if m, err := s.ensureManifest(); err == nil && m != nil {
		// menu/answer 里可能还有 answer/<mac>/<file> 未列入上面两个清单名，
		// 这里按前缀统一扫一遍清单，避免删了文件却留下校验不过的条目。
		for _, it := range m.Items {
			if strings.HasPrefix(it.Name, "answer/"+key+"/") {
				names = append(names, it.Name)
			}
		}
	}
	removed := 0
	for _, name := range names {
		if _, ok := safeManifestName(name); !ok {
			continue
		}
		full := filepath.Join(s.cfg.AssetDir, filepath.FromSlash(name))
		if err := os.Remove(full); err != nil && !os.IsNotExist(err) {
			slog.Warn("pxe artifact remove failed", "name", name, "err", err)
			continue
		}
		if m, err := s.ensureManifest(); err == nil && m != nil {
			if rerr := m.Remove(name); rerr != nil && !errors.Is(rerr, errArtifactMissing) {
				slog.Warn("pxe manifest remove failed", "name", name, "err", rerr)
			}
		}
		removed++
	}
	return removed
}

// SettleTarget 是「终止这一台」的原子结算：删产物 + 归还地址，准入条目保留。
//
// 与 ReleaseTarget（撤准入 + 回收 chain + 还地址）的区别就是准入：终止不碰准入，
// 因为准入归②准入清单管；这里只收拾「这次装机」的痕迹。
func (s *Service) SettleTarget(macHex string) (artifacts int, leaseReleased bool) {
	key := macKey(macHex)
	if key == "" {
		return 0, false
	}
	artifacts = s.RemoveTargetArtifacts(key)
	s.clearLeaseForMAC(key)
	return artifacts, true
}

// hasTarget 报告某个 MAC 当前是否仍在准入登记表里（供结算回执如实回显）。
func (s *Service) hasTarget(macHex string) bool {
	key := macKey(macHex)
	if key == "" {
		return false
	}
	s.targetsMu.RLock()
	defer s.targetsMu.RUnlock()
	_, ok := s.targets[key]
	return ok
}

// ReleaseTarget 撤销「某一个 MAC」的准入，并连带回收它的专用 chain 与地址租约。
//
// 这是「取消并释放」与「停用服务收工」共用的唯一释放入口：只释放这一台，
// 绝不做整表清空（整表清空由 ClearAllTargets 负责）。返回值表示该 MAC 原本是否在册。
//
// 顺序很重要：先从准入表删除，再回收孤儿 chain —— 此时该 MAC 已不在册，
// 它的 boot/<mac>.ipxe 才会被判为孤儿；同批其它目标的 chain 不受影响。
func (s *Service) ReleaseTarget(macHex string) bool {
	key := macKey(macHex)
	if key == "" {
		return false
	}
	s.targetsMu.Lock()
	_, existed := s.targets[key]
	delete(s.targets, key)
	s.targetsMu.Unlock()
	s.reclaimOrphanBootChains()
	s.clearLeaseForMAC(key)
	s.forgetTarget(key)
	return existed
}

// ClearAllTargets 清空全部准入（停用服务「收工」路径）：登记表 + 全部专用 chain + 租约。
func (s *Service) ClearAllTargets() {
	s.ClearBootTargets()
	s.ClearSingleTarget()
}

// ClearBootTargets 清空登记表（停用装机服务 / 换批次时调用）。
func (s *Service) ClearBootTargets() {
	s.targetsMu.Lock()
	s.targets = nil
	s.targetsMu.Unlock()
	// 登记表清空后，所有历史专用 chain 都已不在准入表内：窄口回收磁盘残留。
	s.reclaimOrphanBootChains()
	s.forgetAllTargets()
}

// ClearBootTargetsExcept 清掉除 keepMAC 之外的准入登记，并在回收孤儿 chain 时
// 显式放过 keepMAC 的专用 chain。
//
// 为什么需要例外：standalone 换机时 PrepareInstall 是「先把 boot/<mac>.ipxe 落盘登记，
// 再清旧准入、再登记新准入」的顺序；此刻 keepMAC 尚未进入登记表，若沿用
// ClearBootTargets（登记表已空 → 所有 boot/<mac>.ipxe 都判为孤儿），就会把刚写好的
// 专用 chain 当成残留删掉，DHCP 随后下发一个 404 的 bootfile，目标机 iPXE 报
// "Not found" 再落回 "Operating System not found"（真实现场故障）。
func (s *Service) ClearBootTargetsExcept(keepMAC string) {
	keepMAC = macKey(keepMAC)
	var evicted []string
	s.targetsMu.Lock()
	for k := range s.targets {
		if keepMAC != "" && k == keepMAC {
			continue
		}
		delete(s.targets, k)
		evicted = append(evicted, k)
	}
	s.targetsMu.Unlock()
	for _, k := range evicted {
		s.forgetTarget(k)
	}
	if keepMAC == "" {
		s.reclaimOrphanBootChains()
		return
	}
	s.reclaimOrphanBootChains(keepMAC)
}

// reclaimOrphanBootChains 回收 boot/<mac12>.ipxe 中 MAC 已不在准入登记表的残留
// 专用 chain（N3 窄口回收）。安全边界：
//   - 文件名必须过 chainTargetMAC（boot/ 前缀 + 12 位小写 hex + .ipxe 后缀）；
//   - 清单名再过 safeManifestName，落盘路径必须位于 AssetDir 之内（二次越界校验）；
//   - boot/boot.ipxe、boot/local.ipxe、boot/undionly.kpxe、boot/ipxe.efi 等非 MAC
//     形态文件一律不动；
//   - 只删登记表中已不存在的 MAC；在册 / 已消费（仍在表内）的 chain 保留。
//
// 返回实际从清单移除的孤儿 chain 数量。磁盘删除为 best-effort：文件不存在视为已
// 回收，其它失败只留清单已移除的事实，不回滚。
func (s *Service) reclaimOrphanBootChains(keepMACs ...string) int {
	registered := map[string]bool{}
	s.targetsMu.RLock()
	for k := range s.targets {
		registered[k] = true
	}
	s.targetsMu.RUnlock()
	// 保留名单：刚落盘、尚未登记进准入表的专用 chain（换机提交的中间态）。
	for _, k := range keepMACs {
		if k != "" {
			registered[macKey(k)] = true
		}
	}

	m, err := s.ensureManifest()
	if err != nil {
		return 0
	}
	s.mu.RLock()
	dir := s.cfg.AssetDir
	s.mu.RUnlock()

	m.mu.Lock()
	var orphans []string
	kept := m.Items[:0]
	for _, it := range m.Items {
		macHex, ok := chainTargetMAC(it.Name)
		if !ok || registered[macHex] {
			kept = append(kept, it)
			continue
		}
		if _, cok := safeManifestName(it.Name); !cok {
			kept = append(kept, it)
			continue
		}
		orphans = append(orphans, it.Name)
	}
	m.Items = kept
	if len(orphans) > 0 {
		m.persistLocked()
	}
	m.mu.Unlock()

	for _, name := range orphans {
		full := filepath.Join(dir, filepath.FromSlash(name))
		if !isoPathWithinDir(dir, full) {
			continue
		}
		if rerr := os.Remove(full); rerr != nil && !os.IsNotExist(rerr) {
			s.diag.Inc(DiagISOReject)
		}
	}
	return len(orphans)
}

// ListBootTargets 返回当前登记项（控制台展示用，只读快照）。
func (s *Service) ListBootTargets() []BootTarget {
	s.targetsMu.RLock()
	defer s.targetsMu.RUnlock()
	out := make([]BootTarget, 0, len(s.targets))
	for _, t := range s.targets {
		out = append(out, t)
	}
	return out
}

// ConsumeBootTargetChain 在 boot/<mac12>.ipxe 被成功分发后调用：把该 MAC 的
// 一次性装机登记标记为已消费（幂等）。返回是否真的发生了状态切换。
// 只认「本机专用 chain」这个名字，boot/boot.ipxe、boot/local.ipxe 都不触发。
func (s *Service) ConsumeBootTargetChain(name string) bool {
	macHex, ok := chainTargetMAC(name)
	if !ok {
		return false
	}
	s.targetsMu.Lock()
	t, found := s.targets[macHex]
	if !found || !t.Once || t.Consumed {
		s.targetsMu.Unlock()
		return false
	}
	t.Consumed = true
	t.ConsumedAt = time.Now()
	s.targets[macHex] = t
	s.targetsMu.Unlock()
	// 消费状态必须落库：否则重启后这条 once 登记退回「未消费」，已装完的机器
	// 下一次 DHCP 又会拿到安装 chain（等于把刚装好的硬盘重装一遍）。
	s.persistTarget(t)
	return true
}

// chainTargetMAC 从清单名 boot/<12位小写hex>.ipxe 取出 MAC 键。
func chainTargetMAC(name string) (string, bool) {
	base, ok := strings.CutPrefix(name, "boot/")
	if !ok {
		return "", false
	}
	v, ok := strings.CutSuffix(base, ".ipxe")
	if !ok || len(v) != 12 || v != strings.ToLower(v) {
		return "", false
	}
	if _, err := hex.DecodeString(v); err != nil {
		return "", false
	}
	return v, true
}

// efiClientArch 判断 Option 93 架构是否为 UEFI（x64 0x07/0x09、x64 变体 0x10、ARM64 0x0A/0x0B）。
// 与 proxyBootfile 的 EFI 分支保持一致口径：那里返 snponly/ipxe-arm64 的架构，这里都算 EFI。
func efiClientArch(arch uint16) bool {
	switch arch {
	case 0x07, 0x09, 0x0A, 0x0B, 0x10:
		return true
	}
	return false
}

// normalizeMACKey 把 aa:bb:cc:dd:ee:ff / AA-BB-... / aabbccddeeff 统一成 12 位小写 hex。
func normalizeMACKey(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	if hw, err := net.ParseMAC(v); err == nil && len(hw) == 6 {
		return hex.EncodeToString(hw)
	}
	if b, ok := decodeCompactMAC(v); ok {
		return hex.EncodeToString(b)
	}
	return ""
}

// decodeCompactMAC 解码 12 位紧凑 hex（允许夹带 : - . 分隔符），其它写法返回 false。
func decodeCompactMAC(v string) (net.HardwareAddr, bool) {
	compact := strings.ToLower(strings.NewReplacer(":", "", "-", "", ".", "", " ", "").Replace(v))
	if len(compact) != 12 {
		return nil, false
	}
	for _, r := range compact {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return nil, false
		}
	}
	b, err := hex.DecodeString(compact)
	if err != nil || len(b) != 6 {
		return nil, false
	}
	return b, true
}

// chaddrHex 取请求方 chaddr 前 6 字节的 hex（DHCP 的 MAC 键）。
func chaddrHex(m *DHCPMessage) string {
	if m == nil {
		return ""
	}
	n := int(m.HLen)
	if n < 6 || n > len(m.CHAddr) {
		n = 6
	}
	return hex.EncodeToString(m.CHAddr[:n])
}

// assetDistributable 报告清单中该产物是否真实就位可分发（Present 且非占位哈希）。
// 用于「UEFI 首选 snponly.efi、现场未随包该文件时回退 ipxe.efi」这种降级判断：
// 绝不能把一个必然 404 的名字写进 DHCP 应答，否则固件直接放弃网络引导。
func (s *Service) assetDistributable(name string) bool {
	m, err := s.ensureManifest()
	if err != nil {
		return false
	}
	it, ok := m.Lookup(name)
	if !ok || !it.Present {
		return false
	}
	return strings.Trim(strings.ToLower(it.ExpectedSHA256), "0") != ""
}

// bootfileFor 统一决定「这次请求下发哪个引导文件」：
//   - 登记表非空：先按 MAC 准入，未登记的 MAC 直接不应答；
//   - 登记表为空：一律不应答（fail-closed）；唯一例外是 standalone 的保留目标
//     （它本身就是准入，见 acquireStandaloneLease 的白名单卡口）；
//   - iPXE 二次请求：登记过的 MAC 下发它自己的 boot/<mac>.ipxe；
//   - 首次请求：按 Option 93 架构选，未知架构不应答（绝不兜底错架构）。
//
// 返回 ("", false) 表示静默不应答。「通用引导」开关已下线：不存在「准入为空时的
// 全网开放分支」，boot/boot.ipxe 只作为手动 HTTP 引导/排障时的固定入口保留。
func (s *Service) bootfileFor(req *DHCPMessage, cfg PXEConfig, nextV4 net.IP) (string, bool) {
	if req == nil || nextV4 == nil {
		return "", false
	}
	if s.hasBootTargets() {
		macHex := chaddrHex(req)
		t, ok := s.BootTargetFor(macHex)
		if !ok {
			return "", false
		}
		// F-05：DHCP 已按 MAC/YIADDR 应答 → 推进对应任务到「DHCP 已响应」。
		// 找不到匹配任务时 ObserveByMAC 静默跳过；阶段推进幂等、只前进不后退。
		s.ObserveByMAC(macHex, string(StageDHCP))
		if req.IsIPXE() {
			// 一次性装机的 chain 已被取走过 → 这台机器本轮装完了，直接引回
			// 本地硬盘，绝不再下发安装菜单（否则重启即二次擦盘）。
			// 但「取走 chain」只是引导开始，宽限期内（onceLocalGrace）仍下发
			// 专用 chain：覆盖 iPXE 网络重试 / 误重启，避免装机尚未开始就
			// 掉到 local.ipxe（BIOS 空盘 sanboot 必失败，现场即 OS not found）。
			// 「装完」有真实信号，不能只靠 30 分钟这个猜出来的窗口：各应答族的完成回执
			// （kickstart %post / preseed late_command / AutoYaST post-scripts /
			// autoinstall late-commands / WinPE install.bat 探针）都会打
			// /pxe/install/done，服务端随即把任务推进到 StageDone，且都发生在目标机
			// 重启之前。回执一到就必须停止下发装机 chain —— 菜单默认项在备料时已被
			// flipMenuDefaultToInstall 改成安装项，若继续下发，重启后 3 秒倒计时结束
			// 就会自动擦盘重装（2026-12-04 实测连续三遍）。
			if t.Once && t.Consumed &&
				(s.installCompletedFor(macHex) || time.Since(t.ConsumedAt) >= onceLocalGrace) {
				// UEFI 不能走 sanboot：iPXE 的 EFI 版本没有 INT13 钩子，`exit` 之后
				// VMware/各家固件会停在 Boot Manager 菜单等人工回车（实测 15 分钟
				// 无超时，无人值守等于装完不起）。因此 UEFI 装完后这里干脆不应答
				// DHCP，让固件的 PXE 尝试自然失败并落到下一个启动项（本地硬盘），
				// 由固件自己的 NVRAM/默认路径引导已装系统。
				if efiClientArch(req.ClientArch()) {
					return "", false
				}
				return "http://" + nextV4.String() + ":" + strconv.Itoa(cfg.HTTPPort) + "/" + localBootChainName, true
			}
			return "http://" + nextV4.String() + ":" + strconv.Itoa(cfg.HTTPPort) + "/" + t.ChainName, true
		}
		// 登记 MAC 的首包：按 Option 93 架构给引导器（准入已通过，与通用引导开关无关）。
		bf := s.archLoader(req)
		if bf == "" {
			return "", false
		}
		return bf, true
	}
	// 准入表为空 → fail-closed：没有登记目标就不对外提供服务，避免「停用 / 重启 /
	// 取消之后准入归零 → 自动变成全网开放」这种隐式开关。
	// 唯一例外：standalone 的保留目标本身就是准入（acquireStandaloneLease 已按
	// reserved + 白名单 MAC 卡口，能走到这里说明这台就是被合法保留的那台）。
	if !s.hasReservedTarget() {
		return "", false
	}
	if req.IsIPXE() {
		return "http://" + nextV4.String() + ":" + strconv.Itoa(cfg.HTTPPort) + "/boot/boot.ipxe", true
	}
	bf := s.archLoader(req)
	if bf == "" {
		return "", false
	}
	return bf, true
}

// archLoader 按 Option 93 客户端架构选 TFTP 引导器；未知架构返回空串（绝不兜底
// 错架构）。snponly.efi 未就位时回退完整驱动版 ipxe.efi（现场老包/手工替换）。
func (s *Service) archLoader(req *DHCPMessage) string {
	bf := proxyBootfile(req.ClientArch())
	if bf == "" {
		return ""
	}
	if bf == "boot/snponly.efi" && !s.assetDistributable(bf) {
		bf = "boot/ipxe.efi"
	}
	return bf
}
