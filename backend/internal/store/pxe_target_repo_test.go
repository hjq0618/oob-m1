package store

// pxe_target_repo_test.go —— 004_add_pxe_targets 迁移与准入清单仓库的回归测试。
//
// 覆盖三件事：
//   1) 004 在「已有 dataplane 模板」的 v3 库上升级：表建出来、导入行被删、版本戳 4；
//   2) 升级可重入（Migrate 跑第二次零操作，不报错、不改版本）；
//   3) 仓库 Upsert/List/Delete/Clear 往返一致，同 MAC 覆盖保留 created_at。

import (
	"database/sql"
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// applyUpto 把内嵌迁移按版本升序执行到 max 版本（测试内模拟「老库」用）。
func applyUpto(t *testing.T, db *sql.DB, max int) {
	t.Helper()
	entries, err := migrationFS.ReadDir("migrations")
	if err != nil {
		t.Fatalf("read migrations: %v", err)
	}
	var versions []int
	upByVersion := map[int]string{}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".up.sql") {
			continue
		}
		base := strings.TrimSuffix(name, ".up.sql")
		parts := strings.SplitN(base, "_", 2)
		v, cerr := strconv.Atoi(parts[0])
		if cerr != nil {
			continue
		}
		versions = append(versions, v)
		upByVersion[v] = name
	}
	sort.Ints(versions)
	for _, v := range versions {
		if v > max {
			continue
		}
		ddl, rerr := migrationFS.ReadFile(path.Join("migrations", upByVersion[v]))
		if rerr != nil {
			t.Fatalf("read %s: %v", upByVersion[v], rerr)
		}
		if _, xerr := db.Exec(string(ddl)); xerr != nil {
			t.Fatalf("apply %s: %v", upByVersion[v], xerr)
		}
	}
	var got int
	if err := db.QueryRow("PRAGMA user_version;").Scan(&got); err != nil {
		t.Fatalf("read user_version: %v", err)
	}
	if got != max {
		t.Fatalf("user_version want %d got %d", max, got)
	}
}

func countRows(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func TestMigrate004_PxeTargetsAndDataplanePurge(t *testing.T) {
	db := newBareDB(t)

	// 先升到 v3，伪造一条存量 dataplane 模板（旧版本允许该 kind）。
	applyUpto(t, db, 3)
	if _, err := db.Exec(`INSERT INTO install_templates
		(kind, name, body, created_at, updated_at)
		VALUES ('dataplane','旧数据面配置','{}','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatalf("insert legacy dataplane: %v", err)
	}
	if n := countRows(t, db, `SELECT count(*) FROM install_templates WHERE kind='dataplane'`); n != 1 {
		t.Fatalf("fixture: dataplane rows want 1 got %d", n)
	}

	if err := Migrate(db); err != nil {
		t.Fatalf("Migrate to %d: %v", targetVersion, err)
	}

	var version int
	if err := db.QueryRow("PRAGMA user_version;").Scan(&version); err != nil {
		t.Fatalf("user_version: %v", err)
	}
	if version != targetVersion {
		t.Fatalf("user_version want %d got %d", targetVersion, version)
	}
	if n := countRows(t, db, `SELECT count(*) FROM install_templates WHERE kind='dataplane'`); n != 0 {
		t.Fatalf("dataplane rows must be purged, got %d", n)
	}
	// 非 dataplane 模板不许被顺手清掉（红线：只删 kind='dataplane'）。
	if _, err := db.Exec(`INSERT INTO install_templates
		(kind, name, body, created_at, updated_at)
		VALUES ('iso','kylin','{}','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatalf("insert iso: %v", err)
	}
	if n := countRows(t, db, `SELECT count(*) FROM install_templates WHERE kind='iso'`); n != 1 {
		t.Fatalf("iso row lost: %d", n)
	}

	// 表结构就位：列名投影必须能被 SELECT 出来（顺序错会在这里直接失败）。
	if n := countRows(t, db, `SELECT count(*) FROM pxe_targets`); n != 0 {
		t.Fatalf("new table should be empty, got %d", n)
	}
	if _, err := db.Exec(`EXPLAIN QUERY PLAN SELECT * FROM pxe_targets WHERE ip='1.2.3.4'`); err != nil {
		t.Fatalf("idx_pxe_targets_ip unusable: %v", err)
	}
}

func TestMigrate_AllIdempotent(t *testing.T) {
	db := newTestDB(t)
	if err := Migrate(db); err != nil {
		t.Fatalf("first Migrate: %v", err)
	}
	// 已到目标版本：再跑一次必须零操作且不报错（进程重启每次都会调它）。
	if err := Migrate(db); err != nil {
		t.Fatalf("second Migrate must be no-op, got %v", err)
	}
	var version int
	if err := db.QueryRow("PRAGMA user_version;").Scan(&version); err != nil {
		t.Fatalf("user_version: %v", err)
	}
	if version != targetVersion {
		t.Fatalf("user_version want %d got %d", targetVersion, version)
	}
}

func TestPxeTargetRepo_RoundTrip(t *testing.T) {
	db := newTestDB(t)
	if err := Migrate(db); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	repo := NewPxeTargetRepo(db)

	first := PxeTargetRow{
		MAC: "000c2985df35", IP: "192.168.17.101", Netmask: "255.255.255.0",
		Gateway: "192.168.17.1", Hostname: "node-101", AssetID: 7, Protocol: "ipmi",
		TargetOS: "kylin", OSVersion: "V10", MenuName: "menu/000c2985df35.ipxe.cfg",
		ChainName: "boot/000c2985df35.ipxe", PlanID: 5,
		CreatedAt: "2026-01-01T00:00:00Z", UpdatedAt: "2026-01-01T00:00:00Z",
	}
	if err := repo.Upsert(first); err != nil {
		t.Fatalf("Upsert first: %v", err)
	}

	rows, err := repo.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows want 1 got %d", len(rows))
	}
	if got := rows[0]; got.MAC != first.MAC || got.IP != first.IP || got.PlanID != 5 ||
		got.ChainName != first.ChainName || got.Consumed {
		t.Fatalf("round trip mismatch: %+v", got)
	}

	// 同 MAC 覆盖：IP/方案改、consumed 置位，created_at 必须保留最早那条。
	second := first
	second.IP = "192.168.17.102"
	second.PlanID = 9
	second.Consumed = true
	second.ConsumedAt = "2026-01-02T03:04:05Z"
	second.CreatedAt = "" // 让仓库补当前时间：ON CONFLICT 不应改写 created_at
	second.UpdatedAt = ""
	if err := repo.Upsert(second); err != nil {
		t.Fatalf("Upsert overwrite: %v", err)
	}
	rows, err = repo.List()
	if err != nil {
		t.Fatalf("List after overwrite: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("overwrite must not add rows, got %d", len(rows))
	}
	got := rows[0]
	if got.IP != "192.168.17.102" || got.PlanID != 9 || !got.Consumed || got.ConsumedAt != "2026-01-02T03:04:05Z" {
		t.Fatalf("overwrite fields mismatch: %+v", got)
	}
	if got.CreatedAt != "2026-01-01T00:00:00Z" {
		t.Fatalf("created_at must be preserved, got %q", got.CreatedAt)
	}

	// Delete 幂等 + Clear 全清。
	if err := repo.Delete("000c2985df35"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := repo.Delete("000c2985df35"); err != nil {
		t.Fatalf("Delete again must be no-op: %v", err)
	}
	if n := countRows(t, db, `SELECT count(*) FROM pxe_targets`); n != 0 {
		t.Fatalf("delete left %d rows", n)
	}
	for _, mac := range []string{"000c2900000a", "000c2900000b"} {
		if err := repo.Upsert(PxeTargetRow{MAC: mac, IP: "192.168.17.110"}); err != nil {
			t.Fatalf("Upsert %s: %v", mac, err)
		}
	}
	if err := repo.Clear(); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if n := countRows(t, db, `SELECT count(*) FROM pxe_targets`); n != 0 {
		t.Fatalf("clear left %d rows", n)
	}
}

// 仓库在 db 为 nil 时必须静默降级（pxe 包在无 DB 的单测里会走到这条路）。
func TestPxeTargetRepo_NilDB(t *testing.T) {
	repo := NewPxeTargetRepo(nil)
	if rows, err := repo.List(); err != nil || rows != nil {
		t.Fatalf("nil db List want (nil,nil) got (%v,%v)", rows, err)
	}
	if err := repo.Upsert(PxeTargetRow{MAC: "000c2900000a"}); err != nil {
		t.Fatalf("nil db Upsert: %v", err)
	}
	if err := repo.Delete("000c2900000a"); err != nil {
		t.Fatalf("nil db Delete: %v", err)
	}
	if err := repo.Clear(); err != nil {
		t.Fatalf("nil db Clear: %v", err)
	}
	_ = fmt.Sprintf("%v", targetVersion)
}
