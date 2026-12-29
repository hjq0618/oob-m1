-- =============================================================================
-- 003_add_templates.down.sql —— 逆迁移（user_version 3 -> 2）
-- -----------------------------------------------------------------------------
-- 仅 DROP install_templates；绝不触碰 assets / password_enc / audit_logs。
-- 模板为用户配置数据，回滚即销毁，需人工确认 + 备份（README §5 例外说明）。
-- 单事务原子提交；失败自动回滚、版本戳不变。
-- =============================================================================

BEGIN IMMEDIATE;

DROP TABLE IF EXISTS install_templates;

PRAGMA user_version=2;

COMMIT;
