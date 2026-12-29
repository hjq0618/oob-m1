package pxe

// dhcp_pool_test.go —— standalone 多目标地址池：推导、分配、占用统计与校验。

import (
	"testing"
)

func poolCfg(bind string) PXEConfig {
	c := DefaultConfig()
	c.Bind = bind
	c.DHCPMode = "standalone"
	c.PoolFrom = ""
	c.PoolTo = ""
	return c
}

// poolTarget 构造一条合法准入登记：MenuName 必须非空且 ipxe 安全，
// 否则 SetBootTarget 会按 T-85 拒绝（ipxeSafe("")==false）。
func poolTarget(mac, ip string) BootTarget {
	return BootTarget{
		MAC: mac, IP: ip, OSType: "kylin", OSVersion: "v10", MenuName: "menu.txt",
	}
}

// 留空时按 Bind 推导为同 /24 的 .98–.127。
func TestPool_EffectivePoolDerived(t *testing.T) {
	c := poolCfg("192.168.17.1")
	from, to, ok := c.EffectivePool()
	if !ok {
		t.Fatalf("推导池失败")
	}
	if from != "192.168.17.98" || to != "192.168.17.127" {
		t.Fatalf("默认池应为 .98–.127，得到 %s–%s", from, to)
	}
	// 跨度必须正好等于上限 30，保证容量口径 1:1。
	f, _ := ipv4ToU32(from)
	tt, _ := ipv4ToU32(to)
	if int(tt-f+1) != maxAdmissionTargets {
		t.Fatalf("默认池跨度应等于准入上限 %d，实际 %d", maxAdmissionTargets, tt-f+1)
	}
}

// 显式配置优先于推导。
func TestPool_ExplicitWins(t *testing.T) {
	c := poolCfg("192.168.17.1")
	c.PoolFrom = "192.168.17.100"
	c.PoolTo = "192.168.17.110"
	from, to, ok := c.EffectivePool()
	if !ok || from != "192.168.17.100" || to != "192.168.17.110" {
		t.Fatalf("显式池未生效：%s–%s ok=%v", from, to, ok)
	}
}

// 分配：空准入取首地址；已被占用则顺延；跳过服务机自身地址。
func TestPool_AllocateSkipsUsedAndBind(t *testing.T) {
	c := poolCfg("192.168.17.98") // 故意把 Bind 放进池，验证跳过
	c.PoolFrom = "192.168.17.98"
	c.PoolTo = "192.168.17.101"
	s := NewService(nil, nil, nil, nil, c)

	ip, ok := s.AllocateTargetIP()
	if !ok || ip != "192.168.17.99" {
		t.Fatalf("应跳过 Bind 后取 .99，得到 %q ok=%v", ip, ok)
	}

	// 登记占用 .99，再分配应顺延到 .100。
	if err := s.SetBootTarget(poolTarget("00:0c:29:85:df:35", "192.168.17.99")); err != nil {
		t.Fatalf("登记 .99 失败: %v", err)
	}
	next, ok := s.AllocateTargetIP()
	if !ok || next != "192.168.17.100" {
		t.Fatalf("应顺延到 .100，得到 %q ok=%v", next, ok)
	}
}

// 池耗尽返回 ok=false，不伪造地址。
func TestPool_Exhausted(t *testing.T) {
	c := poolCfg("192.168.17.98")
	c.PoolFrom = "192.168.17.99"
	c.PoolTo = "192.168.17.100"
	s := NewService(nil, nil, nil, nil, c)
	pairs := [][2]string{
		{"52:54:00:17:01:09", "192.168.17.99"},
		{"52:54:00:17:01:10", "192.168.17.100"},
	}
	for _, p := range pairs {
		if err := s.SetBootTarget(poolTarget(p[0], p[1])); err != nil {
			t.Fatalf("登记 %s 失败: %v", p[1], err)
		}
	}
	if ip, ok := s.AllocateTargetIP(); ok {
		t.Fatalf("池已满仍返回 %q", ip)
	}
}

// 占用统计只数池内地址，池外登记不计入总数。
func TestPool_UsageCountsInPoolOnly(t *testing.T) {
	c := poolCfg("192.168.17.1")
	s := NewService(nil, nil, nil, nil, c)
	if err := s.SetBootTarget(poolTarget("00:0c:29:85:df:35", "192.168.17.99")); err != nil {
		t.Fatalf("登记失败: %v", err)
	}
	if err := s.SetBootTarget(poolTarget("00:0c:29:26:2a:b3", "192.168.17.200")); err != nil {
		t.Fatalf("登记池外地址失败: %v", err)
	}
	used, total := s.PoolUsage()
	if total != maxAdmissionTargets || used != 1 {
		t.Fatalf("期望 used=1 total=%d，得到 used=%d total=%d", maxAdmissionTargets, used, total)
	}
}

// Validate：池边界必须成对、同 /24、起点不大于终点、不含服务机地址。
func TestPool_ValidateRules(t *testing.T) {
	cases := []struct {
		name     string
		bind     string
		from, to string
		wantErr  bool
	}{
		{"成对但不同 /24", "192.168.17.1", "192.168.18.98", "192.168.18.127", true},
		{"起点大于终点", "192.168.17.1", "192.168.17.127", "192.168.17.98", true},
		{"包含服务机地址", "192.168.17.100", "192.168.17.98", "192.168.17.127", true},
		{"只给一端", "192.168.17.1", "192.168.17.98", "", true},
		{"合法区间", "192.168.17.1", "192.168.17.98", "192.168.17.127", false},
		{"都留空（走推导）", "192.168.17.1", "", "", false},
	}
	for _, tc := range cases {
		c := poolCfg(tc.bind)
		c.PoolFrom, c.PoolTo = tc.from, tc.to
		err := c.Validate()
		if tc.wantErr && err == nil {
			t.Fatalf("%s：应报 T-85 却通过", tc.name)
		}
		if !tc.wantErr && err != nil {
			t.Fatalf("%s：不应报错，得到 %v", tc.name, err)
		}
	}
}
