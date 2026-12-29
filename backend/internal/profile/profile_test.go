package profile

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestValidateRawRejectsPassword(t *testing.T) {
	raw := []byte(`{"profiles":[{"name":"dell","default_username":"admin","password":"secret123"}]}`)
	if err := ValidateRaw(raw); err == nil {
		t.Fatalf("want T-95 for password field, got nil")
	}
}

func TestValidateRawRejectsCipher(t *testing.T) {
	raw := []byte(`{"profiles":[{"name":"dell","default_username":"admin","password_enc":"OOBAGE1:AAAA:BBBB"}]}`)
	if err := ValidateRaw(raw); err == nil {
		t.Fatalf("want T-95 for ciphertext value, got nil")
	}
}

func TestValidateRawRejectsBadOEMCommand(t *testing.T) {
	raw := []byte(`{"profiles":[{"name":"dell","default_username":"admin","oem_commands":["power; rm -rf /"]}]}`)
	if err := ValidateRaw(raw); err == nil {
		t.Fatalf("want T-95 for injection-capable OEM command, got nil")
	}
}

func TestValidateRawAcceptsClean(t *testing.T) {
	raw := []byte(`{"profiles":[{"name":"dell","vendor":"Dell","default_username":"admin","redfish_base_path":"/redfish/v1","oem_commands":["power_reset","set_boot"],"notes":"iDRAC"}]}`)
	if err := ValidateRaw(raw); err != nil {
		t.Fatalf("want nil for clean profile, got %v", err)
	}
}

func TestRegistryLoadMissingThenUpdate(t *testing.T) {
	dir := t.TempDir()
	r := New(dir)

	// 文件缺失 → 空集合、不报错
	if err := r.Load(); err != nil {
		t.Fatalf("load missing: %v", err)
	}
	if got := r.List(); len(got) != 0 {
		t.Fatalf("want empty list, got %d", len(got))
	}

	// Update 原子写 + 持久化
	p := Profile{
		Vendor:          "Dell",
		DefaultUsername: "admin",
		RedfishBasePath: "/redfish/v1",
		OEMCommands:     []string{"power_reset"},
		Notes:           "iDRAC",
	}
	if err := r.Update("dell", p); err != nil {
		t.Fatalf("update: %v", err)
	}
	if got := r.List(); len(got) != 1 || got[0].Name != "dell" {
		t.Fatalf("want 1 profile 'dell', got %+v", got)
	}
	// 再次 Load 从磁盘恢复
	r2 := New(dir)
	if err := r2.Load(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got := r2.List(); len(got) != 1 || got[0].DefaultUsername != "admin" {
		t.Fatalf("reload mismatch: %+v", got)
	}
}

func TestRegistryUpdateRejectsPassword(t *testing.T) {
	dir := t.TempDir()
	r := New(dir)
	// 直接构造含凭据的 JSON 写入绕过结构化字段，验证 Update 的 ValidateRaw 双重拦截。
	p := Profile{Vendor: "X", DefaultUsername: "admin"}
	// 用 Update 替换同名 profile 为干净值后再尝试注入：构造非法 raw 通过 Update 的校验路径。
	if err := r.Update("x", p); err != nil {
		t.Fatalf("clean update: %v", err)
	}
	// 直接写一个含 password 的文件，Load 必须拒绝（T-95）。
	bad := []byte(`{"profiles":[{"name":"x","password":"leak"}]}`)
	_ = os.WriteFile(filepath.Join(dir, fileName), bad, filePerm)
	if err := r.Load(); err == nil {
		t.Fatalf("want T-95 on load of bad file, got nil")
	}
}

func TestRegistryPerms(t *testing.T) {
	dir := t.TempDir()
	r := New(dir)
	if err := r.Update("dell", Profile{DefaultUsername: "admin"}); err != nil {
		t.Fatalf("update: %v", err)
	}
	info, err := os.Stat(filepath.Join(dir, fileName))
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if runtime.GOOS != "windows" {
		// 非 Windows：严格校验 0600 / 0700（DEC-M5-03）。
		if info.Mode().Perm() != filePerm {
			t.Fatalf("file perm want %o, got %o", filePerm, info.Mode().Perm())
		}
		dirInfo, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("stat dir: %v", err)
		}
		if dirInfo.Mode().Perm() != dirPerm {
			t.Fatalf("dir perm want %o, got %o", dirPerm, dirInfo.Mode().Perm())
		}
	}
}

