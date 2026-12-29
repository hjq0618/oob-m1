package pipeline

import "testing"

// TestActorDefault 未调用 SetActor 时审计主体必须与历史值逐字一致。
func TestActorDefault(t *testing.T) {
	s := &Service{}
	at, aid := s.actor()
	if at != "unauthenticated-local" || aid != "local-single-tenant" {
		t.Fatalf("默认主体错误：%s / %s", at, aid)
	}
}

// TestActorSetAndFallback 启用认证后主体被改写；空值回落到默认，避免写出空主体。
func TestActorSetAndFallback(t *testing.T) {
	s := &Service{}
	s.SetActor("session", "local-admin")
	at, aid := s.actor()
	if at != "session" || aid != "local-admin" {
		t.Fatalf("主体未生效：%s / %s", at, aid)
	}
	s.SetActor("", "")
	at, aid = s.actor()
	if at != "unauthenticated-local" || aid != "local-single-tenant" {
		t.Fatalf("空值应回落默认：%s / %s", at, aid)
	}
}
