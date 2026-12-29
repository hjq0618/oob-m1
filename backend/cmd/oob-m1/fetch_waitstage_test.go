package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

// waitstage 必须静默、只上报一次，并在上报成功后把日志回传过去。
func TestRunWaitStagePostsStageThenLog(t *testing.T) {
	var stageHits, logHits int32
	var gotLog string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/stage":
			atomic.AddInt32(&stageHits, 1)
			if r.URL.Query().Get("stage") != "prewpeinit" {
				t.Errorf("stage query = %q", r.URL.Query().Get("stage"))
			}
			_, _ = w.Write([]byte("stage recorded\n"))
		case "/log":
			atomic.AddInt32(&logHits, 1)
			buf := make([]byte, 64)
			n, _ := r.Body.Read(buf)
			gotLog = string(buf[:n])
			_, _ = w.Write([]byte("log stored\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	logFile := filepath.Join(t.TempDir(), "wpeinit.log")
	if err := os.WriteFile(logFile, []byte("wpeinit: net up\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code := runWaitStage([]string{srv.URL + "/stage?mac=000c29aabb12&stage=prewpeinit", srv.URL + "/log?mac=000c29aabb12&name=wpeinit.log", logFile})
	if code != 0 {
		t.Fatalf("runWaitStage = %d, want 0", code)
	}
	if stageHits != 1 || logHits != 1 {
		t.Fatalf("hits stage=%d log=%d, want 1/1", stageHits, logHits)
	}
	if gotLog != "wpeinit: net up\n" {
		t.Fatalf("uploaded log = %q", gotLog)
	}
}
