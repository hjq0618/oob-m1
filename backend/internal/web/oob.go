package web

// dialogSlotClearHTML 由「确认弹框触发的成功出口」追加；htmx 以 OOB outerHTML 替换 #dialog-slot 从而关闭弹框。
// 字符串与 pxeActionSuccess / redfishActionSuccess / pxeBootSuccess 现有写法逐字一致。
func dialogSlotClearHTML() string {
	return `<div id="dialog-slot" class="wb-dialog-slot" hx-swap-oob="true"></div>`
}
