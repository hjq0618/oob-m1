package web

import (
	"net/url"
	"strings"
	"testing"
)

// TestRedfish_VMediaDisplayFallback 覆盖 E-38 虚拟介质展示的三态：
// ① 厂商最小 payload（Name/MediaTypes 为空）→ 文件名 / 后缀兜底；
// ② 空集合 → 暂无虚拟介质；
// ③ 读取失败 → 专用错误码 T-67，不渲染半截表格。
func TestRedfish_VMediaDisplayFallback(t *testing.T) {
	t.Run("最小 payload 靠文件名与后缀兜底", func(t *testing.T) {
		e := envWithRedfish(t, "vmediaminimal")
		id := createRedfishAsset(t, e, "VMIN", "10.0.0.61", "pw")
		r := rfPostW(t, e, rfPath(id, "/vmedia/status"), url.Values{}, nil)
		if r.code != 200 {
			t.Fatalf("status 应 200，得到 %d", r.code)
		}
		if !strings.Contains(r.body, "Kylin-Server-V10-SP3-x86_64.iso") {
			t.Fatal("Name 为空时应回退到镜像文件名")
		}
		if !strings.Contains(r.body, "CD/DVD") {
			t.Fatal(".iso 应推断为 CD/DVD")
		}
		if !strings.Contains(r.body, "未知介质") {
			t.Fatal("无 Name 且无镜像的行应显示「未知介质」")
		}
		if !strings.Contains(r.body, "CD-ROM") {
			t.Fatal("无任何介质类型的行应回退「CD-ROM」")
		}
		if strings.Contains(r.body, "<td></td>") {
			t.Fatal("不应出现空白单元格")
		}
	})

	t.Run("挂载成功后回执同样带兜底名与类型", func(t *testing.T) {
		e := envWithRedfish(t, "vmediaminimal")
		id := createRedfishAsset(t, e, "VMIN", "10.0.0.64", "pw")
		vals := url.Values{
			"vm_id":     {"Cd"},
			"image_uri": {"https://h/iso/a/Kylin-SP3.iso"},
			"confirm":   {"1"},
		}
		r := rfPostW(t, e, rfPath(id, "/vmedia/mount"), vals, nil)
		if r.code != 200 {
			t.Fatalf("mount 应 200，得到 %d", r.code)
		}
		if !strings.Contains(r.body, "Kylin-SP3.iso") {
			t.Fatal("挂载回执的 Name 应回退到镜像文件名")
		}
		if !strings.Contains(r.body, "CD/DVD") || !strings.Contains(r.body, "已挂载") {
			t.Fatal("挂载回执应显示推断类型与已挂载状态")
		}
	})

	t.Run("空集合给空态提示", func(t *testing.T) {
		e := envWithRedfish(t, "vmediaempty")
		id := createRedfishAsset(t, e, "VEMP", "10.0.0.62", "pw")
		r := rfPostW(t, e, rfPath(id, "/vmedia/status"), url.Values{}, nil)
		if r.code != 200 || !strings.Contains(r.body, "暂无虚拟介质") {
			t.Fatalf("空集合应 200 + 「暂无虚拟介质」，得到 %d %q", r.code, r.body)
		}
	})

	t.Run("读取失败给 T-67", func(t *testing.T) {
		e := envWithRedfish(t, "vmediafail")
		id := createRedfishAsset(t, e, "VFAIL", "10.0.0.63", "pw")
		r := rfPostW(t, e, rfPath(id, "/vmedia/status"), url.Values{}, nil)
		if r.code != 200 || !strings.Contains(r.body, Text("T-67")) {
			t.Fatalf("读取失败应 200 + T-67，得到 %d %q", r.code, r.body)
		}
	})
}
