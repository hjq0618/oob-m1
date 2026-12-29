// realclient.go —— M3 Redfish 真实 REST 客户端（纯标准库，零新增依赖）。
//
// 只持有「认证头字符串」，绝不存明文口令；响应体只进解析器，绝不进日志/错误。
// httpClient.Transport 可在包内替换，供 httptest.Server 做离线往返单测。
//
// 安全：imageURI 仅做协议白名单校验后作为 JSON 字段交给 BMC，本工具绝不代 BMC
// 取回该 URI（防 SSRF / 凭据外带）。
package redfish

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	// 默认资源 id：厂商未走 Discover 点查时的 DMTF 常见值。
	defaultSystemID  = "System.Embedded.1"
	defaultChassisID = "1"

	maxResponseBytes = 4 << 20 // 4 MiB，防止 BMC 返回超大体打爆内存
	retryBackoff     = 200 * time.Millisecond
)

var _ Client = (*realClient)(nil)

// realClient 是无状态 REST 客户端；httpClient 字段可在包内测试里替换 Transport。
// systemID / chassisID 为 Discover 后写回的真实资源 id（lastODataSegment 形式）；
// 空则回退厂商常见默认值。仅进程内内存，重启丢失可接受（不改 DB schema）。
type realClient struct {
	httpClient *http.Client
	baseURL    string // 如 "https://10.0.0.1:443"
	authHeader string // 如 "Basic xxx"；只留认证头，绝不存明文口令
	profile    Profile
	retry      int // 瞬时错误的最大重试次数（不含首次）
	systemID   string
	chassisID  string
	managerID  string
	vendorID   string

	// 会话认证（session.go）：user/pass 仅在建会话前存在，成功后口令清零，
	// 只保留 token；token 为空则全程走 Basic。
	user      string
	pass      []byte
	token     string
	tokenURI  string
	sessTried bool
	sessMu    sync.Mutex
}

// systemIDOr / chassisIDOr：为空回退默认常量，确保未 Discover 的资产仍走 DMTF 常见路径。
func (c *realClient) systemIDOr() string {
	if c != nil && strings.TrimSpace(c.systemID) != "" {
		return c.systemID
	}
	return defaultSystemID
}

func (c *realClient) chassisIDOr() string {
	if c != nil && strings.TrimSpace(c.chassisID) != "" {
		return c.chassisID
	}
	return defaultChassisID
}

// managerIDOr 返回 Discover 缓存的 Manager id；未发现时用 "1"（多数国产 BMC 的取值）。
func (c *realClient) managerIDOr() string {
	if c != nil && strings.TrimSpace(c.managerID) != "" {
		return c.managerID
	}
	return "1"
}

// vmediaPaths 返回虚拟介质的候选路径（按 Profile 优先级），未提供扩展的 Profile
// 回落到 DMTF 标准单路径。国产 BMC 常见只在 Managers 侧实现，故必须支持回退。
func (c *realClient) vmediaPaths() []string {
	if p, ok := c.profile.(vmediaPathProvider); ok {
		if ps := p.VMediaPathCandidates(c.systemIDOr(), c.managerIDOr()); len(ps) > 0 {
			return ps
		}
	}
	return []string{c.profile.VirtualMedia(c.systemIDOr())}
}

func newRealClient(baseURL, authHeader string, timeout time.Duration, retry int, p Profile) *realClient {
	if timeout <= 0 {
		timeout = redfishHTTPTimeout
	}
	if retry < 0 {
		retry = 0
	}
	if p == nil {
		p = DefaultProfile()
	}
	client := &http.Client{Timeout: timeout}
	// 企业内网 BMC 多为自签证书：允许通过 OOB_REDFISH_CA_FILE 指定额外受信 CA（仅追加，不关闭校验）。
	if caFile := strings.TrimSpace(os.Getenv("OOB_REDFISH_CA_FILE")); caFile != "" {
		if pem, err := os.ReadFile(caFile); err == nil {
			pool, _ := x509.SystemCertPool()
			if pool == nil {
				pool = x509.NewCertPool()
			}
			if pool.AppendCertsFromPEM(pem) {
				client.Transport = &http.Transport{TLSClientConfig: &tls.Config{
					MinVersion: tls.VersionTLS12,
					RootCAs:    pool,
				}}
			}
		}
	}
	return &realClient{
		httpClient: client,
		baseURL:    strings.TrimRight(baseURL, "/"),
		authHeader: authHeader,
		profile:    p,
		retry:      retry,
	}
}

// fetchETag 在 PATCH 前先 GET 同一路径取响应 ETag；任何失败都返回空串，
// 让调用方退化为「无 If-Match 的 PATCH」（很多 BMC 不支持 ETag，不能阻断）。
// 响应体只读前 4KiB 后丢弃，绝不写入日志或错误信息。
func (c *realClient) fetchETag(path string) string {
	c.ensureSession()
	target := c.baseURL + path
	if !strings.HasPrefix(path, "/") {
		target = c.baseURL + "/" + path
	}
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		return ""
	}
	c.applyAuth(req)
	req.Header.Set("Accept", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return ""
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ""
	}
	return strings.TrimSpace(resp.Header.Get("ETag"))
}

// do 执行一次 REST 往返：构造请求、设置头、状态归一化、重试、JSON 解析。
// body == nil 时不发送请求体；2xx 且空体（如 204）视为成功空对象。
// PATCH 会先 GET 取 ETag 并带 If-Match（乐观并发），取不到则退化为无 If-Match。
// 响应体绝不写入日志或错误信息。
func (c *realClient) do(method, path string, body any) (map[string]any, error) {
	c.ensureSession()
	var bodyBytes []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, NewErr(CodeParse)
		}
		bodyBytes = b
	}
	target := c.baseURL + path
	if !strings.HasPrefix(path, "/") {
		target = c.baseURL + "/" + path
	}
	// 仅 PATCH 触发 ETag 预取；GET/POST 行为完全不变。
	var ifMatch string
	if method == http.MethodPatch {
		ifMatch = c.fetchETag(path)
	}

	var lastErr error
	for attempt := 0; attempt <= c.retry; attempt++ {
		if attempt > 0 {
			time.Sleep(retryBackoff) // 固定 200ms 退避
		}
		var rdr io.Reader
		if bodyBytes != nil {
			rdr = bytes.NewReader(bodyBytes) // 每次重试重建，避免已消费的 Reader
		}
		req, err := http.NewRequest(method, target, rdr)
		if err != nil {
			return nil, NewErr(CodeConnect)
		}
		c.applyAuth(req)
		req.Header.Set("Accept", "application/json")
		if bodyBytes != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if ifMatch != "" {
			req.Header.Set("If-Match", ifMatch)
		}

		resp, err := c.httpClient.Do(req)
		if err != nil {
			lastErr = transportErr(err)
			if isTransientCode(AsCode(lastErr)) {
				continue // 连接失败 / 超时才重试
			}
			return nil, lastErr
		}

		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
		_ = resp.Body.Close()
		if readErr != nil || len(raw) > maxResponseBytes {
			return nil, NewErr(CodeParse)
		}

		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			// 部分 BMC 接受建会话请求却不认 token（或 token 已过期）：401 时清掉 token
			// 并以 Basic 重试一次，避免整条链路因会话机制不可用而失败。
			if resp.StatusCode == http.StatusUnauthorized && c.token != "" {
				c.clearToken()
				attempt--
				continue
			}
			lastErr = statusErr(resp.StatusCode)
			if isTransientStatus(resp.StatusCode) {
				continue // 429 / 5xx（除 501、505）才重试
			}
			return nil, lastErr
		}

		// 2xx 空体：POST Action 常见 204 No Content，视为成功，不做 JSON 解码。
		if len(bytes.TrimSpace(raw)) == 0 {
			return map[string]any{}, nil
		}
		m, err := ParseJSONMap(raw)
		if err != nil {
			return nil, NewErr(CodeParse)
		}
		return m, nil
	}
	if lastErr == nil {
		lastErr = NewErr(CodeGeneric)
	}
	return nil, lastErr
}

// transportErr 把 net/http 传输错误归一化为 T-64（超时）/ T-62（连接失败）。
func transportErr(err error) error {
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return NewErr(CodeTimeout)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return NewErr(CodeTimeout)
	}
	return NewErr(CodeConnect)
}

func isTransientCode(code string) bool {
	return code == CodeTimeout || code == CodeConnect
}

// isTransientStatus：429 与 5xx（除 501 Not Implemented、505 HTTP Version Not Supported）。
func isTransientStatus(code int) bool {
	if code == http.StatusTooManyRequests {
		return true
	}
	return code >= 500 && code < 600 &&
		code != http.StatusNotImplemented &&
		code != http.StatusHTTPVersionNotSupported
}

// statusErr：401/403 → T-63；404 → T-66；其它非 2xx → T-66。
func statusErr(code int) error {
	switch code {
	case http.StatusUnauthorized, http.StatusForbidden:
		return NewErr(CodeAuth)
	case http.StatusNotFound:
		return NewErr(CodeUnsupported)
	default:
		return NewErr(CodeUnsupported)
	}
}

// validateImageURI 只放行 http/https 且必须带 Host；本工具绝不代 BMC 取回该 URI。
func validateImageURI(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return NewErr(CodeParse)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return NewErr(CodeParse)
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		return nil
	default:
		return NewErr(CodeParse)
	}
}

// ---- Client 接口的 11 个方法 ----

func (c *realClient) Discover() (DiscoveryResult, error) {
	m, err := c.do(http.MethodGet, c.profile.ServiceRoot(), nil)
	if err != nil {
		// 服务根不可达 / 非 2xx 一律 T-69，不回显底层 BMC 细节。
		return DiscoveryResult{Status: "fail", Detail: CodeNoServiceRoot}, NewErr(CodeNoServiceRoot)
	}
	version := strField(m, "RedfishVersion")
	systems := c.expandCollection(c.refs(m, "Systems"), "Systems")
	chassis := c.expandCollection(c.refs(m, "Chassis"), "Chassis")
	managers := c.expandCollection(c.refs(m, "Managers"), "Managers")
	// 无根：既无版本号也无任何资源集合。
	if version == "" && len(systems) == 0 && len(chassis) == 0 && len(managers) == 0 {
		return DiscoveryResult{Status: "fail", Detail: CodeNoServiceRoot}, NewErr(CodeNoServiceRoot)
	}
	// 厂商识别：优先 ServiceRoot 的 Oem，其次第一个 System 资源的 Model/Oem。
	v := DetectVendor(m)
	if v.ID == "" && len(systems) > 0 && strings.HasPrefix(systems[0].ODataID, "/") {
		if sys, err := c.do(http.MethodGet, systems[0].ODataID, nil); err == nil {
			v = DetectVendor(sys)
		}
	}
	if v.ID != "" {
		c.vendorID = v.ID
		c.profile = ProfileForVendor(v.ID)
	}
	return DiscoveryResult{
		Status: "ok", Detail: "ok", RedfishVersion: version,
		Systems: systems, Chassis: chassis, Managers: managers,
		Vendor: v.ID, VendorDisplay: v.Display,
	}, nil
}

// expandCollection：ServiceRoot 里的 Systems/Chassis/Managers 通常是「集合链接」，
// 其 lastODataSegment 是集合名（如 "Chassis"），直接当资源 id 会 404。
// 若唯一引用仍指向集合本身，则拉取该集合的 Members 展开为真实成员。
func (c *realClient) expandCollection(in []ResourceRef, key string) []ResourceRef {
	if len(in) != 1 {
		return in
	}
	ref := in[0]
	if !strings.EqualFold(ref.ID, key) {
		return in
	}
	path := ref.ODataID
	if path == "" || !strings.HasPrefix(path, "/") {
		return in
	}
	m, err := c.do(http.MethodGet, path, nil)
	if err != nil {
		return in
	}
	out := c.refs(m, "Members")
	if len(out) == 0 {
		return in
	}
	return out
}

// refs 解析集合键（单个 {"@odata.id":...}、数组或 Members 数组）为 ResourceRef。
func (c *realClient) refs(m map[string]any, key string) []ResourceRef {
	out := make([]ResourceRef, 0)
	v, ok := m[key]
	if !ok || v == nil {
		return out
	}
	add := func(x any) {
		mm := asMap(x)
		if mm == nil {
			return
		}
		oid := strField(mm, "@odata.id")
		id := lastODataSegment(oid)
		if id == "" {
			id = strField(mm, "Id")
		}
		if oid == "" && id == "" {
			return
		}
		name := strField(mm, "Name")
		if name == "" {
			name = key
		}
		out = append(out, ResourceRef{ID: id, Name: name, ODataID: oid})
	}
	if mm := asMap(v); mm != nil {
		add(mm)
		for _, x := range asSlice(mm["Members"]) {
			add(x)
		}
		return out
	}
	for _, x := range asSlice(v) {
		add(x)
	}
	return out
}

// resetTypes —— 系统枚举 → DMTF ResetType；用户输入不插值进任何文案。
var resetTypes = map[string]string{
	"on":       "On",
	"off":      "ForceOff",
	"cycle":    "ForceRestart",
	"reset":    "GracefulRestart",
	"forceoff": "ForceOff",
	"soft":     "GracefulShutdown",
}

func (c *realClient) Power(action string) (PowerResult, error) {
	rt, ok := resetTypes[strings.ToLower(strings.TrimSpace(action))]
	if !ok {
		return PowerResult{Action: action, Status: "fail", Detail: CodeParse}, NewErr(CodeParse)
	}
	path := c.profile.System(c.systemIDOr()) + "/Actions/ComputerSystem.Reset"
	if _, err := c.do(http.MethodPost, path, map[string]any{"ResetType": rt}); err != nil {
		code := AsCode(err)
		return PowerResult{Action: action, Status: "fail", Detail: code}, err
	}
	// 操作成功后回读系统电源状态；回读失败不影响「操作已下发」的结论。
	ps := "On"
	if sys, err := c.do(http.MethodGet, c.profile.System(c.systemIDOr()), nil); err == nil {
		if v := c.profile.ExtractPowerState(sys); v != "" {
			ps = v
		}
	}
	return PowerResult{Action: action, Status: "ok", Detail: "ok", CurrentPowerState: ps}, nil
}

func (c *realClient) Thermal() (ThermalResult, error) {
	sys, err := c.do(http.MethodGet, c.profile.System(c.systemIDOr()), nil)
	if err != nil {
		return ThermalResult{Status: "fail", Detail: AsCode(err)}, err
	}
	ps := c.profile.ExtractPowerState(sys)
	health := normDisplayStatus(healthOf(sys))
	th, err := c.do(http.MethodGet, c.profile.Thermal(c.chassisIDOr()), nil)
	if err != nil {
		return ThermalResult{Status: "fail", Detail: AsCode(err)}, err
	}
	if health == "na" {
		health = normDisplayStatus(healthOf(th))
	}
	return ThermalResult{
		Status: "ok", Detail: "ok", PowerState: ps, Health: health,
		Temperatures: c.profile.ExtractTemperatures(th),
	}, nil
}

func (c *realClient) Logs() (LogResult, error) {
	m, err := c.do(http.MethodGet, c.profile.LogService(c.systemIDOr()), nil)
	if err != nil {
		return LogResult{Status: "fail", Detail: AsCode(err)}, err
	}
	return LogResult{Status: "ok", Detail: "ok", Entries: c.profile.ExtractLogs(m)}, nil
}

func (c *realClient) Inventory() (InventoryResult, error) {
	sys, err := c.do(http.MethodGet, c.profile.System(c.systemIDOr()), nil)
	if err != nil {
		return InventoryResult{Status: "fail", Detail: AsCode(err)}, err
	}
	ch, err := c.do(http.MethodGet, c.profile.Chassis(c.chassisIDOr()), nil)
	if err != nil {
		return InventoryResult{Status: "fail", Detail: AsCode(err)}, err
	}
	items := append(c.profile.ExtractInventory(sys), c.profile.ExtractInventory(ch)...)
	return InventoryResult{Status: "ok", Detail: "ok", Items: items}, nil
}

func (c *realClient) VMediaList() (VirtualMediaResult, error) {
	var lastErr error = NewErr(CodeUnsupported)
	for _, p := range c.vmediaPaths() {
		m, err := c.do(http.MethodGet, p, nil)
		if err != nil {
			lastErr = err
			continue
		}
		entries := c.profile.ExtractVMedia(m)
		// DMTF 集合默认只给成员引用，不含 Inserted/Image/Name；不展开就会把
		// 「已挂载的 ISO」显示成空白行。逐成员补取详情，最多 16 个防病态 BMC。
		if IsRefOnlyCollection(m) {
			refs := VMediaMemberRefs(m)
			if len(refs) > 16 {
				refs = refs[:16]
			}
			expanded := make([]VirtualMediaEntry, 0, len(refs))
			for _, ref := range refs {
				if !strings.HasPrefix(ref, "/redfish/v1/") {
					continue
				}
				mm, errMem := c.do(http.MethodGet, ref, nil)
				if errMem != nil {
					continue
				}
				expanded = append(expanded, c.profile.ExtractVMedia(mm)...)
			}
			if len(expanded) > 0 {
				entries = expanded
			}
		}
		return VirtualMediaResult{Status: "ok", Detail: "ok", Media: entries}, nil
	}
	return VirtualMediaResult{Status: "fail", Detail: AsCode(lastErr)}, lastErr
}

func (c *realClient) VMediaInsert(vmID, imageURI string) (VirtualMediaResult, error) {
	// 协议白名单必须前置：非法 URI 一个请求都不发，也绝不代 BMC 取回该 URI。
	if err := validateImageURI(imageURI); err != nil {
		return VirtualMediaResult{Status: "fail", Detail: CodeParse}, err
	}
	for _, p := range c.vmediaPaths() {
		path := p + "/" + seg(vmID) + "/Actions/VirtualMedia.InsertMedia"
		if _, err := c.do(http.MethodPost, path, map[string]any{"Image": imageURI}); err != nil {
			continue
		}
		return VirtualMediaResult{
			Status: "ok", Detail: "ok",
			// 成功回执也要走同一条规范化：挂载后页面立刻重渲染这一行，
			// 若这里手拼 Entry，Name 与介质类型会是空的，与列表刷新后不一致。
			Media: []VirtualMediaEntry{vmediaFrom(map[string]any{
				"Id": vmID, "Inserted": true, "Image": imageURI, "ConnectedVia": "URI",
			})},
		}, nil
	}
	return VirtualMediaResult{Status: "fail", Detail: CodeVMedia}, NewErr(CodeVMedia)
}

func (c *realClient) VMediaEject(vmID string) (VirtualMediaResult, error) {
	for _, p := range c.vmediaPaths() {
		path := p + "/" + seg(vmID) + "/Actions/VirtualMedia.EjectMedia"
		if _, err := c.do(http.MethodPost, path, map[string]any{}); err != nil {
			continue
		}
		return VirtualMediaResult{
			Status: "ok", Detail: "ok",
			Media: []VirtualMediaEntry{vmediaFrom(map[string]any{
				"Id": vmID, "Inserted": false, "ConnectedVia": "URI",
			})},
		}, nil
	}
	return VirtualMediaResult{Status: "fail", Detail: CodeVMedia}, NewErr(CodeVMedia)
}

func (c *realClient) FirmwareInventory() (FirmwareResult, error) {
	m, err := c.do(http.MethodGet, c.profile.UpdateService()+"/FirmwareInventory", nil)
	if err != nil {
		return FirmwareResult{Status: "fail", Detail: AsCode(err)}, err
	}
	entries := c.profile.ExtractFirmware(m)
	// DMTF 集合默认只给成员引用，集合响应里没有 Name/Version/Status；不逐成员补取，
	// 页面就是一排只有 ID 的空行（实测 DMTF 官方 mockup 即此形态）。与 VirtualMedia
	// 同一处理：最多展开 16 个，单个失败跳过而不是整条清单失败。
	if MembersRefOnly(m) {
		refs := MemberRefs(m)
		if len(refs) > 16 {
			refs = refs[:16]
		}
		expanded := make([]FirmwareEntry, 0, len(refs))
		for _, ref := range refs {
			if !strings.HasPrefix(ref, "/redfish/v1/") {
				continue
			}
			mm, errMem := c.do(http.MethodGet, ref, nil)
			if errMem != nil {
				continue
			}
			expanded = append(expanded, c.profile.ExtractFirmware(mm)...)
		}
		if len(expanded) > 0 {
			entries = expanded
		}
	}
	return FirmwareResult{Status: "ok", Detail: "ok", Inventory: entries}, nil
}

func (c *realClient) FirmwareUpdate(imageURI string) (FirmwareResult, error) {
	if err := validateImageURI(imageURI); err != nil {
		return FirmwareResult{Status: "fail", Detail: CodeParse}, err
	}
	path := c.profile.UpdateService() + "/Actions/UpdateService.SimpleUpdate"
	if _, err := c.do(http.MethodPost, path, map[string]any{"ImageURI": imageURI}); err != nil {
		return FirmwareResult{Status: "fail", Detail: CodeFirmware}, NewErr(CodeFirmware)
	}
	return FirmwareResult{
		Status: "ok", Detail: "ok",
		Inventory: []FirmwareEntry{}, UpdateStatus: "Accepted",
	}, nil
}

// Close 尽力删除 Redfish 会话，并清零口令与 token；无状态时直接返回 nil。
func (c *realClient) Close() error {
	c.closeSession()
	c.clearToken()
	c.clearSessionPass()
	return nil
}
