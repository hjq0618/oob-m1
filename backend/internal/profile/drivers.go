package profile

// 厂商驱动链接资料库（与 vendorprofiles.json 同目录、独立文件 vendor-drivers.json）。
//
// 只存「官方驱动下载入口 / 文档入口」，绝不存带 token 的直链、账号或口令；
// 内置目录随二进制 embed，首次加载灌入，删除后持久化不复活，另提供「恢复内置」。

import (
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const driverFileName = "vendor-drivers.json"

// CodeDriverInvalid / CodeDriverNotFound 是厂商驱动资料库的业务错误码。
const (
	CodeDriverInvalid  = "T-126"
	CodeDriverNotFound = "T-127"
)

// 允许的类别：网卡、存储（含 HBA/RAID）、综合（厂商整机驱动门户，同时覆盖两类）。
const (
	DriverCategoryNIC     = "nic"
	DriverCategoryStorage = "storage"
	DriverCategoryMixed   = "mixed"
)

//go:embed drivers_seed.json
var driverSeedRaw []byte

// DriverLink 是一条厂商驱动下载入口。
type DriverLink struct {
	ID          string `json:"id"`
	SeedKey     string `json:"seed_key,omitempty"` // 内置条目稳定键；手工条目为空
	Vendor      string `json:"vendor"`
	Category    string `json:"category"` // nic / storage / mixed
	Product     string `json:"product"`  // 产品系列/部件
	OSScope     string `json:"os_scope"`
	VersionNote string `json:"version_note"`
	URL         string `json:"url"` // 仅 https
	DocURL      string `json:"doc_url,omitempty"`
	Note        string `json:"note,omitempty"`
	Source      string `json:"source"` // builtin / manual
	UpdatedAt   string `json:"updated_at"`
}

// DriverDocument 是 vendor-drivers.json 顶层结构。
type DriverDocument struct {
	Version int          `json:"version"`
	Items   []DriverLink `json:"items"`
}

// DriverRegistry 是进程内驱动资料库（JSON 加载 + 原子写 + 校验）。
type DriverRegistry struct {
	mu  sync.RWMutex
	dir string
	doc DriverDocument
}

// NewDriverRegistry 构造资料库；dir 为空回退 ./data/profiles。
func NewDriverRegistry(dir string) *DriverRegistry {
	if dir == "" {
		dir = "./data/profiles"
	}
	return &DriverRegistry{dir: dir}
}

// Dir 返回目录。
func (r *DriverRegistry) Dir() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.dir
}

func seedDocument() (DriverDocument, error) {
	var doc DriverDocument
	if err := json.Unmarshal(driverSeedRaw, &doc); err != nil {
		return DriverDocument{}, fmt.Errorf("parse driver seed: %w", err)
	}
	if doc.Version == 0 {
		doc.Version = 1
	}
	for i := range doc.Items {
		doc.Items[i].Source = "builtin"
		if doc.Items[i].UpdatedAt == "" {
			doc.Items[i].UpdatedAt = "2026-11-29T00:00:00Z"
		}
	}
	if err := validateDriverDocument(doc); err != nil {
		return DriverDocument{}, err
	}
	return doc, nil
}

// Load 加载 JSON；文件缺失时灌入内置目录并落盘。
func (r *DriverRegistry) Load() error {
	p := filepath.Join(r.dir, driverFileName)
	b, err := os.ReadFile(p)
	if err != nil {
		if !os.IsNotExist(err) {
			return fmt.Errorf("read driver file: %w", err)
		}
		doc, serr := seedDocument()
		if serr != nil {
			return serr
		}
		if werr := r.writeDoc(doc); werr != nil {
			return werr
		}
		r.mu.Lock()
		r.doc = doc
		r.mu.Unlock()
		return nil
	}
	var doc DriverDocument
	if err := json.Unmarshal(b, &doc); err != nil {
		return fmt.Errorf("parse driver file: %w", err)
	}
	if doc.Version == 0 {
		doc.Version = 1
	}
	if doc.Items == nil {
		doc.Items = []DriverLink{}
	}
	for i := range doc.Items {
		if doc.Items[i].Source == "" {
			doc.Items[i].Source = "manual"
		}
		doc.Items[i] = normaliseDriverLink(doc.Items[i])
	}
	if err := validateDriverDocument(doc); err != nil {
		return err
	}
	r.mu.Lock()
	r.doc = doc
	r.mu.Unlock()
	return nil
}

// List 返回全部条目副本（按厂商、类别、产品排序）。
func (r *DriverRegistry) List() []DriverLink {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := append([]DriverLink(nil), r.doc.Items...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Vendor != out[j].Vendor {
			return out[i].Vendor < out[j].Vendor
		}
		if out[i].Category != out[j].Category {
			return out[i].Category < out[j].Category
		}
		return out[i].Product < out[j].Product
	})
	return out
}

// Get 返回指定条目副本。
func (r *DriverRegistry) Get(id string) (DriverLink, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, it := range r.doc.Items {
		if it.ID == id {
			return it, true
		}
	}
	return DriverLink{}, false
}

// Create 新增手工条目（source 恒为 manual）。
func (r *DriverRegistry) Create(in DriverLink) (DriverLink, error) {
	in.ID = "m-" + randomHex(8)
	in.SeedKey = ""
	in.Source = "manual"
	in.UpdatedAt = nowRFC3339()
	in = normaliseDriverLink(in)
	if err := validateDriverLink(in); err != nil {
		return DriverLink{}, err
	}
	err := r.mutate(func(doc *DriverDocument) error {
		doc.Items = append(doc.Items, in)
		return nil
	})
	return in, err
}

// Update 修改条目：ID/来源/seed_key 由服务端保留，客户端只改内容字段。
func (r *DriverRegistry) Update(id string, patch DriverLink) error {
	return r.mutate(func(doc *DriverDocument) error {
		for i := range doc.Items {
			if doc.Items[i].ID != id {
				continue
			}
			keep := doc.Items[i]
			patch.ID = keep.ID
			patch.SeedKey = keep.SeedKey
			patch.Source = keep.Source
			patch.UpdatedAt = nowRFC3339()
			patch = normaliseDriverLink(patch)
			if err := validateDriverLink(patch); err != nil {
				return err
			}
			doc.Items[i] = patch
			return nil
		}
		return newDriverErr(CodeDriverNotFound)
	})
}

// Delete 删除条目（内置条目也允许删；删后不因重启复活）。
func (r *DriverRegistry) Delete(id string) error {
	return r.mutate(func(doc *DriverDocument) error {
		out := doc.Items[:0]
		found := false
		for _, it := range doc.Items {
			if it.ID == id {
				found = true
				continue
			}
			out = append(out, it)
		}
		if !found {
			return newDriverErr(CodeDriverNotFound)
		}
		doc.Items = out
		return nil
	})
}

// RestoreBuiltin 补齐所有缺失的内置条目（按 seed_key 判断），返回新增条数。
func (r *DriverRegistry) RestoreBuiltin() (int, error) {
	seed, err := seedDocument()
	if err != nil {
		return 0, err
	}
	added := 0
	err = r.mutate(func(doc *DriverDocument) error {
		have := map[string]bool{}
		for _, it := range doc.Items {
			if it.SeedKey != "" {
				have[it.SeedKey] = true
			}
		}
		for _, it := range seed.Items {
			if have[it.SeedKey] {
				continue
			}
			doc.Items = append(doc.Items, it)
			added++
		}
		return nil
	})
	return added, err
}

func (r *DriverRegistry) mutate(fn func(*DriverDocument) error) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	doc := DriverDocument{Version: r.doc.Version, Items: append([]DriverLink(nil), r.doc.Items...)}
	if doc.Version == 0 {
		doc.Version = 1
	}
	if err := fn(&doc); err != nil {
		return err
	}
	if err := validateDriverDocument(doc); err != nil {
		return err
	}
	if err := r.writeDoc(doc); err != nil {
		return err
	}
	r.doc = doc
	return nil
}

func (r *DriverRegistry) writeDoc(doc DriverDocument) error {
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal driver doc: %w", err)
	}
	if err := os.MkdirAll(r.dir, dirPerm); err != nil {
		return fmt.Errorf("mkdir driver dir: %w", err)
	}
	tmp := filepath.Join(r.dir, driverFileName+".tmp")
	if err := os.WriteFile(tmp, raw, filePerm); err != nil {
		return fmt.Errorf("write driver tmp: %w", err)
	}
	if err := os.Chmod(tmp, filePerm); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("chmod driver tmp: %w", err)
	}
	if err := os.Rename(tmp, filepath.Join(r.dir, driverFileName)); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("rename driver file: %w", err)
	}
	return nil
}

// DriverError 携带业务错误码。
type DriverError struct{ Code string }

func (e *DriverError) Error() string { return "driver error: " + e.Code }

func newDriverErr(code string) error { return &DriverError{Code: code} }

// IsDriverError 判断错误是否为资料库业务错误。
func IsDriverError(err error) bool {
	_, ok := err.(*DriverError)
	return ok
}

// DriverErrorCode 返回业务错误码（非业务错误返回空）。
func DriverErrorCode(err error) string {
	if e, ok := err.(*DriverError); ok {
		return e.Code
	}
	return ""
}

func normaliseDriverLink(it DriverLink) DriverLink {
	it.Vendor = strings.TrimSpace(it.Vendor)
	it.Category = strings.ToLower(strings.TrimSpace(it.Category))
	it.Product = strings.TrimSpace(it.Product)
	it.OSScope = strings.TrimSpace(it.OSScope)
	it.VersionNote = strings.TrimSpace(it.VersionNote)
	it.URL = strings.TrimSpace(it.URL)
	it.DocURL = strings.TrimSpace(it.DocURL)
	it.Note = strings.TrimSpace(it.Note)
	return it
}

func validateDriverDocument(doc DriverDocument) error {
	ids := map[string]bool{}
	seeds := map[string]bool{}
	for _, it := range doc.Items {
		if err := validateDriverLink(it); err != nil {
			return err
		}
		if ids[it.ID] {
			return newDriverErr(CodeDriverInvalid)
		}
		ids[it.ID] = true
		if it.SeedKey != "" {
			if seeds[it.SeedKey] {
				return newDriverErr(CodeDriverInvalid)
			}
			seeds[it.SeedKey] = true
		}
	}
	return nil
}

func validateDriverLink(it DriverLink) error {
	if strings.TrimSpace(it.ID) == "" || len(it.ID) > 64 {
		return newDriverErr(CodeDriverInvalid)
	}
	if t := strings.TrimSpace(it.Vendor); t == "" || len([]rune(t)) > 64 {
		return newDriverErr(CodeDriverInvalid)
	}
	switch it.Category {
	case DriverCategoryNIC, DriverCategoryStorage, DriverCategoryMixed:
	default:
		return newDriverErr(CodeDriverInvalid)
	}
	for _, f := range []struct {
		v   string
		max int
	}{
		{it.Product, 128}, {it.OSScope, 128}, {it.VersionNote, 128}, {it.Note, 300},
	} {
		if len([]rune(f.v)) > f.max {
			return newDriverErr(CodeDriverInvalid)
		}
	}
	if !validHTTPS(it.URL) {
		return newDriverErr(CodeDriverInvalid)
	}
	if it.DocURL != "" && !validHTTPS(it.DocURL) {
		return newDriverErr(CodeDriverInvalid)
	}
	if it.Source != "builtin" && it.Source != "manual" {
		return newDriverErr(CodeDriverInvalid)
	}
	return nil
}

func validHTTPS(raw string) bool {
	s := strings.TrimSpace(raw)
	if len(s) == 0 || len(s) > 512 {
		return false
	}
	u, err := url.Parse(s)
	if err != nil {
		return false
	}
	if u.Scheme != "https" || u.Host == "" || u.User != nil {
		return false
	}
	return true
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func nowRFC3339() string { return time.Now().UTC().Format(time.RFC3339) }
