// winpe_stage.go —— WinPE 装机阶段上报与 PE 日志回传。
//
// 背景：Windows 装机在 WinPE 里跑 install.bat，屏幕之外没有任何可观测性。之前遇到
// 「wpeinit 不返回」时，只能靠 VNC 截屏猜卡在哪；而改 install.bat 做诊断会被资源
// 清单的 SHA256 门禁拦住（改了文件服务端就 404），同步清单又必须重启服务、重启又会
// 回收 per-MAC 一次性 chain，形成死结。
//
// 这两个端点给 install.bat 一个稳定的「说话」通道，且不经过 manifest 门禁：
//   - GET  /pxe/install/stage?mac=&stage=[&rc=]  阶段标记，落到结构化日志 + 每机一份
//     winpe-logs/<mac>.log，按时间顺序留下「最后到达的阶段」；
//   - POST /pxe/install/log?mac=&name=           PE 内文件回传（wpeinit.log 等），
//     落到 winpe-logs/<mac>-<name>，便于失败后直接看安装器日志。
//
// 安全口径与 /pxe/install/done 一致：只收单播 MAC；stage/name 白名单字符；日志体
// 有上限；不回显内部路径与错误码。日志只落在 AssetDir 下的 winpe-logs 子目录，
// 不属于 manifest 资产，不会被当资源对外分发。
package pxe

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	winpeStagePath = "/pxe/install/stage"
	winpeLogPath   = "/pxe/install/log"

	// winpeStageMaxLen 限制单个阶段名的长度；阶段名只允许小写字母、数字、下划线与短横线。
	winpeStageMaxLen = 40
	// winpeLogMaxBytes 限制单次回传体积：wpeinit.log 通常几十 KB，4 MiB 足够且防滥用。
	winpeLogMaxBytes = 4 << 20
)

// winpeSafeToken 判定阶段名/日志名是否只含白名单字符（不信任客户端输入）。
func winpeSafeToken(s string, max int) bool {
	if s == "" || len(s) > max {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '-', r == '.':
		default:
			return false
		}
	}
	return true
}

// winpeLogDir 返回日志落盘目录（AssetDir/winpe-logs），不存在则创建。
func (s *Service) winpeLogDir() (string, error) {
	s.mu.RLock()
	assetDir := s.cfg.AssetDir
	s.mu.RUnlock()
	if strings.TrimSpace(assetDir) == "" {
		return "", errors.New("asset dir empty")
	}
	dir := filepath.Join(assetDir, "winpe-logs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return dir, nil
}

// appendWinPELine 追加一行「时间 阶段 [rc]」到 <mac>.log；失败只记日志，不影响响应。
func (s *Service) appendWinPELine(mac, line string) {
	dir, err := s.winpeLogDir()
	if err != nil {
		slog.Warn("winpe stage log dir", "err", err)
		return
	}
	f, err := os.OpenFile(filepath.Join(dir, mac+".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		slog.Warn("winpe stage log open", "err", err)
		return
	}
	defer f.Close()
	_, _ = f.WriteString(line + "\n")
}

// winpeStageHandler 只接受 GET/HEAD；mac 与 stage 都归一后落日志。
func (s *Service) winpeStageHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	mac := macKey(r.URL.Query().Get("mac"))
	if mac == "" {
		http.Error(w, "bad mac", http.StatusBadRequest)
		return
	}
	stage := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("stage")))
	if !winpeSafeToken(stage, winpeStageMaxLen) {
		http.Error(w, "bad stage", http.StatusBadRequest)
		return
	}
	rc := strings.TrimSpace(r.URL.Query().Get("rc"))
	if len(rc) > 8 {
		rc = rc[:8]
	}
	line := time.Now().Format("2006-01-02T15:04:05") + " " + stage
	if rc != "" {
		line += " rc=" + rc
	}
	slog.Info("winpe stage", "mac", mac, "stage", stage, "rc", rc)
	s.appendWinPELine(mac, line)
	_, _ = w.Write([]byte("stage recorded\n"))
}

// winpeLogHandler 只接受 POST；body 原样落盘，不解析、不回显。
func (s *Service) winpeLogHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	mac := macKey(r.URL.Query().Get("mac"))
	if mac == "" {
		http.Error(w, "bad mac", http.StatusBadRequest)
		return
	}
	name := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("name")))
	if !winpeSafeToken(name, 60) {
		http.Error(w, "bad name", http.StatusBadRequest)
		return
	}
	dir, err := s.winpeLogDir()
	if err != nil {
		http.Error(w, "log dir unavailable", http.StatusServiceUnavailable)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, winpeLogMaxBytes+1))
	if err != nil {
		http.Error(w, "read failed", http.StatusBadRequest)
		return
	}
	if len(body) > winpeLogMaxBytes {
		http.Error(w, "too large", http.StatusRequestEntityTooLarge)
		return
	}
	dst := filepath.Join(dir, mac+"-"+name)
	if err := os.WriteFile(dst, body, 0o644); err != nil {
		slog.Warn("winpe log write", "err", err)
		http.Error(w, "write failed", http.StatusInternalServerError)
		return
	}
	slog.Info("winpe log", "mac", mac, "name", name, "bytes", len(body))
	_, _ = w.Write([]byte("log stored\n"))
}
