package pxe

// admission_test.go —— 阶段 3 ② 准入清单：自动取地址、容量上限、锁定（有在跑任务）、
// 修改（MAC 不可改 / IP 留空沿用）、删除（撤准入 + 清产物 + 还地址 + 终止任务）、
// 选方案（只记 plan_id 不备料）。

import (
	"testing"
)

func admissionSvc() *Service {
	return NewService(nil, nil, nil, nil, poolCfg("192.168.17.1"))
}

// 池不可用（监听地址为空）时必须报 T-112「先去配置」，不能误报 T-108「已满」。
func TestAdmission_PoolUnsetReportsT112(t *testing.T) {
	s := NewService(nil, nil, nil, nil, DefaultConfig())
	if _, err := s.UpsertAdmission(AdmissionInput{MAC: "00:0c:29:85:df:35"}); AsCode(err) != CodePoolUnset {
		t.Fatalf("空监听地址应报 T-112，得到 %v", AsCode(err))
	}
	// 手填 IP 时不依赖池，仍可登记（容量按绝对上限判）。
	if _, err := s.UpsertAdmission(AdmissionInput{MAC: "00:0c:29:85:df:36", IP: "192.168.17.50"}); err != nil {
		t.Fatalf("手填 IP 应可登记: %v", err)
	}
}

func TestAdmission_AutoAllocatesFromPool(t *testing.T) {
	s := admissionSvc()
	got, err := s.UpsertAdmission(AdmissionInput{MAC: "00:0c:29:85:df:35", Hostname: "node-a"})
	if err != nil {
		t.Fatalf("UpsertAdmission: %v", err)
	}
	if got.IP != "192.168.17.98" {
		t.Fatalf("首台应拿到池首地址 .98，实际 %q", got.IP)
	}
	// 菜单名按 per-MAC 命名：产物未就绪时 DHCP 以 no-bootfile 跳过。
	if got.MenuName != "menu/000c2985df35.ipxe.cfg" {
		t.Fatalf("默认菜单名不符: %q", got.MenuName)
	}
	// 第二台拿下一个地址，不撞车。
	second, err := s.UpsertAdmission(AdmissionInput{MAC: "00:0c:29:85:df:36"})
	if err != nil {
		t.Fatalf("second UpsertAdmission: %v", err)
	}
	if second.IP != "192.168.17.99" {
		t.Fatalf("第二台应拿 .99，实际 %q", second.IP)
	}
	// 同 MAC 再登记（覆盖）不应占新地址。
	again, err := s.UpsertAdmission(AdmissionInput{MAC: "00:0c:29:85:df:35", IP: "192.168.17.98"})
	if err != nil || again.IP != "192.168.17.98" {
		t.Fatalf("覆盖登记应幂等: ip=%q err=%v", again.IP, err)
	}
	if used, limit := s.AdmissionCount(); used != 2 || limit != 30 {
		t.Fatalf("准入计数 want(2,30) got(%d,%d)", used, limit)
	}
}

func TestAdmission_CapacityIsThirty(t *testing.T) {
	s := admissionSvc()
	for i := 0; i < 30; i++ {
		mac := "00:0c:29:00:00:" + hex2(i)
		if _, err := s.UpsertAdmission(AdmissionInput{MAC: mac}); err != nil {
			t.Fatalf("第 %d 台应允许: %v", i+1, err)
		}
	}
	_, err := s.UpsertAdmission(AdmissionInput{MAC: "00:0c:29:00:01:00"})
	if code := AsCode(err); code != CodeAdmissionFull {
		t.Fatalf("第 31 台应报清单已满 T-108，实际 %v", code)
	}
	// 覆盖已有 MAC 不受容量限制。
	if _, err := s.UpsertAdmission(AdmissionInput{MAC: "00:0c:29:00:00:00", IP: "192.168.17.120"}); err != nil {
		t.Fatalf("覆盖登记不应受容量限制: %v", err)
	}
}

func hex2(v int) string {
	const digits = "0123456789abcdef"
	return string([]byte{digits[(v>>4)&0xf], digits[v&0xf]})
}

func TestAdmission_LockedWhileTaskActive(t *testing.T) {
	s := admissionSvc()
	if _, err := s.UpsertAdmission(AdmissionInput{MAC: "00:0c:29:85:df:35"}); err != nil {
		t.Fatalf("UpsertAdmission: %v", err)
	}
	if s.AdmissionLocked("00:0c:29:85:df:35") {
		t.Fatal("无任务时不应锁定")
	}
	taskID := s.RegisterInstallTaskFor("000c2985df35", "192.168.17.98", 0, "")
	if taskID == "" {
		t.Fatal("任务 ID 不应为空")
	}
	if !s.AdmissionLocked("000c2985df35") {
		t.Fatal("有在跑任务应视为已下发并锁定")
	}
	// 锁定后改 / 删都被拒（T-109），提示先去 ⑤ 终止任务。
	if _, err := s.ModifyAdmission(AdmissionInput{MAC: "00:0c:29:85:df:35", Hostname: "x"}); AsCode(err) != CodeAdmissionLocked {
		t.Fatalf("锁定后应拒绝修改: %v", err)
	}
	if err := s.DeleteAdmission("00:0c:29:85:df:35"); AsCode(err) != CodeAdmissionLocked {
		t.Fatalf("锁定后应拒绝删除: %v", err)
	}
}

func TestAdmission_DeleteAlsoSettlesTaskAndLease(t *testing.T) {
	s := admissionSvc()
	if _, err := s.UpsertAdmission(AdmissionInput{MAC: "00:0c:29:85:df:35"}); err != nil {
		t.Fatalf("UpsertAdmission: %v", err)
	}
	// 删除前先把任务终结，模拟「⑤ 终止后回 ② 删除」的正常顺序。
	id := s.RegisterInstallTaskFor("000c2985df35", "192.168.17.98", 0, "")
	if _, err := s.CancelTaskSettle(id); err != nil {
		t.Fatalf("CancelTaskSettle: %v", err)
	}
	if err := s.DeleteAdmission("00:0c:29:85:df:35"); err != nil {
		t.Fatalf("DeleteAdmission: %v", err)
	}
	if s.hasTarget("00:0c:29:85:df:35") {
		t.Fatal("删除后准入应消失")
	}
	if used, _ := s.PoolUsage(); used != 0 {
		t.Fatalf("删除后地址应归还，已用 %d", used)
	}
	// 再删一次：应报「不存在」而不是静默重复成功。
	if err := s.DeleteAdmission("00:0c:29:85:df:35"); AsCode(err) != CodeAdmissionNotFound {
		t.Fatalf("重复删除应报 T-110: %v", err)
	}
}

func TestAdmission_ModifyKeepsIPWhenBlankAndMACImmutable(t *testing.T) {
	s := admissionSvc()
	if _, err := s.UpsertAdmission(AdmissionInput{MAC: "00:0c:29:85:df:35", IP: "192.168.17.101", Hostname: "old"}); err != nil {
		t.Fatalf("UpsertAdmission: %v", err)
	}
	got, err := s.ModifyAdmission(AdmissionInput{MAC: "00:0c:29:85:df:35", Hostname: "new"})
	if err != nil {
		t.Fatalf("ModifyAdmission: %v", err)
	}
	if got.IP != "192.168.17.101" || got.Hostname != "new" {
		t.Fatalf("IP 应沿用、主机名应更新，实际 %+v", got)
	}
	// MAC 不在输入里生效：按另一个 MAC 修改只会报「不存在」，不会改到别的机器。
	if _, err := s.ModifyAdmission(AdmissionInput{MAC: "00:0c:29:85:df:99"}); AsCode(err) != CodeAdmissionNotFound {
		t.Fatalf("改不存在的 MAC 应报 T-110: %v", err)
	}
}

func TestAdmission_AssignPlanOnlyRecordsPlanID(t *testing.T) {
	s := admissionSvc()
	if _, err := s.UpsertAdmission(AdmissionInput{MAC: "00:0c:29:85:df:35"}); err != nil {
		t.Fatalf("UpsertAdmission: %v", err)
	}
	got, err := s.AssignPlan("00:0c:29:85:df:35", 5)
	if err != nil {
		t.Fatalf("AssignPlan: %v", err)
	}
	if got.PlanID != 5 {
		t.Fatalf("plan_id 应写入准入，实际 %d", got.PlanID)
	}
	// 备料前不应产生任务（③ 只挂方案）。
	if tasks, _ := s.Tasks(); len(tasks) != 0 {
		t.Fatalf("AssignPlan 不应创建任务，实际 %d 条", len(tasks))
	}
	if _, err := s.AssignPlan("00:0c:29:85:df:35", 0); AsCode(err) != CodeConfig {
		t.Fatalf("plan_id=0 应报配置非法: %v", err)
	}
}
