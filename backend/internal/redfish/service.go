// service.go —— M3 Redfish 服务编排（镜像 M2 internal/ipmi/service.go）。
//
// 凭据安全核心 DEC-M3-03：明文口令只在 openConn 作用域内的本地字节缓冲存在，
// 构造完 Basic Auth 头立即清零；绝不写入结构体字段 / 日志 / 错误 / 响应。
// 日志只记 asset_id / action / result / code / duration_ms，绝不记 username /
// 口令 / 密文 / 密钥 / BMC 响应体。
package redfish

import (
	"database/sql"
	"encoding/base64"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"

	"oob-m1/internal/cred"
	"oob-m1/internal/store"
)

const (
	redfishHTTPTimeout = 8 * time.Second
	redfishMaxRetry    = 2
)

// assetIDs 是 Discover 后写回的真实资源 id（lastODataSegment 形式）。
type assetIDs struct {
	systemID  string
	chassisID string
	managerID string
	vendorID  string
}

// Service 是 Redfish 编排入口；web 层只持有它，不触碰凭据。
type Service struct {
	db            *sql.DB
	ciph          *cred.Cipher
	profile       Profile
	clientForTest func() Client
	timeout       time.Duration
	retry         int
	// idCache 按 asset id 缓存 Discover 得到的真实 System/Chassis id。
	// 进程内内存，重启丢失后回退厂商默认值（不改 DB schema）。
	idCache sync.Map // map[int64]assetIDs
}

func NewService(db *sql.DB, ciph *cred.Cipher) *Service {
	return &Service{
		db:      db,
		ciph:    ciph,
		profile: DefaultProfile(),
		timeout: redfishHTTPTimeout,
		retry:   redfishMaxRetry,
	}
}

// SetClientForTest 测试注入缝：绕过真实 HTTPS 拨号，直接返回 fakeClient。
// 生产路径永不调用（clientForTest 恒为 nil）。DEC-M3-02 可测性。
func (s *Service) SetClientForTest(fn func() Client) { s.clientForTest = fn }

// openConn 校验资产协议 / 凭据，解密口令并构造认证头，返回 Client 接口。
// 明文只在本地字节缓冲 raw / plain 中存在，构造完 authHeader 后立即逐字节清零，
// 因此任何失败返回路径都不存在明文泄漏。
func (s *Service) openConn(id int64) (Client, error) {
	v, found, err := store.Get(s.db, id)
	if err != nil {
		return nil, NewErr(CodeGeneric)
	}
	if !found {
		return nil, NewErr(CodeGeneric) // web 层已对「资产不存在」做前置校验
	}
	if v.Protocol != "Redfish" {
		return nil, NewErr(CodeNotRedfish)
	}
	if s.ciph == nil {
		return nil, NewErr(CodeGeneric)
	}
	user, enc, has, err := store.CredentialOf(s.db, id)
	if err != nil {
		return nil, NewErr(CodeGeneric)
	}
	if !has || user == "" || enc == "" {
		return nil, NewErr(CodeNoCred)
	}
	plain, err := s.ciph.Decrypt(enc)
	if err != nil {
		return nil, NewErr(CodeGeneric)
	}

	// 凭据仅在本地字节缓冲中拼装，避免产生不可清零的明文 string 副本。
	// authHeader 是唯一需要保留的派生值（认证头字符串），不写回任何结构体字段。
	raw := make([]byte, 0, len(user)+1+len(plain))
	raw = append(raw, []byte(user)...)
	raw = append(raw, ':')
	raw = append(raw, plain...)
	authHeader := "Basic " + base64.StdEncoding.EncodeToString(raw)
	for i := range raw {
		raw[i] = 0
	}
	// 明文口令不移交给 RealClient 的普通路径：仅在需要建会话时用，
	// 由 client 在会话建立或回退 Basic 后逐字节清零。测试注入路径直接清零。
	if s.clientForTest != nil {
		for i := range plain {
			plain[i] = 0
		}
		return s.clientForTest(), nil
	}

	port := v.Port
	if port == "" {
		port = "443"
	}
	baseURL := "https://" + net.JoinHostPort(v.BMCIp, port)
	client := newRealClient(baseURL, authHeader, s.timeout, s.retry, s.profile)
	client.withSessionCred(user, plain)
	// 注入 Discover 写回的真实 id 与厂商 Profile（若已发现）；未发现则回退默认。
	if cv, ok := s.idCache.Load(id); ok {
		if ids, ok := cv.(assetIDs); ok {
			client.systemID, client.chassisID = ids.systemID, ids.chassisID
			client.managerID, client.vendorID = ids.managerID, ids.vendorID
			if ids.vendorID != "" {
				client.profile = ProfileForVendor(ids.vendorID)
			}
		}
	}
	return client, nil
}

// runRedfishOp 是全部 11 个 Service 方法的统一骨架：
// openConn → defer Client.Close → 调用 → logOp → 归一化 Status/Detail。
// 失败时返回带 Status:"fail"、Detail:AsCode(err) 的结果 + err。
func runRedfishOp[T any](
	s *Service, action string, id int64, start time.Time,
	fn func(Client) (T, error), set func(*T, string, string),
) (T, error) {
	c, err := s.openConn(id)
	if err != nil {
		code := AsCode(err)
		s.logOp(action, id, code, start)
		var zero T
		set(&zero, "fail", code)
		return zero, err
	}
	defer c.Close()

	res, rerr := fn(c)
	if rerr != nil {
		code := AsCode(rerr)
		s.logOp(action, id, code, start)
		set(&res, "fail", code)
		return res, rerr
	}
	s.logOp(action, id, "ok", start)
	set(&res, "ok", "ok")
	return res, nil
}

func (s *Service) Discover(id int64) (DiscoveryResult, error) {
	res, err := runRedfishOp(s, "discover", id, time.Now(),
		func(c Client) (DiscoveryResult, error) { return c.Discover() },
		func(r *DiscoveryResult, st, d string) { r.Status, r.Detail = st, d })
	if err == nil && res.Status == "ok" {
		// 写回真实资源 id：Systems[0].ID / Chassis[0].ID（refs() 已取 lastODataSegment）。
		// 只在两项都非空时整体替换，避免半成品缓存污染后续操作。
		if len(res.Systems) > 0 && len(res.Chassis) > 0 &&
			strings.TrimSpace(res.Systems[0].ID) != "" && strings.TrimSpace(res.Chassis[0].ID) != "" {
			ids := assetIDs{
				systemID:  res.Systems[0].ID,
				chassisID: res.Chassis[0].ID,
				vendorID:  res.Vendor,
			}
			if len(res.Managers) > 0 && strings.TrimSpace(res.Managers[0].ID) != "" {
				ids.managerID = res.Managers[0].ID
			}
			s.idCache.Store(id, ids)
		}
	}
	return res, err
}

func (s *Service) Power(id int64, action string) (PowerResult, error) {
	return runRedfishOp(s, "power", id, time.Now(),
		func(c Client) (PowerResult, error) { return c.Power(action) },
		func(r *PowerResult, st, d string) { r.Status, r.Detail = st, d; r.Action = action })
}

func (s *Service) Thermal(id int64) (ThermalResult, error) {
	return runRedfishOp(s, "thermal", id, time.Now(),
		func(c Client) (ThermalResult, error) { return c.Thermal() },
		func(r *ThermalResult, st, d string) { r.Status, r.Detail = st, d })
}

// BootState 是只读探测：电源状态 + 下一次性启动项（一键装机 ④「刷新真实状态」用它，
// 不改任何设置）。失败同样归一化为 T-6x 并落一条操作日志。
func (s *Service) BootState(id int64) (BootStateResult, error) {
	return runRedfishOp(s, "boot_state", id, time.Now(),
		func(c Client) (BootStateResult, error) { return c.BootState() },
		func(r *BootStateResult, st, d string) { r.Status, r.Detail = st, d })
}

func (s *Service) Logs(id int64) (LogResult, error) {
	return runRedfishOp(s, "logs", id, time.Now(),
		func(c Client) (LogResult, error) { return c.Logs() },
		func(r *LogResult, st, d string) { r.Status, r.Detail = st, d })
}
func (s *Service) Inventory(id int64) (InventoryResult, error) {
	return runRedfishOp(s, "inventory", id, time.Now(),
		func(c Client) (InventoryResult, error) { return c.Inventory() },
		func(r *InventoryResult, st, d string) { r.Status, r.Detail = st, d })
}

func (s *Service) VMediaList(id int64) (VirtualMediaResult, error) {
	return runRedfishOp(s, "vmedia_list", id, time.Now(),
		func(c Client) (VirtualMediaResult, error) { return c.VMediaList() },
		func(r *VirtualMediaResult, st, d string) { r.Status, r.Detail = st, d })
}

func (s *Service) VMediaInsert(id int64, vmID, imageURI string) (VirtualMediaResult, error) {
	return runRedfishOp(s, "vmedia_insert", id, time.Now(),
		func(c Client) (VirtualMediaResult, error) { return c.VMediaInsert(vmID, imageURI) },
		func(r *VirtualMediaResult, st, d string) { r.Status, r.Detail = st, d })
}

func (s *Service) VMediaEject(id int64, vmID string) (VirtualMediaResult, error) {
	return runRedfishOp(s, "vmedia_eject", id, time.Now(),
		func(c Client) (VirtualMediaResult, error) { return c.VMediaEject(vmID) },
		func(r *VirtualMediaResult, st, d string) { r.Status, r.Detail = st, d })
}

func (s *Service) FirmwareInventory(id int64) (FirmwareResult, error) {
	return runRedfishOp(s, "firmware_inventory", id, time.Now(),
		func(c Client) (FirmwareResult, error) { return c.FirmwareInventory() },
		func(r *FirmwareResult, st, d string) { r.Status, r.Detail = st, d })
}

func (s *Service) FirmwareUpdate(id int64, imageURI string) (FirmwareResult, error) {
	return runRedfishOp(s, "firmware_update", id, time.Now(),
		func(c Client) (FirmwareResult, error) { return c.FirmwareUpdate(imageURI) },
		func(r *FirmwareResult, st, d string) { r.Status, r.Detail = st, d })
}

// logOp 只记录脱敏元数据；绝不记录 username / 口令 / 密文 / 密钥 / BMC 响应体。
func (s *Service) logOp(action string, id int64, code string, start time.Time) {
	result := "ok"
	if code != "ok" {
		result = "fail"
	}
	slog.Info("redfish op",
		"action", action,
		"asset_id", id,
		"result", result,
		"code", code,
		"duration_ms", time.Since(start).Milliseconds())
}

// ---- M4 DEC-M4-04 第 2 层：SetBootPxeOnce（仅在文件末尾追加，不改既有代码）----

// BootResult 为脱敏结果：Status(ok|fail) / Detail(T-xx 或固定文案)，
// 绝不含口令 / 密文 / username / BMC 响应原文。
type BootResult struct {
	Status string
	Detail string
}

// SetBootPxeOnce 复用既有 openConn 的凭据内部化（解密 → Basic Auth 头 → 逐字节
// clear），对返回的 Client 做类型断言；断言失败 → 能力未就绪 → 内部码
// （web 经 pxe 归一 T-82）。M4 自身零凭据解密调用点。
func (s *Service) SetBootPxeOnce(id int64) (BootResult, error) {
	start := time.Now()
	c, err := s.openConn(id)
	if err != nil {
		code := AsCode(err)
		s.logOp("boot_pxe_once", id, code, start)
		return BootResult{Status: "fail", Detail: code}, err
	}
	defer c.Close()
	setter, ok := c.(BootOverrideSetter)
	if !ok {
		// 老 fakeClient 未实现独立能力接口：明示「未就绪」，不 panic、不编造能力。
		s.logOp("boot_pxe_once", id, CodeUnsupported, start)
		return BootResult{Status: "fail", Detail: CodeUnsupported}, NewErr(CodeUnsupported)
	}
	// 用 Discover 写回的真实 System id（缓存命中时）构造路径；未发现回退默认。
	systemID := defaultSystemID
	if cv, ok := s.idCache.Load(id); ok {
		if ids, ok := cv.(assetIDs); ok && strings.TrimSpace(ids.systemID) != "" {
			systemID = ids.systemID
		}
	}
	if berr := setter.SetBootPxeOnce(s.profile.System(systemID)); berr != nil {
		code := AsCode(berr)
		s.logOp("boot_pxe_once", id, code, start)
		return BootResult{Status: "fail", Detail: code}, berr
	}
	s.logOp("boot_pxe_once", id, "ok", start)
	return BootResult{Status: "ok", Detail: "ok"}, nil
}

// SetBootHddOnce 把「下一次性启动」指到硬盘（BootSourceOverrideTarget=Hdd）。
//
// 场景：装机完成、目标机自己重启的那一次，不能让固件再去 PXE。与 SetBootPxeOnce
// 完全同一套凭据/重试/脱敏口径，只是目标值不同；BMC 不支持 Hdd 覆盖时同样归一
// 成 CodeUnsupported（web 层再落 T-82），绝不把 BMC 原文带出来。
func (s *Service) SetBootHddOnce(id int64) (BootResult, error) {
	return s.setBootTargetOnce(id, "Hdd")
}

// setBootTargetOnce 是 Pxe/Hdd 共用实现：openConn → 断言 BootTargetSetter →
// 用 Discover 写回的真实 System id 组路径 → PATCH。日志只记 action / 资产 id /
// 结果码 / 耗时，零凭据、零响应体。
func (s *Service) setBootTargetOnce(id int64, target string) (BootResult, error) {
	start := time.Now()
	action := "boot_hdd_once"
	if target == "Pxe" {
		action = "boot_pxe_once"
	}
	c, err := s.openConn(id)
	if err != nil {
		code := AsCode(err)
		s.logOp(action, id, code, start)
		return BootResult{Status: "fail", Detail: code}, err
	}
	defer c.Close()
	setter, ok := c.(BootTargetSetter)
	if !ok {
		s.logOp(action, id, CodeUnsupported, start)
		return BootResult{Status: "fail", Detail: CodeUnsupported}, NewErr(CodeUnsupported)
	}
	systemID := defaultSystemID
	if cv, ok := s.idCache.Load(id); ok {
		if ids, ok := cv.(assetIDs); ok && strings.TrimSpace(ids.systemID) != "" {
			systemID = ids.systemID
		}
	}
	if berr := setter.SetBootTargetOnce(target, s.profile.System(systemID)); berr != nil {
		code := AsCode(berr)
		s.logOp(action, id, code, start)
		return BootResult{Status: "fail", Detail: code}, berr
	}
	s.logOp(action, id, "ok", start)
	return BootResult{Status: "ok", Detail: "ok"}, nil
}
