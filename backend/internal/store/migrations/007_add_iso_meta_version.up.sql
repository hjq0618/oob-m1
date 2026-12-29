-- =============================================================================
-- 007_add_iso_meta_version.up.sql —— 介质版本记号（user_version 6 -> 7）
-- -----------------------------------------------------------------------------
-- 1) 需求：系统版本只从介质取（方案不再登记 os_version），版本必须是非空、可进
--    菜单/应答的「记号」（如 6.10 / V10 / 24.04.5 / 2019），不能拿自由文本展示名
--    （display）当版本用。
-- 2) 因此 iso_meta 新增 version 列：机器事实解析出的版本记号；检测不到时留空，
--    由介质列表的「补版本」入口写明（source=manual）。
-- 3) display 仍是人可读展示名，两者分开，互不替代。
--
-- 口径：
--   - version 只允许字母数字 . - _ / :（ipxeSafe 子集），应用层写入前校验。
--   - 红线：不触碰 assets / install_templates / pxe_targets / audit_logs。
--   - 单事务原子提交；PRAGMA user_version = 7。
-- =============================================================================

BEGIN IMMEDIATE;

ALTER TABLE iso_meta ADD COLUMN version TEXT NOT NULL DEFAULT '';

PRAGMA user_version=7;

COMMIT;
