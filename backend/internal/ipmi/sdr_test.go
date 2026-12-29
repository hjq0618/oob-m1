package ipmi

import (
	"testing"
)

// buildRecord 构造带 5 字节头的 SDR 记录：data 长度写入长度字段。
func buildRecord(id uint16, typ byte, data []byte) []byte {
	rec := []byte{byte(id), byte(id >> 8), 0x51, typ, byte(len(data))}
	return append(rec, data...)
}

func TestParseSDRRepoInfo(t *testing.T) {
	info := parseSDRRepoInfo([]byte{0x51, 0x06, 0x00})
	if info.Version != 0x51 || info.Count != 6 {
		t.Fatalf("仓库信息解析错误：%+v", info)
	}
	if parseSDRRepoInfo([]byte{0x51}).Count != 0 {
		t.Fatal("短响应应返回 0 记录")
	}
}

func TestParseFullSensorRecordName(t *testing.T) {
	data := make([]byte, 50)
	data[2] = 0x01  // sensor number
	data[7] = 0x01  // sensor type: Temperature
	data[43] = 'S'
	copy(data[43:], []byte("SubTemp"))
	rec := buildRecord(3, 0x01, data)

	info, ok := parseSensorRecord(rec)
	if !ok || info.Number != 1 || info.Type != 0x01 || info.Name != "SubTemp" {
		t.Fatalf("Full Sensor 解析错误：%+v ok=%v", info, ok)
	}
	if unitForSensorType(info.Type) != "°C" {
		t.Fatalf("温度单位应为 °C")
	}
}

func TestParseCompactSensorRecordName(t *testing.T) {
	data := make([]byte, 34)
	data[2] = 0x02
	data[7] = 0x25 // Management Subsystem Health 一类离散量
	copy(data[27:], []byte("mm1pres"))
	rec := buildRecord(2, 0x02, data)

	info, ok := parseSensorRecord(rec)
	if !ok || info.Number != 2 || info.Name != "mm1pres" {
		t.Fatalf("Compact Sensor 解析错误：%+v ok=%v", info, ok)
	}
}

func TestParseEventOnlyName(t *testing.T) {
	data := make([]byte, 20)
	data[2] = 0x00
	copy(data[12:], []byte("watchdog"))
	rec := buildRecord(5, 0x03, data)

	info, ok := parseSensorRecord(rec)
	if !ok || info.Name != "watchdog" {
		t.Fatalf("Event-Only 解析错误：%+v ok=%v", info, ok)
	}
}

func TestParseSensorRecordIgnoresLocator(t *testing.T) {
	for _, typ := range []byte{0x11, 0x12, 0x10, 0x08} {
		rec := buildRecord(1, typ, make([]byte, 20))
		if _, ok := parseSensorRecord(rec); ok {
			t.Fatalf("记录类型 0x%02X 不应被当作传感器解析", typ)
		}
	}
}

func TestParseSensorRecordShortNoPanic(t *testing.T) {
	for _, n := range []int{0, 1, 4, 10} {
		rec := make([]byte, n)
		if _, ok := parseSensorRecord(rec); ok {
			t.Fatalf("长度 %d 的记录不应解析成功", n)
		}
	}
}

func TestSdrRecordNameTruncatedAtTerminator(t *testing.T) {
	data := make([]byte, 50)
	data[43] = 'A'
	data[44] = 'B'
	data[45] = 0x00
	data[46] = 'C' // NUL 之后不应出现
	rec := buildRecord(1, 0x01, data)
	if got := sdrRecordName(rec); got != "AB" {
		t.Fatalf("名称应截断在 NUL，得到 %q", got)
	}
}

func TestReadingStatus(t *testing.T) {
	cases := []struct {
		state byte
		want  string
	}{
		{0x00, "ok"},
		{0x20, "na"},   // 读数不可用优先
		{0x04, "crit"}, // lower non-recoverable
		{0x01, "warn"},
		{0x08, "warn"},
	}
	for _, c := range cases {
		if got := readingStatus(c.state); got != c.want {
			t.Fatalf("state=0x%02X 期望 %s，得到 %s", c.state, c.want, got)
		}
	}
}
