-- 006_add_iso_meta.down.sql —— 回退介质 OS 元数据表（6 -> 5）。
-- 只回退版本戳与建表；检测结果本身是外部事实的缓存，删表不丢原始介质。

BEGIN IMMEDIATE;

DROP TABLE IF EXISTS iso_meta;

PRAGMA user_version=5;

COMMIT;
