package store

// iso_meta_repo.go —— 介质 OS 元数据（006_add_iso_meta）。
//
// 口径（沿用 template_repo.go）：
//   - 全部 SQL 参数化，固定列投影，不用 SELECT *；
//   - 只存检测结果（build / version / display / source / detected_at），绝不存路径或凭据；
//   - version 是「可直接进菜单/应答的版本记号」（6.10 / V10 / 24.04.5 / 2019），
//     display 是人可读展示名，两者分开；version 为空表示待补版本（source=manual 时必有值）。
//   - source 的应用层白名单由调用方（pxe 层）保证，本仓库只做存取。

import (
	"database/sql"
	"errors"
	"fmt"
)

// 检测来源取值（应用层白名单，落库前必须命中其一）。
const (
	ISOMetaSourceWIMXML        = "wim-xml"
	ISOMetaSourceFilenameGuess = "filename-guess"
	ISOMetaSourceManual        = "manual"
	// Linux 介质的三类「实测」来源（与 wim-xml 同级，都是介质内文件里读出的机器事实）。
	ISOMetaSourceTreeInfo  = "treeinfo"
	ISOMetaSourceOSRelease = "os-release"
	ISOMetaSourceDiskInfo  = "disk-info"
)

// ErrISOMetaNotFound 表示该 sha12 尚无检测记录。
var ErrISOMetaNotFound = errors.New("store: iso meta not found")

// ISOMetaRow 是 iso_meta 的对外行模型。
type ISOMetaRow struct {
	Sha12      string
	Build      int64
	Version    string
	Display    string
	Source     string
	DetectedAt string
}

const isoMetaCols = `iso_sha12, build, version, display, source, detected_at`

// ISOMetaRepo 是 iso_meta 的持久化入口。
type ISOMetaRepo struct {
	db *sql.DB
}

// NewISOMetaRepo 构造介质元数据仓库；db 由调用方持有。
func NewISOMetaRepo(db *sql.DB) *ISOMetaRepo { return &ISOMetaRepo{db: db} }

// Upsert 写入或覆盖一条检测结果（同一介质重新检测时直接替换）。
func (r *ISOMetaRepo) Upsert(v ISOMetaRow) error {
	const q = `INSERT INTO iso_meta (iso_sha12, build, version, display, source, detected_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(iso_sha12) DO UPDATE SET
			build = excluded.build,
			version = excluded.version,
			display = excluded.display,
			source = excluded.source,
			detected_at = excluded.detected_at`
	if _, err := r.db.Exec(q, v.Sha12, v.Build, v.Version, v.Display, v.Source, v.DetectedAt); err != nil {
		return fmt.Errorf("upsert iso meta: %w", err)
	}
	return nil
}

// Get 按 sha12 取一条；未找到返回 ErrISOMetaNotFound。
func (r *ISOMetaRepo) Get(sha12 string) (ISOMetaRow, error) {
	var v ISOMetaRow
	err := r.db.QueryRow("SELECT "+isoMetaCols+" FROM iso_meta WHERE iso_sha12 = ?", sha12).
		Scan(&v.Sha12, &v.Build, &v.Version, &v.Display, &v.Source, &v.DetectedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ISOMetaRow{}, ErrISOMetaNotFound
	}
	if err != nil {
		return ISOMetaRow{}, fmt.Errorf("get iso meta: %w", err)
	}
	return v, nil
}

// List 返回全部检测记录，按 sha12 稳定排序（页面批量渲染用）。
func (r *ISOMetaRepo) List() ([]ISOMetaRow, error) {
	rows, err := r.db.Query("SELECT " + isoMetaCols + " FROM iso_meta ORDER BY iso_sha12 ASC")
	if err != nil {
		return nil, fmt.Errorf("list iso meta: %w", err)
	}
	defer rows.Close()
	out := make([]ISOMetaRow, 0)
	for rows.Next() {
		var v ISOMetaRow
		if err := rows.Scan(&v.Sha12, &v.Build, &v.Version, &v.Display, &v.Source, &v.DetectedAt); err != nil {
			return nil, fmt.Errorf("scan iso meta: %w", err)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
