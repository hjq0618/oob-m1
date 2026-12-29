package pxe

// dhcp_pool.go —— standalone 多目标装机的地址池。
//
// 背景：单目标实现里 standalone 只有一条保留地址，天然只能装一台。多台并发要求
// 每台准入条目各自持有一个固定地址，于是需要「池 + 按 MAC 分配」。
//
// 口径：
//   - 池边界由 cfg.PoolFrom/PoolTo 给出（页面默认 .98–.127）；留空时按 Bind 的同 /24
//     段推导同样区间，保证旧配置零回归。
//   - 分配只按「准入表里已占用的 IP」判重，不引入第二套占用表：登记 = 占用，
//     删除/终止结算 = 归还，天然幂等，也不会出现「登记表与池表两套状态打架」。
//   - 上限 maxAdmissionTargets 与池大小取小（容量 = min(30, 池内剩余)），由调用方
//     （web 层）在登记前判定；本文件只负责单点分配。

import (
	"fmt"
	"net"
	"strings"
)

const (
	// maxAdmissionTargets 是准入表条数上限（与页面容量提示同源）。
	maxAdmissionTargets = 30
	// maxPoolSize 是地址池允许的最大跨度，防误填整段 /8 当池。
	maxPoolSize = 254
	// poolDefaultFrom / poolDefaultTo 是留空时的推导区间（同 /24），
	// 刻意避开 .128–.254 这个被现场 DHCP 最常占用的后半段。
	poolDefaultFrom = 98
	poolDefaultTo   = 127
)

// MaxAdmissionTargets 是准入表条数上限的只读出口，供表现层渲染容量提示，
// 避免页面另写一份常量后与后端判定漂移。
func MaxAdmissionTargets() int { return maxAdmissionTargets }

// ipv4ToU32 把点分十进制 IPv4 字面量转成 uint32；非法或非 IPv4 返回 false。
func ipv4ToU32(s string) (uint32, bool) {
	ip := net.ParseIP(strings.TrimSpace(s))
	if ip == nil {
		return 0, false
	}
	v4 := ip.To4()
	if v4 == nil {
		return 0, false
	}
	return uint32(v4[0])<<24 | uint32(v4[1])<<16 | uint32(v4[2])<<8 | uint32(v4[3]), true
}

// ipv4U24 取 IPv4 的 /24 前缀（高 24 位右移后的 24 位值）；非法返回 ^uint32(0)，
// 与任何合法前缀都不相等，从而在 Validate 里自然拒绝。
func ipv4U24(s string) uint32 {
	v, ok := ipv4ToU32(s)
	if !ok {
		return ^uint32(0)
	}
	return v >> 8
}

// u32ToIPv4 把 uint32 还原成点分十进制字符串。
func u32ToIPv4(v uint32) string {
	return fmt.Sprintf("%d.%d.%d.%d", byte(v>>24), byte(v>>16), byte(v>>8), byte(v))
}

// EffectivePool 返回实际生效的地址池边界：显式配置优先，留空按 Bind 推导。
// ok=false 表示连推导都不成立（Bind 不是合法 IPv4）。
func (c PXEConfig) EffectivePool() (from, to string, ok bool) {
	f, okF := ipv4ToU32(c.PoolFrom)
	t, okT := ipv4ToU32(c.PoolTo)
	if okF && okT && f <= t {
		return u32ToIPv4(f), u32ToIPv4(t), true
	}
	b, okB := ipv4ToU32(c.Bind)
	if !okB {
		return "", "", false
	}
	prefix := b >> 8
	return u32ToIPv4(prefix<<8 | poolDefaultFrom), u32ToIPv4(prefix<<8 | poolDefaultTo), true
}

// PoolReady 报告地址池当前是否可用（监听地址为空 / 非法时推导不出池）。
// 供准入层区分「池没配置」（T-112）与「池已被占满」（T-108）。
func (s *Service) PoolReady() bool {
	s.mu.RLock()
	cfg := s.cfg
	s.mu.RUnlock()
	_, _, ok := cfg.EffectivePool()
	return ok
}

// usedTargetIPs 收集准入表里已被占用的地址（不含空 IP）。
// 调用方无需持锁：内部自行取 targetsMu。
func (s *Service) usedTargetIPs() map[uint32]string {
	s.targetsMu.RLock()
	defer s.targetsMu.RUnlock()
	out := make(map[uint32]string, len(s.targets))
	for key, t := range s.targets {
		if v, ok := ipv4ToU32(t.IP); ok {
			out[v] = key
		}
	}
	return out
}

// AllocateTargetIP 返回池内第一个空闲地址。ok=false 表示池耗尽或池不可用，
// 由调用方决定文案（不在本文件造错误码，避免和 T-85「配置非法」混淆）。
//
// 分配不落库、不写任何状态：真正的「占用」由随后 SetBootTarget 写入准入表完成，
// 因此重复调用是安全的，也不会出现「分配了但没登记」的幽灵地址。
func (s *Service) AllocateTargetIP() (string, bool) {
	s.mu.RLock()
	cfg := s.cfg
	s.mu.RUnlock()

	from, to, ok := cfg.EffectivePool()
	if !ok {
		return "", false
	}
	f, okF := ipv4ToU32(from)
	t, okT := ipv4ToU32(to)
	if !okF || !okT || f > t {
		return "", false
	}
	bind, _ := ipv4ToU32(cfg.Bind)
	used := s.usedTargetIPs()
	for v := f; v <= t; v++ {
		if v == bind {
			continue
		}
		if _, taken := used[v]; taken {
			continue
		}
		return u32ToIPv4(v), true
	}
	return "", false
}

// PoolUsage 返回池的「已占用 / 总数」，供页面状态行与容量判定使用。
// 已占用只数池内地址，池外登记的（手填到别的段）不计入，避免容量口径漂移。
func (s *Service) PoolUsage() (used, total int) {
	s.mu.RLock()
	cfg := s.cfg
	s.mu.RUnlock()

	from, to, ok := cfg.EffectivePool()
	if !ok {
		return 0, 0
	}
	f, okF := ipv4ToU32(from)
	t, okT := ipv4ToU32(to)
	if !okF || !okT || f > t {
		return 0, 0
	}
	total = int(t - f + 1)
	bind, _ := ipv4ToU32(cfg.Bind)
	usedIPs := s.usedTargetIPs()
	for v := f; v <= t; v++ {
		if v == bind {
			continue
		}
		if _, taken := usedIPs[v]; taken {
			used++
		}
	}
	return used, total
}
