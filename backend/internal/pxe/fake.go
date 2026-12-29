package pxe

// fake.go —— 可测性注入缝（PRD §11.2，与 M2/M3 的 SetXxxForTest 同形态）。
// 生产路径恒为 nil，全部走真实 stdlib listener / 真实 manifest / 真实 Dispatcher。
// 注入缝只在包级 / 跨包单测里使用，零真机、零真实端口绑定即可验证服务端逻辑。

import "net"

// SetListenerForTest 注入 DHCP/TFTP 的 UDP PacketConn 工厂（kind = "dhcp" | "tftp"）。
// 返回 error 用于模拟「三监听任一失败全回滚」。
func (s *Service) SetListenerForTest(fn func(kind string) (net.PacketConn, error)) {
	s.mu.Lock()
	s.packetConnFn = fn
	s.mu.Unlock()
}

// SetHTTPListenerForTest 注入 HTTP 的 TCP Listener 工厂。
func (s *Service) SetHTTPListenerForTest(fn func(addr string) (net.Listener, error)) {
	s.mu.Lock()
	s.httpListenerFn = fn
	s.mu.Unlock()
}

// SetNFSListenerForTest 注入 NFS 的 TCP Listener 工厂（避免单测真实绑定端口）。
func (s *Service) SetNFSListenerForTest(fn func(addr string) (net.Listener, error)) {
	s.mu.Lock()
	s.nfsListenerFn = fn
	s.mu.Unlock()
}

// SetNFSAuxForTest 注入 NFS 辅助通道（UDP NFS + portmap/111）的开启函数。
// 单测传 no-op，避免真的绑定 111 与 UDP 端口。
func (s *Service) SetNFSAuxForTest(fn func() error) {
	s.mu.Lock()
	s.nfsAuxFn = fn
	s.mu.Unlock()
}

// SetTFTPTIDForTest 注入每会话独立 TID socket 工厂（避免真实端口绑定）。
func (s *Service) SetTFTPTIDForTest(fn func() (net.PacketConn, error)) {
	s.mu.Lock()
	s.tftpTIDFn = fn
	s.mu.Unlock()
}

// SetManifestForTest 注入进程内清单（不读磁盘）。
func (s *Service) SetManifestForTest(m *Manifest) {
	s.mu.Lock()
	s.manifestForTest = m
	if m != nil {
		m.SetHMACKey(s.hmacKey)
	}
	s.mu.Unlock()
}

// SetBootDispatcherForTest 注入 BootPort fake（覆盖双协议分流 / T-82 归一）。
func (s *Service) SetBootDispatcherForTest(d BootPort) {
	s.mu.Lock()
	s.dispatcher = d
	s.mu.Unlock()
}

// Diagnostics 返回脱敏计数快照（供单测 / 诊断展示，绝不含用户输入值）。
func (s *Service) Diagnostics() map[string]int { return s.diag.Snapshot() }
