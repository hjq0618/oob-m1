package pxe

// admission.go —— 阶段 3 ② 准入清单的业务层（增 / 改 / 删 / 锁定 / 选方案）。
//
// 职责边界（评审定稿，两次纠偏后锁定）：
//   - 准入只由本文件这套接口增删；③ 备料、④ 启动、⑤ 终止都不改准入。
//   - 「锁定」不是独立状态字段，而是从任务推导：该 MAC 存在非终态任务即视为已下发、
//     不可改 / 不可删（要改先到 ⑤ 终止任务）。这样不会出现「状态字段与任务事实打架」。
//   - ② 删除 = 撤准入 + 清该台产物 + 归还地址 + 终止在跑任务；准入保留语义只属于
//     ⑤ 终止任务与「停用服务」。
//   - 容量上限 30 台（maxAdmissionTargets，与地址池默认 30 个一一对应）。

import (
	"strings"
)

// AdmissionInput 是 ② 准入清单的一台登记项（只身份，不含方案 / 产物 / 凭据）。
type AdmissionInput struct {
	MAC         string // 必填，接受 aa:bb:.. / aabbcc.. 两种写法
	IP          string // 期望 IP；留空则从地址池自动取一个
	Hostname    string // 留空按 oob-node
	AssetID     int64  // 0 = 无 BMC
	Protocol    string // ipmi / redfish；无 BMC 留空
	Netmask     string // 留空 /24
	Gateway     string // 留空由应答侧回退到 server 自身
	OSHint      string // 仅展示用（如 kylin），可为空
	VersionHint string
}

// UpsertAdmission 新增或更新一台准入（同 MAC 幂等覆盖）。
//
// 校验顺序：MAC → 锁 → 容量 → IP（空则分配）→ 落准入（SetBootTarget 统一校验）。
func (s *Service) UpsertAdmission(in AdmissionInput) (BootTarget, error) {
	macHex := normalizeMACKey(in.MAC)
	if macHex == "" {
		return BootTarget{}, NewErr(CodeConfig)
	}
	// 已下发（有在跑任务）的机器不许改：那会让「任务里记的 IP」与准入脱钩。
	if s.AdmissionLocked(macHex) {
		return BootTarget{}, NewErr(CodeAdmissionLocked)
	}
	// 地址：留空自动取池内第一个空闲地址。池不可用（监听地址空/非法）按 T-112
	// 提示「先去装机服务页配置」，池被占满才按 T-108 报「清单已满」。
	ip := strings.TrimSpace(in.IP)
	if ip == "" {
		if !s.PoolReady() {
			return BootTarget{}, NewErr(CodePoolUnset)
		}
		alloc, ok := s.AllocateTargetIP()
		if !ok {
			return BootTarget{}, NewErr(CodeAdmissionFull)
		}
		ip = alloc
	}
	// 容量：新增（而非覆盖已有 MAC）时才检查上限。池不可用时不能再按池容量判满，
	// 只按绝对上限判，避免把「没配置」报成「满」。
	if !s.hasTarget(macHex) {
		if s.PoolReady() {
			if used, total := s.PoolUsage(); used >= total || used >= maxAdmissionTargets {
				return BootTarget{}, NewErr(CodeAdmissionFull)
			}
		} else if used, _ := s.AdmissionCount(); used >= maxAdmissionTargets {
			return BootTarget{}, NewErr(CodeAdmissionFull)
		}
	}
	t := BootTarget{
		MAC:       in.MAC,
		IP:        ip,
		Netmask:   in.Netmask,
		Gateway:   in.Gateway,
		Hostname:  in.Hostname,
		OSType:    strings.TrimSpace(in.OSHint),
		OSVersion: strings.TrimSpace(in.VersionHint),
		AssetID:   in.AssetID,
		Protocol:  strings.TrimSpace(in.Protocol),
		Once:      true,
	}
	if err := s.SetBootTarget(t); err != nil {
		return BootTarget{}, err
	}
	out, _ := s.BootTargetFor(macHex)
	return out, nil
}

// ModifyAdmission 修改一台准入（MAC 不可改）。
func (s *Service) ModifyAdmission(in AdmissionInput) (BootTarget, error) {
	macHex := normalizeMACKey(in.MAC)
	if macHex == "" {
		return BootTarget{}, NewErr(CodeConfig)
	}
	cur, ok := s.BootTargetFor(macHex)
	if !ok {
		return BootTarget{}, NewErr(CodeAdmissionNotFound)
	}
	if s.AdmissionLocked(macHex) {
		return BootTarget{}, NewErr(CodeAdmissionLocked)
	}
	// 修改时 IP 留空 = 沿用原地址（不重新分配，避免手滑换地址）。
	if v := strings.TrimSpace(in.IP); v != "" {
		cur.IP = v
	}
	if cur.IP == "" {
		alloc, ok2 := s.AllocateTargetIP()
		if !ok2 {
			return BootTarget{}, NewErr(CodeAdmissionFull)
		}
		cur.IP = alloc
	}
	cur.Netmask = strings.TrimSpace(in.Netmask)
	cur.Gateway = strings.TrimSpace(in.Gateway)
	cur.Hostname = strings.TrimSpace(in.Hostname)
	cur.AssetID = in.AssetID
	cur.Protocol = strings.TrimSpace(in.Protocol)
	if v := strings.TrimSpace(in.OSHint); v != "" {
		cur.OSType = v
	}
	if v := strings.TrimSpace(in.VersionHint); v != "" {
		cur.OSVersion = v
	}
	if err := s.SetBootTarget(cur); err != nil {
		return BootTarget{}, err
	}
	out, _ := s.BootTargetFor(macHex)
	return out, nil
}

// DeleteAdmission 是 ② 的唯一「删除」：撤准入 + 清产物 + 还地址 + 终止在跑任务。
// 锁定（有在跑任务）时拒绝，提示先用 ⑤ 终止任务 —— 避免「删了准入但机器还在装」。
func (s *Service) DeleteAdmission(mac string) error {
	macHex := normalizeMACKey(mac)
	if macHex == "" {
		return NewErr(CodeConfig)
	}
	if !s.hasTarget(macHex) {
		return NewErr(CodeAdmissionNotFound)
	}
	if s.AdmissionLocked(macHex) {
		return NewErr(CodeAdmissionLocked)
	}
	// 先结算任务（标记终态 + 删产物 + 还地址），再撤准入登记本身。
	for _, id := range s.taskIDsForMAC(macHex) {
		_, _ = s.CancelTaskSettle(id)
	}
	s.SettleTarget(macHex)
	s.ReleaseTarget(macHex)
	return nil
}

// AssignPlan 把 ③ 选定的装机方案挂到该台准入上（只记方案 id，不备料、不碰 BMC）。
func (s *Service) AssignPlan(mac string, planID int64) (BootTarget, error) {
	macHex := normalizeMACKey(mac)
	if macHex == "" || planID <= 0 {
		return BootTarget{}, NewErr(CodeConfig)
	}
	cur, ok := s.BootTargetFor(macHex)
	if !ok {
		return BootTarget{}, NewErr(CodeAdmissionNotFound)
	}
	cur.PlanID = planID
	if err := s.SetBootTarget(cur); err != nil {
		return BootTarget{}, err
	}
	out, _ := s.BootTargetFor(macHex)
	return out, nil
}

// ClearPlan 撤销该台已挂的装机方案（只清 plan_id，不动准入、产物与任务）。
// ③ 的「移除选中 / 清空计划」用它：移出计划 ≠ 删除准入，后者在 ② 里做。
func (s *Service) ClearPlan(mac string) (BootTarget, error) {
	macHex := normalizeMACKey(mac)
	if macHex == "" {
		return BootTarget{}, NewErr(CodeConfig)
	}
	cur, ok := s.BootTargetFor(macHex)
	if !ok {
		return BootTarget{}, NewErr(CodeAdmissionNotFound)
	}
	cur.PlanID = 0
	if err := s.SetBootTarget(cur); err != nil {
		return BootTarget{}, err
	}
	out, _ := s.BootTargetFor(macHex)
	return out, nil
}

// ClearAllPlans 把每一台准入行的 plan_id 清 0，返回清掉的台数。
// 语义：只动计划，不动准入本身（MAC/IP/主机名/资产/产物/任务都不变）。
// 调用点：关闭工具（Shutdown，③ 装机计划与 ④ 启动目标机一起清空，避免下次打开还挂着待装）、
// 页面的「清空计划」。停用服务**不**调用它（只停监听与终止任务，计划保留）。
func (s *Service) ClearAllPlans() int {
	targets := s.ListBootTargets()
	cleared := 0
	for _, t := range targets {
		if t.PlanID == 0 {
			continue
		}
		mac := normalizeMACKey(t.MAC)
		cur, ok := s.BootTargetFor(mac)
		if !ok {
			continue
		}
		cur.PlanID = 0
		if err := s.SetBootTarget(cur); err != nil {
			continue
		}
		cleared++
	}
	return cleared
}

// AdmissionLocked 报告该台是否已下发（存在非终态任务）。
// 读任务表需持 s.mu（tasks 由 s.mu 保护，见 task.go）。
func (s *Service) AdmissionLocked(mac string) bool {
	macHex := normalizeMACKey(mac)
	if macHex == "" {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, t := range s.tasks {
		if isTerminalStage(t.Stage) {
			continue
		}
		if normalizeMACKey(t.ActualMAC) == macHex || normalizeMACKey(t.MAC) == macHex {
			return true
		}
	}
	return false
}

// taskIDsForMAC 列出绑定该 MAC 的全部任务 ID（含已终态，结算侧自行判断）。
func (s *Service) taskIDsForMAC(macHex string) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]string, 0, 4)
	for id, t := range s.tasks {
		if normalizeMACKey(t.ActualMAC) == macHex || normalizeMACKey(t.MAC) == macHex {
			out = append(out, id)
		}
	}
	return out
}

// AdmissionCount 返回当前准入条数与上限（页面「容量 30」提示同源）。
func (s *Service) AdmissionCount() (used, limit int) {
	s.targetsMu.RLock()
	defer s.targetsMu.RUnlock()
	return len(s.targets), maxAdmissionTargets
}
