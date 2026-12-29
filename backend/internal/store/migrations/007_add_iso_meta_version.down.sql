-- =============================================================================
-- 007_add_iso_meta_version.down.sql —— 回退介质版本记号（7 -> 6）
-- -----------------------------------------------------------------------------
-- SQLite 的 DROP COLUMN 受版本限制，这里按「重建表 + 拷贝非 version 列」回退，
-- 保持既有检测结果（build / display / source）不丢。
-- =============================================================================

BEGIN IMMEDIATE;

CREATE TABLE IF NOT EXISTS iso_meta_old (
    iso_sha12   TEXT    NOT NULL PRIMARY KEY,
    build       INTEGER NOT NULL DEFAULT 0,
    display     TEXT    NOT NULL DEFAULT '',
    source      TEXT    NOT NULL DEFAULT '',
    detected_at TEXT    NOT NULL DEFAULT '',
    CHECK (build >= 0),
    CHECK (length(iso_sha12) = 12)
);

INSERT INTO iso_meta_old (iso_sha12, build, display, source, detected_at)
    SELECT iso_sha12, build, display, source, detected_at FROM iso_meta;

DROP TABLE iso_meta;

ALTER TABLE iso_meta_old RENAME TO iso_meta;

PRAGMA user_version=6;

COMMIT;
