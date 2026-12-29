package web

// pxe_iso_oskey_test.go —— ISO 行的「系统类型」投影回归。
//
// 背景：os_key 从导入表单移入「存为模板」弹层后，行模板要同时展示解析结果徽标与
// data-iso-oskey，弹层据此预填。PxeIsoItem 是 ISOEntry 的展示投影，漏一个字段
// 会让 html/template 在执行阶段报 "can't evaluate field OSKey" 并整页 500
// （空库时不会暴露，只有真的存在整盘 ISO 行才会踩到），故单测直接断言投影。

import (
	"testing"

	"oob-m1/internal/pxe"
)

func TestPxeIsoItems_ProjectsOSKey(t *testing.T) {
	items := pxeIsoItems([]pxe.ISOEntry{
		{RelName: "iso/d8b2af057a37/kylin.iso", Name: "kylin.iso", Kind: "iso-image", SHA12: "d8b2af057a37", OSKey: "kylin"},
		{RelName: "iso/001122334455/unknown.iso", Name: "unknown.iso", Kind: "iso-image", SHA12: "001122334455"},
	})
	if len(items) != 2 {
		t.Fatalf("应投影出 2 条，实际 %d", len(items))
	}
	if items[0].OSKey != "kylin" {
		t.Fatalf("已归类介质的 os_key 应透传，实际 %q", items[0].OSKey)
	}
	if items[1].OSKey != "" {
		t.Fatalf("未归类介质的 os_key 应为空串，实际 %q", items[1].OSKey)
	}
}
