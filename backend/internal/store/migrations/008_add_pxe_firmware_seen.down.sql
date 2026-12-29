-- =============================================================================
-- 008_add_pxe_firmware_seen.down.sql —— 回退实际固件审计（8 -> 7）
-- -----------------------------------------------------------------------------
-- SQLite 的 DROP COLUMN 受版本限制，这里按「重建表 + 拷贝非 firmware_seen 列」
-- 回退，保持准入/保留地址/消费状态不丢。
-- =============================================================================

BEGIN IMMEDIATE;

CREATE TABLE IF NOT EXISTS pxe_targets_old (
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
  consumed   INTEGER NOT NULL DEFAULT 0,
  consumed_at TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);

INSERT INTO pxe_targets_old
  (mac, ip, netmask, gateway, hostname, asset_id, protocol, target_os, os_version,
   menu_name, chain_name, plan_id, consumed, consumed_at, created_at, updated_at)
  SELECT mac, ip, netmask, gateway, hostname, asset_id, protocol, target_os, os_version,
   menu_name, chain_name, plan_id, consumed, consumed_at, created_at, updated_at
  FROM pxe_targets;

DROP TABLE pxe_targets;
ALTER TABLE pxe_targets_old RENAME TO pxe_targets;
CREATE INDEX IF NOT EXISTS idx_pxe_targets_ip ON pxe_targets(ip);

PRAGMA user_version=7;

COMMIT;
