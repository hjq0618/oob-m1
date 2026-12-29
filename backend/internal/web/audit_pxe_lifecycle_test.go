package web

// audit_pxe_lifecycle_test.go —— E2 收口取证：走 /pxe/service/enable 与 /disable
// 完整 HTTP + 中间件链路，核对落库审计行的 enabled / dhcp_mode 摘要与 actor / 时间字段。
// detail 由 F 路在 auditwrite.go 的 pxeServiceDetail 补齐；本文件只读取审计 sink 与
// 既有桩，不改 auditwrite.go / handler / 模板。

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"oob-m1/internal/audit"
)

func TestPxeLifecycle_AuditRowsEnableDisable(t *testing.T) {
	e := newTestEnv(t)
	const ct = "application/x-www-form-urlencoded"

	// 启用（E-51；确认表单透传当前 dhcp_mode=off）。
	w := req(t, e.router, http.MethodPost, "/pxe/service/enable", testHost, csrfHeader(e),
		formBody(makeV("csrf_token", e.app.csrf.Token(), "confirm", "1", "dhcp_mode", "off")), ct)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /pxe/service/enable → %d，期望 200", w.Code)
	}

	// 停用（E-52；表单不透传 dhcp_mode，摘要回读当前配置）。
	w = req(t, e.router, http.MethodPost, "/pxe/service/disable", testHost, csrfHeader(e),
		formBody(makeV("csrf_token", e.app.csrf.Token(), "confirm", "1")), ct)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /pxe/service/disable → %d，期望 200", w.Code)
	}

	// 异步 sink 先排空再查询，保证两行都落库。
	e.sink.Shutdown(context.Background())
	rows, err := e.sink.Query(audit.Filter{TargetKind: "pxe_service", Limit: 50})
	if err != nil {
		t.Fatalf("查询 pxe_service 审计行失败: %v", err)
	}

	var enabledRow, disabledRow *audit.Row
	for i := range rows {
		r := rows[i]
		if r.Op != "update" || r.TargetKind != "pxe_service" {
			continue
		}
		switch {
		case strings.Contains(r.DetailMasked, `"enabled":true`):
			enabledRow = &rows[i]
		case strings.Contains(r.DetailMasked, `"enabled":false`):
			disabledRow = &rows[i]
		}
	}
	if enabledRow == nil {
		t.Fatal("启用行未落 `\"enabled\":true` 摘要")
	}
	if disabledRow == nil {
		t.Fatal("停用行未落 `\"enabled\":false` 摘要")
	}

	// 原文打印两行，供核对 occurred_at / actor_type / actor_id / op / target_kind /
	// target_id / result / detail_masked。
	t.Logf("audit row[enable]:  occurred_at=%s actor_type=%s actor_id=%s op=%s target_kind=%s target_id=%d result=%s error_code=%s detail_masked=%q",
		enabledRow.OccurredAt, enabledRow.ActorType, enabledRow.ActorID, enabledRow.Op,
		enabledRow.TargetKind, enabledRow.TargetID, enabledRow.Result, enabledRow.ErrorCode, enabledRow.DetailMasked)
	t.Logf("audit row[disable]: occurred_at=%s actor_type=%s actor_id=%s op=%s target_kind=%s target_id=%d result=%s error_code=%s detail_masked=%q",
		disabledRow.OccurredAt, disabledRow.ActorType, disabledRow.ActorID, disabledRow.Op,
		disabledRow.TargetKind, disabledRow.TargetID, disabledRow.Result, disabledRow.ErrorCode, disabledRow.DetailMasked)

	for _, r := range []*audit.Row{enabledRow, disabledRow} {
		if r.Result != "ok" {
			t.Fatalf("启用/停用成功行 result 应为 ok，得到 %q", r.Result)
		}
		if r.ActorType == "" || r.ActorID == "" || r.OccurredAt == "" {
			t.Fatalf("审计行缺 actor/时间字段: %+v", r)
		}
		if !strings.Contains(r.DetailMasked, `"dhcp_mode":`) {
			t.Fatalf("摘要缺 dhcp_mode 字段: %q", r.DetailMasked)
		}
	}
	// 两行摘要必须能区分启用/停用，且不是同一串。
	if enabledRow.DetailMasked == disabledRow.DetailMasked {
		t.Fatalf("启用/停用摘要相同，无法区分两态: %q", enabledRow.DetailMasked)
	}
	if !strings.Contains(enabledRow.DetailMasked, `"dhcp_mode":"off"`) {
		t.Fatalf("启用行 dhcp_mode 应为 off，实际 %q", enabledRow.DetailMasked)
	}
	if !strings.Contains(disabledRow.DetailMasked, `"dhcp_mode":"off"`) {
		t.Fatalf("停用行 dhcp_mode 应为 off（回读当前配置），实际 %q", disabledRow.DetailMasked)
	}
}
