-- =============================================================================
-- 001_init.up.sql   user_version: 0 -> 1
-- 用途：M1 首次建库。由 internal/store/migrate.go 在 user_version = 0 时执行。
-- 地位：**运行时 DDL 的唯一真源**。sql/database.sql 是本文件派生出的完整快照，
--       两者的 CREATE TABLE / CREATE INDEX 语句块必须逐字一致（校验见 sql/README.md）。
-- 幂等：CREATE TABLE IF NOT EXISTS / CREATE INDEX IF NOT EXISTS / 版本戳常量赋值，
--       重复执行不报错、不重建表、不重复插入任何数据。
-- 事务：单事务原子提交；任一步失败自动回滚，user_version 保持 0。
-- 前置：journal_mode / busy_timeout / foreign_keys 由运行时 DSN 保证，
--       **本文件不得在事务内切换 journal_mode**（SQLite 会报
--       "cannot change journal mode from within a transaction"）。
-- 红线：本文件只新建 password_enc 列；正向迁移禁止删除 / 修改 / 重写该列。
-- =============================================================================

BEGIN IMMEDIATE;

CREATE TABLE IF NOT EXISTS assets (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,  -- 系统生成、只读、CSV 导入忽略
    name            TEXT    NOT NULL,                   -- 去首尾空白后 1-64，无控制字符（V-01）
    bmc_ip          TEXT    NOT NULL,                   -- 仅 IPv4/IPv6 字面量（V-02），业务唯一键
    protocol        TEXT    NOT NULL,                   -- 'IPMI' | 'Redfish'，统一大小写归一（V-04）
    vendor          TEXT,                              -- <=64（V-05）
    username        TEXT,                              -- <=64；口令非空时必填（V-06）；可导出、禁进日志
    password_enc    TEXT,                              -- 只读密文，禁索引；NULL/'' = 未设置；版本头 OOBAGE1:
    asset_group     TEXT,                              -- 对外名 group；<=64 单值（V-08）；SQL 保留字避让
    tags            TEXT,                              -- 英文分号 ; 分隔；单标签<=32、<=10 个、去重（V-09）
    port            INTEGER,                           -- 空或 1..65535（V-10）；空时按协议推导仅连接用、不回写
    probe_status    TEXT    NOT NULL DEFAULT '未探测',  -- 三态（A-05/06）：系统维护、只读、仅探活写回
    last_probe_at   TEXT,                              -- UTC RFC3339；未探测为 NULL；系统维护、只读
    created_at      TEXT    NOT NULL,                   -- UTC RFC3339；系统维护、只读
    updated_at      TEXT    NOT NULL,                   -- UTC RFC3339；编辑刷新；默认排序前导列

    -- 业务唯一键：DB 层兜底并发重复插入（A-04），也是 CSV 幂等重导的基石（BR-12）。
    -- SQLite 会为表级 UNIQUE 约束自动生成 sqlite_autoindex_assets_1（唯一索引），
    -- 因此不必、也不应再手工 CREATE UNIQUE INDEX，避免冗余索引。
    CONSTRAINT uq_assets_bmc_ip UNIQUE (bmc_ip),

    -- DB 层可表达的结构性兜底约束；语义性校验（IP 字面量合法性、控制字符、
    -- tags 拆分去重、username 条件必填）由应用层 V-01~V-12 承担，理由见
    -- docs/04_m1_data_model.md §4「校验分层」。
    CONSTRAINT ck_assets_name
        CHECK (length(trim(name)) >= 1 AND length(name) <= 64),
    CONSTRAINT ck_assets_protocol
        CHECK (protocol IN ('IPMI','Redfish')),
    CONSTRAINT ck_assets_vendor
        CHECK (vendor IS NULL OR length(vendor) <= 64),
    CONSTRAINT ck_assets_username
        CHECK (username IS NULL OR length(username) <= 64),
    -- 密文版本头约束：只校验版本族前缀 'OOBAGE'，不锁死 v1，
    -- 便于未来平滑升级到 OOBAGE2（密文自带版本标识 A-02）。
    -- 精确的 OOBAGE1:<b64url(salt16)>:<b64url(age_ct)> 格式由 internal/cred 校验。
    -- 空串 / NULL = 未设置凭据。
    CONSTRAINT ck_assets_password_enc_version
        CHECK (password_enc IS NULL OR password_enc = ''
               OR substr(password_enc, 1, 6) = 'OOBAGE'),
    CONSTRAINT ck_assets_asset_group
        CHECK (asset_group IS NULL OR length(asset_group) <= 64),
    -- tags 上界：10 标签 x 32 字符 + 9 个分号 = 329，取 340 留余量仅作 DB 兜底；
    -- 真实规则（个数 / 去重 / 不含分号）由 V-09 在应用层执行。
    CONSTRAINT ck_assets_tags
        CHECK (tags IS NULL OR length(tags) <= 340),
    CONSTRAINT ck_assets_port
        CHECK (port IS NULL OR (port BETWEEN 1 AND 65535)),
    CONSTRAINT ck_assets_probe_status
        CHECK (probe_status IN ('未探测','可达','不可达'))
);

CREATE INDEX IF NOT EXISTS idx_assets_asset_group  ON assets (asset_group);
CREATE INDEX IF NOT EXISTS idx_assets_protocol     ON assets (protocol);
CREATE INDEX IF NOT EXISTS idx_assets_probe_status ON assets (probe_status);
CREATE INDEX IF NOT EXISTS idx_assets_updated_at   ON assets (updated_at DESC, id DESC);

PRAGMA user_version = 1;

COMMIT;

-- 后置验证（migrate.go 或运维执行，期望值）：
--   PRAGMA user_version;                                                   -> 1
--   PRAGMA integrity_check;                                                -> ok
--   SELECT COUNT(*) FROM pragma_index_list('assets') WHERE name LIKE 'idx_assets_%'; -> 4
--   SELECT COUNT(*) FROM pragma_index_list('assets') WHERE "unique"=1 AND origin='u'; -> 1
-- =============================================================================
