-- =============================================================================
-- 002_add_audit_logs.up.sql —— M5 审计日志表（user_version 1 -> 2）
-- -----------------------------------------------------------------------------
-- 仅新增 audit_logs 单表 + 3 个普通索引；**绝不触碰 assets / password_enc**。
-- 单事务原子提交：任一步失败整体回滚、版本戳不变。
-- 文件自带 BEGIN IMMEDIATE / PRAGMA user_version = 2 / COMMIT，
-- 由 internal/store/migrate.go 按版本号升序读取并执行（README §3 泛化规格）。
--
-- 红线（沿用 M1/M4）：
--   - 禁止在事务内切换 journal_mode（SQLite 会报错）；journal_mode=DELETE 由 DSN 保证。
--   - 正向迁移禁止删除 / 修改 / 重写 password_enc 列（本迁移根本不触碰该列）。
--   - audit_logs 为 append-only：仅服务端 sink 写入，无 UPDATE / DELETE 路由。
--   - op 枚举在 M1 基线 8 值基础上扩展 5 个 pipeline_* 值（M5 批量编排审计）。
-- =============================================================================

BEGIN IMMEDIATE;

-- -----------------------------------------------------------------------------
-- M5 唯一新增表：audit_logs（服务端派生 actor + 防篡改哈希链 + append-only）
-- -----------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS audit_logs (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,  -- 系统生成、只读
    occurred_at       TEXT    NOT NULL,                   -- UTC RFC3339
    actor_type        TEXT    NOT NULL,                   -- 服务端派生枚举（DEC-M5-01）
    actor_id          TEXT    NOT NULL,                   -- 服务端派生（M5 恒 local-single-tenant）
    op                TEXT    NOT NULL,                   -- 操作类型（见下方 ck_audit_op）
    target_kind       TEXT,                              -- 受影响的实体种类（如 asset / profile / batch）
    target_id         INTEGER,                           -- 受影响实体 id（对 assets.id 逻辑引用，无外键）
    result            TEXT    NOT NULL,                   -- ok | fail
    error_code        TEXT,                              -- 业务错误码（T-9x）或系统码
    request_id        TEXT,                              -- 服务端派生的请求标识
    detail_masked     TEXT,                              -- 结构化掩码对象，绝不含量密 / 凭据值
    duration_ms       INTEGER,                           -- 操作耗时（毫秒）
    prev_hash         TEXT,                              -- 防篡改链：前驱行 hash（首行 = '0'）
    hash              TEXT,                              -- 防篡改链：本行 SHA256(prev_hash || 规范化字段)

    CONSTRAINT ck_audit_actor_type
        CHECK (actor_type IN ('unauthenticated-local','session','service','system')),
    CONSTRAINT ck_audit_op
        CHECK (op IN ('create','update','delete','import','export','probe','login','key_rotate',
                      'pipeline_create','pipeline_update','pipeline_retry','pipeline_skip','pipeline_cancel')),
    CONSTRAINT ck_audit_result
        CHECK (result IN ('ok','fail'))
);

-- -----------------------------------------------------------------------------
-- 审计查询索引（3 个；password_enc 无索引，审计表不建任何凭据相关索引）
-- -----------------------------------------------------------------------------
CREATE INDEX IF NOT EXISTS idx_audit_occurred ON audit_logs (occurred_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_audit_op       ON audit_logs (op, occurred_at DESC);
CREATE INDEX IF NOT EXISTS idx_audit_target   ON audit_logs (target_kind, target_id);

PRAGMA user_version = 2;

COMMIT;
