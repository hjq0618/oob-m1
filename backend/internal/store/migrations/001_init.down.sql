-- =============================================================================
-- 001_init.down.sql   user_version: 1 -> 0
-- 配对文件：001_init.up.sql（每个迁移必须配成对回滚 SQL，HARD_GATES 门禁 ⑤）
--
-- ★★★ 销毁性回滚 / 执行前必须人工确认 ★★★
--   本脚本会 DROP 整张 assets 表，销毁全部资产记录与全部 password_enc 密文，
--   **物理不可恢复**（M1 无软删除、无审计表、CSV 导出不含口令）。
--   执行前必须同时满足：
--     ① 已按 sql/README.md「备份方案」完成 .db 备份并校验 sha256；
--     ② 已记录「主密钥来源标识」（env / 本机密钥链条目名称），**绝不记录密钥值**；
--     ③ 已确认本次回滚是「数据库 + 主密钥」配对回退（§13.3）：
--        恢复 DB 备份时必须恢复同一把 OOB_MASTER_KEY / 密钥链条目；
--        单独替换其一 -> 启动解密自检失败 -> fail-closed 拒绝启动（A-02/A-03）。
--     ④ 服务进程已停止，无其他连接持有该库（SetMaxOpenConns(1) 场景下即停进程）。
--
-- 【红线例外说明 —— 重要】
--   「正向迁移禁止删改 password_enc 列」约束的是 **002+ 升级迁移**
--   （不得 ALTER/DROP 该列、不得重建表时漏掉该列、不得 UPDATE 密文），
--   以保证历史密文不丢、主密钥不错配。
--   本文件是 001 的**整体卸载**（回到 user_version=0 的空库），是 M1 唯一允许的
--   例外：它不是「变更列」，而是把整个初始化版本完整撤回。
--   灾备/版本回退场景中，若库内已有真实密文，**优先使用备份恢复**而非本脚本。
--
-- 【可执行性】
--   DROP INDEX IF EXISTS + DROP TABLE IF EXISTS + 版本戳回退，单事务，真实可执行；
--   DROP TABLE 会自动删除表级 UNIQUE 约束生成的 sqlite_autoindex_assets_1，
--   无需（也无法）显式 DROP 该自动索引。
--   重复执行不报错（IF EXISTS / 常量赋值），user_version 恒为 0。
--   回滚后重新执行 001_init.up.sql 可回到 user_version = 1。
-- =============================================================================

BEGIN IMMEDIATE;

DROP INDEX IF EXISTS idx_assets_updated_at;
DROP INDEX IF EXISTS idx_assets_probe_status;
DROP INDEX IF EXISTS idx_assets_protocol;
DROP INDEX IF EXISTS idx_assets_asset_group;
DROP TABLE  IF EXISTS assets;

PRAGMA user_version = 0;

COMMIT;

-- 后置验证：
--   PRAGMA user_version;                                                        -> 0
--   SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='assets';    -> 0
--   SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND tbl_name='assets';-> 0
-- =============================================================================
