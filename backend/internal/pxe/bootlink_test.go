package pxe

// bootlink_test.go —— DEC-M4-04 第 3 层 Dispatcher：IPMI/Redfish 双协议分流、
// 所有底层失败归一同脱敏的 T-82、零凭据、Service.SetBootPxeOnce 前置 T-70 +
// 成功后创建装机任务。全部用包内 fake 端口，零真机、零真实凭据。

import (
	"errors"
	"strings"
	"testing"

	"oob-m1/internal/ipmi"
	"oob-m1/internal/redfish"
)

type fakeIPMIBoot struct {
	status string
	err    error
	gotID  int64
	calls  int
	// powerCalls/powerAction 记录电源动作（装机完成复位用）。
	powerCalls  int
	powerID     int64
	powerAction string
	powerErr    error
}

func (f *fakeIPMIBoot) Power(id int64, action string) (ipmi.PowerResult, error) {
	f.powerCalls++
	f.powerID = id
	f.powerAction = action
	if f.powerErr != nil {
		return ipmi.PowerResult{Action: action, Status: "fail", Detail: "internal"}, f.powerErr
	}
	return ipmi.PowerResult{Action: action, Status: "ok", Detail: "ok"}, nil
}

func (f *fakeIPMIBoot) SetBootPxeOnce(id int64) (ipmi.BootResult, error) {
	f.calls++
	f.gotID = id
	if f.err != nil {
		return ipmi.BootResult{Status: "fail", Detail: "internal"}, f.err
	}
	if f.status == "" {
		f.status = "ok"
	}
	return ipmi.BootResult{Status: f.status, Detail: "ok"}, nil
}

type fakeRedfishBoot struct {
	status string
	err    error
	gotID  int64
	calls  int
	// powerCalls/powerAction 记录电源动作（装机完成复位用）。
	powerCalls  int
	powerID     int64
	powerAction string
	powerErr    error
}

func (f *fakeRedfishBoot) Power(id int64, action string) (redfish.PowerResult, error) {
	f.powerCalls++
	f.powerID = id
	f.powerAction = action
	if f.powerErr != nil {
		return redfish.PowerResult{Action: action, Status: "fail", Detail: "internal"}, f.powerErr
	}
	return redfish.PowerResult{Action: action, Status: "ok", Detail: "ok"}, nil
}

func (f *fakeRedfishBoot) SetBootPxeOnce(id int64) (redfish.BootResult, error) {
	f.calls++
	f.gotID = id
	if f.err != nil {
		return redfish.BootResult{Status: "fail", Detail: "internal"}, f.err
	}
	if f.status == "" {
		f.status = "ok"
	}
	return redfish.BootResult{Status: f.status, Detail: "ok"}, nil
}

func (f *fakeRedfishBoot) SetBootHddOnce(id int64) (redfish.BootResult, error) {
	f.calls++
	f.gotID = id
	if f.err != nil {
		return redfish.BootResult{Status: "fail", Detail: "internal"}, f.err
	}
	if f.status == "" {
		f.status = "ok"
	}
	return redfish.BootResult{Status: f.status, Detail: "ok"}, nil
}

func newDispatcher(ip *fakeIPMIBoot, rf *fakeRedfishBoot) *BootDispatcher {
	d := &BootDispatcher{}
	if ip != nil {
		d.ipmi = ip
	}
	if rf != nil {
		d.redfish = rf
	}
	return d
}

func TestBootLink_DispatchByProtocol(t *testing.T) {
	ip := &fakeIPMIBoot{}
	rf := &fakeRedfishBoot{}
	d := newDispatcher(ip, rf)

	// IPMI 分流：仅 ipmi 端口被调用。
	if _, err := d.SetBootPxeOnce(42, "IPMI"); err != nil {
		t.Fatalf("IPMI 成功路径不应报错: %v", err)
	}
	if ip.calls != 1 || ip.gotID != 42 || rf.calls != 0 {
		t.Fatalf("IPMI 分流错误: ipmi=%+v rf=%+v", ip, rf)
	}
	// Redfish 分流：仅 redfish 端口被调用。
	if _, err := d.SetBootPxeOnce(43, "Redfish"); err != nil {
		t.Fatalf("Redfish 成功路径不应报错: %v", err)
	}
	if rf.calls != 1 || rf.gotID != 43 || ip.calls != 1 {
		t.Fatalf("Redfish 分流错误: ipmi=%+v rf=%+v", ip, rf)
	}
}

func TestBootLink_AllFailuresNormalizedToT82(t *testing.T) {
	cases := map[string]struct {
		d     *BootDispatcher
		proto string
	}{
		"nil dispatcher":    {nil, "IPMI"},
		"unknown protocol":  {newDispatcher(&fakeIPMIBoot{}, &fakeRedfishBoot{}), "SNMP"},
		"empty protocol":    {newDispatcher(&fakeIPMIBoot{}, &fakeRedfishBoot{}), ""},
		"lowercase ipmi":    {newDispatcher(&fakeIPMIBoot{}, &fakeRedfishBoot{}), "ipmi"},
		"ipmi port nil":     {newDispatcher(nil, &fakeRedfishBoot{}), "IPMI"},
		"redfish port nil":  {newDispatcher(&fakeIPMIBoot{}, nil), "Redfish"},
		"ipmi err":          {newDispatcher(&fakeIPMIBoot{err: errors.New("bmc down")}, nil), "IPMI"},
		"redfish err":       {newDispatcher(nil, &fakeRedfishBoot{err: errors.New("bmc down")}), "Redfish"},
		"ipmi fail status":  {newDispatcher(&fakeIPMIBoot{status: "fail"}, nil), "IPMI"},
		"redfish fail stat": {newDispatcher(nil, &fakeRedfishBoot{status: "fail"}), "Redfish"},
	}
	for name, tc := range cases {
		res, err := tc.d.SetBootPxeOnce(1, tc.proto)
		if AsCode(err) != CodeBootLink {
			t.Errorf("%s: 期望 T-82，得到 %q", name, AsCode(err))
		}
		// 失败一律不回显底层原文 / 资产名 / 状态细节。
		if res.Status == "ok" || res.Detail == "bmc down" || res.TaskID != "" {
			t.Errorf("%s: 失败结果脱敏不符: %+v", name, res)
		}
	}
	// 底层错误文本绝不出现在 pxe 错误对象里：PXEError 只带错误码，不包装底层 error。
	_, err := newDispatcher(&fakeIPMIBoot{err: errors.New("SECRET-BMC-RESPONSE")}, nil).
		SetBootPxeOnce(1, "IPMI")
	if errors.Is(err, errors.New("SECRET-BMC-RESPONSE")) {
		t.Fatal("T-82 不得包装底层 error")
	}
	if got := err.Error(); strings.Contains(got, "SECRET") || strings.Contains(got, "BMC") {
		t.Fatalf("T-82 不得回显底层原文: %q", got)
	}
}

func TestBootLink_NewBootDispatcherNilSafe(t *testing.T) {
	// 显式判空：(*Service)(nil) 不得被装进非空 interface。
	d := NewBootDispatcher(nil, nil)
	if d.ipmi != nil || d.redfish != nil {
		t.Fatal("nil 服务应留下 nil 端口")
	}
	if _, err := d.SetBootPxeOnce(1, "IPMI"); AsCode(err) != CodeBootLink {
		t.Fatal("nil 端口应归一 T-82")
	}
	if _, err := d.SetBootPxeOnce(1, "Redfish"); AsCode(err) != CodeBootLink {
		t.Fatal("nil 端口应归一 T-82")
	}
	var _ BootPort = (*BootDispatcher)(nil)
}

type fakeBootPort struct {
	status string
	err    error
	gotID  int64
	gotPr  string
	calls  int
}

func (f *fakeBootPort) SetBootHddOnce(id int64, protocol string) (BootResult, error) {
	f.calls++
	f.gotID = id
	f.gotPr = protocol
	if f.err != nil {
		return BootResult{}, f.err
	}
	if f.status == "" {
		f.status = "ok"
	}
	return BootResult{Status: f.status}, nil
}

func (f *fakeBootPort) SetBootPxeOnce(id int64, protocol string) (BootResult, error) {
	f.calls++
	f.gotID = id
	f.gotPr = protocol
	if f.err != nil {
		return BootResult{}, f.err
	}
	if f.status == "" {
		f.status = "ok"
	}
	return BootResult{Status: f.status}, nil
}

func (f *fakeBootPort) PowerCycleOnce(id int64, protocol string) (BootResult, error) {
	f.calls++
	f.gotID = id
	f.gotPr = protocol
	if f.err != nil {
		return BootResult{}, f.err
	}
	return BootResult{Status: "ok"}, nil
}

func TestBootLink_PowerCycleDispatch(t *testing.T) {
	ip := &fakeIPMIBoot{}
	rf := &fakeRedfishBoot{}
	d := newDispatcher(ip, rf)

	if _, err := d.PowerCycleOnce(5, "IPMI"); err != nil {
		t.Fatalf("IPMI 复位不应报错: %v", err)
	}
	if ip.powerCalls != 1 || ip.powerID != 5 || ip.powerAction != "cycle" || rf.powerCalls != 0 {
		t.Fatalf("IPMI 分流错误: ipmi=%+v rf=%+v", ip, rf)
	}
	if _, err := d.PowerCycleOnce(6, "Redfish"); err != nil {
		t.Fatalf("Redfish 复位不应报错: %v", err)
	}
	if rf.powerCalls != 1 || rf.powerID != 6 || rf.powerAction != "cycle" {
		t.Fatalf("Redfish 分流错误: rf=%+v", rf)
	}
	// 未知协议 / nil 端口 / BMC 失败 一律 T-82
	if _, err := d.PowerCycleOnce(7, "BMC"); AsCode(err) != CodeBootLink {
		t.Fatal("未知协议应归一 T-82")
	}
	if _, err := newDispatcher(nil, nil).PowerCycleOnce(7, "IPMI"); AsCode(err) != CodeBootLink {
		t.Fatal("nil 端口应归一 T-82")
	}
	ip.powerErr = errors.New("bmc down")
	if _, err := d.PowerCycleOnce(8, "IPMI"); AsCode(err) != CodeBootLink {
		t.Fatal("BMC 失败应归一 T-82")
	}
}

func TestBootLink_ServicePreconditionsAndTaskCreation(t *testing.T) {
	s := NewService(nil, nil, nil, nil, DefaultConfig())
	port := &fakeBootPort{}
	s.SetBootDispatcherForTest(port)

	// 未启用 → T-70，且绝不触达 Dispatcher（不下发指令）。
	if _, err := s.SetBootPxeOnce(7, "IPMI"); AsCode(err) != CodeDisabled {
		t.Fatalf("未启用应归一 T-70，得到 %q", AsCode(err))
	}
	if port.calls != 0 {
		t.Fatal("未启用时不得下发任何指令")
	}

	// 启用态（测试内直置 state，不创建监听）→ 成功创建任务并推进阶段。
	s.mu.Lock()
	s.state = StateRunning
	s.mu.Unlock()
	res, err := s.SetBootPxeOnce(7, "IPMI")
	if err != nil {
		t.Fatalf("启用后下发应成功: %v", err)
	}
	if res.Status != "ok" || res.TaskID == "" || res.Stage != string(StageBootIssued) {
		t.Fatalf("下发结果不符: %+v", res)
	}
	if port.calls != 1 || port.gotID != 7 || port.gotPr != "IPMI" {
		t.Fatalf("Dispatcher 未被正确调用: %+v", port)
	}
	// 任务状态机落地。
	tv, err := s.TaskStatus(res.TaskID)
	if err != nil || tv.Stage != string(StageBootIssued) || tv.AssetID != 7 || tv.Protocol != "IPMI" {
		t.Fatalf("任务未正确创建: err=%v tv=%+v", err, tv)
	}
	all, _ := s.Tasks()
	if len(all) != 1 {
		t.Fatalf("任务列表应有 1 项，得到 %d", len(all))
	}

	// Dispatcher 失败 → T-82（脱敏），不创建任务。
	port.err = errors.New("bmc secret response")
	if _, err := s.SetBootPxeOnce(8, "Redfish"); AsCode(err) != CodeBootLink {
		t.Fatalf("下发失败应归一 T-82，得到 %q", AsCode(err))
	}
	all2, _ := s.Tasks()
	if len(all2) != 1 {
		t.Fatal("失败下发不得创建任务")
	}
	if s.Diagnostics()[DiagBootDispatch] == 0 {
		t.Fatal("失败下发应累计脱敏计数")
	}

	// dispatcher 为 nil → T-82（能力未就绪，兜底）。
	s.SetBootDispatcherForTest(nil)
	if _, err := s.SetBootPxeOnce(9, "IPMI"); AsCode(err) != CodeBootLink {
		t.Fatal("nil dispatcher 应归一 T-82")
	}
}
