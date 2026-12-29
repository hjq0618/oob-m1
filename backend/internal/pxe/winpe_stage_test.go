package pxe

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// newStageTestService 造一个只带 AssetDir 的服务实例，够 handler 落盘用。
func newStageTestService(t *testing.T) (*Service, string) {
	t.Helper()
	dir := t.TempDir()
	s := &Service{}
	s.cfg.AssetDir = dir
	return s, dir
}

// 阶段上报必须：归一 MAC、拒绝非法阶段名、按时间追加到 <mac>.log。
func TestWinPEStageHandlerRecordsAndRejects(t *testing.T) {
	s, dir := newStageTestService(t)

	req := httptest.NewRequest(http.MethodGet, winpeStagePath+"?mac=00:0c:29:aa:bb:12&stage=wpeinit_start", nil)
	rr := httptest.NewRecorder()
	s.winpeStageHandler(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("stage status = %d, want 200", rr.Code)
	}
	logPath := filepath.Join(dir, "winpe-logs", "000c29aabb12.log")
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read stage log: %v", err)
	}
	if !strings.Contains(string(data), "wpeinit_start") {
		t.Fatalf("stage log missing marker: %q", string(data))
	}

	// 非法阶段名（路径穿越/大写之外的符号）必须 400，且不落盘。
	bad := httptest.NewRequest(http.MethodGet, winpeStagePath+"?mac=00:0c:29:aa:bb:12&stage=../x", nil)
	badRR := httptest.NewRecorder()
	s.winpeStageHandler(badRR, bad)
	if badRR.Code != http.StatusBadRequest {
		t.Fatalf("bad stage status = %d, want 400", badRR.Code)
	}

	// 缺 mac 同样 400。
	noMac := httptest.NewRequest(http.MethodGet, winpeStagePath+"?stage=wpeinit_start", nil)
	noMacRR := httptest.NewRecorder()
	s.winpeStageHandler(noMacRR, noMac)
	if noMacRR.Code != http.StatusBadRequest {
		t.Fatalf("no mac status = %d, want 400", noMacRR.Code)
	}

	// 只允许 GET/HEAD。
	post := httptest.NewRequest(http.MethodPost, winpeStagePath+"?mac=00:0c:29:aa:bb:12&stage=x", nil)
	postRR := httptest.NewRecorder()
	s.winpeStageHandler(postRR, post)
	if postRR.Code != http.StatusMethodNotAllowed {
		t.Fatalf("post stage status = %d, want 405", postRR.Code)
	}
}

// 日志回传必须原样落盘、越界名字被拒、超限体被拒。
func TestWinPELogHandlerStoresAndLimits(t *testing.T) {
	s, dir := newStageTestService(t)

	body := "wpeinit: netsh init done\n"
	req := httptest.NewRequest(http.MethodPost, winpeLogPath+"?mac=00:0c:29:aa:bb:12&name=wpeinit.log", strings.NewReader(body))
	rr := httptest.NewRecorder()
	s.winpeLogHandler(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("log status = %d, want 200", rr.Code)
	}
	got, err := os.ReadFile(filepath.Join(dir, "winpe-logs", "000c29aabb12-wpeinit.log"))
	if err != nil {
		t.Fatalf("read uploaded log: %v", err)
	}
	if string(got) != body {
		t.Fatalf("uploaded log = %q, want %q", string(got), body)
	}

	bad := httptest.NewRequest(http.MethodPost, winpeLogPath+"?mac=00:0c:29:aa:bb:12&name=../x.log", strings.NewReader("x"))
	badRR := httptest.NewRecorder()
	s.winpeLogHandler(badRR, bad)
	if badRR.Code != http.StatusBadRequest {
		t.Fatalf("bad name status = %d, want 400", badRR.Code)
	}

	big := httptest.NewRequest(http.MethodPost, winpeLogPath+"?mac=00:0c:29:aa:bb:12&name=big.log", strings.NewReader(strings.Repeat("a", winpeLogMaxBytes+8)))
	bigRR := httptest.NewRecorder()
	s.winpeLogHandler(bigRR, big)
	if bigRR.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize status = %d, want 413", bigRR.Code)
	}
}
