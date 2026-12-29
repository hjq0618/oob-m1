-- =============================================================================
-- 005_purge_gpl_templates.up.sql —— 下线 GPL 引导镜像模板类别（user_version 4 -> 5）
-- -----------------------------------------------------------------------------
-- 1) 引导镜像模板（kind='gpl'，body 为 {path, sha256} 描述符）只有「存在性校验」
--    一个作用，从不参与实际下发：真正下发哪个引导二进制由 pxe 层按 DHCP 架构
--    从随包 gpl-assets 清单挑（BIOS undionly / UEFI snponly|ipxe / ARM64）。
--    一条描述符只能写一个路径，对 UEFI 机器毫无约束力，语义上会误导，故整体下线。
-- 2) 一次性迁移：删除 kind='gpl' 的模板行；并把 batch 方案 body 里残留的
--    gpl_id 键摘掉（引用目标已被删，留着只会是悬空引用）。
--
-- 红线（沿用前序迁移）：
--   - 绝不触碰 assets / password_enc / audit_logs / pxe_targets。
--   - 不重建 install_templates：CHECK 仍保留 gpl 旧值，新值由应用层白名单
--     （templateKinds 已移除 gpl）拦截，无法再创建。
--   - down 无法恢复已删行（原始正文未留存），回滚脚本只回退版本戳。
--   - 单事务原子提交；文件自带 BEGIN IMMEDIATE / PRAGMA user_version = 5 / COMMIT。
-- =============================================================================

BEGIN IMMEDIATE;

DELETE FROM install_templates WHERE kind='gpl';

-- 摘除方案 body 中的 gpl_id：json_remove 只在 body 是合法 JSON 时执行，
-- 历史裸文本 / 非法 body 一律跳过，绝不因迁移把可读模板变成错误数据。
UPDATE install_templates
   SET body = json_remove(body, '$.gpl_id')
 WHERE kind='batch'
   AND body IS NOT NULL
   AND json_valid(body)
   AND json_type(body, '$.gpl_id') IS NOT NULL;

PRAGMA user_version=5;

COMMIT;
