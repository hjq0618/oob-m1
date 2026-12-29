-- =============================================================================
-- 006_add_iso_meta.up.sql —— 介质 OS 元数据（user_version 5 -> 6）
-- -----------------------------------------------------------------------------
-- 1) 产物判定（驱动是否适用、菜单标题用哪个版本名）的唯一事实源从「人工登记的
--    os_version 字符串」改为「ISO 里 install.wim 的 XML 元数据」，需要一处可查的落库点。
-- 2) 本表只存检测结果，不外键关联 install_templates：模板可被改名/重建，
--    而元数据归属于介质本身（iso/<sha12>），按 sha12 主键即可稳定命中。
--
-- 口径：
--   - build 为目标系统 build 号（如 17763）；0 表示未检出。
--   - source 为检测来源，应用层白名单：wim-xml / filename-guess / manual。
--   - display 为 WIM DISPLAYNAME（如 Windows Server 2019 SERVERSTANDARD），
--     仅作展示，绝不参与任何判定。
--   - 红线：不触碰 assets / install_templates / pxe_targets / audit_logs。
--   - 单事务原子提交；文件自带 BEGIN IMMEDIATE / PRAGMA user_version = 6 / COMMIT。
-- =============================================================================

BEGIN IMMEDIATE;

CREATE TABLE IF NOT EXISTS iso_meta (
    iso_sha12   TEXT    NOT NULL PRIMARY KEY,
    build       INTEGER NOT NULL DEFAULT 0,
    display     TEXT    NOT NULL DEFAULT '',
    source      TEXT    NOT NULL DEFAULT '',
    detected_at TEXT    NOT NULL DEFAULT '',
    CHECK (build >= 0),
    CHECK (length(iso_sha12) = 12)
);

PRAGMA user_version=6;

COMMIT;
