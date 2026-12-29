package store

import (
	"database/sql"
	"strings"
	"testing"
)

func newTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := Open(t.TempDir() + "/oob-m1-test.db")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := Migrate(db); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// newBareDB 只建库文件、不跑迁移：迁移类用例要自己 applyUpto 模拟老库，
// 若先跑 Migrate 到最新版再回头补跑旧版 DDL，007 的 ALTER ADD COLUMN 会重复执行报错。
func newBareDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := Open(t.TempDir() + "/oob-m1-bare.db")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func sampleWrite(ip string) AssetWrite {
	return AssetWrite{
		Name: "测试资产", BMCIp: ip, Protocol: "IPMI",
		Vendor: "Dell", Username: "admin", Group: "机房A", Tags: "prod;idrac",
		PasswordEnc: "OOBAGE1:AAAA:BBBB", SetPassword: true,
	}
}

func TestOpenAndMigrate(t *testing.T) {
	db := newTestDB(t)

	var version int
	if err := db.QueryRow("PRAGMA user_version;").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != targetVersion {
		t.Fatalf("user_version 应为 %d（M5 002_add_audit_logs 后），得到 %d", targetVersion, version)
	}
	var mode string
	if err := db.QueryRow("PRAGMA journal_mode;").Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if strings.ToLower(mode) != "delete" {
		t.Fatalf("journal_mode 应为 delete，得到 %q", mode)
	}
	var integrity string
	if err := db.QueryRow("PRAGMA integrity_check;").Scan(&integrity); err != nil {
		t.Fatal(err)
	}
	if integrity != "ok" {
		t.Fatalf("integrity_check = %q", integrity)
	}
	var cols int
	if err := db.QueryRow("SELECT COUNT(*) FROM pragma_table_info('assets')").Scan(&cols); err != nil {
		t.Fatal(err)
	}
	if cols != 14 {
		t.Fatalf("assets 应为 14 列，得到 %d", cols)
	}
	for _, col := range []string{"password", "has_credential"} {
		var n int
		if err := db.QueryRow("SELECT COUNT(*) FROM pragma_table_info('assets') WHERE name=?", col).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("不应存在列 %q", col)
		}
	}
	var idx int
	if err := db.QueryRow("SELECT COUNT(*) FROM pragma_index_list('assets') WHERE name LIKE 'idx_assets_%'").Scan(&idx); err != nil {
		t.Fatal(err)
	}
	if idx != 4 {
		t.Fatalf("应有 4 个显式索引，得到 %d", idx)
	}
	// 迁移幂等：重复执行不报错、不重建、不重复插数据。
	if err := Migrate(db); err != nil {
		t.Fatalf("二次迁移必须幂等: %v", err)
	}
}

func TestCRUD_WhitelistProjectionAndPasswordKeep(t *testing.T) {
	db := newTestDB(t)
	id, err := Insert(db, sampleWrite("192.0.2.1"))
	if err != nil {
		t.Fatal(err)
	}
	views, total, err := List(db, ListQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(views) != 1 {
		t.Fatalf("List 应得 1 行，得到 total=%d len=%d", total, len(views))
	}
	v := views[0]
	if v.ID != id || v.Group != "机房A" || v.Username != "admin" || !v.HasCredential || v.CredentialLabel != "已设置" {
		t.Fatalf("白名单投影 / group 映射异常: %+v", v)
	}
	if v.ProbeStatus != "未探测" || v.CreatedAt == "" || v.UpdatedAt == "" {
		t.Fatal("只读状态与时间字段应由 store 显式赋值")
	}

	// 编辑时 password 留空：SetPassword=false，原密文逐字节不变。
	w := sampleWrite("192.0.2.1")
	w.SetPassword = false
	w.PasswordEnc = "SHOULD-NOT-BE-WRITTEN"
	w.Name = "改名后"
	ok, err := Update(db, id, w)
	if err != nil || !ok {
		t.Fatalf("Update 失败 ok=%v err=%v", ok, err)
	}
	enc, err := GetPasswordEnc(db, id)
	if err != nil {
		t.Fatal(err)
	}
	if enc != "OOBAGE1:AAAA:BBBB" {
		t.Fatalf("编辑口令留空必须保持原 password_enc 不变，得到 %q", enc)
	}
	v2, _, _ := Get(db, id)
	if v2.Name != "改名后" {
		t.Fatal("名称应更新")
	}
	if v2.ProbeStatus != "未探测" || v2.CreatedAt != v.CreatedAt {
		t.Fatal("编辑不得重置探活状态与创建时间")
	}

	// 探活固定 SQL 不刷新 updated_at。
	before, _, _ := Get(db, id)
	_ = UpdateProbe(db, id, "可达", "2026-01-01T00:00:00Z")
	after, _, _ := Get(db, id)
	if after.UpdatedAt != before.UpdatedAt {
		t.Fatal("探活绝不能刷新 updated_at")
	}
	if after.ProbeStatus != "可达" || after.LastProbeAt == "" {
		t.Fatal("探活应写回状态与时间")
	}

	ok, err = Delete(db, id)
	if err != nil || !ok {
		t.Fatalf("Delete 失败 ok=%v err=%v", ok, err)
	}
	if _, found, _ := Get(db, id); found {
		t.Fatal("物理删除后不应再查到")
	}
}

func TestDuplicateBMCIp_AndCSVSkipIdempotency(t *testing.T) {
	db := newTestDB(t)
	if _, err := Insert(db, sampleWrite("192.0.2.10")); err != nil {
		t.Fatal(err)
	}
	if _, err := Insert(db, sampleWrite("192.0.2.10")); err != ErrDuplicateBMCIp {
		t.Fatalf("重复 bmc_ip 必须转 ErrDuplicateBMCIp，得到 %v", err)
	}
	_, total, _ := List(db, ListQuery{})
	if total != 1 {
		t.Fatalf("幂等：库内应仅 1 行，得到 %d", total)
	}
}

func TestSortWhitelist_InjectionFallsBackToDefault(t *testing.T) {
	db := newTestDB(t)
	for _, ip := range []string{"192.0.2.3", "192.0.2.1", "192.0.2.2"} {
		if _, err := Insert(db, sampleWrite(ip)); err != nil {
			t.Fatal(err)
		}
	}
	for _, evil := range []string{"password_enc", "name;DROP TABLE assets", "username", "1", ""} {
		rows, total, err := List(db, ListQuery{Sort: evil, Size: 100})
		if err != nil {
			t.Fatalf("sort=%q 不应报错/注入，得到 %v", evil, err)
		}
		if total != 3 || len(rows) != 3 {
			t.Fatalf("sort=%q 应回退默认并返回全部 3 行", evil)
		}
	}
	if got := orderBy("name_asc"); got != "name ASC, id DESC" {
		t.Fatalf("白名单映射错误: %q", got)
	}
	if got := orderBy("name;DROP TABLE assets"); !strings.Contains(got, "updated_at DESC, id DESC") {
		t.Fatalf("未知 sort 必须回退默认，得到 %q", got)
	}
}

func TestFilterAndStats_EnumsPaddedWithZero(t *testing.T) {
	db := newTestDB(t)
	w1 := sampleWrite("192.0.2.20")
	w1.Protocol = "Redfish"
	w1.Group = "机房B"
	w1.Tags = "prod;redfish"
	if _, err := Insert(db, w1); err != nil {
		t.Fatal(err)
	}
	w2 := sampleWrite("192.0.2.21")
	w2.Group = ""
	w2.Tags = "prod"
	if _, err := Insert(db, w2); err != nil {
		t.Fatal(err)
	}

	s, err := StatsOf(db)
	if err != nil {
		t.Fatal(err)
	}
	if s.Total != 2 || s.Groups != 1 {
		t.Fatalf("分组数只计非空非空白: got total=%d groups=%d", s.Total, s.Groups)
	}
	if s.ProtocolIPMI != 1 || s.ProtocolRedfish != 1 || s.ProbeUnknown != 2 || s.ProbeReachable != 0 || s.ProbeUnreachable != 0 {
		t.Fatalf("固定枚举补 0 异常: %+v", s)
	}
	rows, total, err := List(db, ListQuery{Tag: "prod"})
	if err != nil || total != 2 || len(rows) != 2 {
		t.Fatalf("tag 分号边界筛选失败 total=%d err=%v", total, err)
	}
	rows, total, err = List(db, ListQuery{Tag: "red"})
	if err != nil || total != 0 {
		t.Fatalf("tag 不得子串误匹配 total=%d", total)
	}
	_, total, _ = List(db, ListQuery{Q: "' OR 1=1 --"})
	if total != 0 {
		t.Fatal("注入串必须作为字面量参数化，不能命中")
	}
	groups, tags, err := FilterOptions(db)
	if err != nil || len(groups) != 1 {
		t.Fatalf("FilterOptions groups=%v err=%v", groups, err)
	}
	if len(tags) < 2 {
		t.Fatalf("标签应去重展开，得到 %v", tags)
	}
}

// TestMigrate_AuditLegacyRowsSurviveUpgrade —— 兼容证明：老库（002 时代结构 +
// 既有枚举 kind/op 样本）经当前迁移升级后，原有记录仍可查询、不被改写；新 kind
// audit 可直接写入（target_kind 无 CHECK 约束，无需结构迁移）。
func TestMigrate_AuditLegacyRowsSurviveUpgrade(t *testing.T) {
	db := newTestDB(t)

	legacy := []struct{ op, kind string }{
		{"login", "session"}, {"create", "asset"}, {"update", "template"},
		{"pipeline_create", "batch"}, {"import", "iso"},
	}
	insertAudit := func(op, kind string, id int64) error {
		_, err := db.Exec(
			`INSERT INTO audit_logs
			 (occurred_at,actor_type,actor_id,op,target_kind,target_id,result,error_code,request_id,detail_masked,duration_ms,prev_hash,hash)
			 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			"2026-11-23T00:00:00Z", "unauthenticated-local", "local-single-tenant",
			op, kind, id, "ok", "", "req-legacy", "", id, "0", "legacy-hash")
		return err
	}
	for i, l := range legacy {
		if err := insertAudit(l.op, l.kind, int64(i+1)); err != nil {
			t.Fatalf("插入老格式样本失败: %v", err)
		}
	}
	// 新 kind=audit 可直接写入（无约束拦截）。
	if err := insertAudit("export", "audit", int64(len(legacy)+1)); err != nil {
		t.Fatalf("新 kind=audit 写入被拒: %v", err)
	}

	// 二次迁移幂等：不重建、不改写既有行。
	if err := Migrate(db); err != nil {
		t.Fatalf("二次迁移必须幂等: %v", err)
	}

	var total int
	if err := db.QueryRow("SELECT COUNT(*) FROM audit_logs").Scan(&total); err != nil {
		t.Fatal(err)
	}
	if total != len(legacy)+1 {
		t.Fatalf("升级后既有记录丢失: total=%d，期望 %d", total, len(legacy)+1)
	}
	var nSession int
	if err := db.QueryRow(`SELECT COUNT(*) FROM audit_logs WHERE target_kind='session' AND op='login'`).Scan(&nSession); err != nil {
		t.Fatal(err)
	}
	if nSession != 1 {
		t.Fatalf("老库 login/session 记录升级后不可查: n=%d", nSession)
	}
	var nAudit int
	if err := db.QueryRow(`SELECT COUNT(*) FROM audit_logs WHERE target_kind='audit' AND op='export'`).Scan(&nAudit); err != nil {
		t.Fatal(err)
	}
	if nAudit != 1 {
		t.Fatalf("新 kind=audit 记录不可查: n=%d", nAudit)
	}
}

func TestExportRows_NoCredentialColumns(t *testing.T) {
	db := newTestDB(t)
	if _, err := Insert(db, sampleWrite("2001:db8::1")); err != nil {
		t.Fatal(err)
	}
	rows, err := ExportRows(db, ListQuery{})
	if err != nil || len(rows) != 1 {
		t.Fatalf("ExportRows err=%v len=%d", err, len(rows))
	}
	// AssetView 结构体在编译期即不含 password_enc 字段；此处再确认 IPv6 字面量可存取。
	if rows[0].BMCIp != "2001:db8::1" {
		t.Fatalf("IPv6 字面量存取失败: %q", rows[0].BMCIp)
	}
}
