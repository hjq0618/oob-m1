package ipmi

// service.go —— M2 IPMI 服务编排：凭据内部使用、电源/传感器/FRU、SOL 会话管理。
// 安全核心（11_m2_architecture.md §4）：明文口令仅在 Open 作用域；connect 建立后
// clear 口令（保留 SIK 供会话完整性）；日志仅记 asset_id / bmc_ip / action /
// result / duration_ms / code，绝不记 username / 口令 / 密文 / 密钥。

import (
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"oob-m1/internal/cred"
	"oob-m1/internal/store"
)

const (
	solIdleTimeout = 30 * time.Minute // 空闲 30 分钟自动释放（单发定时器，非轮询）
	solLimit       = 4                // SOL 并发会话全局上限
)

// Service 是 IPMI 编排入口；web 层仅持有其接口（ipmiOps），不触碰凭据。
type Service struct {
	db          *sql.DB
	ciph        *cred.Cipher
	mu          sync.Mutex
	dial        func(addr string) (transport, error)
	lim         int
	idleTimeout time.Duration
	sessions    map[int64]*solSession
	// clientForTest 仅供单测注入 fakeClient / loopback 客户端，绕过真实拨号与
	// RMCP 握手；生产路径恒为 nil。
	clientForTest func() Client
}

func NewService(db *sql.DB, ciph *cred.Cipher) *Service {
	return &Service{
		db:          db,
		ciph:        ciph,
		dial:        defaultDial,
		lim:         solLimit,
		idleTimeout: solIdleTimeout,
		sessions:    make(map[int64]*solSession),
	}
}

// SetClientForTest 仅供跨包集成测试注入 fakeClient / loopback 客户端，绕过真实
// 拨号与 RMCP 握手；生产路径永不调用（clientForTest 恒为 nil）。DEC-M2-07 可测性。
func (s *Service) SetClientForTest(fn func() Client) { s.clientForTest = fn }

// CloseAll 释放全部 SOL 会话与 BMC 连接（main 退出前调用，幂等）。
func (s *Service) CloseAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, sess := range s.sessions {
		if sess.stopTimer != nil {
			sess.stopTimer.Stop()
		}
		_ = sess.client.Close()
		delete(s.sessions, id)
	}
}

// openConn 加载资产（协议/凭据白名单）、解密口令、拨号并建立 RMCP+ 会话。
// 返回 Client（realClient 或测试注入的 fakeClient）；任何失败返回带 T-xx 码的 IPMIError。
func (s *Service) openConn(id int64) (Client, error) {
	v, found, err := store.Get(s.db, id)
	if err != nil {
		return nil, newErr(CodeGeneric)
	}
	if !found {
		return nil, newErr(CodeGeneric) // 调用方（web）已对不存在做 T-12 前置
	}
	if v.Protocol != "IPMI" {
		return nil, newErr(CodeNotIPMI)
	}
	user, enc, has, err := store.CredentialOf(s.db, id)
	if err != nil {
		return nil, newErr(CodeGeneric)
	}
	if !has || enc == "" || user == "" {
		return nil, newErr(CodeNoCred)
	}
	plain, err := s.ciph.Decrypt(enc)
	if err != nil {
		return nil, newErr(CodeGeneric)
	}
	// 单测注入点：绕过真实拨号与 RMCP 握手（DEC-M2-07 可测性）。
	if s.clientForTest != nil {
		c := s.clientForTest()
		clear(plain)
		return c, nil
	}
	port := v.Port
	if port == "" {
		port = "623"
	}
	addr := net.JoinHostPort(v.BMCIp, port)
	conn, err := s.dial(addr)
	if err != nil {
		clear(plain) // 拨号失败也要 clear 口令
		return nil, newErr(CodeConnect)
	}
	client := newRealClient(conn, user, plain)
	if err := client.establishSession(); err != nil {
		// Close 会再次 clear 口令（幂等）；此处 err 已带 T-52/T-53/T-54/T-58。
		_ = client.Close()
		return nil, err
	}
	client.clearPassword() // 会话已建立，明文口令不再需要（SIK 保留供会话完整性）
	return client, nil
}

// Power 执行电源动作（E-21）。
func (s *Service) Power(id int64, action string) (PowerResult, error) {
	start := time.Now()
	client, err := s.openConn(id)
	if err != nil {
		code := AsCode(err)
		s.logOp("power", id, action, code, start)
		return PowerResult{Action: action, Status: "fail", Detail: code}, err
	}
	defer client.Close()
	if action == "status" {
		st, serr := client.PowerStatus()
		if serr != nil {
			code := AsCode(serr)
			s.logOp("power", id, action, code, start)
			return PowerResult{Action: action, Status: "fail", Detail: code}, serr
		}
		s.logOp("power", id, action, "ok", start)
		return PowerResult{Action: action, Status: "ok", Detail: "ok", PowerState: st}, nil
	}
	if perr := client.Power(action); perr != nil {
		code := AsCode(perr)
		s.logOp("power", id, action, code, start)
		return PowerResult{Action: action, Status: "fail", Detail: code}, perr
	}
	s.logOp("power", id, action, "ok", start)
	return PowerResult{Action: action, Status: "ok", Detail: "ok"}, nil
}

// Sensors 读取传感器（E-22）。
func (s *Service) Sensors(id int64) (SensorResult, error) {
	start := time.Now()
	client, err := s.openConn(id)
	if err != nil {
		code := AsCode(err)
		s.logOp("sensors", id, "", code, start)
		return SensorResult{Status: "fail", Detail: code}, err
	}
	defer client.Close()
	rs, rerr := client.Sensors()
	if rerr != nil {
		code := AsCode(rerr)
		s.logOp("sensors", id, "", code, start)
		return SensorResult{Status: "fail", Detail: code}, rerr
	}
	s.logOp("sensors", id, "", "ok", start)
	return SensorResult{Status: "ok", Detail: "ok", Readings: rs}, nil
}

// FRU 读取 FRU 产品信息（E-27）。
func (s *Service) FRU(id int64) (FruResult, error) {
	start := time.Now()
	client, err := s.openConn(id)
	if err != nil {
		code := AsCode(err)
		s.logOp("fru", id, "", code, start)
		return FruResult{Status: "fail", Detail: code}, err
	}
	defer client.Close()
	fields, ferr := client.FRU()
	if ferr != nil {
		code := AsCode(ferr)
		s.logOp("fru", id, "", code, start)
		return FruResult{Status: "fail", Detail: code}, ferr
	}
	s.logOp("fru", id, "", "ok", start)
	return FruResult{Status: "ok", Detail: "ok", Fields: fields}, nil
}

// SolStart 开启 SOL 会话（E-23）。并发上限 solLimit；单资产至多 1 个（复用）。
func (s *Service) SolStart(id int64) (SolSession, error) {
	s.mu.Lock()
	if existing, ok := s.sessions[id]; ok {
		s.mu.Unlock()
		return existing.view(), nil
	}
	if len(s.sessions) >= s.lim {
		s.mu.Unlock()
		return SolSession{}, newErr(CodeSolLimit)
	}
	s.mu.Unlock()

	client, err := s.openConn(id)
	if err != nil {
		return SolSession{}, err
	}
	readCh := make(chan []byte, 128)
	if serr := client.SolRead(readCh); serr != nil {
		_ = client.Close()
		return SolSession{}, AsCodeErr(serr)
	}
	now := time.Now()
	sess := &solSession{
		id:         fmt.Sprintf("sol-%d-%d", id, now.UnixNano()),
		assetID:    id,
		client:     client,
		createdAt:  now,
		lastActive: now,
		readCh:     readCh,
	}
	sess.stopTimer = time.AfterFunc(s.idleTimeout, func() { _ = s.SolStop(id) })

	s.mu.Lock()
	s.sessions[id] = sess
	s.mu.Unlock()
	return sess.view(), nil
}

// SolInput 写入按键字节（E-25）。
func (s *Service) SolInput(id int64, key []byte) error {
	s.mu.Lock()
	sess, ok := s.sessions[id]
	if ok {
		sess.lastActive = time.Now()
		if sess.stopTimer != nil {
			sess.stopTimer.Reset(s.idleTimeout)
		}
	}
	s.mu.Unlock()
	if !ok {
		return newErr(CodeSolNotFound)
	}
	return sess.client.SolWrite(key)
}

// SolStop 关闭会话（E-26）；不存在视为幂等（返回 T-56 由 web 作 200 Toast）。
func (s *Service) SolStop(id int64) error {
	s.mu.Lock()
	sess, ok := s.sessions[id]
	if ok {
		delete(s.sessions, id)
		if sess.stopTimer != nil {
			sess.stopTimer.Stop()
		}
	}
	s.mu.Unlock()
	if !ok {
		return newErr(CodeSolNotFound)
	}
	_ = sess.client.Close()
	return nil
}

// SolStream 把会话的 BMC 串口输出以 SSE 推送给浏览器（E-24）。调用方需已校验会话存在。
func (s *Service) SolStream(id int64, w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	sess, ok := s.sessions[id]
	s.mu.Unlock()
	if !ok {
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		return
	}
	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			writeSSEData(w, "event: closed\ndata: session closed\n\n")
			flusher.Flush()
			return
		case data, ok := <-sess.readCh:
			if !ok {
				writeSSEData(w, "event: closed\ndata: session closed\n\n")
				flusher.Flush()
				return
			}
			writeSSEData(w, "event: data\ndata: "+sanitizeChunk(data)+"\n\n")
			flusher.Flush()
		}
	}
}

// GetSession 返回会话状态（web 层 E-24 前置校验）。
func (s *Service) GetSession(id int64) (SolSession, bool) {
	s.mu.Lock()
	sess, ok := s.sessions[id]
	s.mu.Unlock()
	if !ok {
		return SolSession{}, false
	}
	return sess.view(), true
}

// ---- 内部 ----

// sessions 字段放在 service 结构体（与 Service 同包）；用单独类型避免循环。
type solSession struct {
	id         string
	assetID    int64
	client     Client
	createdAt  time.Time
	lastActive time.Time
	readCh     chan []byte
	stopTimer  *time.Timer
}

func (s *solSession) view() SolSession {
	return SolSession{
		ID:           s.id,
		AssetID:      s.assetID,
		Status:       "active",
		CreatedAt:    s.createdAt.UTC().Format(time.RFC3339),
		LastActivity: s.lastActive.UTC().Format(time.RFC3339),
	}
}

// AsCodeErr 将 error 规约为 *IPMIError（非 IPMIError 一律 T-22）。
func AsCodeErr(err error) error { return newErr(AsCode(err)) }

func (s *Service) logOp(action string, id int64, detail, code string, start time.Time) {
	slog.Info("ipmi op",
		"code", "E-IPMI", "action", action, "asset_id", id,
		"detail", detail, "result", code, "duration_ms", time.Since(start).Milliseconds())
}

// sanitizeChunk 把 BMC 串口字节做 SSE 安全转义（去除 NUL，统一换行）。
func sanitizeChunk(b []byte) string {
	// 去除控制字符中的 NUL；其余保留。换行交由 writeSSEData 处理为多行 data。
	out := make([]byte, 0, len(b))
	for _, c := range b {
		if c == 0x00 {
			continue
		}
		out = append(out, c)
	}
	return string(out)
}

// writeSSEData 以多行 data: 形式写入事件，保留换行（前端 EventSource 自动拼接）。
func writeSSEData(w io.Writer, data string) {
	if strings.HasPrefix(data, "event:") {
		// 已是完整事件（closed / error），直接写。
		_, _ = io.WriteString(w, data)
		return
	}
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSuffix(line, "\r")
		_, _ = fmt.Fprintf(w, "data: %s\n", line)
	}
	_, _ = io.WriteString(w, "\n")
}

func defaultDial(addr string) (transport, error) {
	conn, err := net.DialTimeout("udp", addr, sessionTimeout)
	if err != nil {
		return nil, err
	}
	return conn, nil
}

// ---- M4 DEC-M4-04 第 2 层：SetBootPxeOnce（仅在文件末尾追加，不改既有代码）----

// BootResult 为脱敏结果：Status(ok|fail) / Detail(T-xx 或固定文案)，
// 绝不含口令 / 密文 / username / BMC 原文。
type BootResult struct {
	Status string
	Detail string
}

// SetBootPxeOnce 复用既有 openConn 的凭据内部化（解密 → 构造认证头 → 逐字节
// clear），对返回的 Client 做类型断言；断言失败 → 能力未就绪 → 内部码（web
// 经 pxe 归一 T-82）。M4 自身零凭据解密调用点。
func (s *Service) SetBootPxeOnce(id int64) (BootResult, error) {
	start := time.Now()
	c, err := s.openConn(id)
	if err != nil {
		code := AsCode(err)
		s.logOp("boot_pxe_once", id, "", code, start)
		return BootResult{Status: "fail", Detail: code}, err
	}
	defer c.Close()
	setter, ok := c.(BootDevSetter)
	if !ok {
		// 老 fakeClient 未实现独立能力接口：明示「未就绪」，不 panic、不编造能力。
		s.logOp("boot_pxe_once", id, "", CodeCompletion, start)
		return BootResult{Status: "fail", Detail: CodeCompletion}, newErr(CodeCompletion)
	}
	if berr := setter.SetBootDevPxeOnce(); berr != nil {
		code := AsCode(berr)
		s.logOp("boot_pxe_once", id, "", code, start)
		return BootResult{Status: "fail", Detail: code}, berr
	}
	s.logOp("boot_pxe_once", id, "", "ok", start)
	return BootResult{Status: "ok", Detail: "ok"}, nil
}

// SetBootHddOnce 把「下一次启动设备」设为硬盘（一次性，不改持久启动顺序）。
// 与 SetBootPxeOnce 同一形态：openConn → 能力断言 → 下发 → 读回确认。
// 读回值不是 hdd 时按操作失败处理（T-58），绝不把"已下发"当成"已生效"。
func (s *Service) SetBootHddOnce(id int64) (BootResult, error) {
	start := time.Now()
	c, err := s.openConn(id)
	if err != nil {
		code := AsCode(err)
		s.logOp("boot_hdd_once", id, "", code, start)
		return BootResult{Status: "fail", Detail: code}, err
	}
	defer c.Close()
	setter, ok := c.(BootDevOnce)
	if !ok {
		s.logOp("boot_hdd_once", id, "", CodeCompletion, start)
		return BootResult{Status: "fail", Detail: CodeCompletion}, newErr(CodeCompletion)
	}
	if berr := setter.SetBootDevOnce("hdd"); berr != nil {
		code := AsCode(berr)
		s.logOp("boot_hdd_once", id, "", code, start)
		return BootResult{Status: "fail", Detail: code}, berr
	}
	got, rerr := setter.BootDev()
	if rerr != nil {
		code := AsCode(rerr)
		s.logOp("boot_hdd_once", id, "", code, start)
		return BootResult{Status: "fail", Detail: code}, rerr
	}
	if got != "hdd" {
		s.logOp("boot_hdd_once", id, "", CodeCompletion, start)
		return BootResult{Status: "fail", Detail: CodeCompletion}, newErr(CodeCompletion)
	}
	s.logOp("boot_hdd_once", id, "", "ok", start)
	return BootResult{Status: "ok", Detail: "ok"}, nil
}
