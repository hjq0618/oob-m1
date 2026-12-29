package pxe

// bootlink.go —— DEC-M4-04 第 3 层 Dispatcher（零凭据）。
//
// 只按 protocol 分流到 ipmi.Service / redfish.Service 的新方法，绝不在本包
// import internal/cred、绝不调用 Decrypt / CredentialOf。
// 任何底层失败（通道不可用 / 能力未就绪 / 凭据缺失 / BMC 失败 / 不支持）
// 一律归一为 T-82，脱敏、不回显 BMC 原文 / 资产名 / 用户输入值。

import (
	"oob-m1/internal/ipmi"
	"oob-m1/internal/redfish"
)

// ipmiBootPort / redfishBootPort 是窄能力接口：只依赖新方法，便于注入 fake。
type ipmiBootPort interface {
	SetBootPxeOnce(id int64) (ipmi.BootResult, error)
	Power(id int64, action string) (ipmi.PowerResult, error)
}

type redfishBootPort interface {
	SetBootPxeOnce(id int64) (redfish.BootResult, error)
	SetBootHddOnce(id int64) (redfish.BootResult, error)
	Power(id int64, action string) (redfish.PowerResult, error)
}

// BootPort 是 web/pxe 测试可注入的分发器窄接口（fake.go 的注入缝）。
type BootPort interface {
	SetBootPxeOnce(assetID int64, protocol string) (BootResult, error)
	// SetBootHddOnce 把资产「下一次性启动」指到硬盘：装机完成收尾用，
	// 避免目标机自己重启那一次又被 PXE 抓走（UEFI 还会停在 Boot Manager）。
	SetBootHddOnce(assetID int64, protocol string) (BootResult, error)
	// PowerCycleOnce 硬复位目标机：装机完成的兜底收尾。
	PowerCycleOnce(assetID int64, protocol string) (BootResult, error)
}

// BootDispatcher 按协议分流；零凭据、零 BMC 原文。
type BootDispatcher struct {
	ipmi    ipmiBootPort
	redfish redfishBootPort
}

var _ BootPort = (*BootDispatcher)(nil)

func NewBootDispatcher(i *ipmi.Service, r *redfish.Service) *BootDispatcher {
	d := &BootDispatcher{}
	// 显式判空，避免把 (*Service)(nil) 装进非空 interface。
	if i != nil {
		d.ipmi = i
	}
	if r != nil {
		d.redfish = r
	}
	return d
}

// SetBootPxeOnce 分流并归一 T-82。底层结果/错误一律不向外透传。
func (d *BootDispatcher) SetBootPxeOnce(assetID int64, protocol string) (BootResult, error) {
	if d == nil {
		return BootResult{}, NewErr(CodeBootLink)
	}
	switch protocol {
	case "IPMI":
		if d.ipmi == nil {
			return BootResult{}, NewErr(CodeBootLink)
		}
		res, err := d.ipmi.SetBootPxeOnce(assetID)
		if err != nil || res.Status != "ok" {
			return BootResult{}, NewErr(CodeBootLink)
		}
	case "Redfish":
		if d.redfish == nil {
			return BootResult{}, NewErr(CodeBootLink)
		}
		res, err := d.redfish.SetBootPxeOnce(assetID)
		if err != nil || res.Status != "ok" {
			return BootResult{}, NewErr(CodeBootLink)
		}
	default:
		// 协议非 IPMI/Redfish → T-82（不编造既有能力，A-PXE-04）
		return BootResult{}, NewErr(CodeBootLink)
	}
	return BootResult{Status: "ok"}, nil
}

// SetBootHddOnce 装机完成后的收尾覆盖：只支持 Redfish（IPMI 的 boot device
// 语义不同，未实现前一律 T-82，绝不假装成功）。
func (d *BootDispatcher) SetBootHddOnce(assetID int64, protocol string) (BootResult, error) {
	if d == nil {
		return BootResult{}, NewErr(CodeBootLink)
	}
	if protocol != "Redfish" || d.redfish == nil {
		return BootResult{}, NewErr(CodeBootLink)
	}
	res, err := d.redfish.SetBootHddOnce(assetID)
	if err != nil || res.Status != "ok" {
		return BootResult{}, NewErr(CodeBootLink)
	}
	return BootResult{Status: "ok"}, nil
}

// PowerCycleOnce 装机完成的兜底收尾：直接对目标机下一次硬复位（cycle）。
//
// 为什么需要：Ubuntu autoinstall 走 netboot=nfs 时，安装器收尾会卡在
// 「Failed unmounting cdrom.mount」而永不掉电重启；autoinstall 的 late-commands
// 又是在 /target chroot 里执行，改不到安装器环境的挂载，所以这条路径无法靠
// 应答文件修好。IPMI（chassis power cycle, 0x02）与 Redfish（ResetType=PowerCycle）
// 都能直接断电重上，装上系统后不再依赖安装器自己的关机逻辑。
func (d *BootDispatcher) PowerCycleOnce(assetID int64, protocol string) (BootResult, error) {
	if d == nil {
		return BootResult{}, NewErr(CodeBootLink)
	}
	switch protocol {
	case "IPMI":
		if d.ipmi == nil {
			return BootResult{}, NewErr(CodeBootLink)
		}
		res, err := d.ipmi.Power(assetID, "cycle")
		if err != nil || res.Status != "ok" {
			return BootResult{}, NewErr(CodeBootLink)
		}
	case "Redfish":
		if d.redfish == nil {
			return BootResult{}, NewErr(CodeBootLink)
		}
		res, err := d.redfish.Power(assetID, "cycle")
		if err != nil || res.Status != "ok" {
			return BootResult{}, NewErr(CodeBootLink)
		}
	default:
		return BootResult{}, NewErr(CodeBootLink)
	}
	return BootResult{Status: "ok"}, nil
}

// SetBootPxeOnce 是 pxeOps E-63：前置 opt-in 校验（T-70）→ Dispatcher 下发（T-82）// → 成功创建装机任务（阶段「已下发 PXE 启动」）。
func (s *Service) SetBootPxeOnce(assetID int64, protocol string) (BootResult, error) {
	if err := s.requireEnabled(); err != nil {
		return BootResult{}, err // 服务未启用 → T-70（避免下发后无服务可引导）
	}
	s.mu.RLock()
	d := s.dispatcher
	s.mu.RUnlock()
	if d == nil {
		s.diag.Inc(DiagBootDispatch)
		return BootResult{}, NewErr(CodeBootLink)
	}
	if _, err := d.SetBootPxeOnce(assetID, protocol); err != nil {
		s.diag.Inc(DiagBootDispatch)
		return BootResult{}, NewErr(CodeBootLink) // 统一归一 T-82，脱敏
	}
	task := s.createTask(assetID, protocol)
	s.Observe(task.ID, BootEvent{TaskID: task.ID, Stage: string(StageBootIssued)})
	return BootResult{
		Status: "ok", Detail: "ok", TaskID: task.ID, Stage: string(StageBootIssued),
	}, nil
}
