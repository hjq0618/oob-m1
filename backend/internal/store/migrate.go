package store

import (
	"database/sql"
	"embed"
	"fmt"
	"path"
	"strconv"
	"strings"
)

// DEC-06：运行时 DDL 的唯一真源是 project/sql/migrations/NNN_*.up.sql（成对的 .down.sql），
// 由 scripts/sync_static.sh 逐字同步到本目录并用 //go:embed 嵌入。
// 严禁手写第二份 DDL 常量；scripts/check_ddl_sync.sh 在构建期 diff 校验。
//
//go:embed migrations/*.sql
var migrationFS embed.FS

// targetVersion 是二进制期望的数据库目标版本。
// 001_init -> 1（M1）；002_add_audit_logs -> 2（M5）；003_add_templates -> 3（Wave1）；
// 004_add_pxe_targets -> 4（准入清单持久化）；005_purge_gpl_templates -> 5（GPL 模板类别下线）；
// 006_add_iso_meta -> 6（介质 OS 元数据：install.wim XML 检测结果）；
// 007_add_iso_meta_version -> 7（介质版本记号：系统版本唯一来源）；
// 008_add_pxe_firmware_seen -> 8（目标机实际固件审计，P3）。
// 升级只升不降。
// current > target 视为「二进制比库旧」，fail-closed 拒绝启动（README §3）。
const targetVersion = 8

// Migrate 执行版本化迁移：PRAGMA user_version current -> targetVersion，升序逐条、单事务幂等。
// 每个 NNN_*.up.sql 自带 BEGIN IMMEDIATE / PRAGMA user_version = v+1 / COMMIT，
// 由本函数按版本号升序读取并执行；执行后断言 user_version 严格 +1（防脚本漏戳版本）。
// 若库中已有目标版本则零操作返回；若 current > target 则 fail-closed 报错。
func Migrate(db *sql.DB) error {
	entries, err := migrationFS.ReadDir("migrations")
	if err != nil {
		return fmt.Errorf("list embedded migrations: %w", err)
	}
	// 版本号 -> up 文件名（仅取 .up.sql；.down.sql 不参与自动升级）
	upByVersion := map[int]string{}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".up.sql") {
			continue
		}
		base := strings.TrimSuffix(name, ".up.sql")
		parts := strings.SplitN(base, "_", 2)
		ver, err := strconv.Atoi(parts[0])
		if err != nil {
			continue
		}
		upByVersion[ver] = name
	}
	if len(upByVersion) == 0 {
		return fmt.Errorf("no embedded up migrations found")
	}

	var version int
	if err := db.QueryRow("PRAGMA user_version;").Scan(&version); err != nil {
		return fmt.Errorf("read user_version: %w", err)
	}

	// fail-closed：二进制比库旧，绝不自动降级 / 盲目重跑 up。
	if version > targetVersion {
		return fmt.Errorf("database user_version=%d newer than binary target=%d (binary too old, refusing to start)", version, targetVersion)
	}

	for version < targetVersion {
		next := version + 1
		file, ok := upByVersion[next]
		if !ok {
			return fmt.Errorf("missing embedded up migration for version %d", next)
		}
		ddl, err := migrationFS.ReadFile(path.Join("migrations", file))
		if err != nil {
			return fmt.Errorf("read embedded migration %s: %w", file, err)
		}
		if _, err := db.Exec(string(ddl)); err != nil {
			return fmt.Errorf("apply %s: %w", file, err)
		}
		if err := db.QueryRow("PRAGMA user_version;").Scan(&version); err != nil {
			return fmt.Errorf("re-read user_version after %s: %w", file, err)
		}
		if version != next {
			return fmt.Errorf("migration %s did not stamp user_version=%d (got %d)", file, next, version)
		}
	}
	return nil
}
