// Package probe 只做用户手动触发的 TCP 端口连通性探测。
// 边界：不解密凭据、不做协议握手、不认证、不拼接 shell、无定时器、无自动重试。
package probe

import (
	"database/sql"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"oob-m1/internal/asset"
	"oob-m1/internal/store"
)

const (
	dialTimeout    = 2 * time.Second
	maxConcurrency = 16
)

// Runner 持有批量探活的进行中标志与并发信号量。
type Runner struct {
	db      *sql.DB
	running atomic.Bool
	sem     chan struct{}
}

func NewRunner(db *sql.DB) *Runner {
	return &Runner{db: db, sem: make(chan struct{}, maxConcurrency)}
}

// SingleResult 是 E-16 结果。Code 承载模板化错误码，不含输入值。
type SingleResult struct {
	Status string // 可达 / 不可达（成功时）
	Code   string // T-40（地址非法）/ T-12（id 不存在）/ T-22（系统失败）
	Found  bool
}

// BatchResult 是 E-17 结果。
type BatchResult struct {
	Reachable   int
	Unreachable int
	Duplicate   bool   // 进行中重复触发 → T-41
	Code        string // T-41 / T-22
}

// derivePort 只在连接时使用协议推导端口（Redfish 443 / IPMI 623），绝不回写 DB。
func derivePort(t store.ProbeTarget) (int, bool) {
	if t.Port != "" {
		n, err := strconv.Atoi(t.Port)
		if err == nil && n >= 1 && n <= 65535 {
			return n, true
		}
	}
	switch t.Protocol {
	case "Redfish":
		return 443, true
	case "IPMI":
		return 623, true
	default:
		return 0, false
	}
}

func dial(ip string, port int) string {
	addr := net.JoinHostPort(ip, strconv.Itoa(port)) // IPv6 自动加方括号
	conn, err := net.DialTimeout("tcp", addr, dialTimeout)
	if err != nil {
		return "不可达"
	}
	_ = conn.Close()
	return "可达"
}

func (r *Runner) persist(id int64, status string) error {
	// 固定 SQL：只写 probe_status / last_probe_at，不触碰 updated_at。
	// 时间由 store 层显式生成 UTC RFC3339。
	return store.UpdateProbe(r.db, id, status, store.NowUTC())
}

// RunSingle 探活单资产（E-16）。目标先过 V-02，非法则不发起任何连接。
func (r *Runner) RunSingle(id int64) SingleResult {
	targets, err := store.ProbeTargets(r.db, []int64{id})
	if err != nil {
		slog.Error("probe lookup failed", "code", "E-PROBE", "action", "probe", "result", "fail")
		return SingleResult{Code: asset.CodeT22}
	}
	if len(targets) == 0 {
		return SingleResult{Code: asset.CodeT12}
	}
	t := targets[0]
	if !asset.ValidateIP(t.BMCIp) {
		slog.Warn("probe target rejected", "code", "E-PROBE", "action", "probe", "result", "fail")
		return SingleResult{Code: asset.CodeT40, Found: true}
	}
	port, ok := derivePort(t)
	if !ok {
		return SingleResult{Code: asset.CodeT40, Found: true}
	}
	status := dial(t.BMCIp, port)
	if err := r.persist(id, status); err != nil {
		slog.Error("probe persist failed", "code", "E-PROBE", "action", "probe", "result", "fail")
		return SingleResult{Code: asset.CodeT22, Found: true}
	}
	slog.Info("probe single", "code", "E-PROBE", "action", "probe", "result", "ok", "asset_id", id, "bmc_ip", t.BMCIp)
	return SingleResult{Status: status, Found: true}
}

// RunBatch 批量探活（E-17）：并发上限 16、单条 2s 超时、失败隔离、无定时器。
// 进行中重复触发直接返回 T-41（200 + Toast），不重复探活。
func (r *Runner) RunBatch(ids []int64) BatchResult {
	if !r.running.CompareAndSwap(false, true) {
		return BatchResult{Duplicate: true, Code: asset.CodeT41}
	}
	defer r.running.Store(false)

	targets, err := store.ProbeTargets(r.db, ids)
	if err != nil {
		slog.Error("batch probe lookup failed", "code", "E-PROBE", "action", "probe", "result", "fail")
		return BatchResult{Code: asset.CodeT22}
	}

	var mu sync.Mutex
	var wg sync.WaitGroup
	res := BatchResult{}
	for _, t := range targets {
		wg.Add(1)
		r.sem <- struct{}{} // 并发上限 16
		go func(t store.ProbeTarget) {
			defer wg.Done()
			defer func() { <-r.sem }()

			status := "不可达"
			// 失败隔离：非法地址 / 无法推导端口的条目直接记不可达，不中断批量。
			if asset.ValidateIP(t.BMCIp) {
				if port, ok := derivePort(t); ok {
					status = dial(t.BMCIp, port)
				}
			}
			if err := r.persist(t.ID, status); err != nil {
				slog.Error("batch probe persist failed", "code", "E-PROBE", "action", "probe", "result", "fail", "asset_id", t.ID)
			}
			mu.Lock()
			if status == "可达" {
				res.Reachable++
			} else {
				res.Unreachable++
			}
			mu.Unlock()
		}(t)
	}
	wg.Wait()
	slog.Info("batch probe summary", "code", "E-PROBE", "action", "probe", "result", "ok",
		"reachable", res.Reachable, "unreachable", res.Unreachable)
	return res
}
