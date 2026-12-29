// sdr.go —— IPMI SDR（Sensor Data Repository）真枚举。
//
// 流程：Get SDR Repository Info(0x0A/0x20) 取记录数 → Reserve SDR Repository(0x0A/0x22)
// 取保留 ID → 逐条 Get SDR(0x0A/0x23) 分片读取 → 解析记录头（5 字节）与记录体 →
// 对传感器类记录（0x01 Full / 0x02 Compact / 0x03 Event-Only）发
// Get Sensor Reading(0x04/0x2D) 取读数与状态。
//
// 解析容错：任何字段越界都返回零值并跳过该条，绝不 panic；记录类型不认识（0x11/0x12
// locator 等）直接忽略，不阻断后续记录。
package ipmi

import (
	"fmt"
	"strings"
)

const (
	netfnSDR        = 0x0A
	cmdSDRInfo      = 0x20
	cmdSDRReserve   = 0x22
	cmdSDRGet       = 0x23
	netfnSensorRead = 0x04
	cmdSensorRead   = 0x2D

	sdrReadChunk  = 0x20 // 单次 Get SDR 读取上限：超过 0x20 多数 BMC 回 0xCA（cannot return requested bytes）
	sdrMaxRecords = 128  // 防御性上限，避免异常 BMC 让循环失控
)

// sdrRepoInfo 是 Get SDR Repository Info 的归一化结果。
type sdrRepoInfo struct {
	Version byte
	Count   uint16
}

// parseSDRRepoInfo 解析响应数据：[0]=version，[1:3]=记录数（LE）。
func parseSDRRepoInfo(b []byte) sdrRepoInfo {
	if len(b) < 3 {
		return sdrRepoInfo{}
	}
	return sdrRepoInfo{Version: b[0], Count: uint16(b[1]) | uint16(b[2])<<8}
}

// parseSDRRecordHeader 解析 5 字节记录头：Id(2,LE)、Version、Type、DataLen。
func parseSDRRecordHeader(b []byte) (id uint16, typ byte, dataLen int, ok bool) {
	if len(b) < 5 {
		return 0, 0, 0, false
	}
	id = uint16(b[0]) | uint16(b[1])<<8
	return id, b[3], int(b[4]), true
}

// sensorRecordInfo 是传感器类记录的关键字段（绝对记录偏移，含 5 字节头）：
// 7=sensor number，12=sensor type（OpenIPMI lanserv 同口径）。
type sensorRecordInfo struct {
	Number uint8
	Type   uint8
	Name   string
}

// parseSensorRecord 只处理 0x01/0x02/0x03 三类传感器记录；其它类型返回 ok=false。
func parseSensorRecord(rec []byte) (sensorRecordInfo, bool) {
	if len(rec) < 14 {
		return sensorRecordInfo{}, false
	}
	typ := rec[3]
	if typ != 0x01 && typ != 0x02 && typ != 0x03 {
		return sensorRecordInfo{}, false
	}
	// 传感器编号与传感器类型的位置：Full/Compact 记录走 openipmi init_sensor_from_sdr
	// 的 sdr[7]=num、sdr[12]=sensor_type；Event-Only 记录固定区更短，sdr[7]=num 但
	// sensor_type 在 sdr[10]（其后 12..16 为事件读数类型与时间戳）。
	info := sensorRecordInfo{Number: rec[7], Type: rec[12]}
	if typ == 0x03 {
		info.Type = rec[10]
	}
	info.Name = sdrRecordName(rec)
	if info.Name == "" {
		info.Name = fmt.Sprintf("Sensor 0x%02X", info.Number)
	}
	return info, true
}

// sdrRecordName 取记录尾部的 ASCII ID 串。记录体长度 = 5 + Len，
// 三类记录的固定字段长度不同，ID 串紧跟在固定字段之后（仿真器 dump 实测校准）：
// 0x01 Full → 48 字节；0x02 Compact → 32 字节；0x03 Event-Only → 15 字节。
func sdrRecordName(rec []byte) string {
	if len(rec) < 5 {
		return ""
	}
	var off int
	switch rec[3] {
	case 0x01:
		off = 48
	case 0x02:
		off = 32
	case 0x03:
		off = 17
	default:
		return ""
	}
	total := 5 + int(rec[4])
	if off >= len(rec) || off >= total {
		return ""
	}
	end := total
	if end > len(rec) {
		end = len(rec)
	}
	raw := rec[off:end]
	// 以 NUL / 0xFF 截断，去尾部空白；只保留可打印 ASCII。
	var b strings.Builder
	for _, c := range raw {
		if c == 0x00 || c == 0xFF {
			break
		}
		if c >= 0x20 && c < 0x7F {
			b.WriteByte(c)
		}
	}
	return strings.TrimSpace(b.String())
}

// unitForSensorType 按传感器类型给展示单位（SDR 里的 units 编码各厂商不一致，
// 这里用类型推断，未知给空串，不猜）。
func unitForSensorType(t byte) string {
	switch t {
	case 0x01:
		return "°C"
	case 0x02:
		return "V"
	case 0x03:
		return "A"
	case 0x04:
		return "RPM"
	case 0x09, 0x0B:
		return "W"
	default:
		return ""
	}
}

// readingStatus 解析 Get Sensor Reading 状态字节：
// bit5=读数不可用 → na；bit2（lower non-recoverable）→ crit；
// 其余越限位（bit0/1/3/4）→ warn；全 0 → ok。
func readingStatus(state byte) string {
	if state&0x20 != 0 {
		return "na"
	}
	if state&0x04 != 0 {
		return "crit"
	}
	if state&0x1B != 0 {
		return "warn"
	}
	return "ok"
}

// ---- SDR 读取（RMCP+ 会话内）----

// sdrInfo 发 Get SDR Repository Info，取版本与记录数。
func (c *realClient) sdrInfo() (sdrRepoInfo, error) {
	comp, resp, err := c.command(netfnSDR, cmdSDRInfo, nil)
	if err != nil {
		return sdrRepoInfo{}, err
	}
	if comp != 0x00 {
		return sdrRepoInfo{}, newErr(CodeCompletion)
	}
	return parseSDRRepoInfo(resp), nil
}

// sdrReserve 发 Reserve SDR Repository，取保留 ID（翻页期间记录可能被 BMC 改动）。
func (c *realClient) sdrReserve() (uint16, error) {
	comp, resp, err := c.command(netfnSDR, cmdSDRReserve, nil)
	if err != nil {
		return 0, err
	}
	if comp != 0x00 || len(resp) < 2 {
		return 0, newErr(CodeCompletion)
	}
	return uint16(resp[0]) | uint16(resp[1])<<8, nil
}

// sdrRecord 分片读取整条记录，返回记录字节与下一条记录 ID。
func (c *realClient) sdrRecord(resv, recordID uint16) ([]byte, uint16, error) {
	var (
		rec     []byte
		nextID  uint16
		off     int
		wantLen = -1 // 5 + Len，首次读到记录头后确定
	)
	for page := 0; page < 8; page++ { // 防御：单条记录最多 8 片（0x40×8=512 字节）
		data := []byte{byte(resv), byte(resv >> 8), byte(recordID), byte(recordID >> 8), byte(off), sdrReadChunk}
		comp, resp, err := c.command(netfnSDR, cmdSDRGet, data)
		if err != nil {
			return nil, 0, err
		}
		if comp != 0x00 {
			return nil, 0, newErr(CodeCompletion)
		}
		if len(resp) < 2 {
			return nil, 0, newErr(CodeParse)
		}
		nextID = uint16(resp[0]) | uint16(resp[1])<<8
		chunk := resp[2:]
		if len(chunk) == 0 {
			break
		}
		rec = append(rec, chunk...)
		off = len(rec)
		if wantLen < 0 && len(rec) >= 5 {
			wantLen = 5 + int(rec[4])
			if wantLen > 5+255 { // 记录体长度字段 1 字节上限
				wantLen = 5 + 255
			}
		}
		if wantLen >= 0 && len(rec) >= wantLen {
			break
		}
	}
	if len(rec) < 5 {
		return nil, 0, newErr(CodeParse)
	}
	return rec, nextID, nil
}

// sensorReading 发 Get Sensor Reading，返回读数与状态；comp 非 0 视为不可读。
func (c *realClient) sensorReading(num uint8) (reading byte, state byte, ok bool) {
	comp, resp, err := c.command(netfnSensorRead, cmdSensorRead, []byte{num})
	if err != nil {
		return 0, 0, false
	}
	if comp != 0x00 || len(resp) < 2 {
		return 0, 0, false
	}
	return resp[0], resp[1], true
}

