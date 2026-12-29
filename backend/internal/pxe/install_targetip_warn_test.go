package pxe

import (
	"strings"
	"testing"
	"time"
)

// TestTargetIPRecentOccupantWarning 覆盖「目标 IP 近期被别的 MAC 占用」告警的判定口径：
// 同尾号视为同一台不告警；未填 MAC（监听模式）仍要告警；无历史/过期/空入参不告警。
func TestTargetIPRecentOccupantWarning(t *testing.T) {
	cases := []struct {
		name     string
		targetIP string
		mac      string
		tail     string
		ok       bool
		wantHit  bool
	}{
		{"占用了别的机器", "192.168.17.222", "00:0c:29:85:df:35", "2207", true, true},
		{"同尾号同一台", "192.168.17.222", "00:0c:29:85:df:35", "df35", true, false},
		{"监听模式未填 MAC 也告警", "192.168.17.222", "", "2207", true, true},
		{"无历史", "192.168.17.222", "00:0c:29:85:df:35", "", false, false},
		{"空 IP", "", "00:0c:29:85:df:35", "2207", true, false},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			var got string
			if c.tail == "" && !c.ok {
				got = targetIPRecentOccupantWarning(c.targetIP, c.mac, func(string) (string, bool) { return "", false })
			} else {
				got = targetIPRecentOccupantWarning(c.targetIP, c.mac, func(string) (string, bool) { return c.tail, c.ok })
			}
			if c.wantHit {
				if got == "" {
					t.Fatalf("应告警但未告警")
				}
				if !strings.Contains(got, c.tail) {
					t.Fatalf("告警应含占用方尾号 %s，实际：%s", c.tail, got)
				}
				if !strings.Contains(got, "Duplicate address") {
					t.Fatalf("告警应说明 dracut Duplicate address 现象，实际：%s", got)
				}
				return
			}
			if got != "" {
				t.Fatalf("不应告警，实际：%s", got)
			}
		})
	}
}

// TestRecentOccupantMACTail 覆盖历史记录的读取、过期清理，以及换目标登记后仍留存
// （SetSingleTarget 只清现行 byMAC 绑定，不得把故障线索一起清掉）。
func TestRecentOccupantMACTail(t *testing.T) {
	s := &Service{}
	tbl := standaloneTableFor(s)

	tbl.mu.Lock()
	tbl.rememberOccupantLocked("192.168.17.222", "000c29172207", time.Now())
	tbl.mu.Unlock()

	if tail, ok := s.RecentOccupantMACTail("192.168.17.222"); !ok || tail != "2207" {
		t.Fatalf("近窗口内应返回 2207/true，实际 %q/%v", tail, ok)
	}

	// 换目标登记（清 byMAC）不得清历史。
	if err := s.SetSingleTarget(TargetLease{IP: "192.168.17.222", Netmask: "255.255.255.0", MAC: "00:0c:29:85:df:35"}); err != nil {
		t.Fatalf("SetSingleTarget: %v", err)
	}
	if tail, ok := s.RecentOccupantMACTail("192.168.17.222"); !ok || tail != "2207" {
		t.Fatalf("登记新目标后历史不得清空，实际 %q/%v", tail, ok)
	}

	// 超窗口视为过期并顺手删除。
	tbl.mu.Lock()
	tbl.history["192.168.17.221"] = leaseHistoryEntry{macKey: "000c29172206", at: time.Now().Add(-3 * time.Hour)}
	tbl.mu.Unlock()
	if tail, ok := s.RecentOccupantMACTail("192.168.17.221"); ok || tail != "" {
		t.Fatalf("超窗口应返回空/false，实际 %q/%v", tail, ok)
	}
	tbl.mu.Lock()
	_, still := tbl.history["192.168.17.221"]
	tbl.mu.Unlock()
	if still {
		t.Fatalf("超窗口条目应被清掉")
	}

	if tail, ok := s.RecentOccupantMACTail(""); ok || tail != "" {
		t.Fatalf("空 IP 应返回空/false")
	}
}
