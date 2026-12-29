// Package store 封装 modernc.org/sqlite（纯 Go，无 CGO）。
// 红线：显式列白名单投影、禁 SELECT *、值参数化、排序标识符白名单常量映射；
// store 不认识 age / 口令语义，只把 password_enc 当不透明 TEXT。
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

var (
	// ErrDuplicateBMCIp：UNIQUE(bmc_ip) 冲突，由 service 转 T-03 / CSV skip。
	ErrDuplicateBMCIp = errors.New("duplicate bmc_ip")
	// ErrNotFound：目标 id 不存在。
	ErrNotFound = errors.New("asset not found")
)

// DSN 按冻结口径构造：单连接、busy_timeout 5s、journal_mode=DELETE、foreign_keys=ON。
// 注意：journal_mode 不得在事务内切换，故由连接级 _pragma 提供。
func DSN(path string) string {
	p := strings.ReplaceAll(path, "\\", "/")
	return "file:" + p + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(DELETE)&_pragma=foreign_keys(1)"
}

// Open 打开（必要时创建）数据库文件，尽力收紧为 0600，并验证可读可写。
func Open(path string) (*sql.DB, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("empty db path")
	}
	if strings.ContainsAny(path, "?#") {
		return nil, errors.New("db path contains reserved DSN characters")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create db directory: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open db file: %w", err)
	}
	if err := f.Close(); err != nil {
		return nil, fmt.Errorf("close db file: %w", err)
	}
	// Windows 忽略 POSIX perm，属「尽力 0600」，不因此拒绝启动。
	_ = os.Chmod(path, 0o600)

	db, err := sql.Open("sqlite", DSN(path))
	if err != nil {
		return nil, fmt.Errorf("sql open: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("db ping: %w", err)
	}
	var mode string
	if err := db.QueryRow("PRAGMA journal_mode;").Scan(&mode); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("read journal_mode: %w", err)
	}
	// 可写性探测（不改动任何业务数据）。
	if _, err := db.Exec("PRAGMA user_version;"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("db not writable: %w", err)
	}
	return db, nil
}

// DB 是 *sql.DB 与 *sql.Tx 的共同子集，便于 service 层显式事务边界。
type DB interface {
	Exec(query string, args ...any) (sql.Result, error)
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}
