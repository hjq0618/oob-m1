package redfish

import (
	"testing"
)

// TestVMediaRefOnlyCollection 覆盖 DMTF 集合「只给引用」的判定与引用提取：
// 引用形态必须判真（触发逐成员展开），内联形态必须判假（直接用集合值）。
func TestVMediaRefOnlyCollection(t *testing.T) {
	refOnly := map[string]any{"Members": []any{
		map[string]any{"@odata.id": "/redfish/v1/Systems/System.Embedded.1/VirtualMedia/Cd"},
		map[string]any{"@odata.id": "/redfish/v1/Systems/System.Embedded.1/VirtualMedia/Usb1"},
	}}
	if !IsRefOnlyCollection(refOnly) {
		t.Fatal("仅 @odata.id 的 Members 应判为引用形态")
	}
	refs := VMediaMemberRefs(refOnly)
	if len(refs) != 2 || refs[1] != "/redfish/v1/Systems/System.Embedded.1/VirtualMedia/Usb1" {
		t.Fatalf("引用提取错误：%+v", refs)
	}

	inline := map[string]any{"Members": []any{
		map[string]any{"@odata.id": "/x/Cd", "Id": "Cd", "Inserted": true, "Image": "a.iso"},
	}}
	if IsRefOnlyCollection(inline) {
		t.Fatal("内联成员不应判为引用形态，否则会多发一次 GET")
	}
	if IsRefOnlyCollection(map[string]any{"Members": []any{}}) {
		t.Fatal("空集合不应判为引用形态")
	}
}

// TestVMediaFrom_EntryNormalization 覆盖三种 payload 形态下的展示字段兜底：
// 标准 DMTF（字段齐全）、国内 BMC 常见最小形态（只有 Image）、空壳成员（字段全空）。
func TestVMediaFrom_EntryNormalization(t *testing.T) {
	cases := []struct {
		name     string
		payload  map[string]any
		wantName string
		wantType string
		wantURI  string
	}{
		{
			name: "标准 DMTF：Name 与 MediaTypes 齐全，取 InsertedMediaType",
			payload: map[string]any{
				"Id": "Cd", "Name": "Virtual CD", "Inserted": true,
				"Image": "http://bmc/media/ubuntu.iso", "MediaTypes": []any{"CD", "DVD"},
				"InsertedMediaType": "DVD",
			},
			wantName: "Virtual CD", wantType: "DVD", wantURI: "http://bmc/media/ubuntu.iso",
		},
		{
			name: "最小形态：Name 空 → 取 URI 文件名，类型由 .iso 推断",
			payload: map[string]any{
				"Id": "Cd", "Inserted": true,
				"Image": "https://h:8081/iso/abc/Kylin-SP3.iso?token=xyz",
			},
			wantName: "Kylin-SP3.iso", wantType: "CD/DVD",
			wantURI: "https://h:8081/iso/abc/Kylin-SP3.iso?token=xyz",
		},
		{
			name: ".img 后缀推断 USBStick，且百分号编码解码",
			payload: map[string]any{
				"Id": "Usb1", "Inserted": true,
				"Image": "/share/%E7%B3%BB%E7%BB%9F.img",
			},
			wantName: "系统.img", wantType: "USBStick", wantURI: "/share/%E7%B3%BB%E7%BB%9F.img",
		},
		{
			name:    "空壳成员：Name/URI/类型全空，且不猜类型",
			payload: map[string]any{"Id": "Cd", "Inserted": false},
			wantName: "", wantType: "", wantURI: "",
		},
	}
	for _, tc := range cases {
		got := vmediaFrom(tc.payload)
		if got.Name != tc.wantName {
			t.Fatalf("%s: Name=%q want %q", tc.name, got.Name, tc.wantName)
		}
		if got.MediaType != tc.wantType {
			t.Fatalf("%s: MediaType=%q want %q", tc.name, got.MediaType, tc.wantType)
		}
		if got.ImageURI != tc.wantURI {
			t.Fatalf("%s: ImageURI=%q want %q", tc.name, got.ImageURI, tc.wantURI)
		}
	}
}

// TestVMediaFrom_MediaTypeFromVendorFields 覆盖厂商用单值 MediaType 而非 InsertedMediaType 的情况。
func TestVMediaFrom_MediaTypeFromVendorFields(t *testing.T) {
	got := vmediaFrom(map[string]any{
		"Id": "Cd", "Inserted": true, "Image": "x.bin", "MediaType": "CD",
	})
	if got.MediaType != "CD" {
		t.Fatalf("MediaType 应取厂商单值字段，得到 %q", got.MediaType)
	}
	// 后缀不可判定时必须留空，不能猜成 CD/DVD。
	if got := vmediaFrom(map[string]any{"Id": "Cd", "Image": "x.bin"}); got.MediaType != "" {
		t.Fatalf(".bin 不应被推断出类型，得到 %q", got.MediaType)
	}
}
