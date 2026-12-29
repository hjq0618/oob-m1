package pxe

// plan_clear_test.go —— ③ 移除/清空计划、「停用服务」与「关闭工具」的语义边界：
//   - ClearPlan 只清 plan_id，不动准入、地址、产物；
//   - ClearAllPlans 把全部行清 0，返回清掉的台数；
//   - Disable（停用服务）只停监听/终止任务，③/④ 的计划保留；
//   - Shutdown（关闭工具）才清空 ③/④，② 准入条目保留。

import (
	"context"
	"testing"
)

func TestClearPlan_KeepsAdmission(t *testing.T) {
	s := admissionSvc()
	if _, err := s.UpsertAdmission(AdmissionInput{MAC: "00:0c:29:85:df:35"}); err != nil {
		t.Fatalf("UpsertAdmission: %v", err)
	}
	if _, err := s.AssignPlan("000c2985df35", 5); err != nil {
		t.Fatalf("AssignPlan: %v", err)
	}
	got, err := s.ClearPlan("000c2985df35")
	if err != nil {
		t.Fatalf("ClearPlan: %v", err)
	}
	if got.PlanID != 0 {
		t.Fatalf("plan_id 应被清 0，实际 %d", got.PlanID)
	}
	if got.IP != "192.168.17.98" || got.MAC == "" {
		t.Fatalf("准入行本身应保留（MAC/IP 不变），实际 %+v", got)
	}
	if t2, ok := s.BootTargetFor("000c2985df35"); !ok || t2.PlanID != 0 {
		t.Fatal("ClearPlan 后仍是准入清单里的一条")
	}
}

func TestClearAllPlans(t *testing.T) {
	s := admissionSvc()
	for _, mac := range []string{"00:0c:29:85:df:35", "00:0c:29:7e:9b:c8"} {
		if _, err := s.UpsertAdmission(AdmissionInput{MAC: mac}); err != nil {
			t.Fatalf("UpsertAdmission %s: %v", mac, err)
		}
		if _, err := s.AssignPlan(mac, 5); err != nil {
			t.Fatalf("AssignPlan %s: %v", mac, err)
		}
	}
	if n := s.ClearAllPlans(); n != 2 {
		t.Fatalf("应清掉 2 台，实际 %d", n)
	}
	for _, mac := range []string{"00:0c:29:85:df:35", "00:0c:29:7e:9b:c8"} {
		if t2, ok := s.BootTargetFor(mac); !ok || t2.PlanID != 0 {
			t.Fatalf("%s 应仍准入且 plan_id=0", mac)
		}
	}
	// 幂等：再跑一次清 0 台，不报错。
	if n := s.ClearAllPlans(); n != 0 {
		t.Fatalf("重复清空应为 0，实际 %d", n)
	}
}

// 停用服务 ≠ 收工：只停监听、终止在跑任务，③/④ 的计划必须保留（回头重新启用接着装）。
func TestDisable_KeepsPlans(t *testing.T) {
	s := admissionSvc()
	if _, err := s.UpsertAdmission(AdmissionInput{MAC: "00:0c:29:85:df:35"}); err != nil {
		t.Fatalf("UpsertAdmission: %v", err)
	}
	if _, err := s.AssignPlan("000c2985df35", 5); err != nil {
		t.Fatalf("AssignPlan: %v", err)
	}
	if _, err := s.Disable(ConfirmEnable); err != nil {
		t.Fatalf("Disable: %v", err)
	}
	t2, ok := s.BootTargetFor("000c2985df35")
	if !ok {
		t.Fatal("停用不得删准入条目")
	}
	if t2.PlanID != 5 {
		t.Fatalf("停用不应清计划（③/④ 保留），实际 plan_id=%d", t2.PlanID)
	}
}

// 关闭工具 = 收工：③ 装机计划与 ④ 启动目标机在 Shutdown 里清空，② 准入条目保留。
func TestShutdown_ClearsPlansKeepsAdmission(t *testing.T) {
	s := admissionSvc()
	if _, err := s.UpsertAdmission(AdmissionInput{MAC: "00:0c:29:85:df:35"}); err != nil {
		t.Fatalf("UpsertAdmission: %v", err)
	}
	if _, err := s.AssignPlan("000c2985df35", 5); err != nil {
		t.Fatalf("AssignPlan: %v", err)
	}
	if err := s.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	t2, ok := s.BootTargetFor("000c2985df35")
	if !ok {
		t.Fatal("关闭工具不得删准入条目")
	}
	if t2.PlanID != 0 {
		t.Fatalf("关闭工具后 plan_id 应为 0（③/④ 清空），实际 %d", t2.PlanID)
	}
	// 幂等：再关一次不报错、余量仍为 0。
	if err := s.Shutdown(context.Background()); err != nil {
		t.Fatalf("重复 Shutdown: %v", err)
	}
}
