-- =============================================================================
-- 004_add_pxe_targets.down.sql —— 回滚准入清单持久化（user_version 4 -> 3）
-- -----------------------------------------------------------------------------
-- 只删 pxe_targets 表及其索引；kind='dataplane' 的模板行删除不可回滚（无原始正文留存）。
-- 文件自带 BEGIN IMMEDIATE / PRAGMA user_version = 3 / COMMIT。
-- =============================================================================

BEGIN IMMEDIATE;

DROP INDEX IF EXISTS idx_pxe_targets_ip;
DROP TABLE IF EXISTS pxe_targets;

PRAGMA user_version=3;

COMMIT;
