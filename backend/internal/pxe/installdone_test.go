package pxe

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// fakeBootPort 已在 bootlink_test.go 定义（同时实现 SetBootPxeOnce / SetBootHddOnce），
// 这里直接复用。

func TestCompleteInstall_NoAsset(t *testing.T) {
	s := NewService(nil, nil, nil, nil, DefaultConfig())
	// 未登记 → false,nil（调用方按「无 BMC，人工调启动顺序」处理）
	if ok, err := s.CompleteInstall("00:0c:29:55:aa:05"); ok || err != nil {
		t.Fatalf("未登记目标应 (false,nil)，实际 ok=%v err=%v", ok, err)
	}
	// 登记了但无资产（assetID=0）→ 同样 false,nil
	s.RegisterInstallTarget("00:0c:29:55:aa:05", 0, "")
	if ok, err := s.CompleteInstall("000C2955AA05"); ok || err != nil {
		t.Fatalf("无资产目标应 (false,nil)，实际 ok=%v err=%v", ok, err)
	}
}

func TestCompleteInstall_NonRedfishNormalizedToT82(t *testing.T) {
	s := NewService(nil, nil, nil, nil, DefaultConfig())
	port := &fakeBootPort{}
	// 用真实分发器 + 只有 IPMI 端口：Hdd 覆盖必须被分发器按协议拒绝（T-82），
	// 而不是落到某个 fake 端口上假装成功。
	s.SetBootDispatcherForTest(newDispatcher(&fakeIPMIBoot{}, nil))
	s.RegisterInstallTarget("00:0c:29:55:aa:06", 7, "IPMI")
	ok, err := s.CompleteInstall("00:0c:29:55:aa:06")
	if ok || AsCode(err) != CodeBootLink {
		t.Fatalf("IPMI 目标应 false+T-82，实际 ok=%v code=%v", ok, AsCode(err))
	}
	_ = port
}

func TestCompleteInstall_RedfishHddOnce(t *testing.T) {
	s := NewService(nil, nil, nil, nil, DefaultConfig())
	rf := &fakeRedfishBoot{}
	s.SetBootDispatcherForTest(newDispatcher(nil, rf))
	s.RegisterInstallTarget("00:0c:29:55:aa:07", 9, "Redfish")
	ok, err := s.CompleteInstall("00-0c-29-55-aa-07")
	if !ok || err != nil {
		t.Fatalf("Redfish 目标应成功，实际 ok=%v err=%v", ok, err)
	}
	if rf.calls != 1 || rf.gotID != 9 {
		t.Fatalf("应下发一次 Hdd 覆盖到资产 9，实际 %+v", rf)
	}
	// BMC 侧失败同样归一 T-82，绝不假装成功
	rf.err = errors.New("bmc down")
	s.RegisterInstallTarget("00:0c:29:55:aa:08", 10, "Redfish")
	if ok, err := s.CompleteInstall("00:0c:29:55:aa:08"); ok || AsCode(err) != CodeBootLink {
		t.Fatalf("BMC 失败应 false+T-82，实际 ok=%v code=%v", ok, AsCode(err))
	}
}

func TestPowerCycle_BothProtocols(t *testing.T) {
	// IPMI：走 chassis power cycle；Redfish：走 PowerCycle。两者都不依赖 Hdd 覆盖
	// （IPMI 没有 Hdd 覆盖能力，装完自启只能靠复位这一跳）。
	ip := &fakeIPMIBoot{}
	s := NewService(nil, nil, nil, nil, DefaultConfig())
	s.SetBootDispatcherForTest(newDispatcher(ip, nil))
	s.RegisterInstallTarget("00:0c:29:55:aa:0a", 21, "IPMI")
	if ok, err := s.PowerCycle("00:0c:29:55:aa:0a"); !ok || err != nil {
		t.Fatalf("IPMI 复位应成功，实际 ok=%v err=%v", ok, err)
	}
	if ip.powerCalls != 1 || ip.powerID != 21 || ip.powerAction != "cycle" {
		t.Fatalf("IPMI 应下发一次 cycle 到资产 21，实际 %+v", ip)
	}

	rf := &fakeRedfishBoot{}
	s2 := NewService(nil, nil, nil, nil, DefaultConfig())
	s2.SetBootDispatcherForTest(newDispatcher(nil, rf))
	s2.RegisterInstallTarget("00:0c:29:55:aa:0b", 22, "Redfish")
	if ok, err := s2.PowerCycle("00-0c-29-55-aa-0b"); !ok || err != nil {
		t.Fatalf("Redfish 复位应成功，实际 ok=%v err=%v", ok, err)
	}
	if rf.powerCalls != 1 || rf.powerID != 22 || rf.powerAction != "cycle" {
		t.Fatalf("Redfish 应下发一次 cycle 到资产 22，实际 %+v", rf)
	}

	// BMC 失败 → T-82，不假装成功
	ip.powerErr = errors.New("bmc down")
	if ok, err := s.PowerCycle("00:0c:29:55:aa:0a"); ok || AsCode(err) != CodeBootLink {
		t.Fatalf("BMC 失败应 false+T-82，实际 ok=%v code=%v", ok, AsCode(err))
	}
	// 未登记目标 → false,nil（不触达 BMC）
	if ok, err := s.PowerCycle("00:0c:29:55:aa:ff"); ok || err != nil {
		t.Fatalf("未登记目标应 false,nil，实际 ok=%v err=%v", ok, err)
	}
}

func TestInstallDoneHandler(t *testing.T) {
	s := NewService(nil, nil, nil, nil, DefaultConfig())
	cases := []struct {
		name   string
		mac    string
		method string
		code   int
		body   string
	}{
		{"bad mac", "zzz", http.MethodGet, http.StatusBadRequest, ""},
		{"post rejected", "00:0c:29:55:aa:05", http.MethodPost, http.StatusMethodNotAllowed, ""},
		{"no bmc", "00:0c:29:55:aa:05", http.MethodGet, http.StatusOK, "no bmc"},
	}
	for _, c := range cases {
		req := httptest.NewRequest(c.method, installDonePath+"?mac="+c.mac, nil)
		w := httptest.NewRecorder()
		s.installDoneHandler(w, req)
		if w.Code != c.code {
			t.Fatalf("%s: 期望 %d 实际 %d", c.name, c.code, w.Code)
		}
		if c.body != "" && !strings.Contains(w.Body.String(), c.body) {
			t.Fatalf("%s: 响应体 %q 不含 %q", c.name, w.Body.String(), c.body)
		}
	}
	// 有 Redfish 资产、但没有标记「装完不会自启」：只做 Hdd 覆盖，绝不动电源
	rf := &fakeRedfishBoot{}
	s.SetBootDispatcherForTest(newDispatcher(nil, rf))
	s.RegisterInstallTarget("00:0c:29:55:aa:09", 11, "Redfish")
	w := httptest.NewRecorder()
	s.installDoneHandler(w, httptest.NewRequest(http.MethodGet, installDonePath+"?mac=00:0c:29:55:aa:09", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "next boot set to hdd") {
		t.Fatalf("Redfish 回执异常: code=%d body=%q", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "power cycle") {
		t.Fatalf("未标记族不得排复位: body=%q", w.Body.String())
	}
	if rf.calls != 1 || rf.gotID != 11 {
		t.Fatalf("回执应下发一次 Hdd 覆盖，实际 %+v", rf)
	}
	if rf.powerCalls != 0 {
		t.Fatalf("未标记族不得下发复位，实际 %d 次", rf.powerCalls)
	}

	// 标记了「装完不会自启」（Ubuntu autoinstall）：回执后必须排一次硬复位
	rf2 := &fakeRedfishBoot{}
	s2 := NewService(nil, nil, nil, nil, DefaultConfig())
	s2.installFinishDelay = time.Millisecond
	s2.SetBootDispatcherForTest(newDispatcher(nil, rf2))
	s2.RegisterInstallTarget("00:0c:29:55:aa:0c", 12, "Redfish")
	s2.SetInstallPowerCycle("00:0c:29:55:aa:0c", true)
	w2 := httptest.NewRecorder()
	s2.installDoneHandler(w2, httptest.NewRequest(http.MethodGet, installDonePath+"?mac=00:0c:29:55:aa:0c", nil))
	if w2.Code != http.StatusOK || !strings.Contains(w2.Body.String(), "power cycle scheduled") {
		t.Fatalf("标记族回执异常: code=%d body=%q", w2.Code, w2.Body.String())
	}
	deadline := time.Now().Add(2 * time.Second)
	for rf2.powerCalls == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if rf2.powerCalls != 1 || rf2.powerID != 12 || rf2.powerAction != "cycle" {
		t.Fatalf("标记族应下发一次 cycle 到资产 12，实际 %+v", rf2)
	}
	// 重新登记（准入 upsert 的重登记）不得把已定的收尾策略清掉
	s2.RegisterInstallTarget("00:0c:29:55:aa:0c", 12, "Redfish")
	if !s2.NeedsInstallPowerCycle("00-0c-29-55-aa-0c") {
		t.Fatal("重登记后收尾策略必须保留")
	}
	if s.NeedsInstallPowerCycle("00:0c:29:55:aa:09") {
		t.Fatal("未标记目标不应被判为需要复位")
	}
}

func TestKickstartInstallDoneCallback_OpenEulerInstallerPhase(t *testing.T) {
	vars := profileVars()
	vars["target_mac"] = "000c2955aa05"
	body := []byte(`{"__fmt":"profile","target_os":"openeuler","desktop":"none",` +
		`"partition_mode":"auto_plain","ip_mode":"dhcp","hostname":"euler-node",` +
		`"root_password":"Euler!2345"}`)
	got, err := renderProfileAnswer(body, vars)
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	text := string(got)
	idx := strings.Index(text, "%post --nochroot")
	if idx < 0 {
		t.Fatalf("openEuler 必须在安装环境额外回执一次:\n%s", text)
	}
	if !strings.Contains(text[idx:], installDonePath+"?mac=000c2955aa05") {
		t.Fatalf("%%post --nochroot 段缺少回执地址:\n%s", text)
	}
	if !strings.Contains(text, "%post\n") {
		t.Fatalf("普通 %%post 段不应被移除:\n%s", text)
	}
	if strings.Contains(text, "authconfig") {
		t.Fatalf("openEuler kickstart 不得含 authconfig:\n%s", text)
	}
}

func TestKickstartInstallDoneCallback(t *testing.T) {
	vars := profileVars()
	vars["target_mac"] = "000c2955aa05"
	got, err := renderProfileAnswer([]byte(`{"__fmt":"profile","target_os":"kylin","install_mode":"text","partition":"auto","hostname":"kylinuefi","ip_mode":"dhcp","desktop":"none","root_password":"Auto!2345"}`), vars)
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	body := string(got)
	want := "?mac=000c2955aa05"
	if !strings.Contains(body, installDonePath+want) {
		t.Fatalf("kickstart %%post 缺少装机完成回执:\n%s", body)
	}
	// 回执必须是尽力而为：失败被吞掉，不能影响装机
	if !strings.Contains(body, "|| true") {
		t.Fatalf("回执未做失败兜底:\n%s", body)
	}
	// 没有 MAC 时不写回执行
	vars2 := profileVars()
	delete(vars2, "target_mac")
	got2, err := renderProfileAnswer([]byte(`{"__fmt":"profile","target_os":"kylin","install_mode":"text","partition":"auto","hostname":"kylinuefi","ip_mode":"dhcp","desktop":"none","root_password":"Auto!2345"}`), vars2)
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	if strings.Contains(string(got2), installDonePath) {
		t.Fatalf("无 MAC 时不应写回执行:\n%s", got2)
	}
}
