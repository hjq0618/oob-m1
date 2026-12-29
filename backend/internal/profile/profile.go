// Package profile 实现 M5 厂商 Profile 注册表（stdlib encoding/json 文件，零 schema / 零表）。
//
// 设计裁定（DEC-M5-03 / DEC-M5-08 / 26 §5.2 / 27 §7）：
//   - 厂商 Profile 存于 <data>/profiles/vendorprofiles.json，目录 0700 / 文件 0600，
//     与凭据库物理隔离；绝不存真实口令。
//   - 默认账号仅 default_username 提示（绝不解密 password_enc）；OEM 命令表为固定字节白名单。
//   - T-95：保存/加载前双重拦截任何凭据字段（password/secret/credential/key/token…）或密文（OOBAGE 前缀）。
//   - **绝不 import internal/cred、绝不调用 Decrypt / CredentialOf**；本包不触碰任何密文。
package profile

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// Profile 是单个厂商 Profile。不含任何密文字段。
type Profile struct {
	Name            string   `json:"name"`
	Vendor          string   `json:"vendor"`
	DefaultUsername string   `json:"default_username"` // 提示，非口令
	RedfishBasePath string   `json:"redfish_base_path"`
	OEMCommands     []string `json:"oem_commands"` // 固定字节白名单
	Notes           string   `json:"notes"`
}

// Document 是 vendorprofiles.json 的顶层结构。
type Document struct {
	Profiles []Profile `json:"profiles"`
}

// ProfileError 携带业务错误码（T-95）。
type ProfileError struct{ Code string }

func (e *ProfileError) Error() string { return "profile error: " + e.Code }

// NewErr 构造带业务码的 ProfileError。
func NewErr(code string) error { return &ProfileError{Code: code} }

// CodeProfileInvalid 是 T-95（含明文口令 / 密文 / 非法 OEM 命令）的错误码。
const CodeProfileInvalid = "T-95"

// forbiddenKeys 是 T-95 禁含凭据字段（精确小写匹配；default_username 为合法提示，不在此列）。
var forbiddenKeys = map[string]bool{
	"password": true, "password_enc": true, "passwd": true, "pwd": true,
	"secret": true, "secret_key": true, "credential": true, "credentials": true,
	"api_key": true, "apikey": true, "private_key": true, "privatekey": true,
	"token": true, "token_value": true,
}

// oemCmdRe 是 OEM 命令的「固定字节白名单」：仅允许字母/数字/下划线/连字符，长度 1–64。
// 直接拒绝任何含注入能力字节（空格、引号、分号、路径分隔符等）的命令。
var oemCmdRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

const (
	fileName = "vendorprofiles.json"
	filePerm = 0600
	dirPerm  = 0700
)

// Registry 是厂商 Profile 的进程内注册表（JSON 加载 + 原子写 + 校验）。
type Registry struct {
	mu  sync.RWMutex
	dir string
	doc Document
}

// New 构造注册表；dir 为空时回退默认 ./data/profiles。
func New(dir string) *Registry {
	if dir == "" {
		dir = "./data/profiles"
	}
	return &Registry{dir: dir}
}

// Dir 返回当前 Profile 目录。
func (r *Registry) Dir() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.dir
}

// Load 加载 JSON 文件；缺失则回退空集合（不报错）。绝不加载/解密任何密文。
func (r *Registry) Load() error {
	p := filepath.Join(r.dir, fileName)
	b, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			r.mu.Lock()
			r.doc = Document{Profiles: []Profile{}}
			r.mu.Unlock()
			return nil
		}
		return fmt.Errorf("read profile file: %w", err)
	}
	if err := ValidateRaw(b); err != nil {
		return err
	}
	var doc Document
	if err := json.Unmarshal(b, &doc); err != nil {
		return fmt.Errorf("parse profile file: %w", err)
	}
	if doc.Profiles == nil {
		doc.Profiles = []Profile{}
	}
	if err := Validate(doc); err != nil {
		return err
	}
	r.mu.Lock()
	r.doc = doc
	r.mu.Unlock()
	return nil
}

// ValidateRaw 是 T-95 第一道拦截：扫描原始 JSON 顶层每个 profile 的键名与值。
// 拒绝任何凭据键（forbiddenKeys）或含密文前缀（OOBAGE）的值。
func ValidateRaw(raw []byte) error {
	var doc struct {
		Profiles []map[string]json.RawMessage `json:"profiles"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("parse profile json: %w", err)
	}
	for _, p := range doc.Profiles {
		for k, v := range p {
			if forbiddenKeys[strings.ToLower(k)] {
				return NewErr(CodeProfileInvalid)
			}
			if looksLikeCipher(v) {
				return NewErr(CodeProfileInvalid)
			}
		}
		if rawCmds, ok := p["oem_commands"]; ok {
			var cmds []string
			if err := json.Unmarshal(rawCmds, &cmds); err == nil {
				for _, c := range cmds {
					if !oemCmdRe.MatchString(c) {
						return NewErr(CodeProfileInvalid)
					}
				}
			}
		}
	}
	return nil
}

// looksLikeCipher 判断原始 JSON 值（去引号后）是否以密文版本头 OOBAGE 开头。
func looksLikeCipher(v json.RawMessage) bool {
	s := strings.TrimSpace(string(v))
	s = strings.Trim(s, `"`)
	return strings.HasPrefix(s, "OOBAGE")
}

// Validate 是 T-95 第二道拦截：对结构化 Document 做 OEM 命令白名单校验。
func Validate(doc Document) error {
	for _, p := range doc.Profiles {
		for _, c := range p.OEMCommands {
			if !oemCmdRe.MatchString(c) {
				return NewErr(CodeProfileInvalid)
			}
		}
	}
	return nil
}

// List 返回全部 Profile 副本（不含任何凭据值；default_username 仅为提示）。
func (r *Registry) List() []Profile {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Profile, len(r.doc.Profiles))
	copy(out, r.doc.Profiles)
	return out
}

// Get 返回指定 Profile 副本（不存在返回零值与 false）。
func (r *Registry) Get(name string) (Profile, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, p := range r.doc.Profiles {
		if p.Name == name {
			return p, true
		}
	}
	return Profile{}, false
}

// Update 原子写：temp + rename，目录 0700 / 文件 0600；写入前再校验（T-95 双重拦截）。
func (r *Registry) Update(name string, p Profile) error {
	p.Name = name

	r.mu.RLock()
	doc := r.doc
	r.mu.RUnlock()
	found := false
	for i := range doc.Profiles {
		if doc.Profiles[i].Name == name {
			doc.Profiles[i] = p
			found = true
			break
		}
	}
	if !found {
		doc.Profiles = append(doc.Profiles, p)
	}

	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal profile doc: %w", err)
	}
	if err := ValidateRaw(raw); err != nil {
		return err
	}
	if err := Validate(doc); err != nil {
		return err
	}

	if err := os.MkdirAll(r.dir, dirPerm); err != nil {
		return fmt.Errorf("mkdir profile dir: %w", err)
	}
	tmp := filepath.Join(r.dir, fileName+".tmp")
	if err := os.WriteFile(tmp, raw, filePerm); err != nil {
		return fmt.Errorf("write profile tmp: %w", err)
	}
	if err := os.Chmod(tmp, filePerm); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("chmod profile tmp: %w", err)
	}
	final := filepath.Join(r.dir, fileName)
	if err := os.Rename(tmp, final); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("rename profile file: %w", err)
	}
	r.mu.Lock()
	r.doc = doc
	r.mu.Unlock()
	return nil
}

// Delete 删除指定 Profile（原子写；不存在返回 T-100）。绝不删除凭据。
func (r *Registry) Delete(name string) error {
	r.mu.RLock()
	doc := r.doc
	r.mu.RUnlock()
	idx := -1
	for i := range doc.Profiles {
		if doc.Profiles[i].Name == name {
			idx = i
			break
		}
	}
	if idx < 0 {
		return NewErr(CodeProfileNotFound)
	}
	doc.Profiles = append(doc.Profiles[:idx], doc.Profiles[idx+1:]...)
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal profile doc: %w", err)
	}
	if err := os.MkdirAll(r.dir, dirPerm); err != nil {
		return fmt.Errorf("mkdir profile dir: %w", err)
	}
	tmp := filepath.Join(r.dir, fileName+".tmp")
	if err := os.WriteFile(tmp, raw, filePerm); err != nil {
		return fmt.Errorf("write profile tmp: %w", err)
	}
	if err := os.Chmod(tmp, filePerm); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("chmod profile tmp: %w", err)
	}
	final := filepath.Join(r.dir, fileName)
	if err := os.Rename(tmp, final); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("rename profile file: %w", err)
	}
	r.mu.Lock()
	r.doc = doc
	r.mu.Unlock()
	return nil
}

// OEMCommandAllowed 判定单个 OEM 命令是否在固定字节白名单内（DEC-M5-03）。
func OEMCommandAllowed(cmd string) bool {
	return oemCmdRe.MatchString(cmd)
}

// CodeProfileNotFound 是 T-100（Profile 不存在 / 已被删除）。
const CodeProfileNotFound = "T-100"
