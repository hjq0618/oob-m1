// profile.go —— M3 Redfish 的 DMTF 标准资源路径 + JSON→结构化结果的抽取适配层。
//
// 设计：Profile 把「厂商差异」收敛到一处。realClient 只负责 HTTP/JSON 往返与错误
// 归一化，所有字段抽取交给 Profile。DMTF 响应字段缺失、nil、类型不符一律容错
// （返回空串 / "na" / 空切片），绝不 panic、绝不越界、绝不回显 BMC 响应体。
//
// 仅依赖标准库，零新增 Go 模块依赖。结果模型全部复用 client.go，不重复定义。
package redfish

import (
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"
)

const serviceRootPath = "/redfish/v1"

// Profile —— 资源路径构造 + DMTF JSON 抽取。可替换实现以适配厂商私有路径/字段。
type Profile interface {
	ServiceRoot() string                 // "/redfish/v1"
	System(id string) string             // "/redfish/v1/Systems/{id}"
	Chassis(id string) string            // "/redfish/v1/Chassis/{id}"
	Thermal(chassisID string) string     // "/redfish/v1/Chassis/{id}/Thermal"
	LogService(systemID string) string   // "/redfish/v1/Systems/{id}/LogServices/Log1/Entries"
	VirtualMedia(systemID string) string // "/redfish/v1/Systems/{id}/VirtualMedia"
	UpdateService() string               // "/redfish/v1/UpdateService"
	ExtractPowerState(m map[string]any) string
	ExtractTemperatures(m map[string]any) []ThermalReading
	ExtractLogs(m map[string]any) []LogEntry
	ExtractInventory(m map[string]any) []InventoryItem
	ExtractVMedia(m map[string]any) []VirtualMediaEntry
	ExtractFirmware(m map[string]any) []FirmwareEntry
}

// defaultProfile —— DMTF 标准实现（值类型，无状态，可安全共享）。
type defaultProfile struct{}

var _ Profile = defaultProfile{}

// DefaultProfile 返回 DMTF 标准 Profile。
func DefaultProfile() Profile { return defaultProfile{} }

// seg 把资源 id 编码为单个 URL 路径段，避免 id 中的 '/'、'?' 等造成路径注入。
// 常见 id（System.Embedded.1 / 1 / Cd）经 PathEscape 后逐字不变。
func seg(id string) string { return url.PathEscape(strings.TrimSpace(id)) }

func (defaultProfile) ServiceRoot() string { return serviceRootPath }
func (defaultProfile) System(id string) string {
	return serviceRootPath + "/Systems/" + seg(id)
}
func (defaultProfile) Chassis(id string) string {
	return serviceRootPath + "/Chassis/" + seg(id)
}
func (defaultProfile) Thermal(chassisID string) string {
	return serviceRootPath + "/Chassis/" + seg(chassisID) + "/Thermal"
}
func (defaultProfile) LogService(systemID string) string {
	return serviceRootPath + "/Systems/" + seg(systemID) + "/LogServices/Log1/Entries"
}
func (defaultProfile) VirtualMedia(systemID string) string {
	return serviceRootPath + "/Systems/" + seg(systemID) + "/VirtualMedia"
}

// VMediaPathCandidates 给未识别厂商用的双路径回退：DMTF 允许虚拟媒体挂在 Systems 或 Managers，
// 单路径硬赌一侧会在只实现另一侧的 BMC 上直接失败。默认仍以 DMTF 的 Systems 侧优先。
func (defaultProfile) VMediaPathCandidates(systemID, managerID string) []string {
	managersPath := serviceRootPath + "/Managers/" + seg(vmediaManagerID(managerID)) + "/VirtualMedia"
	return []string{serviceRootPath + "/Systems/" + seg(systemID) + "/VirtualMedia", managersPath}
}

var _ vmediaPathProvider = defaultProfile{}
func (defaultProfile) UpdateService() string { return serviceRootPath + "/UpdateService" }

// ---- 容错取字段的小工具（全部对 nil / 类型不符返回零值）----

func asString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func strField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	return asString(m[key])
}

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

// asSlice 兼容 encoding/json 产生的 []any 与手工构造的 []map[string]any。
func asSlice(v any) []any {
	switch x := v.(type) {
	case []any:
		return x
	case []map[string]any:
		out := make([]any, 0, len(x))
		for _, e := range x {
			out = append(out, e)
		}
		return out
	default:
		return nil
	}
}

func sliceField(m map[string]any, key string) []any {
	if m == nil {
		return nil
	}
	return asSlice(m[key])
}

// collection 取第一个非空集合（Members 优先，其次厂商别名）。
func collection(m map[string]any, keys ...string) []any {
	for _, k := range keys {
		if arr := sliceField(m, k); len(arr) > 0 {
			return arr
		}
	}
	return nil
}

func hasAny(m map[string]any, keys ...string) bool {
	if m == nil {
		return false
	}
	for _, k := range keys {
		if _, ok := m[k]; ok {
			return true
		}
	}
	return false
}

// scalarString 把标量收敛为展示字符串；nil / 复合类型 / bool → ""（类型不符不 panic）。
func scalarString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(x), 'f', -1, 32)
	case int:
		return strconv.Itoa(x)
	case int32:
		return strconv.FormatInt(int64(x), 10)
	case int64:
		return strconv.FormatInt(x, 10)
	case json.Number:
		return x.String()
	default:
		return ""
	}
}

func boolField(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	switch v := m[key].(type) {
	case bool:
		return v
	case string:
		b, err := strconv.ParseBool(strings.TrimSpace(v))
		return err == nil && b
	case float64:
		return v != 0
	default:
		return false
	}
}

// stringSlice 把字符串数组收敛为逗号分隔串；也兼容直接给字符串。
func stringSlice(v any) string {
	if arr := asSlice(v); len(arr) > 0 {
		parts := make([]string, 0, len(arr))
		for _, e := range arr {
			if s := scalarString(e); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, ",")
	}
	return asString(v)
}

// healthOf 从 Status.Health / Status 字符串 / 顶层 Health 取健康值，缺失→""。
func healthOf(m map[string]any) string {
	if m == nil {
		return ""
	}
	if st, ok := m["Status"]; ok {
		if s := asString(st); s != "" {
			return s
		}
		if sm := asMap(st); sm != nil {
			if s := asString(sm["Health"]); s != "" {
				return s
			}
		}
	}
	if s := asString(m["Health"]); s != "" {
		return s
	}
	if hr := asMap(m["HealthRollup"]); hr != nil {
		return asString(hr["Health"])
	}
	return ""
}

// normThermal —— ThermalReading.Status：ok | warn | crit | na。
func normThermal(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "ok", "healthy", "enabled", "normal":
		return "ok"
	case "warning", "warn", "degraded":
		return "warn"
	case "critical", "crit", "error", "failed", "failure":
		return "crit"
	default:
		return "na"
	}
}

// normDisplayStatus —— InventoryItem / FirmwareEntry / ThermalResult.Health：OK | Warning | Critical | na。
func normDisplayStatus(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "ok", "healthy", "enabled", "normal":
		return "OK"
	case "warning", "warn", "degraded":
		return "Warning"
	case "critical", "crit", "error", "failed", "failure":
		return "Critical"
	default:
		return "na"
	}
}

// normSeverity —— LogEntry.Severity；未知值保留厂商原文（仅展示），缺失→"na"。
func normSeverity(s string) string {
	v := strings.TrimSpace(s)
	switch strings.ToLower(v) {
	case "":
		return "na"
	case "ok":
		return "OK"
	case "warning", "warn":
		return "Warning"
	case "critical", "crit":
		return "Critical"
	default:
		return v
	}
}

// lastODataSegment 从 @odata.id 取末段作为资源 ID。
func lastODataSegment(s string) string {
	if s == "" {
		return ""
	}
	if i := strings.LastIndex(strings.TrimRight(s, "/"), "/"); i >= 0 {
		return strings.TrimRight(s, "/")[i+1:]
	}
	return s
}

// typeFromOData 从 "#ComputerSystem.v1_0_0.ComputerSystem" 取 "ComputerSystem"。
func typeFromOData(s string) string {
	if s == "" {
		return ""
	}
	if i := strings.LastIndex(s, "."); i >= 0 && i+1 < len(s) {
		return s[i+1:]
	}
	return s
}

// ---- Extract* —— 全部返回非 nil 空切片，绝不 panic ----

func (defaultProfile) ExtractPowerState(m map[string]any) string {
	return strField(m, "PowerState")
}

func (defaultProfile) ExtractTemperatures(m map[string]any) []ThermalReading {
	out := make([]ThermalReading, 0)
	for _, raw := range sliceField(m, "Temperatures") {
		mm := asMap(raw)
		if mm == nil {
			continue // 元素类型不符，跳过
		}
		out = append(out, ThermalReading{
			Name:           strField(mm, "Name"),
			ReadingCelsius: scalarString(mm["ReadingCelsius"]),
			Status:         normThermal(healthOf(mm)),
		})
	}
	return out
}

func (defaultProfile) ExtractLogs(m map[string]any) []LogEntry {
	out := make([]LogEntry, 0)
	for _, raw := range collection(m, "Members", "Entries") {
		mm := asMap(raw)
		if mm == nil {
			continue
		}
		id := strField(mm, "Id")
		if id == "" {
			id = strField(mm, "ID")
		}
		if id == "" {
			id = lastODataSegment(strField(mm, "@odata.id"))
		}
		out = append(out, LogEntry{
			ID:       id,
			Severity: normSeverity(strField(mm, "Severity")),
			Created:  strField(mm, "Created"),
			Message:  strField(mm, "Message"),
		})
	}
	return out
}

func (defaultProfile) ExtractInventory(m map[string]any) []InventoryItem {
	out := make([]InventoryItem, 0)
	// 资源本体（System / Chassis / Processor …）：Name / Model / SerialNumber / Status.Health。
	name := strField(m, "Name")
	model := strField(m, "Model")
	serial := strField(m, "SerialNumber")
	if name != "" || model != "" || serial != "" {
		out = append(out, InventoryItem{
			Name:   name,
			Type:   typeFromOData(strField(m, "@odata.type")),
			Model:  model,
			Serial: serial,
			Status: normDisplayStatus(healthOf(m)),
		})
	}
	// 常见硬件集合；Members 为通用集合。纯 @odata.id 引用（全空）跳过，避免空行。
	colls := []struct{ key, typ string }{
		{"Members", ""},
		{"Processors", "Processor"},
		{"Memory", "Memory"},
		{"Drives", "Drive"},
		{"NetworkAdapters", "NetworkAdapter"},
		{"PCIeDevices", "PCIeDevice"},
		{"Storage", "Storage"},
		{"EthernetInterfaces", "NetworkAdapter"},
		{"SimpleStorage", "Storage"},
	}
	for _, c := range colls {
		for _, raw := range sliceField(m, c.key) {
			mm := asMap(raw)
			if mm == nil {
				continue
			}
			typ := c.typ
			if typ == "" {
				typ = typeFromOData(strField(mm, "@odata.type"))
			}
			item := InventoryItem{
				Name:   strField(mm, "Name"),
				Type:   typ,
				Model:  strField(mm, "Model"),
				Serial: strField(mm, "SerialNumber"),
				Status: normDisplayStatus(healthOf(mm)),
			}
			if item.Name == "" && item.Model == "" && item.Serial == "" && item.Status == "na" {
				continue
			}
			out = append(out, item)
		}
	}
	return out
}

func vmediaFrom(mm map[string]any) VirtualMediaEntry {
	id := strField(mm, "Id")
	if id == "" {
		id = strField(mm, "ID")
	}
	if id == "" {
		id = lastODataSegment(strField(mm, "@odata.id"))
	}
	image := strField(mm, "Image")
	if image == "" {
		image = strField(mm, "ImageURI")
	}
	name := strField(mm, "Name")
	if name == "" {
		// 多数国内 BMC（iBMC/XCC/iDRAC 的 CD 成员）只回 ID 与 Image，Name 为空；
		// 直接渲染会得到一条没有名字的行。这里用镜像 URI 的文件名兜底，
		// 仍取不到就留空，由模板显示「未知介质」——不编造「Virtual CD」之类的名字。
		name = imageBaseName(image)
	}
	return VirtualMediaEntry{
		ID:           id,
		Name:         name,
		Inserted:     boolField(mm, "Inserted"),
		ImageURI:     image,
		ConnectedVia: strField(mm, "ConnectedVia"),
		MediaTypes:   stringSlice(mm["MediaTypes"]),
		MediaType:    vmediaTypeOf(mm, image),
	}
}

// imageBaseName 从镜像 URI 取展示文件名：去掉查询串/片段与百分号编码，
// 只保留最后一段。非 URL 形态（共享路径等）同样取最后一段。
func imageBaseName(uri string) string {
	uri = strings.TrimSpace(uri)
	if uri == "" {
		return ""
	}
	if i := strings.IndexAny(uri, "?#"); i >= 0 {
		uri = uri[:i]
	}
	uri = strings.TrimRight(uri, "/")
	if i := strings.LastIndexByte(uri, '/'); i >= 0 {
		uri = uri[i+1:]
	}
	if i := strings.LastIndexByte(uri, '\\'); i >= 0 {
		uri = uri[i+1:]
	}
	if dec, err := url.PathUnescape(uri); err == nil {
		uri = dec
	}
	return strings.TrimSpace(uri)
}

// vmediaTypeOf 取「当前插入介质的类型」：优先 BMC 明示的 InsertedMediaType，
// 其次 MediaType（部分厂商用单值字符串），都没有时按镜像后缀推断。
// 推断只覆盖能确定的两种（.iso→CD/DVD、.img/.dsk→USBStick），其余留空，
// 由模板回退到 MediaTypes 或「CD-ROM」，不做无依据的猜测。
func vmediaTypeOf(mm map[string]any, image string) string {
	if v := strField(mm, "InsertedMediaType"); v != "" {
		return v
	}
	if v := strField(mm, "MediaType"); v != "" {
		return v
	}
	lower := strings.ToLower(imageBaseName(image))
	switch {
	case strings.HasSuffix(lower, ".iso"):
		return "CD/DVD"
	case strings.HasSuffix(lower, ".img"), strings.HasSuffix(lower, ".dsk"):
		return "USBStick"
	}
	return ""
}

// VMediaMemberRefs 取虚拟介质集合里每个成员的 @odata.id（引用形态）。
func VMediaMemberRefs(m map[string]any) []string {
	arr := collection(m, "Members", "Media", "VirtualMedia")
	out := make([]string, 0, len(arr))
	for _, raw := range arr {
		mm := asMap(raw)
		if mm == nil {
			continue
		}
		if ref := strField(mm, "@odata.id"); ref != "" {
			out = append(out, ref)
		}
	}
	return out
}

// IsRefOnlyCollection 判断集合成员是否只有 @odata.id 引用（DMTF 默认形态）。
// 这种形态下集合响应本身不含 Inserted/Image/Name，必须逐成员取详情才能展示真实状态。
func IsRefOnlyCollection(m map[string]any) bool {
	arr := collection(m, "Members", "Media", "VirtualMedia")
	return refOnly(arr)
}

// MembersRefOnly 判断 Members 是否全为纯 @odata.id 引用（供固件清单等通用集合复用）。
func MembersRefOnly(m map[string]any) bool {
	return refOnly(collection(m, "Members", "FirmwareInventory", "Entries"))
}

// MemberRefs 取集合 Members 里每个成员的 @odata.id。
func MemberRefs(m map[string]any) []string {
	arr := collection(m, "Members", "FirmwareInventory", "Entries")
	out := make([]string, 0, len(arr))
	for _, raw := range arr {
		if mm := asMap(raw); mm != nil {
			if ref := strField(mm, "@odata.id"); ref != "" {
				out = append(out, ref)
			}
		}
	}
	return out
}

// refOnly：成员非空且每个都只有 @odata.id 一个键。
func refOnly(arr []any) bool {
	if len(arr) == 0 {
		return false
	}
	for _, raw := range arr {
		mm := asMap(raw)
		if mm == nil || len(mm) != 1 || strField(mm, "@odata.id") == "" {
			return false
		}
	}
	return true
}

func (defaultProfile) ExtractVMedia(m map[string]any) []VirtualMediaEntry {
	out := make([]VirtualMediaEntry, 0)
	arr := collection(m, "Members", "Media", "VirtualMedia")
	if len(arr) == 0 {
		// 单个 VirtualMedia 资源本体（非集合响应）。
		if hasAny(m, "Id", "ID", "Name", "Inserted", "Image", "ImageURI", "MediaTypes", "ConnectedVia") {
			out = append(out, vmediaFrom(m))
		}
		return out
	}
	for _, raw := range arr {
		if mm := asMap(raw); mm != nil {
			out = append(out, vmediaFrom(mm))
		}
	}
	return out
}

func firmwareFrom(mm map[string]any) FirmwareEntry {
	id := strField(mm, "Id")
	if id == "" {
		id = strField(mm, "ID")
	}
	if id == "" {
		id = lastODataSegment(strField(mm, "@odata.id"))
	}
	return FirmwareEntry{
		ID:      id,
		Name:    strField(mm, "Name"),
		Version: strField(mm, "Version"),
		Status:  normDisplayStatus(healthOf(mm)),
	}
}

func (defaultProfile) ExtractFirmware(m map[string]any) []FirmwareEntry {
	out := make([]FirmwareEntry, 0)
	arr := collection(m, "Members", "FirmwareInventory", "Entries")
	if len(arr) == 0 {
		if hasAny(m, "Id", "ID", "Name", "Version") {
			out = append(out, firmwareFrom(m))
		}
		return out
	}
	for _, raw := range arr {
		if mm := asMap(raw); mm != nil {
			out = append(out, firmwareFrom(mm))
		}
	}
	return out
}

// ParseJSONMap 把一个 JSON 对象解析为 map[string]any，供离线单测直接验证抽取容错。
// 非对象 / null / 数组 / 非法 JSON 一律返回 error（由调用方归一化为 CodeParse）。
func ParseJSONMap(b []byte) (map[string]any, error) {
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	if m == nil {
		return nil, errors.New("redfish: response is not a JSON object")
	}
	return m, nil
}
