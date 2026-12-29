package pxe

// service_test.go —— DEC-M4-02 服务状态机：默认零监听 / 双闸门 fail-closed /
// 重复 Enable 幂等 / 三监听任一失败全回滚 / Shutdown 幂等有界 + 密钥清零 /
// Config/SaveConfig 脱敏 / pxeOps 18 方法编译期接口断言 / 任务阶段机。
// 全部用注入缝（listenerKit），零真实端口绑定。

import (
	"context"
	"testing"
	"time"
)

// pxeOpsContract 逐字复刻架构 §5.2 第 4 层 web 层窄接口（16 方法；
// 老式脚本生成两方法随 E-57/E-58 下线一并删除）。
// 编译期断言 *Service 完整实现，签名任何偏差都会导致本文件编译失败。
type pxeOpsContract interface {
	Console() (ConsoleView, error)
	Enable(cfg PXEConfig, confirm string) (ServiceStatus, error)
	Disable(confirm string) (ServiceStatus, error)
	Status() (ServiceStatus, error)
	Config() (PXEConfig, error)
	SaveConfig(cfg PXEConfig) error
	Resources() ([]ResourceEntry, error)
	Verify() (VerifyResult, error)
	Templates() ([]TemplateEntry, error)
	RenderTemplate(name string, vars map[string]string) (RenderResult, error)
	ImportISO(src ISOInput) (ImportResult, error)
	ISOList() ([]ISOEntry, error)
	SetBootPxeOnce(assetID int64, protocol string) (BootResult, error)
	Tasks() ([]TaskView, error)
	TaskStatus(id string) (TaskView, error)
	CancelTask(id string) error
}

var _ pxeOpsContract = (*Service)(nil)

func enabledTestService(t *testing.T) (*Service, *listenerKit) {
	t.Helper()
	t.Setenv(EnvOptIn, "1")
	s := NewService(nil, nil, nil, nil, DefaultConfig())
	k := newListenerKit()
	installKit(s, k)
	return s, k
}

func TestService_DefaultZeroListenerAndDoubleGate(t *testing.T) {
	t.Setenv(EnvOptIn, "")
	dir := t.TempDir()
	k := newListenerKit()
	s := NewService(nil, nil, nil, nil, DefaultConfig())
	installKit(s, k)

	// 构造期绝不创建监听。
	if calls, _, _, _ := k.snapshot(); len(calls) != 0 {
		t.Fatalf("NewService 不得创建任何监听: %v", calls)
	}
	st, err := s.Status()
	if err != nil || st.State != string(StateDisabled) || st.ListenerSummary != "未监听" {
		t.Fatalf("默认状态不符: %+v err=%v", st, err)
	}
	// 未二次确认：不执行、零监听、返回当前状态（供 web 渲染确认片段）。
	if _, err := s.Enable(validTestConfig([3]int{6767, 6969, 8081}, dir), ""); err != nil {
		t.Fatalf("首次确认前不应报错: %v", err)
	}
	if calls, _, _, _ := k.snapshot(); len(calls) != 0 {
		t.Fatalf("confirm!=1 不得创建监听: %v", calls)
	}
	// env 总闸关闭：即使 confirm=1 也恒 T-70，且零监听。
	if _, err := s.Enable(validTestConfig([3]int{6767, 6969, 8081}, dir), ConfirmEnable); AsCode(err) != CodeDisabled {
		t.Fatalf("未 opt-in 应归一 T-70，得到 %q", AsCode(err))
	}
	if calls, _, _, _ := k.snapshot(); len(calls) != 0 {
		t.Fatalf("T-70 时不得创建监听: %v", calls)
	}
	// Start 底层原语同样受 env 总闸约束。
	if AsCode(s.Start()) != CodeDisabled {
		t.Fatal("Start 未 opt-in 应归一 T-70")
	}
	// Shutdown 对未启用态是 no-op（幂等），且零监听。
	if err := s.Shutdown(context.Background()); err != nil {
		t.Fatalf("未启用态 Shutdown 应 no-op: %v", err)
	}
	if calls, _, _, _ := k.snapshot(); len(calls) != 0 {
		t.Fatalf("Shutdown 不得创建监听: %v", calls)
	}
}

func TestService_EnableIdempotentAndDisable(t *testing.T) {
	s, k := enabledTestService(t)
	dir := t.TempDir()
	cfg := validTestConfig([3]int{6767, 6969, 8081}, dir)
	cfg.DHCPMode = "proxy"

	st, err := s.Enable(cfg, ConfirmEnable)
	if err != nil {
		t.Fatalf("启用失败: %v", err)
	}
	if st.State != string(StateRunning) || st.ListenerSummary == "未监听" || !st.OptIn {
		t.Fatalf("启用后状态不符: %+v", st)
	}
	calls, dhcp, tftp, httpLn := k.snapshot()
	if len(calls) != 4 || calls[0] != "dhcp" || calls[1] != "tftp" || calls[2] != "http" || calls[3] != "nfs" {
		t.Fatalf("应依次创建 4 监听（含 NFS 仓库通道）: %v", calls)
	}
	if dhcp == nil || tftp == nil || httpLn == nil {
		t.Fatal("监听句柄缺失")
	}

	// 重复 Enable（重复点击 EX-PXE-25）幂等：不双启动、不新增监听。
	st2, err := s.Enable(cfg, ConfirmEnable)
	if err != nil || st2.State != string(StateRunning) {
		t.Fatalf("重复 Enable 应幂等成功: err=%v st=%+v", err, st2)
	}
	if calls2, _, _, _ := k.snapshot(); len(calls2) != 4 {
		t.Fatalf("重复 Enable 不得创建新监听: %v", calls2)
	}

	// Disable 二次确认后关闭全部监听，状态回已停用。
	st3, err := s.Disable(ConfirmEnable)
	if err != nil || st3.State != string(StateDisabled) || st3.ListenerSummary != "未监听" {
		t.Fatalf("停用后状态不符: err=%v st=%+v", err, st3)
	}
	if !dhcp.isClosed() || !tftp.isClosed() || !httpLn.isClosed() {
		t.Fatal("停用后三监听必须全部关闭")
	}
	// 重复 Disable 幂等（已停用态 no-op）。
	if _, err := s.Disable(ConfirmEnable); err != nil {
		t.Fatalf("重复 Disable 应幂等: %v", err)
	}
	// Stop 幂等。
	if err := s.Stop(); err != nil {
		t.Fatalf("Stop 幂等失败: %v", err)
	}
}

func TestService_ThreeListenerFailureFullRollback(t *testing.T) {
	// 三处分别注入失败：任一失败都必须关闭已开监听 + state 回已停用 + T-71。
	// standalone 模式才创建 DHCP 监听（off 不绑 67，B1），故用例配置走 standalone。
	for _, failKind := range []string{"dhcp", "tftp", "http"} {
		t.Run(failKind, func(t *testing.T) {
			s, k := enabledTestService(t)
			k.fail[failKind] = true
			dir := t.TempDir()
			cfg := validTestConfig([3]int{6767, 6969, 8081}, dir)
			cfg.DHCPMode = "standalone"

			_, err := s.Enable(cfg, ConfirmEnable)
			if AsCode(err) != CodeStartFail {
				t.Fatalf("%s 失败应归一 T-71，得到 %q", failKind, AsCode(err))
			}
			st, _ := s.Status()
			if st.State != string(StateDisabled) || st.ListenerSummary != "未监听" {
				t.Fatalf("%s 失败后状态必须回已停用: %+v", failKind, st)
			}
			_, dhcp, tftp, httpLn := k.snapshot()
			// 所有「已成功打开」的监听都必须被关闭（全回滚）。
			if dhcp != nil && !dhcp.isClosed() {
				t.Fatalf("%s 失败后已开的 DHCP 监听未关闭", failKind)
			}
			if tftp != nil && !tftp.isClosed() {
				t.Fatalf("%s 失败后已开的 TFTP 监听未关闭", failKind)
			}
			if httpLn != nil && !httpLn.isClosed() {
				t.Fatalf("%s 失败后已开的 HTTP 监听未关闭", failKind)
			}
			// 未到失败点之后的监听不得被创建。
			calls, _, _, _ := k.snapshot()
			switch failKind {
			case "dhcp":
				if len(calls) != 1 {
					t.Fatalf("DHCP 失败不应继续创建后续监听: %v", calls)
				}
			case "tftp":
				if len(calls) != 2 {
					t.Fatalf("TFTP 失败不应继续创建 HTTP 监听: %v", calls)
				}
			case "http":
				if len(calls) != 3 {
					t.Fatalf("HTTP 失败前应有 3 次创建: %v", calls)
				}
			}
			if s.Diagnostics()[DiagListenerRollback] == 0 {
				t.Fatal("回滚应累计脱敏计数")
			}
			// 失败后仍可重新启用（清掉注入故障后状态机可恢复）。
			k.fail[failKind] = false
			if _, err := s.Enable(cfg, ConfirmEnable); err != nil {
				t.Fatalf("故障清除后应可重新启用: %v", err)
			}
			if st2, _ := s.Status(); st2.State != string(StateRunning) {
				t.Fatalf("重新启用后应为运行中: %+v", st2)
			}
			_ = s.Shutdown(context.Background())
		})
	}
}

func TestService_ConfigValidationBeforeListening(t *testing.T) {
	// 非法配置（HTTP=8080）→ T-85，且绝不创建任何监听。
	s, k := enabledTestService(t)
	dir := t.TempDir()
	cfg := validTestConfig([3]int{6767, 6969, 8081}, dir)
	cfg.HTTPPort = 8080
	if _, err := s.Enable(cfg, ConfirmEnable); AsCode(err) != CodeConfig {
		t.Fatalf("非法端口应归一 T-85，得到 %q", AsCode(err))
	}
	if calls, _, _, _ := k.snapshot(); len(calls) != 0 {
		t.Fatalf("配置非法时不得创建监听: %v", calls)
	}
	if st, _ := s.Status(); st.State != string(StateDisabled) {
		t.Fatalf("配置非法后状态应为已停用: %+v", st)
	}
}

func TestService_ShutdownIdempotentBoundedAndWipesKey(t *testing.T) {
	s, k := enabledTestService(t)
	dir := t.TempDir()
	cfg := validTestConfig([3]int{6767, 6969, 8081}, dir)
	cfg.DHCPMode = "proxy" // 非 off：创建 DHCP 监听，用于断言停用后全关闭
	if _, err := s.Enable(cfg, ConfirmEnable); err != nil {
		t.Fatal(err)
	}
	// 持有同一底层数组的密钥引用，用于验证逐字节清零。
	s.mu.RLock()
	keyRef := s.hmacKey
	s.mu.RUnlock()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	start := time.Now()
	if err := s.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown 失败: %v", err)
	}
	if time.Since(start) > shutdownBound+time.Second {
		t.Fatal("Shutdown 必须有界")
	}
	for i := range keyRef {
		if keyRef[i] != 0 {
			t.Fatalf("Shutdown 后密钥未逐字节清零: keyRef[%d]=%d", i, keyRef[i])
		}
	}
	// 幂等：重复调用不 panic、不报错。
	if err := s.Shutdown(ctx); err != nil {
		t.Fatalf("重复 Shutdown 应幂等: %v", err)
	}
	_, dhcp, tftp, httpLn := k.snapshot()
	if !dhcp.isClosed() || !tftp.isClosed() || !httpLn.isClosed() {
		t.Fatal("Shutdown 后三监听必须全部关闭")
	}
	if st, _ := s.Status(); st.State != string(StateDisabled) {
		t.Fatalf("Shutdown 后状态应为已停用: %+v", st)
	}
	// 清零后生成类操作不得再产出可签名产物。
	if len(s.sign([]byte("x"))) != 0 {
		t.Fatal("Shutdown 后不得再签名")
	}
}

func TestService_SaveConfigScrubbedAndOptInAuthoritative(t *testing.T) {
	t.Setenv(EnvOptIn, "1")
	s := NewService(nil, nil, nil, nil, DefaultConfig())
	cfg := DefaultConfig()
	cfg.Bind = "10.0.0.9"
	cfg.DHCPMode = "proxy"
	cfg.HMACKey = []byte("form-supplied-secret") // 表单不得注入密钥
	cfg.OptIn = false                            // 表单不得覆盖 env 总闸
	if err := s.SaveConfig(cfg); err != nil {
		t.Fatalf("合法配置应保存: %v", err)
	}
	got, err := s.Config()
	if err != nil {
		t.Fatal(err)
	}
	if len(got.HMACKey) != 0 {
		t.Fatal("SaveConfig 后 Config() 不得回显密钥")
	}
	if !got.OptIn {
		t.Fatal("opt-in 权威来自 env 总闸，不接受表单覆盖")
	}
	if got.Bind != "10.0.0.9" || got.DHCPMode != "proxy" {
		t.Fatalf("配置回显不符: %+v", got.Scrubbed())
	}
	// 非法配置 → T-85，且不改变已保存配置。
	bad := cfg
	bad.HTTPPort = 8080
	if AsCode(s.SaveConfig(bad)) != CodeConfig {
		t.Fatal("非法配置应归一 T-85")
	}
	got2, _ := s.Config()
	if got2.Bind != "10.0.0.9" || got2.HTTPPort != 8081 {
		t.Fatalf("非法配置不得污染已保存配置: %+v", got2.Scrubbed())
	}
}

func TestService_ConsoleAlwaysOpenableAndReadOnlyOps(t *testing.T) {
	t.Setenv(EnvOptIn, "1")
	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.AssetDir = dir
	s := NewService(nil, nil, nil, nil, cfg)
	// 未启用时控制台恒可打开，且只读操作不硬失败（T-70 仅内联提示，见契约 §5.2）。
	cv, err := s.Console()
	if err != nil {
		t.Fatal(err)
	}
	if cv.Service.State != string(StateDisabled) || cv.OptInEnabled != true ||
		cv.ExposedHint == "" || cv.ProgressBoundaryHint == "" {
		t.Fatalf("Console 视图不符: %+v", cv)
	}
	if _, err := s.Status(); err != nil {
		t.Fatal("Status 只读不得硬失败")
	}
	if _, err := s.Templates(); err != nil {
		t.Fatal("Templates 只读清单不得硬失败")
	}
	if _, err := s.Tasks(); err != nil {
		t.Fatal("Tasks 只读清单不得硬失败")
	}
	if _, err := s.ISOList(); err != nil {
		t.Fatal("ISOList 只读清单不得硬失败")
	}
	// Verify / Resources 依赖清单：注入空清单验证只读投影。
	s.SetManifestForTest(&Manifest{Version: 1, dir: dir})
	if _, err := s.Resources(); err != nil {
		t.Fatalf("Resources 空清单应返回空态: %v", err)
	}
	vr, err := s.Verify()
	if err != nil || !vr.OK {
		t.Fatalf("空清单全量校验应通过: err=%v vr=%+v", err, vr)
	}
}

func TestTask_StateMachineAndTimeout(t *testing.T) {
	s := NewService(nil, nil, nil, nil, DefaultConfig())
	// 不存在 → T-83。
	if _, err := s.TaskStatus("ghost"); AsCode(err) != CodeTaskNotFound {
		t.Fatal("不存在的任务应归一 T-83")
	}
	if err := s.CancelTask("ghost"); AsCode(err) != CodeTaskNotFound {
		t.Fatal("取消不存在的任务应归一 T-83")
	}
	task := s.createTask(11, "IPMI")
	if task.Stage != StagePending || task.AssetID != 11 || task.Protocol != "IPMI" {
		t.Fatalf("新任务不符: %+v", task)
	}
	// 只前进不后退。
	s.Observe(task.ID, BootEvent{Stage: string(StageKernel)})
	tv, err := s.TaskStatus(task.ID)
	if err != nil || tv.Stage != string(StageKernel) {
		t.Fatalf("阶段推进失败: err=%v tv=%+v", err, tv)
	}
	s.Observe(task.ID, BootEvent{Stage: string(StageDHCP)})
	if tv2, _ := s.TaskStatus(task.ID); tv2.Stage != string(StageKernel) {
		t.Fatalf("阶段不得后退: %+v", tv2)
	}
	// 旁路阶段直接落地。
	s.Observe(task.ID, BootEvent{Stage: string(StageFailed)})
	if tv3, _ := s.TaskStatus(task.ID); tv3.Stage != string(StageFailed) {
		t.Fatalf("失败旁路应落地: %+v", tv3)
	}
	// 完成阶段后不再推进。
	s.Observe(task.ID, BootEvent{Stage: string(StageDone)})
	s.Observe(task.ID, BootEvent{Stage: string(StageBootIssued)})
	if tv4, _ := s.TaskStatus(task.ID); tv4.Stage != string(StageDone) {
		t.Fatalf("完成阶段应为终态: %+v", tv4)
	}
	// 取消：非终态 → 已取消(预留)；终态不变更。
	t2 := s.createTask(12, "Redfish")
	if err := s.CancelTask(t2.ID); err != nil {
		t.Fatal(err)
	}
	if tv5, _ := s.TaskStatus(t2.ID); tv5.Stage != string(StageCancelled) {
		t.Fatalf("取消后阶段不符: %+v", tv5)
	}
	t3 := s.createTask(13, "IPMI")
	s.Observe(t3.ID, BootEvent{Stage: string(StageDone)})
	if err := s.CancelTask(t3.ID); err != nil {
		t.Fatal(err)
	}
	if tv6, _ := s.TaskStatus(t3.ID); tv6.Stage != string(StageDone) {
		t.Fatalf("已完成终态不得被取消覆盖: %+v", tv6)
	}
	// idle 超时 → T-84 + 阶段「超时」。
	s.mu.Lock()
	s.cfg.TaskTimeout = time.Millisecond
	tt := s.tasks[task.ID]
	tt.Stage = StageBootIssued
	tt.UpdatedAt = time.Now().UTC().Add(-time.Hour)
	s.mu.Unlock()
	tv7, err := s.TaskStatus(task.ID)
	if AsCode(err) != CodeTaskTimeout || tv7.Stage != string(StageTimeout) || !tv7.HasTimeout {
		t.Fatalf("idle 超时应归一 T-84: err=%q tv=%+v", AsCode(err), tv7)
	}
	// 阶段机 8 主阶段 + 3 旁路枚举齐全。
	if len(stageOrder) != 8 || stageIndex(StageDone) != 7 || stageIndex(StageFailed) != -1 {
		t.Fatal("阶段枚举表不符")
	}
	// Tasks 列表按 ID 倒序稳定输出。
	all, err := s.Tasks()
	if err != nil || len(all) != 3 {
		t.Fatalf("任务列表应有 3 项: err=%v n=%d", err, len(all))
	}
	for i := 1; i < len(all); i++ {
		if all[i-1].ID < all[i].ID {
			t.Fatal("Tasks 应按 ID 倒序")
		}
	}
}
