package pxe

// installdone.go —— 「装机完成」回执：把目标机自报的完成信号转成一次启动覆盖收尾。
//
// 为什么需要：kickstart/anaconda 装完会自己重启一次。如果资产的持久启动顺序是
// 网络优先（虚拟机与不少现场机器都是），这次重启又会被 PXE 抓走；UEFI 固件在
// iPXE exit 之后还会停在 Boot Manager，人就卡在那里。
// 所以应答里的 %post 在装完时回打一次 http://<server>:<http_port>/pxe/install/done?mac=<mac>，
// 本包收到后：
//   - 该 MAC 登记过资产（且有 Redfish 能力）：把「下一次性启动」指到硬盘，
//     目标随后那次重启直接进已装系统；
//   - 没有资产 / 无 BMC（虚拟机、无带外机器）：只记日志，回 200 让 %post 不报错，
//     真实状态由 web 层提示「请把硬盘调为第一启动项」。
//
// 安全口径：回执地址只带 MAC（不含资产名/凭据/口令），响应体恒为固定文案，
// 不回显 BMC 结果码以外的任何内容；BMC 失败一律归一 T-82。

import (
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// installTarget 是装机时登记的目标信息（只存内存，随进程生命周期）。
type installTarget struct {
	assetID  int64
	protocol string
	// powerCycle 表示该目标的应答族「装完不会自己重启」，需要在收到完成回执后
	// 由 BMC 硬复位收尾（见 NeedsPowerCycle）。默认 false：不清白就不动电源。
	powerCycle bool
}

// doneMu / doneTargets 独立锁：DHCP/HTTP 热路径不参与 cfg/state 的 mu 锁序。
var doneTargetsMu sync.Mutex

func (s *Service) doneMap() map[string]installTarget {
	if s.doneTargets == nil {
		s.doneTargets = make(map[string]installTarget)
	}
	return s.doneTargets
}

// RegisterInstallTarget 在装机下发成功时登记 MAC → 资产/协议，供 %post 回执使用。
// mac 只接受 12 位十六进制（由调用方先归一化）；assetID<=0 表示无带外资产，
// 只登记 MAC 以便日志可查。
func (s *Service) RegisterInstallTarget(mac string, assetID int64, protocol string) {
	m := macKey(mac)
	if m == "" {
		return
	}
	doneTargetsMu.Lock()
	defer doneTargetsMu.Unlock()
	prev := s.doneMap()[m]
	s.doneMap()[m] = installTarget{assetID: assetID, protocol: protocol, powerCycle: prev.powerCycle}
}

// SetInstallPowerCycle 标记该目标的收尾策略：true 表示装完不会自己重启，
// 回执后由 BMC 硬复位（当前只有 Ubuntu autoinstall / netboot=nfs 这一族会卡在
// Failed unmounting cdrom.mount）。false 表示沿用原有的「只设下次启动为硬盘」。
// 由备料阶段按实际渲染族写入，避免「所有带 BMC 的机器都被复位」。
func (s *Service) SetInstallPowerCycle(mac string, on bool) {
	m := macKey(mac)
	if m == "" {
		return
	}
	doneTargetsMu.Lock()
	defer doneTargetsMu.Unlock()
	t, ok := s.doneMap()[m]
	if !ok {
		// 还没登记（备料先于准入的极端顺序）：先建一条只有策略的空记录，
		// assetID=0 仍会被回执判为「无带外」，不会误触 BMC。
		t = installTarget{}
	}
	t.powerCycle = on
	s.doneMap()[m] = t
}

// NeedsInstallPowerCycle 返回该目标是否需要 BMC 收尾复位（未登记视为不需要）。
func (s *Service) NeedsInstallPowerCycle(mac string) bool {
	m := macKey(mac)
	if m == "" {
		return false
	}
	doneTargetsMu.Lock()
	defer doneTargetsMu.Unlock()
	return s.doneMap()[m].powerCycle
}

// LookupInstallTarget 返回该 MAC 登记的目标信息（无登记时 found=false）。
func (s *Service) LookupInstallTarget(mac string) (assetID int64, protocol string, found bool) {
	m := macKey(mac)
	if m == "" {
		return 0, "", false
	}
	doneTargetsMu.Lock()
	defer doneTargetsMu.Unlock()
	t, ok := s.doneMap()[m]
	return t.assetID, t.protocol, ok
}

// CompleteInstall 处理目标机的「装机完成」回执：
//   - 无登记 / 无资产：ok=false（调用方提示人工切启动顺序）；
//   - 有资产但非 Redfish：ok=false, err=T-82（IPMI 的 Hdd 覆盖未实现，不假装成功）；
//   - 有 Redfish 资产：下发一次性 Hdd 覆盖，成功 ok=true。
func (s *Service) CompleteInstall(mac string) (ok bool, err error) {
	assetID, protocol, found := s.LookupInstallTarget(mac)
	if !found || assetID <= 0 {
		return false, nil
	}
	s.mu.RLock()
	d := s.dispatcher
	s.mu.RUnlock()
	if d == nil {
		return false, NewErr(CodeBootLink)
	}
	res, berr := d.SetBootHddOnce(assetID, protocol)
	if berr != nil || res.Status != "ok" {
		return false, NewErr(CodeBootLink)
	}
	return true, nil
}

// installDonePath 是 %post 回执的固定路径（写在应答里，必须稳定）。
const installDonePath = "/pxe/install/done"

// installFinishDelay 是「收到回执 → 下发硬复位」之间的等待。
// 回执在 late-commands 阶段就发出，此时安装器还要做最后收尾（写日志 / 卸载 / 同步）；
// 立刻复位会把最后一步截断。等一小会儿再复位：安装器自己能正常关机时，这次复位
// 只是打在重启过程中的无害动作；它卡死时，这次复位才是唯一的出路。
const installFinishDelay = 45 * time.Second

// PowerCycle 对已登记的目标机下发一次硬复位（IPMI cycle / Redfish PowerCycle）。
// 无登记、无资产、BMC 不可用一律失败，绝不假装成功。
func (s *Service) PowerCycle(mac string) (ok bool, err error) {
	assetID, protocol, found := s.LookupInstallTarget(mac)
	if !found || assetID <= 0 {
		return false, nil
	}
	s.mu.RLock()
	d := s.dispatcher
	s.mu.RUnlock()
	if d == nil {
		return false, NewErr(CodeBootLink)
	}
	res, perr := d.PowerCycleOnce(assetID, protocol)
	if perr != nil || res.Status != "ok" {
		return false, NewErr(CodeBootLink)
	}
	return true, nil
}

// schedulePowerCycle 在后台延迟下发复位：不阻塞回执响应，也不截断安装器收尾。
func (s *Service) schedulePowerCycle(mac string) {
	delay := installFinishDelay
	s.mu.RLock()
	if s.installFinishDelay > 0 {
		delay = s.installFinishDelay
	}
	s.mu.RUnlock()
	go func() {
		if delay > 0 {
			time.Sleep(delay)
		}
		ok, err := s.PowerCycle(mac)
		if ok {
			slog.Info("install done", "action", "install_power_cycle", "mac", mac, "result", "cycled")
			return
		}
		slog.Info("install done", "action", "install_power_cycle", "mac", mac, "result", "failed", "code", string(AsCode(err)))
	}()
}

// installDoneHandler 只接受 GET，只认 mac 查询参数；响应体固定三选一，无 JSON、
// 不回显任何内部错误码。
func (s *Service) installDoneHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	mac := macKey(r.URL.Query().Get("mac"))
	if mac == "" {
		http.Error(w, "bad mac", http.StatusBadRequest)
		return
	}
	// F-05：收到装机完成回执 → 对应任务推进到「引导阶段完成(移交 OS)」；
	// 任务保留在列表中（不删除），阶段作为卡点/完成结论展示。
	s.ObserveByMAC(mac, string(StageDone))
	assetID, protocol, found := s.LookupInstallTarget(mac)
	switch {
	case !found || assetID <= 0:
		if s.diag != nil {
			s.diag.Inc(DiagHTTPReject)
		}
		slog.Info("install done", "action", "install_done", "mac", mac, "result", "no_bmc")
		_, _ = w.Write([]byte("install done recorded; no bmc, set hdd as first boot device\n"))
		return
	default:
		ok, err := s.CompleteInstall(mac)
		// 只有「装完不会自己重启」的族（当前=Ubuntu autoinstall，netboot=nfs 下会卡在
		// Failed unmounting cdrom.mount）才排硬复位；其它族保持原有语义，只设下次启动为
		// 硬盘，避免把本来能自己重启的机器多断一次电（可能截断首启的 resize2fs/fsck）。
		cycled := s.NeedsInstallPowerCycle(mac)
		if cycled {
			s.schedulePowerCycle(mac)
		}
		if err != nil || !ok {
			slog.Info("install done", "action", "install_done", "mac", mac, "protocol", protocol, "result", "boot_override_failed", "power_cycle", cycled, "code", string(AsCode(err)))
			if cycled {
				_, _ = w.Write([]byte("install done; bmc power cycle scheduled (" + protocol + ")\n"))
			} else {
				_, _ = w.Write([]byte("install done recorded; bmc boot override failed (" + protocol + ")\n"))
			}
			return
		}
		slog.Info("install done", "action", "install_done", "mac", mac, "protocol", protocol, "asset_id", assetID, "result", "hdd_set", "power_cycle", cycled)
		if cycled {
			_, _ = w.Write([]byte("install done; next boot set to hdd; power cycle scheduled\n"))
		} else {
			_, _ = w.Write([]byte("install done; next boot set to hdd\n"))
		}
	}
}

// macKey 归一化查询参数里的 MAC：复用 boottarget.go 的 normalizeMAC 口径
// （只收 6 字节单播 MAC），校验不过一律返回空串（fail-closed）。
func macKey(raw string) string {
	if raw == "" {
		return ""
	}
	_, hexStr, err := normalizeMAC(raw)
	if err != nil {
		return ""
	}
	return hexStr
}

// installDoneHostPort 从安装源 URL 取 host / port（用于不依赖 curl/wget 的
// bash /dev/tcp 回执兜底）。URL 无显式端口时按 scheme 补 80/443。
func installDoneHostPort(installURL string) (host, port string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(installURL))
	if err != nil || u.Hostname() == "" {
		return "", "", false
	}
	h := u.Hostname()
	if strings.ContainsAny(h, "'\"`\\ \t") {
		return "", "", false // 绝不把含引号/空白的主机名拼进 shell 语句
	}
	p := u.Port()
	if p == "" {
		switch u.Scheme {
		case "http":
			p = "80"
		case "https":
			p = "443"
		default:
			return "", "", false
		}
	}
	return h, p, true
}

// installBaseURL 从安装源 URL（http://<host>:<port>/iso/<sha12>/）取 scheme://host:port，
// 用作回执地址前缀。没有 scheme/host 时返回 ok=false（调用方就不写回执行）。
func installBaseURL(installURL string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(installURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", false
	}
	return u.Scheme + "://" + u.Host, true
}
