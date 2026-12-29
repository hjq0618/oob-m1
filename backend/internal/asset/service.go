package asset

import (
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"oob-m1/internal/cred"
	"oob-m1/internal/store"
)

// 对外暴露 store 的只读类型别名，保证 web 层不直接依赖 store 包细节。
type (
	ListQuery = store.ListQuery
	Stats     = store.Stats
)

// Service 是资产业务编排：校验 → 凭据加密 → 事务写入 → 唯一键幂等。
// 事务边界：Create / Update / Delete / ImportCSV 逐行写入均显式开启事务；
// 加密失败或写失败即回滚，整条不入库。
type Service struct {
	db     *sql.DB
	cipher *cred.Cipher
}

func NewService(db *sql.DB, cipher *cred.Cipher) *Service {
	return &Service{db: db, cipher: cipher}
}

// WriteResult 是写操作的统一结果。Code 只承载模板化错误码，不含输入值。
type WriteResult struct {
	OK          bool
	ID          int64
	FieldErrors FieldErrors
	Code        string
}

func toWrite(c Clean, enc string) store.AssetWrite {
	return store.AssetWrite{
		Name: c.Name, BMCIp: c.BMCIp, Protocol: c.Protocol,
		Vendor: c.Vendor, Username: c.Username, Group: c.Group, Tags: c.Tags,
		Port: c.Port, PasswordEnc: enc, SetPassword: enc != "",
	}
}

func since(start time.Time) int64 { return time.Since(start).Milliseconds() }

func logWrite(action string, code string, result string, id int64, bmcIP string, start time.Time) {
	// 允许字段：code / action / asset_id / bmc_ip / result / duration_ms / msg。
	// 禁止：username 值、口令、密文、主密钥、请求体、DB 路径、CSRF token。
	slog.Info("asset write", "code", code, "action", action, "asset_id", id,
		"bmc_ip", bmcIP, "result", result, "duration_ms", since(start))
}

// encryptIfAny 只把明文口令留在请求内存；返回密文，失败返回通用脱敏错误码。
func (s *Service) encryptIfAny(plain, action string) (string, bool) {
	if plain == "" {
		return "", true
	}
	enc, err := s.cipher.Encrypt(plain)
	if err != nil {
		slog.Error("credential encryption failed", "code", "E-CRYPTO", "action", action, "result", "fail")
		return "", false
	}
	return enc, true
}

// Create 新增资产（E-09）。
func (s *Service) Create(in Input) WriteResult {
	start := time.Now()
	c, ferrs := Validate(in)
	if len(ferrs) > 0 {
		logWrite("create", "E-VALIDATION", "fail", 0, "", start)
		return WriteResult{FieldErrors: ferrs}
	}
	enc, ok := s.encryptIfAny(c.Password, "create")
	if !ok {
		return WriteResult{Code: CodeT22}
	}
	tx, err := s.db.Begin()
	if err != nil {
		slog.Error("begin transaction failed", "code", "E-DB", "action", "create", "result", "fail")
		return WriteResult{Code: CodeT22}
	}
	defer func() { _ = tx.Rollback() }()

	id, err := store.Insert(tx, toWrite(c, enc))
	if errors.Is(err, store.ErrDuplicateBMCIp) {
		logWrite("create", "E-DB", "fail", 0, c.BMCIp, start)
		return WriteResult{Code: CodeT03}
	}
	if err != nil {
		slog.Error("insert failed", "code", "E-DB", "action", "create", "result", "fail")
		return WriteResult{Code: CodeT22}
	}
	if err := tx.Commit(); err != nil {
		slog.Error("commit failed", "code", "E-DB", "action", "create", "result", "fail")
		return WriteResult{Code: CodeT22}
	}
	logWrite("create", "E-DB", "ok", id, c.BMCIp, start)
	return WriteResult{OK: true, ID: id}
}

// Update 编辑资产（E-10）。password 留空 = 保持原 password_enc 逐字节不变。
func (s *Service) Update(id int64, in Input) WriteResult {
	start := time.Now()
	c, ferrs := Validate(in)
	if len(ferrs) > 0 {
		logWrite("update", "E-VALIDATION", "fail", id, "", start)
		return WriteResult{FieldErrors: ferrs}
	}
	tx, err := s.db.Begin()
	if err != nil {
		slog.Error("begin transaction failed", "code", "E-DB", "action", "update", "result", "fail")
		return WriteResult{Code: CodeT22}
	}
	defer func() { _ = tx.Rollback() }()

	_, found, err := store.Get(tx, id)
	if err != nil {
		slog.Error("lookup failed", "code", "E-DB", "action", "update", "result", "fail")
		return WriteResult{Code: CodeT22}
	}
	if !found {
		return WriteResult{Code: CodeT12}
	}

	enc, ok := s.encryptIfAny(c.Password, "update")
	if !ok {
		return WriteResult{Code: CodeT22}
	}
	w := toWrite(c, enc)
	w.SetPassword = c.Password != "" // 空口令 → UPDATE 中完全不出现 password_enc 列

	updated, err := store.Update(tx, id, w)
	if errors.Is(err, store.ErrDuplicateBMCIp) {
		return WriteResult{Code: CodeT03}
	}
	if err != nil {
		slog.Error("update failed", "code", "E-DB", "action", "update", "result", "fail")
		return WriteResult{Code: CodeT22}
	}
	if !updated {
		return WriteResult{Code: CodeT12}
	}
	if err := tx.Commit(); err != nil {
		slog.Error("commit failed", "code", "E-DB", "action", "update", "result", "fail")
		return WriteResult{Code: CodeT22}
	}
	logWrite("update", "E-DB", "ok", id, c.BMCIp, start)
	return WriteResult{OK: true, ID: id}
}

// Delete 物理删除（E-12），不可恢复；返回是否命中目标 id。
func (s *Service) Delete(id int64) (bool, error) {
	start := time.Now()
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	deleted, err := store.Delete(tx, id)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	logWrite("delete", "E-DB", "ok", id, "", start)
	return deleted, nil
}

// 以下为只读查询的薄封装，web 层不直接接触 store 原始行。
func (s *Service) List(q ListQuery) ([]AssetView, int, error) { return store.List(s.db, q) }
func (s *Service) Get(id int64) (AssetView, bool, error)      { return store.Get(s.db, id) }
func (s *Service) Stats() (Stats, error)                      { return store.StatsOf(s.db) }
func (s *Service) FilterOptions() ([]string, []string, error) { return store.FilterOptions(s.db) }
