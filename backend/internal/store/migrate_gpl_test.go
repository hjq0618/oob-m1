package store

// migrate_gpl_test.go —— 005_purge_gpl_templates 迁移回归。
//
// 关注点：
//   - kind='gpl' 的存量行被删；
//   - batch 方案 body 中残留的 gpl_id 键被摘除，其余字段（iso_id / target_os…）原样保留；
//   - 非 gpl 模板、body 非 JSON 的 batch 模板一律不动（迁移不得把可读模板改成坏数据）。

import (
	"strings"
	"testing"
)

func TestMigrate005_PurgeGplTemplates(t *testing.T) {
	db := newBareDB(t)
	applyUpto(t, db, 4)

	ins := func(kind, name, body string) {
		t.Helper()
		if _, err := db.Exec(`INSERT INTO install_templates
			(kind, name, body, created_at, updated_at)
			VALUES (?, ?, ?, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, kind, name, body); err != nil {
			t.Fatalf("insert %s/%s: %v", kind, name, err)
		}
	}
	ins("gpl", "GPL引导", `{"path":"boot/undionly.kpxe","sha256":"09b9"}`)
	ins("iso", "ISO-kylin", `{"os_key":"kylin","iso_sha12":"6f0d388af9f8"}`)
	ins("answer", "kylin", `{"__fmt":"raw","answer_format":"kickstart","text":"# ks"}`)
	ins("batch", "旧方案", `{"target_os":"kylin","gpl_id":"2","iso_id":"3","answer_id":"4"}`)
	ins("batch", "裸文本方案", `旧版纯文本 body，不是 JSON`)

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

	if n := countRows(t, db, `SELECT count(*) FROM install_templates WHERE kind='gpl'`); n != 0 {
		t.Fatalf("gpl rows must be purged, got %d", n)
	}
	// 红线：只删 kind='gpl'，其它类别一行不少。
	for _, kind := range []string{"iso", "answer"} {
		if n := countRows(t, db, `SELECT count(*) FROM install_templates WHERE kind=?`, kind); n != 1 {
			t.Fatalf("%s rows must stay 1, got %d", kind, n)
		}
	}

	var batchBody string
	if err := db.QueryRow(`SELECT body FROM install_templates WHERE name='旧方案'`).Scan(&batchBody); err != nil {
		t.Fatalf("read 旧方案: %v", err)
	}
	if strings.Contains(batchBody, "gpl_id") {
		t.Fatalf("batch body 的 gpl_id 应被摘除，实际 %q", batchBody)
	}
	if !strings.Contains(batchBody, `"iso_id":"3"`) || !strings.Contains(batchBody, `"target_os":"kylin"`) {
		t.Fatalf("batch body 的其它字段不得被迁移改动，实际 %q", batchBody)
	}

	var rawBody string
	if err := db.QueryRow(`SELECT body FROM install_templates WHERE name='裸文本方案'`).Scan(&rawBody); err != nil {
		t.Fatalf("read 裸文本方案: %v", err)
	}
	if rawBody != `旧版纯文本 body，不是 JSON` {
		t.Fatalf("非 JSON body 不得被改写，实际 %q", rawBody)
	}
}
