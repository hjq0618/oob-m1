package pxe

// menu_preview.go —— 菜单正文预览的只读取源（不改 templates.go）。
//
// 装机配置页的 [data-wb-ipxe-menu="<key>"] 节点由前端消费本方法返回的 map：
// <key> 即内置菜单模板文件名，value 为未渲染的原始正文（仍含 @@BASE_URL@@
// 等占位符，仅作「正文预览 / 存为模板」的文本来源）。
// 这里只做 templateText 的薄封装：不渲染、不落盘、不接触凭据；
// 缺失的内嵌模板不写空串占位，直接省略该键，避免前端误把空正文当成有效模板。
//
// 本方法属于 pxeOps 接口：*Service 实现它，web 层经 a.pxe.MenuTemplateTexts() 调用，
// 与 PrepareInstall 的菜单选择共用同一 templateText / templateFS 真源。

// MenuTemplateTexts 返回内置 iPXE 菜单模板的原文，键为模板文件名：
//
//	install_menu.txt          —— RHEL / 麒麟 / UOS dracut 菜单
//	install_menu_rhel6.txt    —— RHEL6 世代 anaconda 13 菜单（repo=/stage2=/ks=）
//	install_menu_ubuntu.txt   —— Ubuntu casper / cloud-init 菜单
//	install_menu_preseed.txt  —— Ubuntu Debian Installer preseed 菜单
//	install_menu_debian.txt   —— Debian Debian Installer preseed 菜单
//	install_menu_suse.txt     —— SUSE AutoYaST 菜单
//	install_menu_windows.txt  —— Windows wimboot 菜单
//
// 与 PrepareInstall 的菜单选择同源（同一 templateText / templateFS），
// 预览看到的正文就是一键装机实际下发的正文，杜绝「预览与下发两套口径」假绿。
func (s *Service) MenuTemplateTexts() map[string]string {
	out := make(map[string]string, 7)
	for _, name := range []string{
		"install_menu.txt",
		"install_menu_rhel6.txt",
		"install_menu_ubuntu.txt",
		"install_menu_preseed.txt",
		"install_menu_debian.txt",
		"install_menu_suse.txt",
		"install_menu_windows.txt",
	} {
		if v, ok := templateText(name); ok {
			out[name] = v
		}
	}
	return out
}
