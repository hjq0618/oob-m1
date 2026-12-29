// Package pxe 中的只读 NFSv3 服务端。
//
// 目的：让目标机安装器以「挂载远端目录」的方式拿到安装介质，而不是把整盘
// ISO 下载到内存。
//
//   - Ubuntu(casper) 用 netboot=nfs nfsroot=<server>:<dir>,nfsvers=3,...
//   - RHEL 系(anaconda) 用 inst.repo=nfs:[<opts>:]<server>:/<dir>（默认就是 v3）
//
// 设计取舍：
//  1. 单端口同时承载 MOUNT(100005/v3) 与 NFS(100003/v3)，因此客户端必须用
//     port=<p>,mountport=<p> 显式指定，不需要 rpcbind/portmap(111)。
//  2. 全部写操作返回 NFS3ERR_ROFS，导出根之外一律拒绝。
//  3. filehandle 用服务端句柄表（8 字节 id），客户端只当不透明串使用；进程
//     重启后句柄失效，客户端重新 MOUNT 即可。
package pxe

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	rpcProgNFS   = 100003
	rpcProgMount = 100005
	rpcVersNFS   = 3
	rpcVersMount = 3

	// portmap(rpcbind) v2：目标机内核 NFS 客户端在 nfsroot 里给了 port 也不一定
	// 直接用，Ubuntu/Debian 的 klibc nfsmount 实测会先向 UDP/111 发 GETPORT 查询
	// （2026-11-21 抓包确认：192.168.17.222 → 192.168.17.1:111，CALL prog=100000
	// vers=2 proc=3）。没有 portmap 时它会立刻报 "connect: Connection refused"。
	rpcProgPortmap = 100000
	rpcVersPortmap = 2

	// IPPROTO 值（portmap GETPORT 的 proto 参数）
	ipprotoTCP = 6
	ipprotoUDP = 17

	// NFSv3 状态码（只列本实现用到的）
	nfsOK          = 0
	nfsErrNoEnt    = 2
	nfsErrAcces    = 13
	nfsErrNotDir   = 20
	nfsErrInval    = 22
	nfsErrROFS     = 30
	nfsErrNameToo  = 63
	nfsErrNotSupp  = 10004
	nfsErrSrvFault = 10006

	// ftype3
	nfsTypeReg = 1
	nfsTypeDir = 2
	nfsTypeLnk = 5

	mountOK = 0

	// nfsMaxInflight 是单条 TCP 连接上并发处理的 RPC 上限。内核 NFS 客户端
	// 会 pipeline 多个请求，串行处理会把延迟叠加成 RPC 超时。
	nfsMaxInflight = 8

	// nfsMaxReadBytes 是本服务端真正能稳定给出的单次 READ 大小上限。
	// FSINFO 的 rtmax/rtpref 必须与之一致：实机上若声明 1 MB，内核会把
	// rsize 顶到 1048576，1 MB 单报文对接收缓冲和主机 socket 都很苛刻，
	// 曾导致连接被客户端重置后不再重连（mount 参数里 rsize=1048576）。
	// 128 KB 是 Linux nfsd 长期使用的安全值。
	nfsMaxReadBytes = 32 << 10
)

// stuckDumps 限制「慢请求栈 dump」最多打印 3 次，避免排障时刷爆日志。
var stuckDumps int32

// NFSRootHandle 是导出根的句柄编号，固定为 1。
const NFSRootHandle = 1

var (
	traceMu   sync.Mutex
	traceSeen = map[[3]uint32]bool{}
)

// NFSv3Server 是只读的 NFSv3 + MOUNT 服务端。
type NFSv3Server struct {
	Root string // 导出目录的绝对路径
	Addr string // 监听地址，如 "0.0.0.0:2049"

	// PortmapPort 是 portmap GETPORT 要返回的端口（NFS 与 MOUNT 共用该端口）。
	// 为 0 时不提供 portmap（也不监听 111）。
	PortmapPort int

	handlerOnly bool // 仅用于测试：不启动监听

	mu     sync.RWMutex
	aux    []io.Closer         // 辅助监听（UDP <port> / TCP+UDP 111），Close 时一并关闭
	auxUDP []net.PacketConn    // 需要起收包循环的 UDP 句柄
	auxLN  []net.Listener      // 需要起 Accept 循环的 TCP 句柄
	ids    map[uint64]string   // 句柄 -> 相对导出根的路径（"" 表示根）
	paths  map[string]uint64   // 路径 -> 句柄
	files  map[uint64]*os.File // 句柄 -> 已打开的文件（READ 热路径，避免每次 open/close）
	// fileAttrs 缓存句柄对应的属性。导出只读，属性不会变，因此首次 Stat 后
	// 一直复用：否则每个 READ 都做一次 Stat syscall，随机 4 KB 读场景下 QPS
	// 被压到客户端 RPC 超时的水平。
	fileAttrs map[uint64]os.FileInfo
	rdPool    sync.Pool // READ 缓冲池，避免每个请求分配 128 KB 造成 GC 停顿
	nextID    uint64
	listener  net.Listener
	closed    bool
}

// NewNFSv3Server 构造服务端；root 会被解析成绝对路径。
func NewNFSv3Server(root, addr string) (*NFSv3Server, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	fi, err := os.Stat(abs)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("nfs export root is not a directory: %s", abs)
	}
	s := &NFSv3Server{
		Root:      abs,
		Addr:      addr,
		ids:       map[uint64]string{},
		paths:     map[string]uint64{},
		files:     map[uint64]*os.File{},
		fileAttrs: map[uint64]os.FileInfo{},
		nextID:    NFSRootHandle,
	}
	s.rdPool.New = func() any { buf := make([]byte, nfsMaxReadBytes); return &buf }
	s.ids[NFSRootHandle] = ""
	s.paths[""] = NFSRootHandle
	return s, nil
}

// Serve 在已登记的 listener（没有则按 Addr 建一个）上阻塞服务，直到 Close。
func (s *NFSv3Server) Serve() error {
	s.mu.Lock()
	ln := s.listener
	s.mu.Unlock()
	if ln == nil {
		l, err := net.Listen("tcp", s.Addr)
		if err != nil {
			return err
		}
		ln = l
		s.mu.Lock()
		s.listener = ln
		s.mu.Unlock()
	}
	return s.serveOn(ln)
}

// ServeListener 先登记 listener（不阻塞）。Service 用它把可关闭的句柄放进
// 统一的 opened 数组后再起 goroutine，避免「已监听但 rollback 找不到句柄」。
func (s *NFSv3Server) ServeListener(ln net.Listener) error {
	if ln == nil {
		return NewErr(CodeISOBad)
	}
	s.mu.Lock()
	s.listener = ln
	s.mu.Unlock()
	return nil
}

// ServeOn 在已创建的 listener 上服务（便于与 Service 的统一 rollback 协作）。
func (s *NFSv3Server) ServeOn(ln net.Listener) error {
	if err := s.ServeListener(ln); err != nil {
		return err
	}
	return s.serveOn(ln)
}

func (s *NFSv3Server) serveOn(ln net.Listener) error {
	s.mu.Lock()
	s.listener = ln
	s.mu.Unlock()
	return s.acceptLoop(ln)
}

// acceptLoop 在给定 listener 上做 TCP 循环；不记录到 s.listener，供辅助通道复用。
func (s *NFSv3Server) acceptLoop(ln net.Listener) error {
	for {
		conn, err := ln.Accept()
		if err != nil {
			s.mu.Lock()
			closed := s.closed
			s.mu.Unlock()
			if closed {
				return nil
			}
			return err
		}
		go func(c net.Conn) {
			defer c.Close()
			// 不要显式设置 socket 缓冲：Windows 上设了 SO_RCVBUF/SO_SNDBUF 会关闭
			// receive/send window autotuning，大块 NFS 读时窗口反而更容易被钉在
			// 低值上，表现为客户端零窗口、我们发送超时后连接被重置。
			// 内核 NFS 在同一条 TCP 连接上会 pipeline 多个 in-flight 请求
			//（不同 slot，靠 XID 匹配应答，允许乱序）。此前逐请求串行处理，
			// 任一请求抖动都会让后续请求排队，累计超过 RPC 超时后客户端报
			// "server not responding"，进程转 D 状态并触发 hung_task。
			var wg sync.WaitGroup
			sem := make(chan struct{}, nfsMaxInflight)
			// 应答统一走「每连接一个写队列 + 单个写 goroutine」。此前所有处理
			// goroutine 共享一把 wmu 直接写 socket，只要有一个写因为客户端接收
			// 窗口为 0 而卡住，后面所有应答都被这把锁堵住，客户端所有 slot 都
			// 等不到 XID，TCP 窗口永远不打开，形成闭环死锁（实机表现为 guest
			// 整体冻结、连 console 上的 free/ps 都不返回）。
			out := make(chan []byte, nfsMaxInflight*8)
			writerDone := make(chan struct{})
			var broken int32
			go func() {
				defer close(writerDone)
				for resp := range out {
					// 写超时必须远大于客户端 RPC 重传窗口。NFS root 是 hard 挂载：
					// 服务端主动断连等于把客户端的 root 拆掉，客户端所有 IO 会永久
					// 挂起（现象是 console 上连 free/ps 都不返回，因为这两个二进制
					// 本身也要从 NFS root 读）。此前 10s 在共享虚拟网卡上会被
					// 瞬时零窗口直接触发，属于服务端自己把根砍断。
					_ = c.SetWriteDeadline(time.Now().Add(120 * time.Second))
					if werr := writeRPCRecord(c, resp); werr != nil {
						if traceEnabled() {
							fmt.Fprintf(os.Stderr, "nfs conn: write end remote=%s len=%d err=%v\n", c.RemoteAddr(), len(resp), werr)
						}
						atomic.StoreInt32(&broken, 1)
						_ = c.Close()
						for range out {
						}
						return
					}
				}
			}()
			quit := make(chan struct{})
			var pending int32
			go func() {
				tk := time.NewTicker(5 * time.Second)
				defer tk.Stop()
				for {
					select {
					case <-quit:
						return
					case <-tk.C:
						if n := atomic.LoadInt32(&pending); n > 0 && traceEnabled() {
							fmt.Fprintf(os.Stderr, "nfs conn: pending remote=%s in-flight=%d\n", c.RemoteAddr(), n)
						}
					}
				}
			}()
			for {
				body, err := readRPCRecord(c)
				if err != nil {
					if traceEnabled() && !isClosedConnErr(err) {
						fmt.Fprintf(os.Stderr, "nfs conn: read end remote=%s err=%v\n", c.RemoteAddr(), err)
					}
					_ = c.Close()
					close(quit)
					wg.Wait()
					close(out)
					<-writerDone
					return
				}
				sem <- struct{}{}
				wg.Add(1)
				atomic.AddInt32(&pending, 1)
				go func(req []byte) {
					defer wg.Done()
					defer func() { <-sem }()
					defer atomic.AddInt32(&pending, -1)
					t0 := time.Now()
					// 现场诊断：RPC 处理超过 3 秒时把全进程 goroutine 栈落盘。只在
					// OOB_PXE_NFS_TRACE=2 时启用（会生成 nfs-stuck.log），默认级别
					// 不产生任何文件；用于排查「客户端永久等某个 XID、客机整体冻结」。
					var dumped int32
					wd := time.AfterFunc(3*time.Second, func() {
						if !traceVerbose() || !atomic.CompareAndSwapInt32(&dumped, 0, 1) {
							return
						}
						if atomic.AddInt32(&stuckDumps, 1) > 10 {
							return
						}
						proc := uint32(0)
						if len(req) >= 24 {
							proc = binary.BigEndian.Uint32(req[20:24])
						}
						buf := make([]byte, 1<<20)
						n := runtime.Stack(buf, true)
						if f, oerr := os.OpenFile("nfs-stuck.log", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); oerr == nil {
							fmt.Fprintf(f, "=== stuck proc=%d pending=%d at %s ===\n%s\n", proc, atomic.LoadInt32(&pending), time.Now().Format(time.RFC3339), buf[:n])
							_ = f.Close()
						}
						fmt.Fprintf(os.Stderr, "nfs watchdog fired proc=%d pending=%d\n", proc, atomic.LoadInt32(&pending))
					})
					defer wd.Stop()
					resp, herr := s.handle(req)
					if d := time.Since(t0); d > 2*time.Second && traceEnabled() {
						fmt.Fprintf(os.Stderr, "nfs slow call remote=%s took=%v\n", c.RemoteAddr(), d.Round(time.Millisecond))
					}
					if herr != nil {
						// 无法解析的报文按「程序不可用」回复
						resp = rpcErrReply(req, 2 /*PROG_UNAVAIL*/)
					}
					if resp == nil {
						resp = rpcErrReply(req, 3 /*PROC_UNAVAIL*/)
					}
					if atomic.LoadInt32(&broken) != 0 {
						return
					}
					select {
					case out <- resp:
					default:
						// 写队列满说明写 goroutine 卡在 socket 上（客户端窗口为 0）。
						// 不能像以前那样立刻断连：NFS root 是 hard 挂载，断连会把
						// 客户端 root 拆掉，客户端整体挂死且几乎不会自愈。改为阻塞
						// 等写入队，只在持续 60s 完全不动（远超客户端 RPC 重传窗口）
						// 时才放弃。
						select {
						case out <- resp:
						case <-time.After(60 * time.Second):
							if traceEnabled() {
								fmt.Fprintf(os.Stderr, "nfs conn: queue stalled remote=%s, closing\n", c.RemoteAddr())
							}
							if atomic.CompareAndSwapInt32(&broken, 0, 1) {
								_ = c.Close()
							}
						}
					}
				}(body)
			}
		}(conn)
	}
}

// Close 关闭监听。
func (s *NFSv3Server) Close() error {
	s.mu.Lock()
	s.closed = true
	ln := s.listener
	aux := append([]io.Closer(nil), s.aux...)
	files := s.files
	s.files = map[uint64]*os.File{}
	s.fileAttrs = map[uint64]os.FileInfo{}
	s.mu.Unlock()
	for _, f := range files {
		_ = f.Close()
	}
	for _, c := range aux {
		_ = c.Close()
	}
	if ln != nil {
		return ln.Close()
	}
	return nil
}

// ---------------- RPC 记录层 ----------------

func readRPCRecord(r io.Reader) ([]byte, error) {
	var out []byte
	for {
		var h [4]byte
		if _, err := io.ReadFull(r, h[:]); err != nil {
			return nil, err
		}
		marker := binary.BigEndian.Uint32(h[:])
		n := int(marker & 0x7fffffff)
		if n > 4<<20 {
			return nil, errors.New("rpc fragment too large")
		}
		frag := make([]byte, n)
		if _, err := io.ReadFull(r, frag); err != nil {
			return nil, err
		}
		out = append(out, frag...)
		if marker&0x80000000 != 0 {
			return out, nil
		}
	}
}

func writeRPCRecord(w io.Writer, body []byte) error {
	buf := make([]byte, 4+len(body))
	binary.BigEndian.PutUint32(buf, uint32(len(body))|0x80000000)
	copy(buf[4:], body)
	_, err := w.Write(buf)
	return err
}

func rpcErrReply(req []byte, stat uint32) []byte {
	if len(req) < 4 {
		return nil
	}
	var w xdrWriter
	w.u32(binary.BigEndian.Uint32(req[:4])) // xid
	w.u32(1)                                // REPLY
	w.u32(1)                                // MSG_DENIED
	_ = stat
	return w.buf
}

// ---------------- XDR ----------------

type xdrReader struct {
	b   []byte
	off int
	err error
}

func (r *xdrReader) u32() uint32 {
	if r.err != nil {
		return 0
	}
	if r.off+4 > len(r.b) {
		r.err = io.ErrUnexpectedEOF
		return 0
	}
	v := binary.BigEndian.Uint32(r.b[r.off:])
	r.off += 4
	return v
}

func (r *xdrReader) u64() uint64 {
	hi := r.u32()
	lo := r.u32()
	return uint64(hi)<<32 | uint64(lo)
}

func (r *xdrReader) opaque() []byte {
	n := int(r.u32())
	if r.err != nil {
		return nil
	}
	if n < 0 || r.off+n > len(r.b) {
		r.err = io.ErrUnexpectedEOF
		return nil
	}
	b := r.b[r.off : r.off+n]
	r.off += n
	if pad := (4 - n%4) % 4; pad > 0 {
		r.off += pad
	}
	return b
}

func (r *xdrReader) str() string { return string(r.opaque()) }

// skipFlavor 跳过一个 rpc 凭据/校验子（flavor + length + body）。
func (r *xdrReader) skipFlavor() {
	_ = r.u32() // flavor
	n := int(r.u32())
	if r.err != nil {
		return
	}
	if n < 0 || r.off+n > len(r.b) {
		r.err = io.ErrUnexpectedEOF
		return
	}
	r.off += n
	if pad := (4 - n%4) % 4; pad > 0 {
		r.off += pad
	}
}

type xdrWriter struct{ buf []byte }

func (w *xdrWriter) u32(v uint32) {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], v)
	w.buf = append(w.buf, b[:]...)
}

func (w *xdrWriter) u64(v uint64) {
	w.u32(uint32(v >> 32))
	w.u32(uint32(v))
}

func (w *xdrWriter) opaque(b []byte) {
	w.u32(uint32(len(b)))
	w.buf = append(w.buf, b...)
	if pad := (4 - len(b)%4) % 4; pad > 0 {
		w.buf = append(w.buf, make([]byte, pad)...)
	}
}

func (w *xdrWriter) str(s string) { w.opaque([]byte(s)) }

func (w *xdrWriter) boolean(v bool) {
	if v {
		w.u32(1)
	} else {
		w.u32(0)
	}
}

// ---------------- 句柄与路径 ----------------

func (s *NFSv3Server) handleFor(rel string) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id, ok := s.paths[rel]; ok {
		return id
	}
	s.nextID++
	id := s.nextID
	s.ids[id] = rel
	s.paths[rel] = id
	_ = id
	return id
}

func (s *NFSv3Server) pathFor(h []byte) (string, bool) {
	if len(h) != 8 {
		return "", false
	}
	id := binary.BigEndian.Uint64(h)
	s.mu.Lock()
	defer s.mu.Unlock()
	rel, ok := s.ids[id]
	return rel, ok
}

// cleanRel 把客户端给的相对路径规整化，拒绝越界。
func cleanRel(p string) (string, bool) {
	p = strings.ReplaceAll(p, "\\", "/")
	p = path.Clean("/" + p)
	p = strings.TrimPrefix(p, "/")
	if p == "." {
		p = ""
	}
	if strings.HasPrefix(p, "..") {
		return "", false
	}
	return p, true
}

func (s *NFSv3Server) abs(rel string) string {
	if rel == "" {
		return s.Root
	}
	return filepath.Join(s.Root, filepath.FromSlash(rel))
}

// ---------------- 请求分发 ----------------

func (s *NFSv3Server) handle(req []byte) ([]byte, error) {
	r := &xdrReader{b: req}
	xid := r.u32()
	mtype := r.u32()
	rpcvers := r.u32()
	prog := r.u32()
	vers := r.u32()
	proc := r.u32()
	// 凭据与校验子（各为 flavor + length + body）
	r.skipFlavor()
	r.skipFlavor()
	if r.err != nil {
		return nil, r.err
	}
	if mtype != 0 || rpcvers != 2 {
		return rpcErrReply(req, 1), nil
	}
	traceRPC(prog, vers, proc)
	var body []byte
	switch prog {
	case rpcProgMount:
		if vers != rpcVersMount {
			return rpcErrReply(req, 2), nil
		}
		body = s.mountProc(proc, r)
	case rpcProgNFS:
		if vers != rpcVersNFS {
			return rpcErrReply(req, 2), nil
		}
		body = s.nfsProc(proc, r)
	case rpcProgPortmap:
		if vers != rpcVersPortmap {
			return rpcErrReply(req, 2), nil
		}
		body = s.portmapProc(proc, r)
	default:
		return rpcErrReply(req, 2), nil // PROG_UNAVAIL
	}
	if body == nil {
		return nil, errors.New("unknown proc")
	}
	traceReply(prog, proc, body)
	var w xdrWriter
	w.u32(xid)
	w.u32(1) // REPLY
	w.u32(0) // MSG_ACCEPTED
	w.u32(0) // AUTH_NULL
	w.u32(0) // verifier length
	w.u32(0) // SUCCESS
	w.buf = append(w.buf, body...)
	return w.buf, nil
}

// ---------------- 辅助通道：UDP + portmap ----------------

// OpenAux 绑定辅助监听：UDP <NFS 端口>（NFS/MOUNT over UDP）与 TCP+UDP 111
// （portmap/rpcbind v2）。任何一步失败都会关闭已绑定的句柄并返回错误，交由
// Service 决定是否整体回滚 —— 不允许出现「菜单写 NFS 但 portmap 没起来」的
// 半可用态：内核 NFS 客户端会先查 111，查不到就直接 mount 失败。
func (s *NFSv3Server) OpenAux() error {
	if s.PortmapPort <= 0 {
		return nil
	}
	host, _, err := net.SplitHostPort(s.Addr)
	if err != nil {
		return err
	}
	nfsAddr := net.JoinHostPort(host, strconv.Itoa(s.PortmapPort))
	pmapAddr := net.JoinHostPort(host, "111")

	pc, err := net.ListenPacket("udp", nfsAddr)
	if err != nil {
		s.closeAux()
		return fmt.Errorf("pxe: NFS over UDP 监听 %s 失败: %w", nfsAddr, err)
	}
	s.mu.Lock()
	s.aux = append(s.aux, pc)
	s.auxUDP = append(s.auxUDP, pc)
	s.mu.Unlock()

	pmUDP, err := net.ListenPacket("udp", pmapAddr)
	if err != nil {
		s.closeAux()
		return fmt.Errorf("pxe: portmap UDP 监听 %s 失败: %w", pmapAddr, err)
	}
	s.mu.Lock()
	s.aux = append(s.aux, pmUDP)
	s.auxUDP = append(s.auxUDP, pmUDP)
	s.mu.Unlock()

	pmLn, err := net.Listen("tcp", pmapAddr)
	if err != nil {
		s.closeAux()
		return fmt.Errorf("pxe: portmap TCP 监听 %s 失败: %w", pmapAddr, err)
	}
	s.mu.Lock()
	s.aux = append(s.aux, pmLn)
	s.auxLN = append(s.auxLN, pmLn)
	s.mu.Unlock()
	return nil
}

func (s *NFSv3Server) closeAux() {
	s.mu.Lock()
	aux := append([]io.Closer(nil), s.aux...)
	s.aux = nil
	s.auxUDP = nil
	s.auxLN = nil
	s.mu.Unlock()
	for _, c := range aux {
		_ = c.Close()
	}
}

// ServeAux 阻塞服务全部辅助监听，直到 Close 让它们出错返回。
func (s *NFSv3Server) ServeAux() error {
	s.mu.Lock()
	udps := append([]net.PacketConn(nil), s.auxUDP...)
	lns := append([]net.Listener(nil), s.auxLN...)
	s.mu.Unlock()
	var wg sync.WaitGroup
	for _, pc := range udps {
		wg.Add(1)
		go func(c net.PacketConn) { defer wg.Done(); _ = s.serveUDP(c) }(pc)
	}
	for _, ln := range lns {
		wg.Add(1)
		go func(l net.Listener) { defer wg.Done(); _ = s.acceptLoop(l) }(ln)
	}
	wg.Wait()
	return nil
}

// serveUDP 处理 UDP 上的 RPC：每个数据报是一条完整调用（无记录标记）。
func (s *NFSv3Server) serveUDP(pc net.PacketConn) error {
	buf := make([]byte, 65535)
	for {
		n, addr, err := pc.ReadFrom(buf)
		if err != nil {
			s.mu.Lock()
			closed := s.closed
			s.mu.Unlock()
			if closed {
				return nil
			}
			return err
		}
		req := make([]byte, n)
		copy(req, buf[:n])
		go func(req []byte, addr net.Addr) {
			resp, herr := s.handle(req)
			if herr != nil {
				resp = rpcErrReply(req, 2)
			}
			if resp == nil || len(resp) > 65507 {
				return
			}
			_ = pc.SetWriteDeadline(time.Now().Add(10 * time.Second))
			_, _ = pc.WriteTo(resp, addr)
		}(req, addr)
	}
}

// portmapProc 处理 PMAP v2。只读导出不需要注册表，SET/UNSET 一律回 false。
func (s *NFSv3Server) portmapProc(proc uint32, r *xdrReader) []byte {
	switch proc {
	case 0: // NULL
		return []byte{}
	case 3: // GETPORT: prog, vers, proto, port
		prog := r.u32()
		vers := r.u32()
		proto := r.u32()
		_ = r.u32() // 调用方给的占位端口，忽略
		if r.err != nil {
			return nil
		}
		var w xdrWriter
		w.u32(s.portFor(prog, vers, proto))
		return w.buf
	case 4: // DUMP：映射列表 + 结束标记
		var w xdrWriter
		if s.PortmapPort > 0 {
			for _, m := range []struct{ prog, proto uint32 }{
				{rpcProgNFS, ipprotoTCP},
				{rpcProgNFS, ipprotoUDP},
				{rpcProgMount, ipprotoTCP},
				{rpcProgMount, ipprotoUDP},
			} {
				w.u32(1)
				w.u32(m.prog)
				w.u32(rpcVersNFS)
				w.u32(m.proto)
				w.u32(uint32(s.PortmapPort))
			}
		}
		w.u32(0)
		return w.buf
	case 1, 2, 5, 6: // SET / UNSET / GETVERSADDR / GETSTAT
		var w xdrWriter
		w.boolean(false)
		return w.buf
	default:
		return []byte{}
	}
}

// portFor 返回 prog/vers/proto 组合对应的端口；0 表示不提供。
func (s *NFSv3Server) portFor(prog, vers, proto uint32) uint32 {
	if s.PortmapPort <= 0 || vers != rpcVersNFS {
		return 0
	}
	switch prog {
	case rpcProgNFS, rpcProgMount:
		if proto == ipprotoTCP || proto == ipprotoUDP {
			return uint32(s.PortmapPort)
		}
	}
	return 0
}

// traceEnabled 报告是否开启 NFS 排障日志（默认开启，OOB_PXE_NFS_TRACE=0 关闭）。
func traceEnabled() bool { return os.Getenv("OOB_PXE_NFS_TRACE") != "0" }

// traceVerbose 是 trace=2 级别的细粒度打点（逐次 READ 的 offset/count）。
func traceVerbose() bool { return os.Getenv("OOB_PXE_NFS_TRACE") == "2" }

// isClosedConnErr 判断读取错误是否只是对端正常关闭，用于避免日志噪声。
func isClosedConnErr(err error) bool {
	if err == nil {
		return false
	}
	if err == io.EOF {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return false
	}
	s := err.Error()
	return strings.Contains(s, "EOF") || strings.Contains(s, "closed network connection") ||
		strings.Contains(s, "connection reset by peer") || strings.Contains(s, "forcibly closed")
}

// traceRPC 把「每种 prog/vers/proc 的第一次调用」打到 stderr，用于现场排障：
// 客户端 mount 只回一个 errno（如 Not a directory），没有调用序列就无从判断是哪
// 一步失败。同一组合只打一次，避免 NFS READ 刷屏。设 OOB_PXE_NFS_TRACE=0 关闭。
func traceRPC(prog, vers, proc uint32) {
	if os.Getenv("OOB_PXE_NFS_TRACE") == "0" {
		return
	}
	if os.Getenv("OOB_PXE_NFS_TRACE") == "2" {
		// 逐请求全量日志（排障用）：不去重，每个 RPC 调用一行。
		fmt.Fprintf(os.Stderr, "nfs call: prog=%d vers=%d proc=%d\n", prog, vers, proc)
		return
	}
	traceMu.Lock()
	key := [3]uint32{prog, vers, proc}
	if traceSeen[key] {
		traceMu.Unlock()
		return
	}
	traceSeen[key] = true
	traceMu.Unlock()
	fmt.Fprintf(os.Stderr, "nfs trace: call prog=%d vers=%d proc=%d\n", prog, vers, proc)
}

// traceReply 在逐请求模式下记录应答状态与长度，用于定位内核解析失败的那一步。
func traceReply(prog, proc uint32, body []byte) {
	if os.Getenv("OOB_PXE_NFS_TRACE") != "2" {
		return
	}
	st := uint32(0)
	if len(body) >= 4 {
		st = binary.BigEndian.Uint32(body[:4])
	}
	fmt.Fprintf(os.Stderr, "nfs reply: prog=%d proc=%d status=%d len=%d\n", prog, proc, st, len(body))
}

// ---------------- MOUNT v3 ----------------

func (s *NFSv3Server) mountProc(proc uint32, r *xdrReader) []byte {
	switch proc {
	case 0: // NULL
		return []byte{}
	case 1: // MNT
		p := r.str()
		rel, ok := cleanRel(p)
		if !ok {
			var w xdrWriter
			w.u32(nfsErrAcces)
			return w.buf
		}
		info, err := os.Stat(s.abs(rel))
		if err != nil || !info.IsDir() {
			// 现场诊断用：内核 MOUNT 失败只透出 errno（No such file or directory），
			// 不打印原始 dirpath 就无法判断是路径拼错还是导出根缺失。
			fmt.Fprintf(os.Stderr, "nfs mount rejected: dirpath=%q rel=%q abs=%q err=%v\n",
				p, rel, s.abs(rel), err)
			var w xdrWriter
			w.u32(nfsErrNoEnt)
			return w.buf
		}
		h := s.handleFor(rel)
		var id [8]byte
		binary.BigEndian.PutUint64(id[:], h)
		var w xdrWriter
		w.u32(mountOK)
		w.opaque(id[:])
		// auth_flavors 在 RFC 1813 里是定长数组 auth_flavors[1]，
		// 只能给一个元素。早期实现发了 2 个（AUTH_NULL+AUTH_UNIX），
		// 内核解码越界直接判 -EIO，实机表现就是 "mount: I/O error"。
		// 这里只声明 AUTH_UNIX：内核默认 sec=sys 走 AUTH_UNIX，
		// 且本服务端对凭据 flavor 不做校验（skipFlavor 一律跳过）。
		w.u32(1)
		w.u32(1) // AUTH_UNIX
		return w.buf
	case 2: // DUMP
		var w xdrWriter
		w.boolean(false)
		return w.buf
	case 3: // UMNT
		return []byte{}
	case 4: // UMNTALL
		return []byte{}
	case 5: // EXPORT
		var w xdrWriter
		w.boolean(true) // 列表非空
		p := "/" + strings.TrimPrefix(filepath.ToSlash(s.Root), "/")
		w.str(p)
		w.boolean(false)
		return w.buf
	}
	return nil
}

// ---------------- 属性 ----------------

// writeAttr 输出 fattr3（84 字节）。
func writeAttr(w *xdrWriter, fi os.FileInfo, h uint64, rel string) {
	t := uint32(nfsTypeReg)
	switch {
	case fi.IsDir():
		t = nfsTypeDir
	case fi.Mode()&os.ModeSymlink != 0:
		t = nfsTypeLnk
	}
	w.u32(t)
	// mode 必须带 S_IF* 类型位：Linux 内核 nfs_fhget() 直接用 fattr->mode 当
	// inode->i_mode，S_ISDIR(inode->i_mode) 依赖这一位。只给 0777 权限位时
	// 目录会被当成普通文件，客户端 `[ -d /cdrom/casper ]` 判假，
	// casper 于是报 Unable to find a live file system on the network。
	perm := uint32(fi.Mode().Perm())
	switch {
	case fi.IsDir():
		perm |= 0o040000
	case fi.Mode()&os.ModeSymlink != 0:
		perm |= 0o120000
	case fi.Mode()&os.ModeDevice != 0:
		perm |= 0o060000
	case fi.Mode()&os.ModeNamedPipe != 0:
		perm |= 0o010000
	case fi.Mode()&os.ModeSocket != 0:
		perm |= 0o140000
	default:
		perm |= 0o100000
	}
	w.u32(perm)
	w.u32(1) // nlink
	w.u32(0) // uid
	w.u32(0) // gid
	sz := uint64(fi.Size())
	if fi.IsDir() {
		sz = 4096
	}
	w.u64(sz) // size
	w.u64(sz) // used
	w.u32(0)  // rdev major
	w.u32(0)  // rdev minor
	w.u64(0)  // fsid
	w.u64(h)  // fileid
	ts := fi.ModTime()
	w.u32(uint32(ts.Unix()))
	w.u32(0)
	w.u32(uint32(ts.Unix()))
	w.u32(0)
	w.u32(uint32(ts.Unix()))
	w.u32(0)
	_ = rel
}

// writePostOpAttr 输出 post_op_attr(true)：一个 boolean 后接 fattr3。
// RFC 1813 里只有 GETATTR 的 resok 用裸 fattr3，其余（LOOKUP/ACCESS/READ/
// READLINK/READDIR/FSSTAT/FSINFO/PATHCONF）都是 post_op_attr；少了这个 boolean
// 客户端会把 fattr3 的首字段当成 present，整体错位 4 字节，内核直接 EIO。
func writePostOpAttr(w *xdrWriter, fi os.FileInfo, h uint64, rel string) {
	w.boolean(true)
	writeAttr(w, fi, h, rel)
}

// fileFor 返回句柄对应的已打开文件与属性；没有则打开并缓存。
// 导出只读，缓存无需失效。
func (s *NFSv3Server) fileFor(h uint64, rel string) (*os.File, os.FileInfo, error) {
	s.mu.RLock()
	if f, ok := s.files[h]; ok {
		fi := s.fileAttrs[h]
		s.mu.RUnlock()
		return f, fi, nil
	}
	s.mu.RUnlock()
	f, err := os.Open(s.abs(rel))
	if err != nil {
		return nil, nil, err
	}
	fi, serr := f.Stat()
	if serr != nil {
		_ = f.Close()
		return nil, nil, serr
	}
	s.mu.Lock()
	if old, ok := s.files[h]; ok {
		oldFi := s.fileAttrs[h]
		s.mu.Unlock()
		_ = f.Close()
		return old, oldFi, nil
	}
	s.files[h] = f
	s.fileAttrs[h] = fi
	s.mu.Unlock()
	return f, fi, nil
}

// fattrUnavailable 用于 post_op_attr(false)。
func (s *NFSv3Server) statRel(rel string) (os.FileInfo, uint64, bool) {
	fi, err := os.Stat(s.abs(rel))
	if err != nil {
		return nil, 0, false
	}
	return fi, s.handleFor(rel), true
}

// ---------------- NFS v3 ----------------

func (s *NFSv3Server) nfsProc(proc uint32, r *xdrReader) []byte {
	switch proc {
	case 0: // NULL
		return []byte{}
	case 1: // GETATTR
		return s.procGetattr(r)
	case 3: // LOOKUP
		return s.procLookup(r)
	case 4: // ACCESS
		return s.procAccess(r)
	case 5: // READLINK
		return s.procReadlink(r)
	case 6: // READ
		return s.procRead(r)
	case 16: // READDIR
		return s.procReaddir(r, false)
	case 17: // READDIRPLUS
		return s.procReaddir(r, true)
	case 18: // FSSTAT
		return s.procFsstat(r)
	case 19: // FSINFO
		return s.procFsinfo(r)
	case 20: // PATHCONF
		return s.procPathconf(r)
	case 7, 8, 9, 10, 11, 12, 13, 14, 15, 21: // WRITE/CREATE/.../COMMIT
		var w xdrWriter
		w.u32(nfsErrROFS)
		return w.buf
	}
	return nil
}

func statusOnly(code uint32) []byte {
	var w xdrWriter
	w.u32(code)
	return w.buf
}

func (s *NFSv3Server) procGetattr(r *xdrReader) []byte {
	rel, ok := s.pathFor(r.opaque())
	if !ok {
		return statusOnly(nfsErrInval)
	}
	fi, err := os.Stat(s.abs(rel))
	if err != nil {
		return statusOnly(nfsErrNoEnt)
	}
	var w xdrWriter
	w.u32(nfsOK)
	writeAttr(&w, fi, s.handleFor(rel), rel)
	return w.buf
}

func (s *NFSv3Server) procLookup(r *xdrReader) []byte {
	dir, ok := s.pathFor(r.opaque())
	if !ok {
		return statusOnly(nfsErrInval)
	}
	name := r.str()
	if name == "" || strings.ContainsAny(name, "/\\") || name == ".." {
		return statusOnly(nfsErrAcces)
	}
	child := name
	if dir != "" {
		child = path.Join(dir, name)
	}
	if name == "." {
		child = dir
	}
	fi, err := os.Stat(s.abs(child))
	if err != nil {
		if os.Getenv("OOB_PXE_NFS_TRACE") == "2" {
			fmt.Fprintf(os.Stderr, "nfs lookup miss: dir=%q name=%q err=%v\n", dir, name, err)
		}
		return statusOnly(nfsErrNoEnt)
	}
	if os.Getenv("OOB_PXE_NFS_TRACE") == "2" {
		fmt.Fprintf(os.Stderr, "nfs lookup ok: dir=%q name=%q dir=%v\n", dir, name, fi.IsDir())
	}
	h := s.handleFor(child)
	var id [8]byte
	binary.BigEndian.PutUint64(id[:], h)
	var w xdrWriter
	w.u32(nfsOK)
	w.opaque(id[:]) // object
	writePostOpAttr(&w, fi, h, child)
	w.boolean(false) // dir_attributes 不返回
	return w.buf
}

func (s *NFSv3Server) procAccess(r *xdrReader) []byte {
	rel, ok := s.pathFor(r.opaque())
	if !ok {
		return statusOnly(nfsErrInval)
	}
	req := r.u32()
	fi, err := os.Stat(s.abs(rel))
	if err != nil {
		return statusOnly(nfsErrNoEnt)
	}
	const (
		accRead = 0x1
		accLook = 0x2
		accMod  = 0x4
		accExt  = 0x8
		accDel  = 0x10
		accExec = 0x20
	)
	// 只读导出：READ/LOOKUP/EXECUTE 允许，其余一律拒绝
	granted := req & (accRead | accLook | accExt | accExec)
	var w xdrWriter
	w.u32(nfsOK)
	writePostOpAttr(&w, fi, s.handleFor(rel), rel)
	w.u32(granted)
	_ = accMod
	_ = accDel
	return w.buf
}

func (s *NFSv3Server) procReadlink(r *xdrReader) []byte {
	rel, ok := s.pathFor(r.opaque())
	if !ok {
		return statusOnly(nfsErrInval)
	}
	fi, err := os.Stat(s.abs(rel))
	if err != nil {
		return statusOnly(nfsErrNoEnt)
	}
	var w xdrWriter
	w.u32(nfsOK)
	writePostOpAttr(&w, fi, s.handleFor(rel), rel)
	w.str("")
	return w.buf
}

func (s *NFSv3Server) procRead(r *xdrReader) []byte {
	rel, ok := s.pathFor(r.opaque())
	if !ok {
		return statusOnly(nfsErrInval)
	}
	offset := r.u64()
	count := r.u32()
	if count > nfsMaxReadBytes {
		count = nfsMaxReadBytes
	}
	// 文件句柄缓存：casper 从 squashfs 读元数据是大量 4KB 随机读，每次
	// os.Stat+os.Open+Close 会让活系统启动慢到内核报 hung_task。
	h := s.handleFor(rel)
	f, fi, err := s.fileFor(h, rel)
	if err != nil || fi == nil {
		return statusOnly(nfsErrAcces)
	}
	if fi == nil || fi.IsDir() {
		return statusOnly(nfsErrInval)
	}
	bufp := s.rdPool.Get().(*[]byte)
	buf := (*bufp)[:count]
	if traceVerbose() {
		fmt.Fprintf(os.Stderr, "nfs read begin rel=%q off=%d cnt=%d\n", rel, offset, count)
	}
	n, rerr := f.ReadAt(buf, int64(offset))
	if traceVerbose() {
		fmt.Fprintf(os.Stderr, "nfs read done rel=%q off=%d n=%d err=%v\n", rel, offset, n, rerr)
	}
	if rerr != nil && rerr != io.EOF {
		s.rdPool.Put(bufp)
		return statusOnly(nfsErrSrvFault)
	}
	eof := rerr == io.EOF || offset+uint64(n) >= uint64(fi.Size())
	var w xdrWriter
	w.u32(nfsOK)
	writePostOpAttr(&w, fi, h, rel)
	// READ3resok 顺序是 file_attributes、count、eof、data(<>)。把 eof 写在
	// data 之后会让内核把数据的长度字段当成 eof、把数据当长度校验，
	// 直接 -EIO（实机表现为 cat: read error: Input/output error）。
	w.u32(uint32(n)) // count
	w.boolean(eof)   // eof
	w.opaque(buf[:n])
	s.rdPool.Put(bufp)
	return w.buf
}

// attrFor 返回句柄的属性缓存（首次由 fileFor 填充）。
func (s *NFSv3Server) attrFor(h uint64) os.FileInfo {
	s.mu.Lock()
	fi := s.fileAttrs[h]
	s.mu.Unlock()
	if fi != nil {
		return fi
	}
	s.mu.Lock()
	rel, ok := s.ids[h]
	s.mu.Unlock()
	if ok {
		if st, err := os.Stat(s.abs(rel)); err == nil {
			s.mu.Lock()
			s.fileAttrs[h] = st
			s.mu.Unlock()
			return st
		}
	}
	return nil
}

func (s *NFSv3Server) procReaddir(r *xdrReader, plus bool) []byte {
	rel, ok := s.pathFor(r.opaque())
	if !ok {
		return statusOnly(nfsErrInval)
	}
	cookie := r.u64()
	_ = r.u32() // cookieverf 高 4 字节
	_ = r.u32() // cookieverf 低 4 字节
	count := r.u32()
	if count > nfsMaxReadBytes {
		count = nfsMaxReadBytes
	}
	fi, err := os.Stat(s.abs(rel))
	if err != nil {
		return statusOnly(nfsErrNoEnt)
	}
	if !fi.IsDir() {
		return statusOnly(nfsErrNotDir)
	}
	entries, err := os.ReadDir(s.abs(rel))
	if err != nil {
		return statusOnly(nfsErrAcces)
	}

	type ent struct {
		name   string
		rel    string
		fileid uint64
	}
	list := make([]ent, 0, len(entries)+2)
	list = append(list, ent{".", rel, s.handleFor(rel)})
	if rel != "" {
		list = append(list, ent{"..", path.Dir(rel), s.handleFor(path.Dir(rel))})
	} else {
		list = append(list, ent{"..", "", NFSRootHandle})
	}
	for _, e := range entries {
		child := e.Name()
		if rel != "" {
			child = path.Join(rel, e.Name())
		}
		list = append(list, ent{e.Name(), child, s.handleFor(child)})
	}

	var w xdrWriter
	w.u32(nfsOK)
	writePostOpAttr(&w, fi, s.handleFor(rel), rel)
	w.u32(0) // cookieverf：恒为 0
	w.u32(0)

	startLen := len(w.buf)
	written := 0
	idx := int(cookie)
	if idx < 0 || idx > len(list) {
		idx = 0
	}
	// dirlist3 是递归 union：bool 在 entry 之前，true 表示"没有更多"，false
	// 表示"后面还有一个 entry，接着又是一个 dirlist3"。早期实现把 bool 写在
	// entry 之后且语义反了（最后一条写 false），内核从第一个 bool 读到 true
	// 就认定列表结束，只返回 1 条甚至 0 条，随后 EIO。casper 因此拿不到
	// casper/*.squashfs，报 Unable to find a live file system on the network。
	// 目录页的字节格式（对照 Linux nfsd 的 svcxdr_encode_entry3_common /
	// nfs3svc_encode_readdirres，以及内核 fs/nfs/nfs3xdr.c 的
	// nfs3_decode_dirent）：
	//   每条 entry 之前先写 item_present=1，然后 fileid/name/cookie/attr/fh；
	//   dirlist 结束时写 item_absent=0，最后再写 eof bool（true 表示目录读完）。
	// 内核读到头部 u32==0 才认作"本页没有更多"，读到 1 才去解析 entry。
	// 之前把 bool 写在 entry 之前且取值为 false(0)，内核直接判定无条目，
	// getdents 每次重来，cookie 永远停在 0，casper 于是拿不到 casper/*.squashfs。
	for i := idx; i < len(list); i++ {
		mark := len(w.buf)
		w.u32(1) // item_present
		e := list[i]
		w.u64(e.fileid)
		w.str(e.name)
		w.u64(uint64(i + 1)) // 下一项的 cookie
		if plus {
			info, serr := os.Stat(s.abs(e.rel))
			if serr != nil {
				w.boolean(false)
				w.boolean(false)
			} else {
				w.boolean(true)
				writeAttr(&w, info, e.fileid, e.rel)
				w.boolean(true)
				var id [8]byte
				binary.BigEndian.PutUint64(id[:], e.fileid)
				w.opaque(id[:])
			}
		}
		// 应答体不得超过客户端给的 count，否则内核会把这次 readdir 判成非法。
		// 第一条无论如何保留。
		if written > 0 && len(w.buf)-startLen > int(count) {
			w.buf = w.buf[:mark]
			break
		}
		written++
	}
	w.u32(0)                            // item_absent：本页没有更多 entry
	w.boolean(idx+written >= len(list)) // true=目录已读完；false=还有后续页
	if os.Getenv("OOB_PXE_NFS_TRACE") == "2" {
		fmt.Fprintf(os.Stderr, "nfs readdir plus=%v rel=%q cookie=%d count=%d entries=%d of=%d eof=%v\n",
			plus, rel, cookie, count, written, len(list), idx+written >= len(list))
	}
	return w.buf
}

func (s *NFSv3Server) procFsstat(r *xdrReader) []byte {
	rel, ok := s.pathFor(r.opaque())
	if !ok {
		return statusOnly(nfsErrInval)
	}
	fi, err := os.Stat(s.abs(rel))
	if err != nil {
		return statusOnly(nfsErrNoEnt)
	}
	var w xdrWriter
	w.u32(nfsOK)
	writePostOpAttr(&w, fi, s.handleFor(rel), rel)
	w.u64(1 << 40) // tbytes
	w.u64(1 << 39) // fbytes
	w.u64(0)       // abytes
	w.u64(1 << 44) // tfiles
	w.u64(1 << 43) // ffiles
	w.u64(0)
	return w.buf
}

func (s *NFSv3Server) procFsinfo(r *xdrReader) []byte {
	rel, ok := s.pathFor(r.opaque())
	if !ok {
		return statusOnly(nfsErrInval)
	}
	fi, err := os.Stat(s.abs(rel))
	if err != nil {
		return statusOnly(nfsErrNoEnt)
	}
	const maxRead = nfsMaxReadBytes
	const maxWrite = 4096
	var w xdrWriter
	w.u32(nfsOK)
	writePostOpAttr(&w, fi, s.handleFor(rel), rel)
	// FSINFO3resok 的字段顺序必须严格按 RFC 1813 来：obj_attributes(post_op_attr)，
	// rtmax/rtpref/rtmult，wtmax/wtpref/wtmult，dtpref，maxfilesize(uint64)，
	// time_delta(2×uint32)，properties。
	// 早期实现在这里多塞了 3 个字段（把 fsmax 误插进 dtpref 位置），导致后面
	// maxfilesize 与 properties 整体错位，内核按错位值解析后 mount 直接失败
	// （实机表现为 "mount: Not a directory"）。
	w.u32(maxRead)  // rtmax
	w.u32(maxRead)  // rtpref
	w.u32(4096)     // rtmult
	w.u32(maxWrite) // wtmax
	w.u32(maxWrite) // wtpref
	w.u32(4096)     // wtmult
	w.u32(4096)     // dtpref
	w.u64(1 << 48)  // maxfilesize
	w.u32(1)        // time_delta.seconds
	w.u32(0)        // time_delta.nseconds
	w.u32(0)        // properties
	return w.buf
}

func (s *NFSv3Server) procPathconf(r *xdrReader) []byte {
	rel, ok := s.pathFor(r.opaque())
	if !ok {
		return statusOnly(nfsErrInval)
	}
	fi, err := os.Stat(s.abs(rel))
	if err != nil {
		return statusOnly(nfsErrNoEnt)
	}
	var w xdrWriter
	w.u32(nfsOK)
	writePostOpAttr(&w, fi, s.handleFor(rel), rel)
	w.u32(1024)      // linkmax
	w.u32(255)       // name_max
	w.boolean(true)  // no_trunc
	w.boolean(true)  // chown_restricted
	w.boolean(false) // case_insensitive
	w.boolean(true)  // case_preserving
	_ = nfsErrNameToo
	return w.buf
}
