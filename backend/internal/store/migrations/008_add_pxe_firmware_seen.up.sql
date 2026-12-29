-- =============================================================================
-- 008_add_pxe_firmware_seen.up.sql —— 目标机实际固件审计（user_version 7 -> 8）
-- -----------------------------------------------------------------------------
-- P3：iPXE 菜单/停机脚本的 URL 带 ?fw=${platform}，服务端记录目标机首次取件时
-- 自报的平台（bios/uefi）。该字段只做审计与告警，绝不参与下一次分区几何决策。
--
-- 口径：
--   - 只新增一列，不触碰 assets / install_templates / iso_meta / audit_logs。
--   - 旧行默认空串，表示"尚未观测"。
--   - 单事务原子提交；PRAGMA user_version = 8。
-- =============================================================================

BEGIN IMMEDIATE;

ALTER TABLE pxe_targets ADD COLUMN firmware_seen TEXT NOT NULL DEFAULT '';

PRAGMA user_version=8;

COMMIT;
