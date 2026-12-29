package pxe

// httpserver_test.go —— 协议级自测第 ③ 类：PXE 数据面独立 HTTP mux 的
// 只读路径白名单、GET/HEAD、404/405、MIME/no-store/nosniff、Content-Length、
// 分发前 SHA256 摘要校验、路径穿越 / URL 编码穿越拒绝。
// 主要用 httptest.NewRecorder 驱动 handler / mux；大文件分发另用 httptest.NewServer
// 真实 TCP 回归，防止 Windows sendfile 快路径损坏（见 TestHTTP_LargeArtifactRealTCPIntegrity）。

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func serveMux(s *Service, method, target string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, nil)
	w := httptest.NewRecorder()
	s.newResourceMux().ServeHTTP(w, r)
	return w
}

// serveHandler 直接驱动 assetHandler（绕过 ServeMux 自身的 path.Clean 301 重定向），
// 用于验证 handler 内部的穿越/编码/归一化拒绝逻辑。
func serveHandler(s *Service, method, target string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, nil)
	w := httptest.NewRecorder()
	s.assetHandler(w, r)
	return w
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestHTTP_ISOtreeUnregisteredFile(t *testing.T) {
	s, dir := newArtifactService(t)
	sha12 := strings.Repeat("a", 12)
	treeFile := filepath.Join(dir, "iso", sha12, "dists", "bookworm", "Release")
	if err := os.MkdirAll(filepath.Dir(treeFile), 0o700); err != nil {
		t.Fatal(err)
	}
	body := []byte("Origin: Debian\nSuite: stable\n")
	if err := os.WriteFile(treeFile, body, 0o600); err != nil {
		t.Fatal(err)
	}

	urlPath := "/iso/" + sha12 + "/dists/bookworm/Release"
	w := serveMux(s, http.MethodGet, urlPath)
	if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), body) {
		t.Fatalf("安装树未登记文件应可读: code=%d body=%q", w.Code, w.Body.String())
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("安装树文件也应 no-store: %q", w.Header().Get("Cache-Control"))
	}

	// 非 12 位十六进制的目录不得落入子树服务。
	w = serveMux(s, http.MethodGet, "/iso/zzzzzzzzzzzz/dists/bookworm/Release")
	if w.Code != http.StatusNotFound {
		t.Fatalf("非法 sha12 目录应 404，得到 %d", w.Code)
	}
	// 清单内同名项若存在但校验失败，仍必须 404，绝不回退到树文件。
	if w = serveHandler(s, http.MethodGet, "/iso/"+sha12+"/../secret"); w.Code != http.StatusNotFound {
		t.Fatalf("穿越路径应 404，得到 %d", w.Code)
	}
}

func TestHTTP_MimeFor(t *testing.T) {
	cases := map[string]string{
		"boot/undionly.kpxe":   "application/octet-stream",
		"boot/ipxe.efi":        "application/octet-stream",
		"boot/wimboot":         "application/octet-stream",
		"kernel/vmlinuz":       "application/octet-stream",
		"initrd/initrd.img":    "application/octet-stream",
		"script/a.ipxe":        "text/plain; charset=utf-8",
		"menu/a.ipxe.cfg":      "text/plain; charset=utf-8",
		"answer/a.ks":          "text/plain; charset=utf-8",
		"answer/a.seed":        "text/plain; charset=utf-8",
		"answer/a.autoinstall": "text/plain; charset=utf-8",
		"answer/a.xml":         "text/plain; charset=utf-8",
		"unknown.xyz":          "application/octet-stream",
	}
	for name, want := range cases {
		if got := mimeFor(name); got != want {
			t.Errorf("mimeFor(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestHTTP_GetAndHeadWhitelistedResource(t *testing.T) {
	s, _ := newArtifactService(t)
	body := "#!ipxe\necho offline test\n"

	w := serveMux(s, http.MethodGet, "/script/a.ipxe")
	if w.Code != http.StatusOK {
		t.Fatalf("清单内 GET 应 200，得到 %d body=%q", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Fatalf("Content-Type 不符: %q", got)
	}
	if got := w.Header().Get("Content-Length"); got != itoa(len(body)) {
		t.Fatalf("Content-Length 显式设置不符: %q", got)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control 应为 no-store: %q", got)
	}
	if got := w.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options 应为 nosniff: %q", got)
	}
	if w.Body.String() != body {
		t.Fatalf("GET 正文不符: %q", w.Body.String())
	}

	// HEAD：同样响应头，但无正文。
	h := serveMux(s, http.MethodHead, "/script/a.ipxe")
	if h.Code != http.StatusOK || h.Body.Len() != 0 {
		t.Fatalf("HEAD 应 200 且无正文: code=%d body=%q", h.Code, h.Body.String())
	}
	if h.Header().Get("Content-Length") != itoa(len(body)) ||
		h.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Fatal("HEAD 应带与 GET 一致的 Content-* 头")
	}

	// GPL 二进制项在测试清单中有文件，可读（真实仓库中缺失 → 404）。
	g := serveMux(s, http.MethodGet, "/boot/undionly.kpxe")
	if g.Code != http.StatusOK || g.Header().Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("GPL 项存在时按清单分发: code=%d ct=%q", g.Code, g.Header().Get("Content-Type"))
	}
}

func TestHTTP_404And405(t *testing.T) {
	s, _ := newArtifactService(t)
	// 未注册根 / 管理路径 / 清单外 / 已注册前缀但名字不在清单 → 404。
	notFound := []string{
		"/", "/pxe/status", "/assets/x", "/health",
		"/script/missing.ipxe", "/menu/nope.cfg", "/kernel/vmlinuz",
		"/answer/ghost.ks", "/initrd/initrd", "/boot/missing.efi",
	}
	for _, p := range notFound {
		if w := serveMux(s, http.MethodGet, p); w.Code != http.StatusNotFound {
			t.Errorf("GET %q 应 404，得到 %d", p, w.Code)
		}
	}
	// 非 GET/HEAD → 405（Allow: GET, HEAD），且不得读取资源。
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		w := serveMux(s, m, "/script/a.ipxe")
		if w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s 应 405，得到 %d", m, w.Code)
		}
		if got := w.Header().Get("Allow"); got != "GET, HEAD" {
			t.Errorf("%s 应带 Allow: GET, HEAD，得到 %q", m, got)
		}
	}
}

func TestHTTP_PathTraversalAndEncodingRejected(t *testing.T) {
	s, _ := newArtifactService(t)
	// 目录穿越 / 反斜杠 / URL 编码穿越 / 尾斜杠归一化 → 404 + 脱敏计数。
	bad := []string{
		"/script/../secret", "/script/../../etc/passwd",
		"/script/%2e%2e/secret", "/script/%2F..%2Fsecret",
		"/script\\a.ipxe", "/script/a.ipxe/", "/script//a.ipxe",
		"/script/./a.ipxe",
	}
	before := s.Diagnostics()[DiagHTTPReject]
	for _, p := range bad {
		// 直接驱动 handler（ServeMux 会先把 ../ 归一化为 301，测不到 handler 防线）。
		if w := serveHandler(s, http.MethodGet, p); w.Code != http.StatusNotFound {
			t.Errorf("穿越路径 %q 应被 handler 判 404，得到 %d", p, w.Code)
		}
		// 经 mux 的真实请求也绝不能返回 200 或泄漏资源正文。
		if w := serveMux(s, http.MethodGet, p); w.Code == http.StatusOK ||
			strings.Contains(w.Body.String(), "offline test") {
			t.Errorf("穿越路径 %q 经 mux 不得分发资源，得到 code=%d body=%q", p, w.Code, w.Body.String())
		}
	}
	if after := s.Diagnostics()[DiagHTTPReject]; after <= before {
		t.Fatal("拒绝应累计脱敏计数 DiagHTTPReject")
	}
}

func TestHTTP_IntegrityFailClosedAndRejectCounter(t *testing.T) {
	s, dir := newArtifactService(t)
	// 篡改资源 → 分发前 SHA256 不符 → 404（不泄漏内容）。
	if err := os.WriteFile(filepath.Join(dir, "script", "a.ipxe"), []byte("TAMPERED"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := serveMux(s, http.MethodGet, "/script/a.ipxe")
	if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "TAMPERED") {
		t.Fatalf("篡改资源应 404 且不回显内容: code=%d body=%q", w.Code, w.Body.String())
	}
	if s.Diagnostics()[DiagDistIntegrity] == 0 {
		t.Fatal("篡改应累计完整性计数")
	}
}

func TestHTTP_CleanURLPath(t *testing.T) {
	cases := map[string]string{
		"/script/a.ipxe":    "/script/a.ipxe",
		"/script/../secret": "/secret",
		"/script/./a.ipxe":  "/script/a.ipxe",
		"/script//a.ipxe":   "/script/a.ipxe",
		"/script/a.ipxe/":   "/script/a.ipxe",
		"/a/b/../../c":      "/c",
		"":                  "/",
	}
	for in, want := range cases {
		if got := cleanURLPath(in); got != want {
			t.Errorf("cleanURLPath(%q) = %q, want %q", in, got, want)
		}
	}
}

// newResourceMux 只注册只读前缀，绝不注册 "/" 或任何管理/可写路径。
func TestHTTP_OnlyReadOnlyPrefixesRegistered(t *testing.T) {
	s, _ := newArtifactService(t)
	mux := s.newResourceMux()
	// 通过一次请求探测：管理类路径必须是 404 而非被 handler 处理。
	for _, p := range []string{"/admin", "/api", "/config", "/pxe/enable", "/auth-store"} {
		r := httptest.NewRequest(http.MethodGet, p, nil)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != http.StatusNotFound {
			t.Errorf("管理路径 %q 不应注册，得到 %d", p, w.Code)
		}
	}
	// resourcePrefixes 恰好是约定的 6 个只读前缀。
	want := []string{"/boot/", "/script/", "/menu/", "/answer/", "/kernel/", "/initrd/"}
	if len(resourcePrefixes) != len(want) {
		t.Fatalf("只读前缀数量不符: %v", resourcePrefixes)
	}
	for i := range want {
		if resourcePrefixes[i] != want[i] {
			t.Fatalf("只读前缀[%d] = %q, want %q", i, resourcePrefixes[i], want[i])
		}
	}
}

// TestHTTP_ServerTimeouts 固化写超时修复：数据面不得设全局 WriteTimeout
// （否则低速链路上大文件会被 RST）；读侧超时与头部上限保持原值。
func TestHTTP_ServerTimeouts(t *testing.T) {
	s, _ := newArtifactService(t)
	srv := s.newResourceServer()
	if srv.WriteTimeout != 0 {
		t.Fatalf("WriteTimeout = %v，期望 0（不得误杀慢速大文件传输）", srv.WriteTimeout)
	}
	if srv.ReadHeaderTimeout != 5*time.Second {
		t.Fatalf("ReadHeaderTimeout = %v，期望 5s", srv.ReadHeaderTimeout)
	}
	if srv.ReadTimeout != 15*time.Second {
		t.Fatalf("ReadTimeout = %v，期望 15s", srv.ReadTimeout)
	}
	if srv.MaxHeaderBytes != 1<<20 {
		t.Fatalf("MaxHeaderBytes = %d，期望 %d", srv.MaxHeaderBytes, 1<<20)
	}
	if srv.Handler == nil {
		t.Fatal("Handler 不得为 nil")
	}
}

// newLargeArtifactService 构造 >10MB 确定性伪随机资源 + 真实 manifest + Service。
// 供 ResponseRecorder 单测与真实 TCP 回归测试共用（同一份数据、同一条分发链）。
func newLargeArtifactService(t *testing.T, size int) (*Service, []byte, string) {
	t.Helper()
	data := make([]byte, size)
	// 确定性 LCG，避免全零/重复内容掩盖截断或错位。
	var x uint32 = 0x12345678
	for i := range data {
		x = x*1664525 + 1013904223
		data[i] = byte(x >> 24)
	}
	wantSHA := sha256Bytes(data)

	dir := t.TempDir()
	sub := filepath.Join(dir, "iso", "d8b2af057a37")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "vmlinuz"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	m := &Manifest{Version: 1, dir: dir, Items: []ManifestItem{
		{Name: "iso/d8b2af057a37/vmlinuz", Arch: "x86", Version: "1",
			License: "GPLv2", Source: "test", ExpectedSHA256: wantSHA, Kind: "kernel"},
	}}
	s := NewService(nil, nil, nil, nil, DefaultConfig())
	s.mu.Lock()
	s.cfg.AssetDir = dir
	s.mu.Unlock()
	s.SetManifestForTest(m)
	return s, data, wantSHA
}

// TestHTTP_LargeArtifactIntegrity 固化大文件分发链路零损：用 >10MB 的确定性
// 伪随机内容（现场 vmlinuz 量级）经真实 manifest + 真实文件驱动 assetHandler，
// 断言 Content-Length / body 长度 / SHA256 三者一致。
// httptest 无 RST，本用例专门锁住「分发层不截断、不篡改大文件」的语义；
// 写超时移除由 TestHTTP_ServerTimeouts 单独固化。
func TestHTTP_LargeArtifactIntegrity(t *testing.T) {
	const size = 10*1024*1024 + 512 // >10MB，接近现场 10.7MB vmlinuz
	s, data, wantSHA := newLargeArtifactService(t, size)

	w := serveHandler(s, http.MethodGet, "/iso/d8b2af057a37/vmlinuz")
	if w.Code != http.StatusOK {
		t.Fatalf("大文件 GET 应 200，得到 %d", w.Code)
	}
	if got := w.Header().Get("Content-Length"); got != itoa(len(data)) {
		t.Fatalf("Content-Length = %q，期望 %d", got, len(data))
	}
	if got := w.Header().Get("Content-Type"); got != "application/octet-stream" {
		t.Fatalf("Content-Type = %q，期望 application/octet-stream", got)
	}
	if w.Body.Len() != len(data) {
		t.Fatalf("body 长度 = %d，期望 %d", w.Body.Len(), len(data))
	}
	if got := sha256Bytes(w.Body.Bytes()); got != wantSHA {
		t.Fatalf("body SHA256 = %s，期望 %s", got, wantSHA)
	}
	if !bytes.Equal(w.Body.Bytes(), data) {
		t.Fatal("body 与源文件逐字节不一致")
	}
	if got := s.Diagnostics()[DiagDistIntegrity]; got != 0 {
		t.Fatalf("校验一致不应累计完整性diag，得到 %v", got)
	}
}

// TestHTTP_LargeArtifactRealTCPIntegrity 是 Windows sendfile 损坏 bug 的防回归门禁。
// ResponseRecorder 不经过真实 TCP，无法暴露 (*net.TCPConn).ReadFrom →
// TransmitFile 把 io.LimitReader.N=ISOMaxBytes(32GiB) 当发送长度的缺陷；
// 本用例用 httptest.NewServer（真实 listen + net/http Serve）连续下载 >10MB
// 确定性大文件，逐一校验 HTTP 状态 / Content-Length / 字节长度 / SHA256，
// 并用原始 socket 复核正文恰好一份（防止 net/http 客户端掩盖重复发送）。
func TestHTTP_LargeArtifactRealTCPIntegrity(t *testing.T) {
	const size = 10*1024*1024 + 1024
	s, data, wantSHA := newLargeArtifactService(t, size)
	srv := httptest.NewServer(s.newResourceMux())
	defer srv.Close()
	target := "/iso/d8b2af057a37/vmlinuz"

	for i := 0; i < 8; i++ {
		resp, err := http.Get(srv.URL + target)
		if err != nil {
			t.Fatalf("第 %d 次 GET 失败: %v", i, err)
		}
		body, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil {
			t.Fatalf("第 %d 次读取正文失败: %v", i, readErr)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("第 %d 次状态 = %d，期望 200", i, resp.StatusCode)
		}
		if got := resp.Header.Get("Content-Length"); got != itoa(size) {
			t.Fatalf("第 %d 次 Content-Length = %q，期望 %d", i, got, size)
		}
		if len(body) != size {
			t.Fatalf("第 %d 次正文长度 = %d，期望 %d", i, len(body), size)
		}
		if got := sha256Bytes(body); got != wantSHA {
			t.Fatalf("第 %d 次正文 SHA256 = %s，期望 %s", i, got, wantSHA)
		}
		if !bytes.Equal(body, data) {
			t.Fatalf("第 %d 次正文与源文件逐字节不一致", i)
		}
	}

	// 原始 socket：只读一份正文，长度必须精确等于 Content-Length。
	hostPort := strings.TrimPrefix(srv.URL, "http://")
	for i := 0; i < 3; i++ {
		conn, err := net.DialTimeout("tcp", hostPort, 5*time.Second)
		if err != nil {
			t.Fatalf("第 %d 次原始 socket 拨号失败: %v", i, err)
		}
		_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
		_, _ = fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", target, hostPort)
		br := bufio.NewReader(conn)
		if line, err := br.ReadString('\n'); err != nil || !strings.Contains(line, "200 OK") {
			t.Fatalf("第 %d 次原始 socket 状态行 = %q err=%v", i, line, err)
		}
		for {
			h, err := br.ReadString('\n')
			if err != nil || h == "\r\n" || h == "\n" {
				break
			}
			if strings.HasPrefix(strings.ToLower(h), "content-length:") {
				want := strings.TrimSpace(h[len("content-length:"):])
				if want != itoa(size) {
					t.Fatalf("第 %d 次原始 socket Content-Length = %q，期望 %d", i, want, size)
				}
			}
		}
		got, err := io.ReadAll(br)
		_ = conn.Close()
		if err != nil {
			t.Fatalf("第 %d 次原始 socket 读取正文失败: %v", i, err)
		}
		if len(got) != size {
			t.Fatalf("第 %d 次原始 socket 正文长度 = %d，期望 %d（sendfile 重复发送回归）", i, len(got), size)
		}
		if sha256Bytes(got) != wantSHA {
			t.Fatalf("第 %d 次原始 socket 正文 SHA256 不符", i)
		}
	}
}

// newPlusNamedArtifactService 构造现场同款含 '+' 的 RPM 清单项（librepo 会把
// '+' 编码成 %2B），manifest 精确登记解码后的名字，供 URL 编码回归测试共用。
func newPlusNamedArtifactService(t *testing.T) (*Service, []byte, string) {
	t.Helper()
	const artifactName = "iso/6f0d388af9f8/Packages/libstdc++-7.3.0-2020033101.58.p01.ky10.x86_64.rpm"
	data := []byte("#!rpm-payload\nlibstdc++ fake rpm for URL encoding regression\n")
	wantSHA := sha256Bytes(data)

	dir := t.TempDir()
	sub := filepath.Join(dir, "iso", "6f0d388af9f8", "Packages")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "libstdc++-7.3.0-2020033101.58.p01.ky10.x86_64.rpm"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	m := &Manifest{Version: 1, dir: dir, Items: []ManifestItem{
		{Name: artifactName, Arch: "x86_64", Version: "7.3.0", License: "GPLv2",
			Source: "kylin-v10-sp3", ExpectedSHA256: wantSHA, Kind: "repo-package"},
	}}
	s := NewService(nil, nil, nil, nil, DefaultConfig())
	s.mu.Lock()
	s.cfg.AssetDir = dir
	s.mu.Unlock()
	s.SetManifestForTest(m)
	return s, data, wantSHA
}

// TestHTTP_PlusEncodedRPMURL 是麒麟 V10 SP3 装机 RPM 404 的防回归门禁：
// Anaconda/librepo 把文件名里的 '+' percent-encode 成 %2B，URL 中必须命中
// manifest 里解码后的 '+' 名字并逐字节返回；裸 '+' 写法同样必须成功。
func TestHTTP_PlusEncodedRPMURL(t *testing.T) {
	s, data, wantSHA := newPlusNamedArtifactService(t)
	paths := []string{
		// librepo 实际发出的形态（RawPath 保留 %2B，URL.Path 解码为 '+'）。
		"/iso/6f0d388af9f8/Packages/libstdc%2B%2B-7.3.0-2020033101.58.p01.ky10.x86_64.rpm",
		// 裸 '+' 亦必须命中同一清单项。
		"/iso/6f0d388af9f8/Packages/libstdc++-7.3.0-2020033101.58.p01.ky10.x86_64.rpm",
	}
	for _, p := range paths {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		if !strings.Contains(req.URL.EscapedPath(), "%2B") && strings.Contains(p, "%2B") {
			t.Fatalf("构造请求未保留原始编码，测试缝失效: %q escaped=%q", p, req.URL.EscapedPath())
		}
		w := httptest.NewRecorder()
		s.assetHandler(w, req)
		if w.Code != http.StatusOK {
			t.Errorf("GET %q 应 200，得到 %d body=%q", p, w.Code, w.Body.String())
			continue
		}
		if got := w.Header().Get("Content-Length"); got != itoa(len(data)) {
			t.Errorf("GET %q Content-Length = %q，期望 %d", p, got, len(data))
		}
		if !bytes.Equal(w.Body.Bytes(), data) {
			t.Errorf("GET %q body 与源文件逐字节不一致: %q", p, w.Body.Bytes())
		}
		if got := sha256Bytes(w.Body.Bytes()); got != wantSHA {
			t.Errorf("GET %q body SHA256 = %s，期望 %s", p, got, wantSHA)
		}
	}
}

// TestHTTP_EncodedTraversalStillRejected 确认放宽 %2B 后编码穿越防线不回退：
// 双重编码 %25、编码 .. / 斜杠 / 反斜杠、NUL 截断、..%2f 混合编码一律 404，
// 且绝不回显资源正文。
func TestHTTP_EncodedTraversalStillRejected(t *testing.T) {
	s, _, _ := newPlusNamedArtifactService(t)
	base := "/iso/6f0d388af9f8/Packages/"
	bad := []string{
		base + "%2e%2e/secret",                  // 编码 ..
		base + "%252E%252E/x.rpm",               // 双重编码（解码后残留 %）
		base + "..%2fsecret",                    // ..%2f 混合编码
		"/iso/6f0d388af9f8%2fPackages%2fsecret", // 编码斜杠改写路径
		base + "libstdc%5c%5c++.rpm",            // 编码反斜杠
		base + "libstdc++-%00-7.3.0.rpm",        // NUL 截断
		// 安全复核补充（sec-url-encoding-review）：解码一层后仍含 % 编码引导符。
		base + "%255csecret.rpm",      // %25 + 反斜杠双重编码
		base + "%2500secret.rpm",      // %25 + NUL 双重编码
		base + ".%2e/secret",          // 混合点编码
		base + "%2e%2e%2fsecret",      // 全编码 ../
		base + "//etc/passwd",         // 重复斜杠（cleanURLPath 归一）
		base + "libstdc+%D1%96++.rpm", // 西里尔 і 同形字，非清单精确名
		// overlong UTF-8：Go net/url 逐字节解码，不会还原成 . / / / NUL。
		base + "%C0%AE%C0%AE/secret", // overlong ..
		base + "%C0%AFsecret",        // overlong /
		base + "%E0%80%AFsecret",     // 3 字节 overlong /
		base + "%C0%80secret",        // overlong NUL
		base + "%FFsecret",           // 裸无效字节
		base + "%EF%BC%8Fsecret",     // 全角斜杠 U+FF0F
	}
	before := s.Diagnostics()[DiagHTTPReject]
	for _, p := range bad {
		w := httptest.NewRecorder()
		s.assetHandler(w, httptest.NewRequest(http.MethodGet, p, nil))
		if w.Code != http.StatusNotFound {
			t.Errorf("编码穿越 %q 应 404，得到 %d body=%q", p, w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "fake rpm") {
			t.Errorf("编码穿越 %q 泄漏了资源正文", p)
		}
	}
	if after := s.Diagnostics()[DiagHTTPReject]; after <= before {
		t.Fatalf("拒绝应累计脱敏计数 DiagHTTPReject: before=%d after=%d", before, after)
	}
}

// TestHTTP_EncodedSlashPrefixBoundary 固化安全复核发现的两条不变量：
//  1. 编码斜杠出现在前缀边界时，escaped path 没有字面 "/iso/"，ServeMux 直接 404，
//     handler 根本不会进入（生产 mux 未注册 "/" 兜底）；
//  2. Manifest.Lookup 必须保持逐字精确匹配，绝不能改成前缀/模糊匹配——编码斜杠
//     出现在前缀之后时，解码路径虽干净，正是靠清单精确名查表兜底 404。
//
// 本用例不改动 manifest.go，仅把该不变量锁在测试里（安全复核建议）。
func TestHTTP_EncodedSlashPrefixBoundary(t *testing.T) {
	s, _, _ := newPlusNamedArtifactService(t)
	target := "/iso%2F6f0d388af9f8%2FPackages%2Flibstdc++.rpm"
	req := httptest.NewRequest(http.MethodGet, target, nil)
	w := httptest.NewRecorder()
	s.newResourceMux().ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Errorf("编码斜杠前缀边界应被 mux 404，得到 %d body=%q", w.Code, w.Body.String())
	}
	// 直接驱动 handler 也必须落清单精确名未命中，而非命中其它资源。
	w2 := httptest.NewRecorder()
	s.assetHandler(w2, httptest.NewRequest(http.MethodGet, target, nil))
	if w2.Code != http.StatusNotFound || strings.Contains(w2.Body.String(), "fake rpm") {
		t.Errorf("编码斜杠前缀边界不得命中任何清单资源: code=%d body=%q", w2.Code, w2.Body.String())
	}
}
