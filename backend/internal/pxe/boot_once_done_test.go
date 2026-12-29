package pxe

// boot_once_done_test.go —— 「装完回执一到就别再发装机 chain」的回归测试。
//
// 缺陷现场（2026-12-04，Win2019 UEFI 整机）：onceLocalGrace=30min 宽限期内专用
// chain 照发，而备料时 flipMenuDefaultToInstall 已把菜单默认项改成安装项，于是
// 装完重启 → 菜单 3 秒倒计时 → 自动擦盘重装，连续三遍。
// 修复判据：完成回执把任务推到 StageDone，DHCP 侧据此立刻停发装机 chain。

import (
	"strconv"
	"testing"
	"time"
)

// addTaskForMAC 在服务里登记一条任务（测试用，模拟备料时创建的进程内任务）。
func addTaskForMAC(s *Service, id, macHex string, stage Stage, createdAt time.Time) {
	s.mu.Lock()
	s.tasks[id] = &Task{ID: id, MAC: macHex, Stage: stage, CreatedAt: createdAt, UpdatedAt: createdAt}
	s.mu.Unlock()
}

// consumedOnceTarget 准备一台已消费 chain 的一次性目标，返回服务、配置与请求。
func consumedOnceTarget(t *testing.T) (*Service, PXEConfig, *DHCPMessage, string) {
	t.Helper()
	s := onceTestService(t)
	cfg := DefaultConfig()
	cfg.Bind = "192.168.10.5"
	cfg.NextServer = "192.168.10.5"
	req := dhcpReqForMAC("00:11:22:33:44:55", true)
	biosArch(req)
	if !s.ConsumeBootTargetChain("boot/001122334455.ipxe") {
		t.Fatal("专用 chain 首次分发应把登记项标记为已消费")
	}
	wantChain := "http://192.168.10.5:" + strconv.Itoa(cfg.HTTPPort) + "/boot/001122334455.ipxe"
	return s, cfg, req, wantChain
}

func TestBootOnce_InstallDone_StopsInstallChain(t *testing.T) {
	s, cfg, req, wantChain := consumedOnceTarget(t)
	next := parseIPv4ForTest(t, "192.168.10.5")
	wantLocal := "http://192.168.10.5:" + strconv.Itoa(cfg.HTTPPort) + "/" + localBootChainName

	// 宽限期内：没有完成回执时照旧发专用 chain（保住 iPXE 网络重试能力）。
	addTaskForMAC(s, "t1", "001122334455", StageAnswer, time.Now())
	if bf, ok := s.bootfileFor(req, cfg, next); !ok || bf != wantChain {
		t.Fatalf("未收到完成回执时应继续下发专用 chain，得到 ok=%v bf=%q", ok, bf)
	}

	// 收到完成回执（任务推进到 StageDone）→ 立刻改下发本地盘，不等 30 分钟。
	s.ObserveByMAC("00:11:22:33:44:55", string(StageDone))
	if bf, ok := s.bootfileFor(req, cfg, next); !ok || bf != wantLocal {
		t.Fatalf("装完回执到达后应改下发本地盘 chain，得到 ok=%v bf=%q", ok, bf)
	}
}

func TestBootOnce_NewerTaskNotDone_KeepsInstallChain(t *testing.T) {
	s, cfg, req, wantChain := consumedOnceTarget(t)
	next := parseIPv4ForTest(t, "192.168.10.5")
	now := time.Now()

	// 上一轮已装完（Done），随后又为同 MAC 新建了重装任务（更新的一条，仍在早期阶段）。
	addTaskForMAC(s, "old", "001122334455", StageDone, now.Add(-2*time.Hour))
	addTaskForMAC(s, "new", "001122334455", StagePending, now)

	if bf, ok := s.bootfileFor(req, cfg, next); !ok || bf != wantChain {
		t.Fatalf("最新任务未装完时应继续下发专用 chain（不能沿用旧任务的 Done），得到 ok=%v bf=%q", ok, bf)
	}
}

func TestInstallCompletedFor_NoTaskIsFalse(t *testing.T) {
	s := onceTestService(t)
	if s.installCompletedFor("001122334455") {
		t.Fatal("没有任务时不应判定为已装完")
	}
	if s.installCompletedFor("") || s.installCompletedFor("not-a-mac") {
		t.Fatal("非法 MAC 应 fail-closed 返回 false")
	}
}
