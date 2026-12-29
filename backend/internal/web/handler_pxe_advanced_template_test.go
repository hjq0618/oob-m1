package web

// handler_pxe_advanced_template_test.go —— P2：高级手写分区模板只读端点。

import (
	"net/http"
	"strings"
	"testing"
)

func TestAdvancedTemplateEndpoint_PerFamily(t *testing.T) {
	e := newTestEnv(t)

	cases := []struct {
		query  string
		expect []string
	}{
		{"target_os=kylin", []string{"volgroup vg0 pv.01", "--percent=100 --grow", "# 方案二"}},
		{"target_os=centos-rhel&os_version=6.8", []string{"--size=51200", "fstype=ext4"}},
		{"target_os=ubuntu", []string{"storage:", "layout:", "name: direct"}},
		{"target_os=ubuntu&answer_format=preseed", []string{"partman-auto/method"}},
	}

	for _, tc := range cases {
		w := req(t, e.router, http.MethodGet, "/ui/pxe/advanced-template?"+tc.query, testHost, nil, nil, "")
		if w.Code != http.StatusOK {
			t.Fatalf("%s → %d，期望 200", tc.query, w.Code)
		}
		body := w.Body.String()
		for _, want := range tc.expect {
			if !strings.Contains(body, want) {
				t.Fatalf("%s 模板缺少 %q:\n%s", tc.query, want, body)
			}
		}
		if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
			t.Fatalf("%s Content-Type=%q，期望 text/plain", tc.query, ct)
		}
	}
}

func TestAdvancedTemplateEndpoint_RejectsUnknownOs(t *testing.T) {
	e := newTestEnv(t)
	for _, q := range []string{"target_os=windows", "target_os=", "target_os=kylin&answer_format=bogus"} {
		w := req(t, e.router, http.MethodGet, "/ui/pxe/advanced-template?"+q, testHost, nil, nil, "")
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s → %d，期望 400", q, w.Code)
		}
	}
}
