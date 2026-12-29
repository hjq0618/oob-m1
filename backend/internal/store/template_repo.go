package store

// template_repo.go —— Wave1 装机配置模板持久化（003_add_templates）。
//
// 安全口径（沿用 asset_repo.go）：
//   - 全部 SQL 参数化；kind/name 只作为绑定参数进入语句，绝不拼接进 SQL 文本。
//   - 列投影固定为 templateCols（等价白名单），不使用 SELECT *。
//   - 时间为显式 UTC RFC3339（nowUTC 与 asset_repo 同源），无数据库隐式默认值。
//   - 本仓库只持有调用方传入的 *sql.DB，不打开 / 关闭连接，生命周期由 main 管理。

import (
	"database/sql"
	"errors"
	"fmt"
)

var (
	// ErrTemplateNotFound 表示按 id 未找到模板（Get / Update / Delete 共用）。
	ErrTemplateNotFound = errors.New("store: install template not found")
	// ErrTemplateDuplicateName 表示模板名冲突（name 为全局 UNIQUE）。
	ErrTemplateDuplicateName = errors.New("store: install template name already exists")
)

// TemplateRow 是 install_templates 的对外行模型（无敏感字段）。
type TemplateRow struct {
	ID          int64
	Kind        string
	Name        string
	Body        string
	Description string
	CreatedAt   string
	UpdatedAt   string
}

// templateCols 是 repo 层唯一允许的列投影；COALESCE 把可空文本收敛为空串，
// 让上层 JSON / 表单回填直接消费，无需处理 sql.NullString。
const templateCols = `id, kind, name, COALESCE(body, ''), COALESCE(description, ''), created_at, updated_at`

// TemplateRepo 是 install_templates 的持久化入口。
type TemplateRepo struct {
	db *sql.DB
}

// NewTemplateRepo 构造模板仓库；db 由调用方持有并负责关闭。
func NewTemplateRepo(db *sql.DB) *TemplateRepo {
	return &TemplateRepo{db: db}
}

func scanTemplate(s scanner) (TemplateRow, error) {
	var v TemplateRow
	if err := s.Scan(&v.ID, &v.Kind, &v.Name, &v.Body, &v.Description, &v.CreatedAt, &v.UpdatedAt); err != nil {
		return TemplateRow{}, err
	}
	return v, nil
}

// List 返回全部模板（kind 为空）或指定 kind 的模板，按 id ASC 稳定排序。
func (r *TemplateRepo) List(kind string) ([]TemplateRow, error) {
	q := "SELECT " + templateCols + " FROM install_templates"
	args := make([]any, 0, 1)
	if kind != "" {
		q += " WHERE kind = ?"
		args = append(args, kind)
	}
	q += " ORDER BY id ASC"
	rows, err := r.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("list templates: %w", err)
	}
	defer rows.Close()
	out := make([]TemplateRow, 0)
	for rows.Next() {
		v, err := scanTemplate(rows)
		if err != nil {
			return nil, fmt.Errorf("scan template: %w", err)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// Get 按 id 取单条模板；未找到返回 ErrTemplateNotFound（可用 errors.Is 判定）。
func (r *TemplateRepo) Get(id int64) (TemplateRow, error) {
	v, err := scanTemplate(r.db.QueryRow("SELECT "+templateCols+" FROM install_templates WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return TemplateRow{}, ErrTemplateNotFound
	}
	if err != nil {
		return TemplateRow{}, fmt.Errorf("get template: %w", err)
	}
	return v, nil
}

// Create 新建模板；created_at / updated_at 显式取 UTC RFC3339。
func (r *TemplateRepo) Create(kind, name, body, description string) (int64, error) {
	const q = `INSERT INTO install_templates
		(kind, name, body, description, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)`
	now := nowUTC()
	res, err := r.db.Exec(q, kind, name, nullString(body), nullString(description), now, now)
	if isUniqueErr(err) {
		return 0, ErrTemplateDuplicateName
	}
	if err != nil {
		return 0, fmt.Errorf("insert template: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("insert template id: %w", err)
	}
	return id, nil
}

// Update 全量更新可写字段并刷新 updated_at；未找到返回 ErrTemplateNotFound。
func (r *TemplateRepo) Update(id int64, kind, name, body, description string) error {
	const q = `UPDATE install_templates
		SET kind = ?, name = ?, body = ?, description = ?, updated_at = ?
		WHERE id = ?`
	res, err := r.db.Exec(q, kind, name, nullString(body), nullString(description), nowUTC(), id)
	if isUniqueErr(err) {
		return ErrTemplateDuplicateName
	}
	if err != nil {
		return fmt.Errorf("update template: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("update template rows: %w", err)
	}
	if n == 0 {
		return ErrTemplateNotFound
	}
	return nil
}

// Delete 物理删除模板；未找到返回 ErrTemplateNotFound。
func (r *TemplateRepo) Delete(id int64) error {
	res, err := r.db.Exec("DELETE FROM install_templates WHERE id = ?", id)
	if err != nil {
		return fmt.Errorf("delete template: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete template rows: %w", err)
	}
	if n == 0 {
		return ErrTemplateNotFound
	}
	return nil
}
