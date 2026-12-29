package pxe

// settle_test.go —— 阶段 0.4 结算语义的回归用例：
//   - 终止任务 = 删该台本次装机产物 + 归还地址，准入保留；
//   - 停用服务 = 终止在跑任务（同样结算），但不清准入；
//   - ②删除（ReleaseTarget）= 撤准入 + 回收产物 + 还地址；
//   - 重试只针对终态任务，新建任务不动旧任务、不碰准入。

import (
	"os"
	"path/filepath"
	"testing"
)

const settleMAC = "00:11:22:33:44:55"

// registerOne 备料并登记一台，返回任务 ID。
func registerOne(t *testing.T, s *Service, mac string) (string, InstallPlan) {
	t.Helper()
	in := defaultInstallInput()
	in.MAC = mac
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("备料 %s 失败: %v", mac, err)
	}
	id := s.RegisterInstallTaskFor(macKey(mac), plan.TargetIP, 0, "IPMI")
	return id, plan
}

func mustExist(t *testing.T, dir, name string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(name))); err != nil {
		t.Fatalf("产物应存在 %s: %v", name, err)
	}
}

func mustMissing(t *testing.T, dir, name string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(name))); !os.IsNotExist(err) {
		t.Fatalf("产物应已删除 %s（err=%v）", name, err)
	}
}

// 终止任务：删产物 + 还地址，准入仍在。
func TestSettle_CancelTaskKeepsAdmission(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)
	id, plan := registerOne(t, s, settleMAC)

	mustExist(t, dir, plan.TargetChainName)
	mustExist(t, dir, "menu/"+macKey(settleMAC)+".ipxe.cfg")
	mustExist(t, dir, "answer/"+macKey(settleMAC)+".ks")
	if _, ok := s.BootTargetFor(macKey(settleMAC)); !ok {
		t.Fatal("前提：备料后应在准入表")
	}

	st, err := s.CancelTaskSettle(id)
	if err != nil {
		t.Fatalf("终止任务失败: %v", err)
	}
	if st.Artifacts == 0 || !st.LeaseReleased || !st.AdmissionKept {
		t.Fatalf("结算回执不完整: %+v", st)
	}
	mustMissing(t, dir, "boot/"+macKey(settleMAC)+".ipxe")
	mustMissing(t, dir, "menu/"+macKey(settleMAC)+".ipxe.cfg")
	mustMissing(t, dir, "answer/"+macKey(settleMAC)+".ks")
	if _, ok := s.BootTargetFor(macKey(settleMAC)); !ok {
		t.Fatal("终止任务不得撤准入")
	}
	if tv, _ := s.TaskStatus(id); string(tv.Stage) != string(StageCancelled) {
		t.Fatalf("终止后阶段应为已取消，得到 %v", tv.Stage)
	}
}

// 停用服务：在跑任务被终止并结算，准入全保留。
func TestSettle_AbortActiveTasksKeepsAdmission(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)
	id, _ := registerOne(t, s, settleMAC)

	s.AbortActiveTasks()
	mustMissing(t, dir, "boot/"+macKey(settleMAC)+".ipxe")
	mustMissing(t, dir, "menu/"+macKey(settleMAC)+".ipxe.cfg")
	if _, ok := s.BootTargetFor(macKey(settleMAC)); !ok {
		t.Fatal("停用服务不得清准入")
	}
	if tv, _ := s.TaskStatus(id); string(tv.Stage) != string(StageAborted) {
		t.Fatalf("停用后阶段应为已终止，得到 %v", tv.Stage)
	}
}

// ②删除（撤准入）：准入没了、产物回收、地址归还。
func TestSettle_ReleaseTargetRemovesAdmission(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)
	_, _ = registerOne(t, s, settleMAC)

	if !s.ReleaseTarget(macKey(settleMAC)) {
		t.Fatal("撤准入应报告原本在册")
	}
	if _, ok := s.BootTargetFor(macKey(settleMAC)); ok {
		t.Fatal("撤准入后不应仍在表内")
	}
	mustMissing(t, dir, "boot/"+macKey(settleMAC)+".ipxe")
}

// 重试：只针对终态任务新建一条，旧任务保留、准入不动。
func TestSettle_RetryCreatesNewTask(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)
	id, _ := registerOne(t, s, settleMAC)

	if _, err := s.RetryTask(id); err == nil {
		t.Fatal("活跃任务不应允许重试")
	}
	if _, err := s.CancelTaskSettle(id); err != nil {
		t.Fatalf("终止任务失败: %v", err)
	}
	newID, err := s.RetryTask(id)
	if err != nil {
		t.Fatalf("终态任务重试应成功: %v", err)
	}
	if newID == id {
		t.Fatal("重试应产生新任务 ID")
	}
	if tv, err := s.TaskStatus(id); err != nil || string(tv.Stage) != string(StageCancelled) {
		t.Fatalf("旧任务应保持已取消: %v %v", tv.Stage, err)
	}
	if tv, err := s.TaskStatus(newID); err != nil || string(tv.Stage) != string(StagePending) {
		t.Fatalf("新任务应从待处理开始: %v %v", tv.Stage, err)
	}
	if _, ok := s.BootTargetFor(macKey(settleMAC)); !ok {
		t.Fatal("重试不应动准入")
	}
}
