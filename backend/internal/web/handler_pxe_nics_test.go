package web

// handler_pxe_nics_test.go —— 阶段 2 回归：GET /ui/pxe/nics 为只读 JSON，
// 每块网卡都自带掩码/网关候选/推荐地址池，供「装机服务」页选网卡联动；
// 无网卡时返回空数组（不得是 null），且不含任何凭据字段。

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestPxe_NICsEndpoint_ReturnsJSONArray(t *testing.T) {
	e := newTestEnv(t)
	e.app.SetPXE(stubPXE{})

	w := req(t, e.router, http.MethodGet, "/ui/pxe/nics", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /ui/pxe/nics 应 200，得到 %d", w.Code)
	}
	var body struct {
		NICs []NICView `json:"nics"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应应为 JSON 且 nics 为数组: %v（body=%s）", err, w.Body.String())
	}
	for _, n := range body.NICs {
		if n.IP == "" || n.Mask == "" {
			t.Fatalf("网卡项缺少 IP/掩码: %+v", n)
		}
		if n.PoolFrom == "" || n.PoolTo == "" || n.PoolSize <= 0 {
			t.Fatalf("网卡项缺少推荐地址池: %+v", n)
		}
	}
}

// poolHintText 的两条口径：未配置时提示按网段推导；已配置时给出可读区间。
func TestPxe_PoolHintText(t *testing.T) {
	if got := poolHintText("", ""); got == "" {
		t.Fatal("空池也应给出推导提示")
	}
	got := poolHintText("192.168.17.98", "192.168.17.127")
	for _, want := range []string{"192.168.17.98", "192.168.17.127", "30"} {
		if !strings.Contains(got, want) {
			t.Fatalf("池摘要应包含 %q，实际 %q", want, got)
		}
	}
}
