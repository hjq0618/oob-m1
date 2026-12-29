package pxe

// qa_assertions_test.go —— 第三轮 §7 遗留的四条专项断言（作为可复现证据）。
// ① 显式介质匹配成功 + 多介质命中告警：见 install_spec_test.go
//    TestPreviewInstall_EquivalentToPrepareInstall_ExplicitMedia /
//    TestPreviewInstall_EquivalentToPrepareInstall_MultiMediaAutoMatch。
// ② 预填 JSON 可解析且字段与方案 body 一一对应（本文件）。
// ③ static_ip 覆盖告知确实进了 Warnings（直接断言文本，不经 overrideFreeWarnings helper）。
// ④ 任务阶段推进幂等（重复事件不后退）+ 失败任务保留不删。

import (
	"encoding/json"
	"strings"
	"testing"
)

// ② 预填 profile JSON 必须可解析，且每个结构化字段与方案 body 字面量一一对应；
// 渲染产物里未被本次请求覆盖的字段（网关 / DNS / 时区 / NTP）必须落在应答正文。
func TestQA_ProfilePrefillJSONParsesOneToOne(t *testing.T) {
	body := []byte(`{"__fmt":"profile","install_mode":"text","partition":"auto",` +
		`"hostname":"prefill-host","ip_mode":"static","static_ip":"192.168.17.222",` +
		`"gateway":"192.168.17.2","dns":"192.168.17.3","timezone":"Asia/Shanghai",` +
		`"ntp":"ntp.aliyun.com","desktop":"none","root_password":"Pw!234567"}`)

	var p installProfile
	if err := json.Unmarshal(body, &p); err != nil {
		t.Fatalf("预填 JSON 不可解析: %v", err)
	}
	// 字段与 body 一一对应（逐条比对，不接受默认值兜底）。
	if p.Fmt != "profile" || p.InstallMode != "text" || p.Partition != "auto" ||
		p.Hostname != "prefill-host" || p.IPMode != "static" ||
		p.StaticIP != "192.168.17.222" || p.Gateway != "192.168.17.2" ||
		p.DNS != "192.168.17.3" || p.Timezone != "Asia/Shanghai" ||
		p.NTP != "ntp.aliyun.com" || p.Desktop != "none" {
		t.Fatalf("字段与方案 body 不一一对应: %+v", p)
	}

	vars := profileVars()
	vars["target_ip"] = "192.168.17.222"
	vars["gateway"] = "192.168.17.2"
	vars["dhcp_mode"] = "proxy"
	vars["http_port"] = "8081"
	got, err := renderProfileAnswer(body, vars)
	if err != nil {
		t.Fatalf("渲染预填 profile 失败: %v", err)
	}
	text := string(got)
	for _, want := range []string{
		"--gateway=192.168.17.2",
		"--nameserver=192.168.17.3",
		"timezone Asia/Shanghai --utc --ntpservers=ntp.aliyun.com",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("应答正文缺 body 字段对应行 %q:\n%s", want, text)
		}
	}
}

// ③ 本次 target_ip / hostname 覆盖模板 static_ip / hostname 的告知，必须逐条
// 直接进入 plan.Warnings；这里直断言告警文本，不经过 overrideFreeWarnings 过滤 helper。
func TestQA_StaticIPOverrideNoteEntersWarnings(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)

	body := `{"__fmt":"profile","install_mode":"text","partition":"auto",` +
		`"hostname":"template-host","ip_mode":"static","static_ip":"10.1.2.3",` +
		`"gateway":"192.168.17.2","dns":"192.168.17.2","timezone":"Asia/Shanghai","desktop":"none",` +
		`"root_password":"Pw!234567"}`
	in := defaultInstallInput()
	in.AnswerBody = body
	in.TargetIP = "192.168.17.222"
	in.Hostname = "qa-m03"

	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("PrepareInstall 失败: %v", err)
	}

	wantIPNote := "模板内 static_ip=10.1.2.3 已被本次 192.168.17.222 覆盖"
	wantHostNote := "模板内 hostname=template-host 已被本次 qa-m03 覆盖"
	if !warningHasText(plan.Warnings, wantIPNote) {
		t.Errorf("static_ip 覆盖告知未进入 Warnings（直断言文本）: %v", plan.Warnings)
	}
	if !warningHasText(plan.Warnings, wantHostNote) {
		t.Errorf("hostname 覆盖告知未进入 Warnings（直断言文本）: %v", plan.Warnings)
	}
}

func warningHasText(ws []string, want string) bool {
	for _, w := range ws {
		if strings.Contains(w, want) {
			return true
		}
	}
	return false
}

// ④ 任务阶段推进幂等：旧阶段事件重复到达不得后退；失败任务落地后必须保留在
// 任务列表，不得被删除。
func TestQA_TaskStageIdempotentAndFailedRetained(t *testing.T) {
	s := NewService(nil, nil, nil, nil, DefaultConfig())
	id := s.RegisterInstallTaskFor("aabbccddeef1", "192.168.17.230", 21, "IPMI")

	s.ObserveByMAC("aa:bb:cc:dd:ee:f1", string(StageKernel))
	s.ObserveByIP("192.168.17.230", string(StageAnswer))
	// 重复更早阶段的事件：不得把阶段打回。
	s.ObserveByMAC("aa:bb:cc:dd:ee:f1", string(StageDHCP))
	s.ObserveByIP("192.168.17.230", string(StageBootIssued))

	tv, err := s.TaskStatus(id)
	if err != nil || tv.Stage != string(StageAnswer) {
		t.Fatalf("重复事件不得后退阶段: tv=%+v err=%v", tv, err)
	}

	// 失败旁路落地；任务保留不删。
	s.ObserveByMAC("aa:bb:cc:dd:ee:f1", string(StageFailed))
	tasks, _ := s.Tasks()
	var found *TaskView
	for i := range tasks {
		if tasks[i].ID == id {
			found = &tasks[i]
		}
	}
	if found == nil {
		t.Fatal("失败任务必须保留在任务列表，不得删除")
	}
	if found.Stage != string(StageFailed) {
		t.Errorf("失败任务阶段应为「失败」: %+v", found)
	}
}
