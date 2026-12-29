package pxe

// firmware_seen.go —— P3 运行期固件事实：目标机取菜单/停机脚本时自报平台。
//
// 口径：
//   - 唯一可靠来源是 iPXE 的 ${platform}，它被菜单/停机脚本的 URL 以 ?fw= 带回；
//   - 后端只记录 pxe_targets.firmware_seen（bios/uefi），绝不反过来影响几何；
//   - 显式固件声明与平台不一致时，chain 走 boot/fw-mismatch-<mac>.ipxe，
//     该取件同时把任务置为失败（T-135 停机），屏幕上也打印 T-135。

import (
	"log/slog"
	"net"
	"strings"
)

// normalizeFirmwareSeen 把 iPXE ${platform} 的常见取值归一为 bios/uefi。
func normalizeFirmwareSeen(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "efi", "uefi":
		return string(FirmwareUEFI)
	case "pcbios", "bios", "legacy":
		return string(FirmwareBIOS)
	default:
		return ""
	}
}

func isFirmwareHex12(v string) bool {
	if len(v) != 12 {
		return false
	}
	for _, c := range v {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// targetMACFromAssetName 从 boot/<mac>.ipxe、menu/<mac>[.fw].ipxe.cfg、
// boot/fw-mismatch-<mac>.ipxe 里取出 12 位 MAC；取不到返回空。
func targetMACFromAssetName(name string) string {
	base := name
	if v, ok := strings.CutPrefix(base, "boot/"); ok {
		base = v
	} else if v, ok := strings.CutPrefix(base, "menu/"); ok {
		base = v
	} else {
		return ""
	}
	if i := strings.Index(base, "."); i > 0 {
		base = base[:i]
	}
	if isFirmwareHex12(base) {
		return base
	}
	// fw-mismatch-<mac>：脚本名内嵌 MAC，用于把不一致的取件挂回任务。
	if strings.HasPrefix(base, "fw-mismatch-") {
		if mac := strings.TrimPrefix(base, "fw-mismatch-"); isFirmwareHex12(mac) {
			return mac
		}
	}
	return ""
}

// recordFirmwareSeen 记录一次实际平台取件。assetName 必须是已通过清单校验的名字，
// 避免伪造 URL 触发任务失败（调用点在 resolveArtifact 成功之后）。
func (s *Service) recordFirmwareSeen(assetName, remoteAddr, raw string, mismatch bool) {
	seen := normalizeFirmwareSeen(raw)
	if seen == "" {
		return
	}
	mac := targetMACFromAssetName(assetName)
	if mac == "" {
		if host, _, err := net.SplitHostPort(remoteAddr); err == nil && host != "" {
			s.targetsMu.RLock()
			for _, t := range s.targets {
				if t.IP == host {
					mac = normalizeMACKey(t.MAC)
					break
				}
			}
			s.targetsMu.RUnlock()
		}
	}
	if mac == "" {
		return
	}
	s.targetsMu.Lock()
	t, ok := s.targets[mac]
	if ok {
		t.FirmwareSeen = seen
		s.targets[mac] = t
	}
	s.targetsMu.Unlock()
	if !ok {
		return
	}
	if repo := s.targetRepo(); repo != nil {
		if err := repo.SetFirmwareSeen(mac, seen); err != nil {
			slog.Warn("pxe firmware_seen persist failed", "mac_tail", macTail(mac), "err", err)
		}
	}
	if mismatch {
		// T-135：显式声明与实际平台不一致，安装已被 chain 停机；任务侧同步置失败。
		slog.Warn("firmware mismatch, install aborted",
			"code", CodePartitionFirmwareMismatch,
			"mac_tail", macTail(mac),
			"firmware_seen", seen,
			"asset", assetName)
		s.ObserveByMAC(mac, string(StageFailed))
		return
	}
	slog.Info("firmware seen", "mac_tail", macTail(mac), "firmware_seen", seen, "asset", assetName)
}
