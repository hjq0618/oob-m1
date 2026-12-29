package pxe

// target_persist.go —— 准入清单落库（阶段 1，004_add_pxe_targets）。
//
// 口径：
//   - 写库是 best-effort：DB 未装配 / 语句失败只记 WARN，绝不阻断 DHCP 应答路径，
//     也绝不把已经生效的内存准入回滚（现场宁可重启后少一条，也不能应答不了）。
//   - 只落「准入身份 + 保留地址 + 产物名」，不落任何凭据。
//   - 恢复时逐条走 SetBootTarget 的同一套校验；非法行跳过并记 WARN（不 fail-closed，
//     否则一条脏数据会让整张准入表都恢复不出来）。

import (
	"log/slog"
	"strings"
	"time"

	"oob-m1/internal/store"
)

// targetRepo 返回仓库实例；DB 未装配时返回 nil（调用方必须容忍）。
// 仓库本身是薄壳，按需构造比在 Service 上长期持有一份更省心。
func (s *Service) targetRepo() *store.PxeTargetRepo {
	if s == nil || s.db == nil {
		return nil
	}
	return store.NewPxeTargetRepo(s.db)
}

// persistTarget 把一台目标写进 pxe_targets（best-effort）。
func (s *Service) persistTarget(t BootTarget) {
	repo := s.targetRepo()
	if repo == nil {
		return
	}
	key := normalizeMACKey(t.MAC)
	if key == "" {
		return
	}
	// 键统一成 12 位 hex 入库，展示用 MAC 由读取侧还原（避免同一台机器两种写法两张行）。
	consumedAt := ""
	if t.Consumed && !t.ConsumedAt.IsZero() {
		consumedAt = t.ConsumedAt.UTC().Format(time.RFC3339)
	}
	if err := repo.Upsert(store.PxeTargetRow{
		MAC:          key,
		IP:           t.IP,
		Netmask:      t.Netmask,
		Gateway:      t.Gateway,
		Hostname:     t.Hostname,
		AssetID:      t.AssetID,
		Protocol:     t.Protocol,
		TargetOS:     t.OSType,
		OSVersion:    t.OSVersion,
		MenuName:     t.MenuName,
		ChainName:    t.ChainName,
		PlanID:       t.PlanID,
		Consumed:     t.Consumed,
		ConsumedAt:   consumedAt,
		FirmwareSeen: t.FirmwareSeen,
	}); err != nil {
		slog.Warn("pxe target persist failed", "mac_tail", macTail(key), "err", err)
	}
}

// forgetTarget 把一台目标从库里删掉（best-effort）。
func (s *Service) forgetTarget(macHex string) {
	repo := s.targetRepo()
	if repo == nil {
		return
	}
	key := normalizeMACKey(macHex)
	if key == "" {
		return
	}
	if err := repo.Delete(key); err != nil {
		slog.Warn("pxe target delete failed", "mac_tail", macTail(key), "err", err)
	}
}

// forgetAllTargets 清空持久化准入（仅在整表撤准入时调用）。
func (s *Service) forgetAllTargets() {
	repo := s.targetRepo()
	if repo == nil {
		return
	}
	if err := repo.Clear(); err != nil {
		slog.Warn("pxe targets clear failed", "err", err)
	}
}

// RestoreTargets 在进程启动时把 pxe_targets 恢复回内存准入表，
// 并立刻把「MAC → 保留地址」投影出来（standalone 才能继续应答）。
//
// 返回成功恢复的条数与跳过的条数；DB 未装配或没有数据时返回 (0, 0, nil)。
// 必须在启用服务之前调用（此时还没有监听，不存在与 DHCP 应答竞争的问题）。
func (s *Service) RestoreTargets() (restored, skipped int, err error) {
	repo := s.targetRepo()
	if repo == nil {
		return 0, 0, nil
	}
	rows, lerr := repo.List()
	if lerr != nil {
		return 0, 0, lerr
	}
	for _, r := range rows {
		mac := colonMAC(r.MAC)
		if strings.TrimSpace(mac) == "" || strings.TrimSpace(r.IP) == "" {
			skipped++
			slog.Warn("pxe target restore skipped", "reason", "mac-or-ip-empty", "mac_tail", macTail(r.MAC))
			continue
		}
		if serr := s.SetBootTarget(BootTarget{
			MAC:          mac,
			IP:           r.IP,
			Netmask:      r.Netmask,
			Gateway:      r.Gateway,
			Hostname:     r.Hostname,
			OSType:       r.TargetOS,
			OSVersion:    r.OSVersion,
			MenuName:     r.MenuName,
			AssetID:      r.AssetID,
			Protocol:     r.Protocol,
			PlanID:       r.PlanID,
			Once:         true,
			FirmwareSeen: r.FirmwareSeen,
		}); serr != nil {
			skipped++
			slog.Warn("pxe target restore skipped", "reason", "invalid-row", "mac_tail", macTail(r.MAC), "err", serr)
			continue
		}
		restored++
		// SetBootTarget 是「新登记」语义，必然把 Consumed 复位成 false；
		// 这里把库里的已消费状态重新压回去，否则重启后已装完的机器会被再次引导安装。
		if r.Consumed {
			s.restoreConsumed(mac, r.ConsumedAt)
		}
	}
	// 恢复后立刻投影保留地址：否则 standalone 起来时「表里有机器却没有地址」。
	s.syncReservedFromTargets()
	return restored, skipped, nil
}

// restoreConsumed 把「已取走专用 chain」状态压回内存登记，并写回库。
// 时间解析失败时用当前时刻兜底：只要 Consumed 为真，宽限期按"刚刚消费"算最安全。
//
// 必须写库：恢复走的 SetBootTarget 是「新登记」语义，刚把库里的 consumed 清成 0；
// 若只改内存，进程再重启一次就从库里读到 0，已装好的机器会被重新引导安装。
func (s *Service) restoreConsumed(mac string, consumedAt string) {
	key := macKey(mac)
	if key == "" {
		return
	}
	at := time.Now()
	if ts := strings.TrimSpace(consumedAt); ts != "" {
		if parsed, err := time.Parse(time.RFC3339, ts); err == nil {
			at = parsed
		}
	}
	s.targetsMu.Lock()
	t, ok := s.targets[key]
	if !ok {
		s.targetsMu.Unlock()
		return
	}
	t.Consumed = true
	t.ConsumedAt = at
	s.targets[key] = t
	s.targetsMu.Unlock()
	s.persistTarget(t)
}
