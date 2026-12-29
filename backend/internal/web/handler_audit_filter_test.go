package web

// handler_audit_filter_test.go —— T3（Bug2 审计筛选为空）回归：
// datetime-local / RFC3339 输入统一归一化为与库内 occurred_at 逐字可比的
// RFC3339 UTC 字符串；Until 推到分钟末尾 +59s；其它参数不变。

import (
	"net/url"
	"testing"
	"time"
)

func TestNormalizeAuditTime_RFC3339(t *testing.T) {
	// 带 Z：原样（UTC）。
	if got := normalizeAuditTime("2026-01-02T03:04:05Z", false); got != "2026-01-02T03:04:05Z" {
		t.Fatalf("RFC3339 Z 归一失败: %q", got)
	}
	// 带偏移：转 UTC。+08:00 的 11:04 → 03:04Z。
	if got := normalizeAuditTime("2026-01-02T11:04:05+08:00", false); got != "2026-01-02T03:04:05Z" {
		t.Fatalf("RFC3339 偏移转 UTC 失败: %q", got)
	}
}

func TestNormalizeAuditTime_DateTimeLocal_UTC(t *testing.T) {
	want := time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC).Format("2006-01-02T15:04:05Z")
	if got := normalizeAuditTime("2026-01-02T03:04", false); got != want {
		t.Fatalf("datetime-local 归一失败: got=%q want=%q（本机时区 %v）", got, want, time.Local)
	}
}

func TestNormalizeAuditTime_UntilEndOfMinute(t *testing.T) {
	if got := normalizeAuditTime("2026-01-02T03:04", true); got != "2026-01-02T03:04:59Z" {
		t.Fatalf("Until 应推到分钟末尾 +59s: %q", got)
	}
	// RFC3339 到秒也推到分钟末尾。
	if got := normalizeAuditTime("2026-01-02T03:04:05Z", true); got != "2026-01-02T03:04:59Z" {
		t.Fatalf("RFC3339 Until 应推到分钟末尾: %q", got)
	}
}

func TestNormalizeAuditTime_InvalidPassthrough(t *testing.T) {
	if got := normalizeAuditTime("not-a-time", false); got != "not-a-time" {
		t.Fatalf("非法输入应原样返回: %q", got)
	}
	if got := normalizeAuditTime("  ", false); got != "" {
		t.Fatalf("空白输入应为空: %q", got)
	}
}

func TestParseAuditFilter_NormalizesAndKeepsOthers(t *testing.T) {
	f := parseAuditFilter(url.Values{
		"since": {"2026-01-02T03:04"},
		"until": {"2026-01-02T04:05"},
		"op":    {"power-on"}, "target_kind": {"asset"},
		"request_id": {"req-1"}, "target_id": {"42"},
	})
	if f.Since != "2026-01-02T03:04:00Z" {
		t.Fatalf("Since 归一失败: %q", f.Since)
	}
	if f.Until != "2026-01-02T04:05:59Z" {
		t.Fatalf("Until 归一失败: %q", f.Until)
	}
	if f.Op != "power-on" || f.TargetKind != "asset" || f.RequestID != "req-1" || f.TargetID != 42 {
		t.Fatalf("其它参数被改动: %+v", f)
	}
}
