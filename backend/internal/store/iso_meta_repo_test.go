package store

// iso_meta_repo_test.go —— 介质 OS 元数据的建表迁移与读写口径。

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestISOMetaRepo_UpsertGetList(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "oob-m1-isometa.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := Migrate(db); err != nil {
		t.Fatalf("store.Migrate: %v", err)
	}
	repo := NewISOMetaRepo(db)

	if _, err := repo.Get("f651cf4972bc"); !errors.Is(err, ErrISOMetaNotFound) {
		t.Fatalf("want ErrISOMetaNotFound, got %v", err)
	}

	row := ISOMetaRow{
		Sha12: "f651cf4972bc", Build: 17763, Version: "2019",
		Display: "Windows Server 2019 SERVERSTANDARDCORE",
		Source:  ISOMetaSourceWIMXML, DetectedAt: "2026-11-29T00:00:00Z",
	}
	if err := repo.Upsert(row); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	got, err := repo.Get(row.Sha12)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got != row {
		t.Fatalf("roundtrip mismatch: %+v vs %+v", got, row)
	}

	// 同一介质重新检测：覆盖而不是新增。
	row2 := row
	row2.Build = 20348
	row2.Source = ISOMetaSourceFilenameGuess
	if err := repo.Upsert(row2); err != nil {
		t.Fatalf("re-upsert: %v", err)
	}
	got, _ = repo.Get(row.Sha12)
	if got.Build != 20348 || got.Source != ISOMetaSourceFilenameGuess {
		t.Fatalf("override failed: %+v", got)
	}
	list, err := repo.List()
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("list len = %d, want 1 (upsert 不应新增行)", len(list))
	}
}

func TestISOMetaRepo_RejectsBadSha12(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "oob-m1-isometa2.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := Migrate(db); err != nil {
		t.Fatalf("store.Migrate: %v", err)
	}
	// CHECK 约束：iso_sha12 必须 12 位。
	err = NewISOMetaRepo(db).Upsert(ISOMetaRow{Sha12: "abc", Build: 1})
	if err == nil {
		t.Fatal("want CHECK violation for short sha12")
	}
}
