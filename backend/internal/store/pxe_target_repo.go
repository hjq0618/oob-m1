package store

// pxe_target_repo.go —— 准入清单持久化仓库（004_add_pxe_targets）。
//
// 为什么要落库：准入与保留地址原本只在 pxe 包内存里，进程一重启「准入表空了、
// standalone 也没有可下发的地址」，现场表现为目标机上电后 PXE-E53/拿不到引导。
// 这里只做「一台目标 = 一行」的薄仓储，不承载业务判断。
//
// 安全口径（沿用 asset_repo / template_repo）：
//   - 全部 SQL 参数化；MAC / IP 只作为绑定参数进入语句。
//   - 列投影固定为 pxeTargetCols，不使用 SELECT *；可空文本 COALESCE 成空串。
//   - 时间由调用方给出显式 UTC RFC3339，不在 DB 侧隐式生成。
//   - 只持有调用方传入的 *sql.DB，不打开 / 关闭连接。

import (
	"database/sql"
	"fmt"
	"time"
)

// PxeTargetRow 是 pxe_targets 的对外行模型（无敏感字段：不含任何凭据）。
type PxeTargetRow struct {
	MAC       string // 12 位小写 hex（主键）
	IP        string
	Netmask   string
	Gateway   string
	Hostname  string
	AssetID   int64
	Protocol  string
	TargetOS  string
	OSVersion string
	MenuName  string
	ChainName string
	PlanID    int64
	// Consumed 表示「本机专用 chain 已被目标机取走」（一次性装机已生效）。
	// 重启后必须原样恢复，否则已装完的机器会被再次下发安装引导。
	Consumed   bool
	ConsumedAt string // UTC RFC3339，空表示未消费
	// FirmwareSeen 是目标机首次取引导件时自报的平台（bios/uefi），空表示未观测到；
	// 只做审计/告警，不参与下一次几何决策（P3）。
	FirmwareSeen string
	CreatedAt    string
	UpdatedAt    string
}

const pxeTargetCols = `mac, ip, netmask, gateway, hostname, asset_id, protocol,
	target_os, os_version, menu_name, chain_name, plan_id, consumed, consumed_at,
	firmware_seen, created_at, updated_at`

// PxeTargetRepo 是 pxe_targets 的持久化入口。
type PxeTargetRepo struct {
	db *sql.DB
}

// NewPxeTargetRepo 构造准入清单仓库；db 由调用方持有并负责关闭。
func NewPxeTargetRepo(db *sql.DB) *PxeTargetRepo {
	return &PxeTargetRepo{db: db}
}

// List 返回全部准入行（按 mac 稳定排序），供启动恢复。
func (r *PxeTargetRepo) List() ([]PxeTargetRow, error) {
	if r == nil || r.db == nil {
		return nil, nil
	}
	rows, err := r.db.Query("SELECT " + pxeTargetCols + " FROM pxe_targets ORDER BY mac ASC")
	if err != nil {
		return nil, fmt.Errorf("list pxe_targets: %w", err)
	}
	defer rows.Close()
	out := make([]PxeTargetRow, 0, 32)
	for rows.Next() {
		var v PxeTargetRow
		var consumed int
		if err := rows.Scan(&v.MAC, &v.IP, &v.Netmask, &v.Gateway, &v.Hostname,
			&v.AssetID, &v.Protocol, &v.TargetOS, &v.OSVersion,
			&v.MenuName, &v.ChainName, &v.PlanID, &consumed, &v.ConsumedAt,
			&v.FirmwareSeen, &v.CreatedAt, &v.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan pxe_targets: %w", err)
		}
		v.Consumed = consumed != 0
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate pxe_targets: %w", err)
	}
	return out, nil
}

// Upsert 写入/更新一台目标（同 MAC 覆盖），保留最早的 created_at。
func (r *PxeTargetRepo) Upsert(v PxeTargetRow) error {
	if r == nil || r.db == nil {
		return nil
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if v.UpdatedAt == "" {
		v.UpdatedAt = now
	}
	if v.CreatedAt == "" {
		v.CreatedAt = now
	}
	_, err := r.db.Exec(`INSERT INTO pxe_targets
		(mac, ip, netmask, gateway, hostname, asset_id, protocol, target_os, os_version,
		 menu_name, chain_name, plan_id, consumed, consumed_at, firmware_seen, created_at, updated_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(mac) DO UPDATE SET
		 ip=excluded.ip, netmask=excluded.netmask, gateway=excluded.gateway,
		 hostname=excluded.hostname, asset_id=excluded.asset_id, protocol=excluded.protocol,
		 target_os=excluded.target_os, os_version=excluded.os_version,
		 menu_name=excluded.menu_name, chain_name=excluded.chain_name,
		 plan_id=excluded.plan_id, consumed=excluded.consumed,
		 consumed_at=excluded.consumed_at, firmware_seen=excluded.firmware_seen,
		 updated_at=excluded.updated_at`,
		v.MAC, v.IP, v.Netmask, v.Gateway, v.Hostname, v.AssetID, v.Protocol,
		v.TargetOS, v.OSVersion, v.MenuName, v.ChainName, v.PlanID,
		boolToInt(v.Consumed), v.ConsumedAt, v.FirmwareSeen, v.CreatedAt, v.UpdatedAt)
	if err != nil {
		return fmt.Errorf("upsert pxe_target: %w", err)
	}
	return nil
}

// SetFirmwareSeen 只更新目标机实际固件审计字段（bios/uefi）；不存在则忽略。
// 单独一条 UPDATE 避免把内存里其它易变字段（consumed_at 等）覆盖回旧值。
func (r *PxeTargetRepo) SetFirmwareSeen(mac, seen string) error {
	if r == nil || r.db == nil {
		return nil
	}
	_, err := r.db.Exec("UPDATE pxe_targets SET firmware_seen = ?, updated_at = ? WHERE mac = ?",
		seen, time.Now().UTC().Format(time.RFC3339), mac)
	if err != nil {
		return fmt.Errorf("update pxe_target firmware_seen: %w", err)
	}
	return nil
}

// Delete 删除一台目标；不存在视为成功（幂等）。
func (r *PxeTargetRepo) Delete(mac string) error {
	if r == nil || r.db == nil {
		return nil
	}
	if _, err := r.db.Exec("DELETE FROM pxe_targets WHERE mac = ?", mac); err != nil {
		return fmt.Errorf("delete pxe_target: %w", err)
	}
	return nil
}

// Clear 清空全部准入行（仅在整表撤准入时调用）。
func (r *PxeTargetRepo) Clear() error {
	if r == nil || r.db == nil {
		return nil
	}
	if _, err := r.db.Exec("DELETE FROM pxe_targets"); err != nil {
		return fmt.Errorf("clear pxe_targets: %w", err)
	}
	return nil
}

// boolToInt 把 Go bool 落成 SQLite 的 0/1（SQLite 无原生布尔类型）。
func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
