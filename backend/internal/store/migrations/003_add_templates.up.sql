-- =============================================================================
-- 003_add_templates.up.sql —— Wave1 装机配置模板表（user_version 2 -> 3）
-- -----------------------------------------------------------------------------
-- 仅新增 install_templates 单表 + 1 个普通索引；绝不触碰 assets / password_enc /
-- audit_logs。单事务原子提交：任一步失败整体回滚、版本戳不变。
-- 文件自带 BEGIN IMMEDIATE / PRAGMA user_version = 3 / COMMIT，
-- 由 internal/store/migrate.go 按版本号升序读取并执行（README §3 泛化规格）。
--
-- 红线（沿用 M1/M4/M5）：
--   - 禁止在事务内切换 journal_mode；journal_mode=DELETE 由 DSN 保证。
--   - 正向迁移禁止删除 / 修改 / 重写 password_enc 列（本迁移根本不触碰该列）。
--   - kind 为 6 值白名单，由 CHECK 约束兜底；name 全局唯一，写操作全部参数化。
-- =============================================================================

BEGIN IMMEDIATE;

CREATE TABLE IF NOT EXISTS install_templates (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  kind TEXT NOT NULL CHECK(kind IN ('dataplane','gpl','iso','answer','ipxe','batch')),
  name TEXT NOT NULL UNIQUE,
  body TEXT,
  description TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_install_templates_kind ON install_templates(kind);

PRAGMA user_version=3;

COMMIT;
