package profile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDriverRegistry_SeedsBuiltinOnFirstLoad(t *testing.T) {
	dir := t.TempDir()
	r := NewDriverRegistry(dir)
	if err := r.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	items := r.List()
	if len(items) < 20 {
		t.Fatalf("内置条目过少: %d", len(items))
	}
	seen := map[string]bool{}
	for _, it := range items {
		if it.Source != "builtin" || it.SeedKey == "" {
			t.Fatalf("内置条目元信息缺失: %+v", it)
		}
		if !validHTTPS(it.URL) {
			t.Fatalf("内置条目 URL 非 https: %s", it.URL)
		}
		if seen[it.SeedKey] {
			t.Fatalf("seed_key 重复: %s", it.SeedKey)
		}
		seen[it.SeedKey] = true
	}
	if _, err := os.Stat(filepath.Join(dir, driverFileName)); err != nil {
		t.Fatalf("首次加载未落盘: %v", err)
	}
}

func TestDriverRegistry_CRUDPersistsAcrossReload(t *testing.T) {
	dir := t.TempDir()
	r := NewDriverRegistry(dir)
	if err := r.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	created, err := r.Create(DriverLink{
		Vendor: " 测试厂商 ", Category: DriverCategoryNIC, Product: "X1",
		OSScope: "Linux", URL: "https://example.com/drivers",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.Source != "manual" || !strings.HasPrefix(created.ID, "m-") {
		t.Fatalf("手工条目元信息错误: %+v", created)
	}

	r2 := NewDriverRegistry(dir)
	if err := r2.Load(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	got, ok := r2.Get(created.ID)
	if !ok || got.Vendor != "测试厂商" {
		t.Fatalf("新增未持久化: %+v, ok=%v", got, ok)
	}

	got.Product = "X2"
	got.URL = "https://example.com/x2"
	if err := r2.Update(created.ID, got); err != nil {
		t.Fatalf("Update: %v", err)
	}
	r3 := NewDriverRegistry(dir)
	if err := r3.Load(); err != nil {
		t.Fatalf("reload2: %v", err)
	}
	got2, _ := r3.Get(created.ID)
	if got2.Product != "X2" || got2.Source != "manual" || got2.SeedKey != "" {
		t.Fatalf("更新后元信息被改坏: %+v", got2)
	}
	if err := r3.Delete(created.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	r4 := NewDriverRegistry(dir)
	if err := r4.Load(); err != nil {
		t.Fatalf("reload3: %v", err)
	}
	if _, ok := r4.Get(created.ID); ok {
		t.Fatal("删除未持久化")
	}
}

func TestDriverRegistry_RejectsInvalidLinks(t *testing.T) {
	r := NewDriverRegistry(t.TempDir())
	if err := r.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	cases := []DriverLink{
		{Vendor: "", Category: DriverCategoryNIC, URL: "https://example.com"},
		{Vendor: "X", Category: "bad", URL: "https://example.com"},
		{Vendor: "X", Category: DriverCategoryNIC, URL: "http://example.com"},
		{Vendor: "X", Category: DriverCategoryNIC, URL: "javascript:alert(1)"},
		{Vendor: "X", Category: DriverCategoryNIC, URL: "https://user:pass@example.com/a"},
		{Vendor: "X", Category: DriverCategoryNIC, URL: "https://example.com", DocURL: "http://example.com"},
	}
	for i, c := range cases {
		if _, err := r.Create(c); err == nil || DriverErrorCode(err) != CodeDriverInvalid {
			t.Fatalf("case %d 未按 T-126 拒绝: %v", i, err)
		}
	}
}

func TestDriverRegistry_DeleteBuiltinThenRestore(t *testing.T) {
	dir := t.TempDir()
	r := NewDriverRegistry(dir)
	if err := r.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	var target DriverLink
	for _, it := range r.List() {
		if it.SeedKey == "huawei-server" {
			target = it
			break
		}
	}
	if target.ID == "" {
		t.Fatal("未找到华为内置条目")
	}
	if err := r.Delete(target.ID); err != nil {
		t.Fatalf("Delete builtin: %v", err)
	}

	// 改另一条内置条目，恢复动作不得覆盖它。
	var edited DriverLink
	for _, it := range r.List() {
		if it.SeedKey == "intel-nic" {
			edited = it
			break
		}
	}
	edited.Note = "人工改过的备注"
	if err := r.Update(edited.ID, edited); err != nil {
		t.Fatalf("Update builtin: %v", err)
	}

	n, err := r.RestoreBuiltin()
	if err != nil {
		t.Fatalf("RestoreBuiltin: %v", err)
	}
	if n != 1 {
		t.Fatalf("应只补回 1 条，实际 %d", n)
	}
	restored, ok := r.Get(target.ID)
	if !ok || restored.SeedKey != "huawei-server" || restored.Source != "builtin" {
		t.Fatalf("恢复条目错误: %+v, ok=%v", restored, ok)
	}
	got, _ := r.Get(edited.ID)
	if got.Note != "人工改过的备注" {
		t.Fatalf("恢复动作覆盖了人工修改: %+v", got)
	}

	r2 := NewDriverRegistry(dir)
	if err := r2.Load(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if _, ok := r2.Get(target.ID); !ok {
		t.Fatal("恢复后的条目未持久化")
	}
}

func TestDriverRegistry_LoadRejectsBadFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, driverFileName), []byte(`{"version":1,"items":[{"id":"x","vendor":"V","category":"nic","url":"http://a"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	r := NewDriverRegistry(dir)
	if err := r.Load(); err == nil {
		t.Fatal("非法存量文件应报错")
	}
}
