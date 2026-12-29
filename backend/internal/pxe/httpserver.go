package pxe

// httpserver.go —— PXE 数据面独立 HTTP 资源服务（DEC-M4-02）。
//
// 独立 http.Server + 独立 http.ServeMux（不是 Gin / 主 Router），不经
// hostGuard / csrfGuard / methodGuard / structuredLog；仅 GET/HEAD；
// 只注册清单内只读路径前缀，清单外 / 目录穿越 / 编码穿越 / 未注册根 → 404；
// 其它方法 → 405；显式 MIME + Content-Length + no-store + nosniff。

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// 只读路径前缀（架构 §6.1 / 21_m4_api_contract.md §6.1）。
// 刻意不注册 "/"（未注册路径由 ServeMux 自行 404），不注册 /assets / /health
// / /pxe/* 或任何管理/凭据/可写路径。
var resourcePrefixes = []string{
	"/boot/", "/script/", "/menu/", "/answer/", "/kernel/", "/initrd/",
}

// aliasPrefixes 是运行期产物所在的额外只读前缀（不并入 resourcePrefixes：
// 该变量被 httpserver_test.go 断言恰好 6 项且逐项相等）。
// /iso/ 对应 ImportISO 提取的 iso/<sha12>/vmlinuz|initrd，以及 ImportISO 原子落盘的
// 整盘安装源 iso/<sha12>/<basename>.iso（kind="iso-image"，供 kickstart 安装源 URL 取回）；
// /generated/ 对应 RenderTemplate / GenerateScript 落盘的 generated/answer|menu|script。
// 二者虽已登记 manifest，但首段不命中已注册前缀时 HTTP 恒 404。
var aliasPrefixes = []string{"/generated/", "/iso/"}

// mimeFor 显式设置 MIME，禁 sniff。
func mimeFor(name string) string {
	switch {
	case strings.HasSuffix(name, ".kpxe"),
		strings.HasSuffix(name, ".efi"),
		strings.HasSuffix(name, "wimboot"),
		strings.Contains(name, "vmlinuz"),
		strings.Contains(name, "initrd"):
		return "application/octet-stream"
	case strings.HasSuffix(name, ".iso"):
		// 整盘安装源：显式声明二进制 MIME，禁止浏览器/客户端嗅探。
		return "application/octet-stream"
	case strings.HasSuffix(name, ".ipxe"),
		strings.HasSuffix(name, ".cfg"),
		strings.HasSuffix(name, ".ks"),
		strings.HasSuffix(name, ".seed"),
		strings.HasSuffix(name, ".autoinstall"),
		strings.HasSuffix(name, ".sh"),
		strings.HasSuffix(name, ".xml"):
		return "text/plain; charset=utf-8"
	default:
		return "application/octet-stream"
	}
}

func (s *Service) newResourceMux() *http.ServeMux {
	mux := http.NewServeMux()
	// 装机完成回执：应答里的 %post 打这个固定路径（见 installdone.go）。
	// 必须在只读前缀之前注册，且只认 mac 查询参数。
	mux.HandleFunc(installDonePath, s.installDoneHandler)
	// WinPE 阶段上报与日志回传（见 winpe_stage.go）：同样必须早于只读前缀注册。
	mux.HandleFunc(winpeStagePath, s.winpeStageHandler)
	mux.HandleFunc(winpeLogPath, s.winpeLogHandler)
	// 遍历「约定只读前缀 + 运行期产物别名前缀」的并集，命中任一即进入
	// 同一 assetHandler（仍按 manifest 精确名 + SHA256 分发前校验）。
	for _, prefixes := range [][]string{resourcePrefixes, aliasPrefixes} {
		for _, prefix := range prefixes {
			p := prefix
			mux.HandleFunc(p, s.assetHandler)
		}
	}
	return mux
}

// observeHTTPAsset 按资源名与来源地址推进对应任务阶段（F-05）。
// chain/菜单 → 脚本已下发；kernel/initrd/iso 内核件 → 内核+initrd 已分发；
// answer/generated 应答 → 应答文件已分发。MAC 从 boot/<mac12>.ipxe 名内嵌提取，
// 提取不到时按来源 IP 兜底；找不到匹配任务静默跳过。
func (s *Service) observeHTTPAsset(name, remoteAddr string) {
	var stage Stage
	switch {
	case strings.HasPrefix(name, "boot/") || strings.HasPrefix(name, "menu/"):
		stage = StageScript
	case strings.HasPrefix(name, "kernel/") || strings.HasPrefix(name, "initrd/") ||
		strings.Contains(name, "vmlinuz") || strings.Contains(name, "initrd"):
		stage = StageKernel
	case strings.HasPrefix(name, "answer/") || strings.HasPrefix(name, "generated/"):
		stage = StageAnswer
	default:
		return
	}
	if mac, ok := chainTargetMAC(name); ok {
		s.ObserveByMAC(mac, string(stage))
	}
	if host, _, err := net.SplitHostPort(remoteAddr); err == nil && host != "" {
		s.ObserveByIP(host, string(stage))
	}
}

// resolveISOTreeArtifact 服务 iso/<sha12>/ 下未登记到 manifest 的安装树文件。
// 用途：Debian 的 dists/、pool/ 与 SUSE 的 repodata/、x86_64/ 都由 ISO 原样解包，
// 安装器会按 HTTP 相对路径逐个抓取；若只登记内核 / initrd，choose-mirror 与
// librepo 会因 404 判定「镜像不可用」。安全口径与 manifest 项一致：名字必须
// 已归一且不含 .. / 反斜杠 / 百分号，sha12 目录必须恰为 12 位十六进制，
// 落盘对象必须是常规文件（拒绝符号链接），路径必须落在 AssetDir/iso 内。
func (s *Service) resolveISOTreeArtifact(name string) (io.ReadCloser, string, int64, error) {
	clean, ok := safeManifestName(name)
	if !ok {
		return nil, "", 0, errArtifactName
	}
	parts := strings.Split(clean, "/")
	if len(parts) < 3 || parts[0] != "iso" || len(parts[1]) != 12 || parts[2] == "" {
		return nil, "", 0, errArtifactName
	}
	for _, c := range parts[1] {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return nil, "", 0, errArtifactName
		}
	}

	s.mu.RLock()
	assetDir := s.cfg.AssetDir
	s.mu.RUnlock()
	if strings.TrimSpace(assetDir) == "" {
		return nil, "", 0, errArtifactMissing
	}
	root, err := filepath.Abs(filepath.Join(assetDir, "iso", parts[1]))
	if err != nil {
		return nil, "", 0, errArtifactMissing
	}
	fullPath, err := filepath.Abs(filepath.Join(assetDir, filepath.FromSlash(clean)))
	if err != nil || !strings.HasPrefix(fullPath, root+string(os.PathSeparator)) {
		return nil, "", 0, errArtifactName
	}
	info, err := os.Lstat(fullPath)
	if err != nil {
		return nil, "", 0, errArtifactMissing
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, "", 0, errArtifactSymlink
	}
	f, err := os.Open(fullPath)
	if err != nil {
		return nil, "", 0, errArtifactMissing
	}
	return f, mimeFor(clean), info.Size(), nil
}

// assetHandler 处理清单内精确路径：path.Clean + 清单查表 + 分发前完整性校验，
// 绝不 os.Open(用户提供的路径)；任何拒绝都是协议层 404/405，无 Web Toast。
func (s *Service) assetHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// AutoYaST（openSUSE Leap 15.6 安装器）取 profile 的 HTTP 客户端不声明 Connection，
	// 却按「读到 EOF 才算下载完成」处理响应：服务端默认 keep-alive 时它会一直
	// 等到 30s 超时，随后报 "A profile for this machine could not be found or
	// retrieved"。显式要过 keep-alive 的客户端（iPXE/yum）保持长连接，其余按
	// HTTP/1.1 语义回 close，读完 Content-Length 即断开，避免安装器空等。
	if !strings.Contains(strings.ToLower(r.Header.Get("Connection")), "keep-alive") {
		w.Header().Set("Connection", "close")
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// 只校验解码后的 r.URL.Path，绝不拿 EscapedPath() 里的 "%" 一刀切：
	// Anaconda/librepo 会把 RPM 文件名里的 '+' 编码成 %2B，Go 已把 Path 还原
	// 成 '+'，此时按清单精确名分发才是正确语义。残留 '%' 只可能是 %25
	// 双重编码；'\' 是 Windows 路径穿越；控制字符覆盖 %00 NUL 截断等注入。
	if strings.ContainsAny(r.URL.Path, "%\\") || hasControlChar(r.URL.Path) {
		s.diag.Inc(DiagHTTPReject)
		http.NotFound(w, r)
		return
	}
	// 目录穿越（含编码后的 .. / %2f 混合形式解码后归一）一律拒绝。
	if cleaned := cleanURLPath(r.URL.Path); cleaned != r.URL.Path || cleaned == "/" {
		s.diag.Inc(DiagHTTPReject)
		http.NotFound(w, r)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/")
	rc, mime, size, err := s.resolveArtifact(name)
	if err != nil {
		// 安装树（dists/、pool/、repodata/ 等）体积大且随 ISO 版本整体落盘，
		// 不逐文件登记 manifest；仅在「清单内没有该名字」时回退到 iso/<sha12>/ 子树。
		// 已登记项（内核 / initrd / 应答 / 菜单）仍走上面的 SHA256 校验，
		// 校验失败绝不回退，避免绕过篡改检测。
		if errors.Is(err, errArtifactMissing) && strings.HasPrefix(name, "iso/") {
			rc, mime, size, err = s.resolveISOTreeArtifact(name)
		}
	}
	if err != nil {
		s.diag.Inc(DiagHTTPReject)
		http.NotFound(w, r) // 清单外 / 校验失败 / 符号链接 → 404（T-75/T-86）
		return
	}
	defer rc.Close()
	// P3：iPXE 菜单/停机脚本 URL 带 ?fw=${platform}；这里只记录实际平台（bios/uefi）
	// 与显式声明不一致导致的 T-135 停机，不参与下一次几何决策。
	if r.Method == http.MethodGet {
		if fw := r.URL.Query().Get("fw"); fw != "" {
			s.recordFirmwareSeen(name, r.RemoteAddr, fw, strings.Contains(name, "fw-mismatch"))
		}
	}
	// F-05：HTTP 取 chain / 菜单 / 内核 initrd / 应答时按 MAC（本机专用 chain 名内嵌）
	// 或来源 IP 反查任务推进阶段。找不到任务静默跳过；幂等、只前进不后退。
	s.observeHTTPAsset(name, r.RemoteAddr)

	// 一次性装机：本机专用 chain 分发成功即视为「本轮安装已开始」，
	// 把该 MAC 登记项标为已消费；重启后 DHCP 会下发 boot/local.ipxe（sanboot 硬盘），
	// 从根上消除「装完又被 PXE 拉去重装」的循环（见 boottarget.go）。
	s.ConsumeBootTargetChain(name)

	w.Header().Set("Content-Type", mime)
	w.Header().Set("Accept-Ranges", "bytes")
	// CentOS 7 Anaconda/yum 会按 primary.xml 的 <rpm:header-range> 发单区间
	// Range 请求，只取 RPM 头部若干 KB 以廉价读取包元数据。若这里忽略 Range
	// 直接回 200 全量包体，客户端拿到超出期望的响应会立刻中止连接
	// （现场：只发出 128KB 便收到 RST），yum 随后把它当作下载失败，
	// 无限重试同一包，最终报 "Error populating transaction"。
	br, hasRange, satisfiable := parseByteRange(r.Header.Get("Range"), size)
	if hasRange && !satisfiable {
		w.Header().Set("Content-Range", "bytes */"+strconv.FormatInt(size, 10))
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	}
	if hasRange {
		w.Header().Set("Content-Range", "bytes "+strconv.FormatInt(br.start, 10)+"-"+
			strconv.FormatInt(br.start+br.length-1, 10)+"/"+strconv.FormatInt(size, 10))
		w.Header().Set("Content-Length", strconv.FormatInt(br.length, 10))
		w.WriteHeader(http.StatusPartialContent)
	} else {
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	}
	if r.Method == http.MethodHead {
		return
	}
	s.mu.RLock()
	max := s.cfg.ISOMaxBytes
	s.mu.RUnlock()
	if max <= 0 {
		max = defaultISOMaxBytes
	}
	// 分发上限必须收敛到本次响应的真实长度：Content-Length 已声明，
	// 绝不能让响应体写出超过声明的字节。
	body := io.Reader(rc)
	limit := size
	if hasRange {
		limit = br.length
		// 用 SectionReader 精确取区间，绝不把整文件交给客户端。
		if ra, ok := rc.(io.ReaderAt); ok {
			body = io.NewSectionReader(ra, br.start, br.length)
		} else {
			if _, err := io.CopyN(io.Discard, rc, br.start); err != nil {
				slog.Warn("pxe asset range skip failed", "name", name, "remote", r.RemoteAddr, "err", err)
				return
			}
			body = io.LimitReader(rc, br.length)
		}
	}
	if max < limit {
		limit = max
	}
	slog.Info("pxe asset served", "name", name, "remote", r.RemoteAddr, "size", size,
		"ua", r.Header.Get("User-Agent"), "range", r.Header.Get("Range"), "conn", r.Header.Get("Connection"), "te", r.Header.Get("Transfer-Encoding"))
	// 关键：绝不把 *os.File + io.LimitReader 直接交给 io.Copy(w, ...)。
	// net/http 的 (*response).ReadFrom 会把它们转交给底层 *net.TCPConn.ReadFrom；
	// 在 Windows 上后者走 TransmitFile（internal/poll.SendFile），把 LimitReader.N
	// 当作发送字节数循环发送。N=ISOMaxBytes（默认 32GiB）远大于文件真实大小时，
	// 会对 10MB 级文件反复发送/越过 EOF，现场表现为：HTTP 200 + 正确 Content-Length
	// 但 body 随机截断、SHA 每次不同、原始 socket 收到约 2 倍字节、连接被 RST。
	// 用只暴露 io.Writer 的包装隐藏 ResponseWriter 的 ReaderFrom，强制走通用
	// 缓冲拷贝（io.CopyBuffer），彻底绕开 sendfile 快路径。
	n, copyErr := copyPaced(bufferedBodyWriter{w}, io.LimitReader(body, limit))
	if copyErr != nil || n != limit {
		slog.Warn("pxe asset copy short", "name", name, "remote", r.RemoteAddr, "want", limit, "wrote", n, "err", copyErr)
		return
	}
	slog.Info("pxe asset copy done", "name", name, "remote", r.RemoteAddr, "wrote", n)
}

// assetPaceBytesPerSec 是数据面大文件的发送节奏上限（40 MiB/s ≈ 320 Mbps）。
//
// 现场：VMware e1000 + iPXE 在 10MB 级内核/initrd 上偶发 write tcp timeout，
// 固定停在约 8–9 MB（3728E8/8.9MB 同款）。不是文件读错，而是 Windows 侧一次
// 把数 MB 灌进虚拟网卡，guest 接收环短时来不及 ACK，TCP 等 19s 后整体超时；
// 同一台机换一次可能 6 秒全量成功，属突发拥塞而非数据损坏。
// 这里按字节进度节流，把突发摊到约 300 Mbps 持续速；237MB initrd 仍约 6 秒，
// 与正常成功路径同速，不牺牲可用性。
const assetPaceBytesPerSec = 40 << 20

func copyPaced(dst io.Writer, src io.Reader) (int64, error) {
	buf := make([]byte, 64<<10)
	start := time.Now()
	var written int64
	for {
		n, rerr := src.Read(buf)
		if n > 0 {
			wn, werr := dst.Write(buf[:n])
			written += int64(wn)
			if werr != nil {
				return written, werr
			}
			if wn != n {
				return written, io.ErrShortWrite
			}
			// 只按已写字节等预算；落后于预算（客户端慢/磁盘慢）时不再额外等待。
			if want := time.Duration(float64(written) / float64(assetPaceBytesPerSec) * float64(time.Second)); want > time.Since(start) {
				if d := want - time.Since(start); d > 200*time.Microsecond {
					time.Sleep(d)
				}
			}
		}
		if rerr == io.EOF {
			return written, nil
		}
		if rerr != nil {
			return written, rerr
		}
	}
}

// byteRange 是单区间 Range 的解析结果（start 为文件内偏移，length 为字节数）。
type byteRange struct {
	start  int64
	length int64
}

// parseByteRange 解析 RFC 7233 单区间 Range：
// "bytes=a-b"（闭区间）、"bytes=a-"（到文件尾）、"bytes=-n"（末 n 字节）。
// 返回 (区间, 是否带了 Range 头, 是否可满足)。
// 语法不认识 / 多区间 / 单位非 bytes 时按"未带 Range"处理（回退 200 全量），
// 这是允许的宽松策略；语法正确但起点越界 → 不可满足（调用方回 416）。
func parseByteRange(h string, size int64) (byteRange, bool, bool) {
	h = strings.TrimSpace(h)
	if h == "" || !strings.HasPrefix(h, "bytes=") {
		return byteRange{}, false, false
	}
	spec := strings.TrimSpace(strings.TrimPrefix(h, "bytes="))
	if spec == "" || strings.Contains(spec, ",") {
		return byteRange{}, false, false
	}
	i := strings.Index(spec, "-")
	if i < 0 {
		return byteRange{}, false, false
	}
	startS := strings.TrimSpace(spec[:i])
	endS := strings.TrimSpace(spec[i+1:])
	if startS == "" {
		n, err := strconv.ParseInt(endS, 10, 64)
		if err != nil || n <= 0 {
			return byteRange{}, true, false
		}
		if n > size {
			n = size
		}
		return byteRange{start: size - n, length: n}, true, true
	}
	start, err := strconv.ParseInt(startS, 10, 64)
	if err != nil || start < 0 || start >= size {
		return byteRange{}, true, false
	}
	end := size - 1
	if endS != "" {
		v, err := strconv.ParseInt(endS, 10, 64)
		if err != nil || v < start {
			return byteRange{}, true, false
		}
		if v < end {
			end = v
		}
	}
	return byteRange{start: start, length: end - start + 1}, true, true
}

// bufferedBodyWriter 只暴露 io.Writer，隐藏 http.ResponseWriter 的 ReaderFrom// 方法，避免 net/http 在 Windows 上把 *os.File 交给 TransmitFile（见 assetHandler）。
// 仅用于数据面大文件分发；不改变响应头/状态码/Content-Length 语义。
type bufferedBodyWriter struct{ io.Writer }

// hasControlChar 判断解码后的 URL 路径是否含 ASCII 控制字符（<0x20 或 0x7f），
// 用于拒绝 %00 等 NUL 截断 / 控制字符注入；不改动 UTF-8 多字节路径的语义。
func hasControlChar(p string) bool {
	for i := 0; i < len(p); i++ {
		if p[i] < 0x20 || p[i] == 0x7f {
			return true
		}
	}
	return false
}

// cleanURLPath 用 path.Clean 语义归一化（删除尾斜杠、折叠 . / ..）。
func cleanURLPath(p string) string {
	if p == "" {
		return "/"
	}
	parts := strings.Split(p, "/")
	stack := make([]string, 0, len(parts))
	for _, seg := range parts {
		switch seg {
		case "", ".":
			continue
		case "..":
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		default:
			stack = append(stack, seg)
		}
	}
	if !strings.HasPrefix(p, "/") {
		// URL.Path 恒以 / 开头；非此形态直接判异常。
		return "/"
	}
	return "/" + strings.Join(stack, "/")
}

// newResourceServer 构造 PXE 数据面独立 http.Server。
//
// 刻意不设 WriteTimeout（保持 0）：数据面是独立只读大文件服务，清单内资源从
// 几十字节的 boot 脚本到数 GB 的整盘 ISO 都有。Go 的 WriteTimeout 是绝对写
// 截止时间，到点会强制 RST 连接；iPXE 的极简 TCP 栈无窗口缩放，在 100Mbps
// 低速链路上下载 10MB vmlinuz / 68MB initrd / GB 级 ISO 很容易越过固定的
// 30s，表现为「小文件成功、大文件 Connection reset」。
// 传输的有界性改由资源大小上限（cfg.ISOMaxBytes）+ ctx.Done() → srv.Close()
// 的强制关闭保证，不再叠加一个会误杀合法慢速传输的全局写超时。
// 请求读侧超时（Slowloris 防护）与头部大小上限照旧保留，不受影响。
func (s *Service) newResourceServer() *http.Server {
	return &http.Server{
		Handler:           s.newResourceMux(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
}

// serveHTTP 独立 http.Server；ctx.Done 触发有界关闭。
func (s *Service) serveHTTP(ctx context.Context, ln net.Listener) error {
	srv := s.newResourceServer()
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = srv.Close()
		case <-done:
		}
	}()
	err := srv.Serve(ln)
	close(done)
	if errors.Is(err, http.ErrServerClosed) || err == nil {
		return nil
	}
	return err
}
