package pxe

import (
	"strings"
	"testing"
)

// 有 MAC 时 install.bat 必须在 wpeinit 前后打阶段标记，并能回传 wpeinit.log；
// 关键顺序是 drvload_done → wpeinit_start → wpeinit → wpeinit_done，
// 这样才能把「卡在 drvload」和「卡在 wpeinit」区分开。
func TestWindowsInstallBATEmitsStageMarkers(t *testing.T) {
	wim := "http://192.168.17.1:8081/iso/f651cf4972bc/sources/install.wim"
	drivers := []winPEDriverFile{{Name: "i40eb68.inf", Data: []byte("x")}}
	bat := string(renderWindowsInstallBATDrivers(wim, 123, "name", "Windows Server 2019 SERVERSTANDARDDESKTOPEXPERIENCE", drivers, "00:0c:29:aa:bb:12", "http://192.168.17.1:8081", "", ""))

	if !strings.Contains(bat, "/pxe/install/stage?mac=000c29aabb12&stage=") {
		t.Fatalf("install.bat missing stage URL:\n%s", bat)
	}
	// 带 & 的 URL 必须整体加引号，否则 cmd 会把参数后半段当命令。
	if !strings.Contains(bat, "\"http://192.168.17.1:8081/pxe/install/stage?mac=000c29aabb12&stage=%~1\"") {
		t.Fatalf("stage URL not quoted:\n%s", bat)
	}
	order := []string{"call :stage net_probe_ok", "call :stage diskpart_done"}
	pos := -1
	for _, want := range order {
		i := strings.Index(bat, want)
		if i < 0 {
			t.Fatalf("install.bat missing %q", want)
		}
		if i <= pos {
			t.Fatalf("%q out of order (at %d, previous %d)", want, i, pos)
		}
		pos = i
	}
	if !strings.Contains(bat, ":stage") || !strings.Contains(bat, "exit /b 0") {
		t.Fatalf("install.bat missing :stage subroutine")
	}
	if !strings.Contains(bat, "/pxe/install/log?mac=000c29aabb12&name=wpeinit.log") {
		t.Fatalf("install.bat missing wpeinit.log upload")
	}
	// wpeinit 之前必须是异步探针，不能同步等网络（否则 wpeinit 还没跑就先白等）。
	probe := strings.Index(bat, "waitstage \"http://192.168.17.1:8081/pxe/install/stage?mac=000c29aabb12&stage=prewpeinit\"")
	wpe := strings.Index(bat, "\r\nstart \"oobinit\" /b wpeutil initializenetwork\r\n")
	if probe < 0 || wpe < 0 || probe > wpe {
		t.Fatalf("waitstage prober must be started before network init (probe=%d init=%d)", probe, wpe)
	}
	if !strings.Contains(bat[:wpe], "start \"oobstage\" /b") {
		t.Fatalf("network prober must be detached with start /b")
	}
}

// 无 MAC（单测/离线渲染）时不得生成任何阶段标记，保持与旧产物一致。
func TestWindowsInstallBATNoStageMarkersWithoutMAC(t *testing.T) {
	wim := "http://192.168.17.1:8081/iso/x/sources/install.wim"
	bat := string(renderWindowsInstallBATDrivers(wim, 123, "name", "K", nil, "", "", "", ""))
	if strings.Contains(bat, "/pxe/install/stage") || strings.Contains(bat, ":stage") {
		t.Fatalf("install.bat should not contain stage calls without mac")
	}
}

// 固件必须按计划渲染，不能靠 WinPE 运行期探测：Server 2019 的 PE 里没有
// PEFirmwareType（实测），缺省会把 EFI 机器装成 MBR 单分区 + bcdboot /f BIOS，
// 结果固件引导不了。这里锁死「计划值决定分区脚本/应答/bcdboot 分支」。
func TestWindowsInstallBATFirmwareFromPlan(t *testing.T) {
	wim := "http://192.168.17.1:8081/iso/x/sources/install.wim"
	cases := []struct {
		name     string
		firmware string
		want     string
		wantSeen string
	}{
		{"uefi", "uefi", "uefi", "0x2"},
		{"bios", "bios", "bios", "0x1"},
		{"empty falls back to bios", "", "bios", "0x1"},
		{"unknown value falls back to bios", "garbage", "bios", "0x1"},
		{"mixed case uefi", "UEFI", "uefi", "0x2"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			bat := string(renderWindowsInstallBATDrivers(wim, 0, "index", "1", nil, "", "", "", c.firmware))
			if !strings.Contains(bat, "set \"OOBFW="+c.want+"\"") {
				t.Fatalf("want firmware %q from plan:\n%s", c.want, bat)
			}
			// 探测只做交叉校验：不得再出现「探测到 0x2 就改道 uefi」的赋值。
			if strings.Contains(bat, "==\"0x2\" set \"OOBFW=uefi\"") {
				t.Fatalf("firmware must not be decided by runtime probe:\n%s", bat)
			}
			if !strings.Contains(bat, "firmware-mismatch planned="+c.want+" seen=%%A") {
				t.Fatalf("missing mismatch warning for %q", c.want)
			}
			// 分区脚本与应答都按 %OOBFW% 取名，因此「OOBFW 是否来自计划」就是唯一开关；
			// 两个固件分支都在同一份 bat 里，只能断言选择支路存在，不能按字面区分。
			if !strings.Contains(bat, "diskpart-%OOBFW%.txt") || !strings.Contains(bat, "unattend-%OOBFW%.xml") {
				t.Fatalf("diskpart/answer must follow %%OOBFW%%:\n%s", bat)
			}
			if !strings.Contains(bat, `if /i "%OOBFW%"=="uefi" goto oobfw_boot_uefi`) {
				t.Fatalf("bcdboot must branch on %%OOBFW%%")
			}
		})
	}
}
