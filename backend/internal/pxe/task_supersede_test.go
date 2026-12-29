package pxe

import (
	"testing"
	"time"
)

// 单目标语义：重新下发时，除保留的那条之外，所有非终态任务必须落「已取代(新目标)」，
// 且记录被谁顶替；人工取消的任务不动（取消与取代是两种事实）。
func TestSupersedeOtherTasks_MarksNonTerminalOnly(t *testing.T) {
	s := NewService(nil, nil, nil, nil, DefaultConfig())

	cancelled := s.RegisterInstallTaskFor("00:0c:29:26:2a:b3", "192.168.17.222", 5, "IPMI")
	if err := s.CancelTask(cancelled); err != nil {
		t.Fatalf("取消任务应成功: %v", err)
	}
	active := s.RegisterInstallTaskFor("00:0c:29:7e:9b:c8", "192.168.17.221", 0, "IPMI")
	keep := s.RegisterInstallTaskFor("00:0c:29:85:df:35", "192.168.17.223", 0, "IPMI")

	n := s.SupersedeOtherTasks(keep)
	if n != 1 {
		t.Fatalf("应只取代 1 条非终态任务，实际 %d", n)
	}

	views, err := s.Tasks()
	if err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]TaskView, len(views))
	for _, v := range views {
		byID[v.ID] = v
	}
	if v := byID[keep]; v.IsTerminal || v.Stage != string(StagePending) {
		t.Fatalf("保留任务不得被改写: %+v", v)
	}
	if v := byID[active]; !v.IsTerminal || v.Stage != string(StageSuperseded) ||
		v.SupersededBy != keep || v.EndReason != endReasons[StageSuperseded] {
		t.Fatalf("旧活跃任务应落「已取代」并记录顶替者: %+v", v)
	}
	if v := byID[cancelled]; !v.IsTerminal || v.Stage != string(StageCancelled) {
		t.Fatalf("人工取消的任务不得被改成已取代: %+v", v)
	}
}

// 已取代是终态：迟到的引导事件不得把它顶回中间阶段（此前旁路阶段 stageIndex=-1，
// 迟到事件会把已取消任务推回 DHCP 等阶段，现场表现为「取消过的机器又活过来」）。
func TestSupersededTask_NotRevivedByLateEvents(t *testing.T) {
	s := NewService(nil, nil, nil, nil, DefaultConfig())
	old := s.RegisterInstallTaskFor("00:0c:29:26:2a:b3", "192.168.17.222", 5, "IPMI")
	keep := s.RegisterInstallTaskFor("00:0c:29:85:df:35", "192.168.17.223", 0, "IPMI")
	s.SupersedeOtherTasks(keep)

	s.ObserveByMAC("00:0c:29:26:2a:b3", string(StageDHCP))
	s.ObserveByIP("192.168.17.222", string(StageBootFile))
	s.Observe(old, BootEvent{TaskID: old, Stage: string(StageKernel)})

	v, err := s.TaskStatus(old)
	if err != nil {
		t.Fatalf("已取代任务查询不应报错: %v", err)
	}
	if v.Stage != string(StageSuperseded) || v.SupersededBy != keep {
		t.Fatalf("已取代任务被迟到事件推进了: %+v", v)
	}
	if v.HasTimeout {
		t.Fatalf("已取代任务不参与超时判定: %+v", v)
	}
}

// 已取代任务不再作为「监听中(未认领)」的认领来源：认领钩子不得把被顶替的任务复活。
func TestSupersededUnclaimedTask_NotClaimable(t *testing.T) {
	s := NewService(nil, nil, nil, nil, DefaultConfig())
	old := s.RegisterInstallTask(5, "IPMI") // 空 MAC → 未认领
	keep := s.RegisterInstallTaskFor("00:0c:29:85:df:35", "192.168.17.223", 0, "IPMI")
	s.SupersedeOtherTasks(keep)

	if s.hasUnclaimedInstallTask() {
		t.Fatal("已取代的未认领任务不得再被当作认领候选")
	}
	if err := s.ClaimByMAC("00:0c:29:26:2a:b3"); err == nil {
		t.Fatal("已取代任务不应被认领")
	}
	if _, err := s.TaskStatus(old); err != nil {
		t.Fatal(err)
	}
}

// 已取消任务同样是终态：迟到事件不得把它推进（回归既有旁路阶段缺陷）。
func TestCancelledTask_NotRevivedByLateEvents(t *testing.T) {
	s := NewService(nil, nil, nil, nil, DefaultConfig())
	id := s.RegisterInstallTaskFor("00:0c:29:26:2a:b3", "192.168.17.222", 5, "IPMI")
	if err := s.CancelTask(id); err != nil {
		t.Fatal(err)
	}
	s.ObserveByMAC("00:0c:29:26:2a:b3", string(StageDHCP))
	v, err := s.TaskStatus(id)
	if err != nil {
		t.Fatal(err)
	}
	if v.Stage != string(StageCancelled) {
		t.Fatalf("已取消任务被复活为 %q", v.Stage)
	}
	// 重复取消幂等。
	if err := s.CancelTask(id); err != nil {
		t.Fatal(err)
	}
}

// 超时判定覆盖到「已取代」：终态任务永远不会被标成超时。
func TestTaskStatus_TimeoutSkipsTerminal(t *testing.T) {
	s := NewService(nil, nil, nil, nil, DefaultConfig())
	s.cfg.TaskTimeout = time.Millisecond
	id := s.RegisterInstallTaskFor("00:0c:29:26:2a:b3", "192.168.17.222", 5, "IPMI")
	s.SupersedeOtherTasks(s.RegisterInstallTaskFor("00:0c:29:85:df:35", "192.168.17.223", 0, "IPMI"))
	time.Sleep(5 * time.Millisecond)
	v, err := s.TaskStatus(id)
	if err != nil || v.HasTimeout || v.Stage != string(StageSuperseded) {
		t.Fatalf("已取代任务不得超时: v=%+v err=%v", v, err)
	}
}
