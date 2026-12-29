package store

import (
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// selectCols 是 repo 层对外唯一允许的列投影（契约 §2.3）。
// 严禁 SELECT *：password_enc 只作为 CASE 判定输入，绝不作为投影列输出。
const selectCols = `id, name, bmc_ip, protocol, vendor, username, asset_group, tags, port,
       probe_status, last_probe_at, created_at, updated_at,
       CASE WHEN password_enc IS NOT NULL AND password_enc <> '' THEN 1 ELSE 0 END AS has_credential`

// AssetView 是对外白名单模型。绝不含 password / password_enc 字段。
// 所有 NULL 一律收敛为空串，模板 / CSV / JSON 可直接消费，不接触原始行。
type AssetView struct {
	ID              int64
	Name            string
	BMCIp           string
	Protocol        string
	Vendor          string
	Username        string
	Group           string // 对外名 group ↔ 物理列 asset_group
	Tags            string
	Port            string // "" 表示未设置（不回写协议推导端口）
	ProbeStatus     string
	LastProbeAt     string
	CreatedAt       string
	UpdatedAt       string
	HasCredential   bool
	CredentialLabel string // 已设置 / 未设置
}

// AssetWrite 是写模型。SetPassword=false 时 UPDATE 不含 password_enc 列
// （编辑态口令留空 = 保持原密文逐字节不变）。
type AssetWrite struct {
	Name        string
	BMCIp       string
	Protocol    string
	Vendor      string
	Username    string
	Group       string
	Tags        string
	Port        *int
	PasswordEnc string
	SetPassword bool
}

// ListQuery 是 E-05 / E-15 的筛选、排序、分页参数。全部值参数化。
type ListQuery struct {
	Group    string
	Tag      string
	Protocol string
	Q        string
	Sort     string
	Page     int
	Size     int
}

// sortWhitelist：SQL 标识符无法参数化，白名单常量映射是唯一防线（AC-23）。
// 恒附 ", id DESC"；未命中（含注入串）一律回退默认。
var sortWhitelist = map[string]string{
	"updated_at_desc": "updated_at DESC, id DESC",
	"updated_at_asc":  "updated_at ASC, id DESC",
	"name_asc":        "name ASC, id DESC",
	"name_desc":       "name DESC, id DESC",
	"bmc_ip_asc":      "bmc_ip ASC, id DESC",
	"bmc_ip_desc":     "bmc_ip DESC, id DESC",
}

func orderBy(sortKey string) string {
	if s, ok := sortWhitelist[sortKey]; ok {
		return s
	}
	return sortWhitelist["updated_at_desc"]
}

// NormalizeQuery 收敛分页与筛选参数，避免异常值进入 SQL。
func NormalizeQuery(q ListQuery) ListQuery {
	if q.Page < 1 {
		q.Page = 1
	}
	if q.Size < 1 || q.Size > 100 {
		q.Size = 20
	}
	if len(q.Group) > 64 {
		q.Group = q.Group[:64]
	}
	if len(q.Tag) > 64 {
		q.Tag = q.Tag[:64]
	}
	if len(q.Q) > 128 {
		q.Q = q.Q[:128]
	}
	if q.Protocol != "IPMI" && q.Protocol != "Redfish" {
		q.Protocol = ""
	}
	return q
}

func buildWhere(q ListQuery) (string, []any) {
	var b strings.Builder
	b.WriteString(" WHERE 1=1")
	args := make([]any, 0, 8)
	if q.Group != "" {
		b.WriteString(" AND asset_group = ?")
		args = append(args, q.Group)
	}
	if q.Tag != "" {
		// 分号边界匹配，避免子串误命中；值仍参数化。
		b.WriteString(" AND (';' || COALESCE(tags,'') || ';') LIKE ?")
		args = append(args, "%;"+q.Tag+";%")
	}
	if q.Protocol != "" {
		b.WriteString(" AND protocol = ?")
		args = append(args, q.Protocol)
	}
	if q.Q != "" {
		b.WriteString(" AND (name LIKE ? OR bmc_ip LIKE ? OR vendor LIKE ? OR asset_group LIKE ? OR tags LIKE ?)")
		kw := "%" + q.Q + "%"
		for i := 0; i < 5; i++ {
			args = append(args, kw)
		}
	}
	return b.String(), args
}

func withArgs(base []any, extra ...any) []any {
	out := make([]any, 0, len(base)+len(extra))
	out = append(out, base...)
	out = append(out, extra...)
	return out
}

type scanner interface{ Scan(dest ...any) error }

func scanView(s scanner) (AssetView, error) {
	var v AssetView
	var vendor, username, group, tags, lastProbe sql.NullString
	var port sql.NullInt64
	var has int
	err := s.Scan(&v.ID, &v.Name, &v.BMCIp, &v.Protocol, &vendor, &username,
		&group, &tags, &port, &v.ProbeStatus, &lastProbe, &v.CreatedAt, &v.UpdatedAt, &has)
	if err != nil {
		return AssetView{}, err
	}
	v.Vendor, v.Username, v.Group, v.Tags = vendor.String, username.String, group.String, tags.String
	v.LastProbeAt = lastProbe.String
	if port.Valid {
		v.Port = fmt.Sprintf("%d", port.Int64)
	}
	v.HasCredential = has != 0
	if v.HasCredential {
		v.CredentialLabel = "已设置"
	} else {
		v.CredentialLabel = "未设置"
	}
	return v, nil
}

// List 返回当前页数据与筛选后的总行数（分页控件唯一数据源 E-05）。
func List(db DB, q ListQuery) ([]AssetView, int, error) {
	q = NormalizeQuery(q)
	where, args := buildWhere(q)
	var total int
	if err := db.QueryRow("SELECT COUNT(*) FROM assets"+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count assets: %w", err)
	}
	query := "SELECT " + selectCols + " FROM assets" + where +
		" ORDER BY " + orderBy(q.Sort) + " LIMIT ? OFFSET ?"
	rows, err := db.Query(query, withArgs(args, q.Size, (q.Page-1)*q.Size)...)
	if err != nil {
		return nil, 0, fmt.Errorf("list assets: %w", err)
	}
	defer rows.Close()
	out := make([]AssetView, 0, q.Size)
	for rows.Next() {
		v, err := scanView(rows)
		if err != nil {
			return nil, 0, fmt.Errorf("scan asset: %w", err)
		}
		out = append(out, v)
	}
	return out, total, rows.Err()
}

// ExportRows 按当前筛选导出（不带分页），供 E-15 固定 14 列 CSV 使用。
func ExportRows(db DB, q ListQuery) ([]AssetView, error) {
	q = NormalizeQuery(q)
	where, args := buildWhere(q)
	rows, err := db.Query("SELECT "+selectCols+" FROM assets"+where+" ORDER BY "+orderBy(q.Sort), args...)
	if err != nil {
		return nil, fmt.Errorf("export rows: %w", err)
	}
	defer rows.Close()
	out := make([]AssetView, 0)
	for rows.Next() {
		v, err := scanView(rows)
		if err != nil {
			return nil, fmt.Errorf("scan export row: %w", err)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// Get 按 id 取白名单投影（不含密文）。
func Get(db DB, id int64) (AssetView, bool, error) {
	v, err := scanView(db.QueryRow("SELECT "+selectCols+" FROM assets WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return AssetView{}, false, nil
	}
	if err != nil {
		return AssetView{}, false, fmt.Errorf("get asset: %w", err)
	}
	return v, true, nil
}

// GetPasswordEnc 仅供 service 编辑时判定原密文，绝不对外输出。
func GetPasswordEnc(db DB, id int64) (string, error) {
	var enc sql.NullString
	if err := db.QueryRow("SELECT password_enc FROM assets WHERE id = ?", id).Scan(&enc); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrNotFound
		}
		return "", fmt.Errorf("read credential marker: %w", err)
	}
	return enc.String, nil
}

// CredentialOf 仅供 internal/ipmi 使用：绕过 AssetView 白名单，返回内部只读投影
// （username + password_enc 信封）。绝不进入 web/asset 层，绝不出现在任何响应/日志。
// 目标不存在 → found=false（无错误）；其余错误按读失败上报。
func CredentialOf(db DB, id int64) (username, passwordEnc string, found bool, err error) {
	var u, enc sql.NullString
	if e := db.QueryRow("SELECT username, password_enc FROM assets WHERE id = ?", id).Scan(&u, &enc); e != nil {
		if errors.Is(e, sql.ErrNoRows) {
			return "", "", false, nil
		}
		return "", "", false, fmt.Errorf("credential of asset: %w", e)
	}
	return u.String, enc.String, true, nil
}

// AnyPasswordEnc 供启动自检取一条历史密文（只在进程内部使用，不外泄）。
func AnyPasswordEnc(db DB) (string, error) {
	var enc sql.NullString
	err := db.QueryRow("SELECT password_enc FROM assets WHERE password_enc IS NOT NULL AND password_enc <> '' LIMIT 1").Scan(&enc)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("self-check probe: %w", err)
	}
	return enc.String, nil
}

func nullString(s string) any {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}

func nullPort(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

func nowUTC() string { return time.Now().UTC().Format(time.RFC3339) }

// NowUTC 供 probe 等上层复用 store 层的统一时间源（UTC RFC3339，显式赋值，
// 不使用 DEFAULT CURRENT_TIMESTAMP）。
func NowUTC() string { return nowUTC() }

func isUniqueErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// Insert 显式列清单（不含 id / probe_status / last_probe_at 以外的只读列）。
func Insert(db DB, a AssetWrite) (int64, error) {
	const q = `INSERT INTO assets
		(name, bmc_ip, protocol, vendor, username, password_enc, asset_group, tags, port,
		 probe_status, last_probe_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, '未探测', NULL, ?, ?)`
	now := nowUTC()
	res, err := db.Exec(q, a.Name, a.BMCIp, a.Protocol,
		nullString(a.Vendor), nullString(a.Username), nullString(a.PasswordEnc),
		nullString(a.Group), nullString(a.Tags), nullPort(a.Port), now, now)
	if isUniqueErr(err) {
		return 0, ErrDuplicateBMCIp
	}
	if err != nil {
		return 0, fmt.Errorf("insert asset: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("insert id: %w", err)
	}
	return id, nil
}

// Update 刷新 updated_at；不重置 probe_status / last_probe_at / created_at / id。
// SetPassword=false 时 SQL 中完全不出现 password_enc 列（AC-11）。
func Update(db DB, id int64, a AssetWrite) (bool, error) {
	now := nowUTC()
	var res sql.Result
	var err error
	if a.SetPassword {
		const q = `UPDATE assets SET name=?, bmc_ip=?, protocol=?, vendor=?, username=?,
			password_enc=?, asset_group=?, tags=?, port=?, updated_at=? WHERE id=?`
		res, err = db.Exec(q, a.Name, a.BMCIp, a.Protocol,
			nullString(a.Vendor), nullString(a.Username), nullString(a.PasswordEnc),
			nullString(a.Group), nullString(a.Tags), nullPort(a.Port), now, id)
	} else {
		const q = `UPDATE assets SET name=?, bmc_ip=?, protocol=?, vendor=?, username=?,
			asset_group=?, tags=?, port=?, updated_at=? WHERE id=?`
		res, err = db.Exec(q, a.Name, a.BMCIp, a.Protocol,
			nullString(a.Vendor), nullString(a.Username),
			nullString(a.Group), nullString(a.Tags), nullPort(a.Port), now, id)
	}
	if isUniqueErr(err) {
		return false, ErrDuplicateBMCIp
	}
	if err != nil {
		return false, fmt.Errorf("update asset: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("update rows: %w", err)
	}
	return n > 0, nil
}

// Delete 物理删除（无软删除，不可恢复）。
func Delete(db DB, id int64) (bool, error) {
	res, err := db.Exec("DELETE FROM assets WHERE id = ?", id)
	if err != nil {
		return false, fmt.Errorf("delete asset: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("delete rows: %w", err)
	}
	return n > 0, nil
}

// UpdateProbe 固定 SQL（契约 §7②）：只写 probe_status / last_probe_at，
// 绝不触碰 updated_at（探活是系统观测行为，不改变「最近编辑」语义）。
func UpdateProbe(db DB, id int64, status, at string) error {
	_, err := db.Exec("UPDATE assets SET probe_status=?, last_probe_at=? WHERE id=?", status, at, id)
	if err != nil {
		return fmt.Errorf("update probe: %w", err)
	}
	return nil
}

// Stats 是仪表盘聚合（E-03）：协议 / 状态分布按固定枚举补 0。
type Stats struct {
	Total            int
	Groups           int
	ProtocolIPMI     int
	ProtocolRedfish  int
	ProbeUnknown     int
	ProbeReachable   int
	ProbeUnreachable int
	LastProbeAt      string
}

func StatsOf(db DB) (Stats, error) {
	var s Stats
	if err := db.QueryRow("SELECT COUNT(*) FROM assets").Scan(&s.Total); err != nil {
		return s, fmt.Errorf("stats total: %w", err)
	}
	if err := db.QueryRow("SELECT COUNT(DISTINCT asset_group) FROM assets WHERE asset_group IS NOT NULL AND trim(asset_group) <> ''").Scan(&s.Groups); err != nil {
		return s, fmt.Errorf("stats groups: %w", err)
	}
	rows, err := db.Query("SELECT protocol, COUNT(*) FROM assets GROUP BY protocol")
	if err != nil {
		return s, fmt.Errorf("stats protocol: %w", err)
	}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			rows.Close()
			return s, err
		}
		switch k {
		case "IPMI":
			s.ProtocolIPMI = n
		case "Redfish":
			s.ProtocolRedfish = n
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return s, err
	}
	rows.Close()

	rows, err = db.Query("SELECT probe_status, COUNT(*) FROM assets GROUP BY probe_status")
	if err != nil {
		return s, fmt.Errorf("stats probe: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			return s, err
		}
		switch k {
		case "未探测":
			s.ProbeUnknown = n
		case "可达":
			s.ProbeReachable = n
		case "不可达":
			s.ProbeUnreachable = n
		}
	}
	var last sql.NullString
	if err := db.QueryRow("SELECT MAX(last_probe_at) FROM assets").Scan(&last); err != nil {
		return s, fmt.Errorf("stats last probe: %w", err)
	}
	s.LastProbeAt = last.String
	return s, rows.Err()
}

// FilterOptions 返回去重的分组与标签（E-06 OOB 刷新 <select>）。
func FilterOptions(db DB) ([]string, []string, error) {
	rows, err := db.Query("SELECT DISTINCT asset_group FROM assets WHERE asset_group IS NOT NULL AND trim(asset_group) <> '' ORDER BY asset_group")
	if err != nil {
		return nil, nil, fmt.Errorf("filter groups: %w", err)
	}
	groups := make([]string, 0)
	for rows.Next() {
		var g sql.NullString
		if err := rows.Scan(&g); err != nil {
			rows.Close()
			return nil, nil, err
		}
		groups = append(groups, g.String)
	}
	rows.Close()

	rows, err = db.Query("SELECT tags FROM assets WHERE tags IS NOT NULL AND tags <> ''")
	if err != nil {
		return nil, nil, fmt.Errorf("filter tags: %w", err)
	}
	defer rows.Close()
	tagSet := map[string]struct{}{}
	for rows.Next() {
		var t sql.NullString
		if err := rows.Scan(&t); err != nil {
			return nil, nil, err
		}
		for _, tag := range strings.Split(t.String, ";") {
			if tag = strings.TrimSpace(tag); tag != "" {
				tagSet[tag] = struct{}{}
			}
		}
	}
	tags := make([]string, 0, len(tagSet))
	for t := range tagSet {
		tags = append(tags, t)
	}
	sort.Strings(tags)
	return groups, tags, rows.Err()
}

// ProbeTarget 是探活所需的最小投影，绝不含凭据。
type ProbeTarget struct {
	ID       int64
	BMCIp    string
	Protocol string
	Port     string
}

// ProbeTargets 按可选 id 集合取探活目标；空集合表示当前全部资产。
func ProbeTargets(db DB, ids []int64) ([]ProbeTarget, error) {
	q := "SELECT id, bmc_ip, protocol, port FROM assets"
	args := make([]any, 0, len(ids))
	if len(ids) > 0 {
		placeholders := make([]string, 0, len(ids))
		for _, id := range ids {
			placeholders = append(placeholders, "?")
			args = append(args, id)
		}
		q += " WHERE id IN (" + strings.Join(placeholders, ",") + ")"
	}
	q += " ORDER BY id ASC"
	rows, err := db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("probe targets: %w", err)
	}
	defer rows.Close()
	out := make([]ProbeTarget, 0)
	for rows.Next() {
		var t ProbeTarget
		var port sql.NullInt64
		if err := rows.Scan(&t.ID, &t.BMCIp, &t.Protocol, &port); err != nil {
			return nil, err
		}
		if port.Valid {
			t.Port = fmt.Sprintf("%d", port.Int64)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
