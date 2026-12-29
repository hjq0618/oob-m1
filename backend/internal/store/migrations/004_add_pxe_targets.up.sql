-- =============================================================================
-- 004_add_pxe_targets.up.sql —— 准入清单 / 保留地址持久化（user_version 3 -> 4）
-- -----------------------------------------------------------------------------
-- 1) 新增 pxe_targets 单表：把「准入清单」从进程内存搬到库里，进程重启后
--    准入与保留地址（MAC → IP）能恢复，不再"重启即丢"。
-- 2) 一次性迁移：删除已下线的 kind='dataplane' 模板（数据面配置改由「装机服务」页管）。
--
-- 红线（沿用前序迁移）：
--   - 只新增表 + 只删 kind='dataplane' 的模板行，绝不触碰 assets / password_enc / audit_logs。
--   - 不重建 install_templates（SQLite 无法就地改 CHECK）：CHECK 仍保留 dataplane 旧值，
--     新值由应用层白名单（templateKinds）拦截，无法再创建。
--   - 单事务原子提交；文件自带 BEGIN IMMEDIATE / PRAGMA user_version = 4 / COMMIT。
-- =============================================================================

BEGIN IMMEDIATE;

CREATE TABLE IF NOT EXISTS pxe_targets (
  mac        TEXT PRIMARY KEY,
  ip         TEXT NOT NULL DEFAULT '',
  netmask    TEXT NOT NULL DEFAULT '',
  gateway    TEXT NOT NULL DEFAULT '',
  hostname   TEXT NOT NULL DEFAULT '',
  asset_id   INTEGER NOT NULL DEFAULT 0,
  protocol   TEXT NOT NULL DEFAULT '',
  target_os  TEXT NOT NULL DEFAULT '',
  os_version TEXT NOT NULL DEFAULT '',
  menu_name  TEXT NOT NULL DEFAULT '',
  chain_name TEXT NOT NULL DEFAULT '',
  plan_id    INTEGER NOT NULL DEFAULT 0,
  -- consumed / consumed_at：一次性装机的「本机专用 chain 已被取走」状态也要落库，
  -- 否则重启后已装完的机器会被当成没装机、再次下发安装引导（会重装一遍硬盘）。
  consumed   INTEGER NOT NULL DEFAULT 0,
  consumed_at TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_pxe_targets_ip ON pxe_targets(ip);

DELETE FROM install_templates WHERE kind='dataplane';

PRAGMA user_version=4;

COMMIT;
