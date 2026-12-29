package ipmi

// rmcp.go —— 自包含最小 IPMI 2.0 RMCP+ 客户端（见 docs/11_m2_architecture.md §2.0）。
//
// 仅依赖标准库 + golang.org/x/crypto（HMAC-SHA1 / SHA1，已在 M1 直接依赖中）。
// transport 可注入（net.Conn 满足），便于 loopback transport 做帧级往返单测。
//
// 安全口径（§4）：口令仅作 HMAC 密钥/连接作用域，session 建立后 clear（Close）。
//
// 说明：本实现遵循 IPMI 2.0 RMCP+ 的安全模型（RAKP-HMAC-SHA1 密钥派生 SIK、
// 每报文 HMAC-SHA1-96 会话完整性），HMAC 计算与状态机按规范实现。Open Session /
// RAKP 报文的精确字节布局遵循 RMCP+ 帧结构；真实硬件（含完整 SDR 枚举 / SOL 全双工）
// 的端到端验证由 ipmi_sim（OpenIPMI）集成测试补齐（见 12_m2_api_contract.md §9）。

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/binary"
	"fmt"
	"sync"
	"time"
)

const (
	rmcpVer        = 0x06
	rmcpClass      = 0x07 // IPMI class on RMCP
	authTypeRMCPP  = 0x06 // RMCP+ authentication type (IPMI 2.0 Table 13-8)
	privAdmin      = 0x04 // requested maximum privilege level (ADMIN)
	nameOnly       = 0x10 // RAKP name-only lookup bit (Table 13-13)
	sessionTimeout = 5 * time.Second

	payloadIPMI     = 0x00 // RMCP+ payload type: IPMI message
	payloadSOL      = 0x01 // RMCP+ payload type: SOL
	payloadOpenReq  = 0x10 // RMCP+ payload type: Open Session Request
	payloadRAKP1    = 0x12
	payloadRAKP2    = 0x13
	payloadRAKP3    = 0x14
	payloadRAKP4    = 0x15
	integrityBit    = 0x40 // payload type bit: authenticated payload
	confBit         = 0x80 // payload type bit: encrypted payload
	integritySHA1   = 0x01 // integrity algorithm number: HMAC-SHA1-96
	authAlgoRAKP    = 0x01 // authentication algorithm number: RAKP-HMAC-SHA1
	confAlgoAES     = 0x01 // confidentiality algorithm number: AES-CBC-128
	algPayloadLen   = 0x08 // algorithm payload length in Open Session Request
	rakpAuthCodeLen = 12   // HMAC-SHA1-96 truncated length
	aesKeyLen       = 16
)

// transport 是 RMCP 传输抽象；net.Conn 原生满足，测试用内存 pipe 实现。
type transport interface {
	Read(b []byte) (int, error)
	Write(b []byte) (int, error)
	Close() error
	SetDeadline(t time.Time) error
}

// dialFunc 是可注入的连接工厂（默认 net.Dial，测试用 loopback）。
type dialFunc func(addr string) (transport, error)

// realClient 是 Client 的真实 IPMI 2.0 RMCP+ 实现。
type realClient struct {
	conn      transport
	username  string
	password  []byte // 口令仅在连接作用域；Close / 建会话后 clear
	sid       uint32 // 会话头使用的 Session ID（RAKP2 后为 BMC 分配的 pending ID）
	localsid  uint32 // 本端随机 Session ID（Open Session / RAKP 使用）
	seq       uint32 // RMCP+ payload 序号（会话建立后从 1 起）
	rqSeq     uint32
	sik       []byte // Session Integrity Key，Close 时 clear
	k1        []byte // SIK 派生的报文完整性密钥
	aesKey    []byte // K2 派生的 AES-CBC-128 会话加密密钥
	sessionUp bool
	msgTag    byte

	solDone   chan struct{}
	solActive bool  // BMC 端 SOL payload 是否已激活（用于 Close 时撤销）
	solSeq    byte  // 发往 BMC 的 SOL 包序号（1..15，0 保留给 ACK）
	solPeer   byte  // 已收到的 BMC SOL 包序号，用于回 ACK
	sendMu    sync.Mutex // 串行化 conn 写，避免 SOL 读协程 ACK 与按键写并发
	mu        sync.Mutex
}

func newRealClient(conn transport, username string, password []byte) *realClient {
	var ls [4]byte
	_, _ = rand.Read(ls[:])
	return &realClient{
		conn:     conn,
		username: username,
		password: password,
		localsid: binary.LittleEndian.Uint32(ls[:]),
		msgTag:   0x00,
		solDone:  make(chan struct{}),
	}
}

// ---- 基础工具 ----

func hmacSHA1(key, data []byte) []byte {
	m := hmac.New(sha1.New, key)
	m.Write(data)
	return m.Sum(nil)
}

func hmacSHA1_96(key, data []byte) []byte {
	full := hmacSHA1(key, data)
	return full[:rakpAuthCodeLen] // HMAC-SHA1-96 截断为 12 字节
}

func le32(v uint32) []byte {
	b := make([]byte, 4)
	binary.LittleEndian.PutUint32(b, v)
	return b
}

func random16() []byte {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return b
}

// sendPayload 按 RMCP+ 帧（IPMI 2.0 Table 13-8）构造并发送一条报文：
// RMCP(4) + authType(0x06) + payloadType(+0x40) + SessionID(4,LE) + Seq(4,LE) +
// payloadLen(2,LE) + payload [+ pad 0xFF + padLen + 0x07 + HMAC-SHA1-96(K1)]。
// 握手阶段（Open Session / RAKP）不启用完整性，sid=0、seq=0。
func (c *realClient) sendPayload(payloadType byte, payload []byte, secure bool) error {
	msg := []byte{rmcpVer, 0x00, 0xFF, rmcpClass, authTypeRMCPP}
	var body []byte
	if secure {
		payloadType |= integrityBit | confBit
		// AES-CBC-128：IV(16) + 密文，明文按 IPMI 2.0 Table 13-20 填充
		iv := random16()
		block, err := aes.NewCipher(c.aesKey)
		if err != nil {
			return newErr(CodeConnect)
		}
		n := len(payload) + 1
		padLen := 0
		if n%aes.BlockSize != 0 {
			padLen = aes.BlockSize - n%aes.BlockSize
		}
		plain := make([]byte, 0, len(payload)+padLen+1)
		plain = append(plain, payload...)
		for i := 1; i <= padLen; i++ {
			plain = append(plain, byte(i))
		}
		plain = append(plain, byte(padLen))
		enc := make([]byte, len(plain))
		cipher.NewCBCEncrypter(block, iv).CryptBlocks(enc, plain)
		body = append(iv, enc...)
	} else {
		body = payload
	}
	msg = append(msg, payloadType)
	msg = append(msg, le32(c.sid)...)
	msg = append(msg, le32(c.seq)...)
	msg = append(msg, byte(len(body)), byte(len(body)>>8))
	msg = append(msg, body...)
	if secure {
		pad := (len(msg) - 2) % 4
		if pad != 0 {
			pad = 4 - pad
		}
		for i := 0; i < pad; i++ {
			msg = append(msg, 0xFF)
		}
		msg = append(msg, byte(pad), 0x07) // pad length + next header marker
		msg = append(msg, hmacSHA1_96(c.k1, msg[4:])...)
	}
	_ = c.conn.SetDeadline(time.Now().Add(sessionTimeout))
	_, err := c.conn.Write(msg)
	return err
}

// recvPayload 解析一条 RMCP+ 响应，校验完整性并按需 AES 解密，返回净载荷类型与载荷。
func (c *realClient) recvPayload() (byte, []byte, error) {
	_ = c.conn.SetDeadline(time.Now().Add(sessionTimeout))
	buf := make([]byte, 8192)
	n, err := c.conn.Read(buf)
	if err != nil {
		return 0, nil, err
	}
	d := buf[:n]
	if n < 16 || d[0] != rmcpVer || d[2] != 0xFF || d[3] != rmcpClass || d[4] != authTypeRMCPP {
		return 0, nil, fmt.Errorf("bad rmcp+ header")
	}
	ptype := d[5]
	plen := int(binary.LittleEndian.Uint16(d[14:16]))
	if n < 16+plen {
		return 0, nil, fmt.Errorf("short rmcp+ payload")
	}
	payload := d[16 : 16+plen]
	if ptype&integrityBit != 0 {
		if n < 16+plen+rakpAuthCodeLen {
			return 0, nil, fmt.Errorf("missing integrity tail")
		}
		expect := hmacSHA1_96(c.k1, d[4:n-rakpAuthCodeLen])
		if !hmac.Equal(expect, d[n-rakpAuthCodeLen:n]) {
			return 0, nil, newErr(CodeAuth)
		}
	}
	if ptype&confBit != 0 {
		if len(payload) < 16+aes.BlockSize {
			return 0, nil, fmt.Errorf("short encrypted payload")
		}
		block, err := aes.NewCipher(c.aesKey)
		if err != nil {
			return 0, nil, newErr(CodeConnect)
		}
		plain := make([]byte, len(payload)-16)
		cipher.NewCBCDecrypter(block, payload[:16]).CryptBlocks(plain, payload[16:])
		if len(plain) == 0 {
			return 0, nil, fmt.Errorf("empty decrypted payload")
		}
		padsize := int(plain[len(plain)-1]) + 1
		if padsize > len(plain) {
			return 0, nil, fmt.Errorf("bad aes padding")
		}
		payload = plain[:len(plain)-padsize]
	}
	return ptype &^ (integrityBit | confBit), payload, nil
}

// ---- 会话建立：Open Session + RAKP 1/2/3/4 ----

func (c *realClient) establishSession() error {
	privByte := byte(privAdmin)
	user := []byte(c.username)

	// 1) Open Session Request：协商 RAKP-HMAC-SHA1 + HMAC-SHA1-96 完整性、不做加密。
	open := []byte{c.msgTag, privAdmin, 0x00, 0x00}
	open = append(open, le32(c.localsid)...)
	open = append(open, 0x00, 0x00, 0x00, algPayloadLen, authAlgoRAKP, 0x00, 0x00, 0x00)   // 认证算法
	open = append(open, 0x01, 0x00, 0x00, algPayloadLen, integritySHA1, 0x00, 0x00, 0x00)  // 完整性算法
	open = append(open, 0x02, 0x00, 0x00, algPayloadLen, confAlgoAES, 0x00, 0x00, 0x00) // AES-CBC-128
	if err := c.sendPayload(payloadOpenReq, open, false); err != nil {
		return newErr(CodeConnect)
	}
	pt, resp, err := c.recvPayload()
	if err != nil {
		return newErr(CodeConnect)
	}
	if pt != payloadOpenReq+1 || len(resp) < 12 || resp[1] != 0x00 {
		return newErr(CodeAuth)
	}
	c.msgTag = resp[0]
	pendingSID := binary.LittleEndian.Uint32(resp[8:12]) // BMC 分配的 Managed Session ID

	// 2) RAKP Message 1：R_M + 特权/用户名字段。
	rM := random16()
	m1 := []byte{c.msgTag, 0x00, 0x00, 0x00}
	m1 = append(m1, le32(pendingSID)...)
	m1 = append(m1, rM...)
	m1 = append(m1, privByte, 0x00, 0x00, byte(len(user)))
	m1 = append(m1, user...)
	if err := c.sendPayload(payloadRAKP1, m1, false); err != nil {
		return newErr(CodeConnect)
	}
	pt, r2, err := c.recvPayload()
	if err != nil {
		return newErr(CodeConnect)
	}
	if pt != payloadRAKP2 || len(r2) < 40+rakpAuthCodeLen || r2[1] != 0x00 {
		return newErr(CodeAuth)
	}
	if binary.LittleEndian.Uint32(r2[4:8]) != c.localsid {
		return newErr(CodeAuth)
	}
	rB := r2[8:24]    // BMC 随机数 R_B
	guid := r2[24:40] // BMC GUID
	auth2 := r2[40 : 40+rakpAuthCodeLen]

	// 校验 auth2 = HMAC(K, localsid || pendingSID || R_M || R_B || GUID || priv || len || user)
	k := c.password
	expect2 := hmacSHA1(k, concat(le32(c.localsid), le32(pendingSID), rM, rB, guid,
		[]byte{privByte, byte(len(user))}, user))
	if !hmac.Equal(expect2[:rakpAuthCodeLen], auth2) {
		return newErr(CodeAuth)
	}

	// 3) 派生 SIK / K1（IPMI 2.0 §13.31）：SIK=HMAC(K,R_M||R_B||priv||len||user)，K1=HMAC(SIK,0x01*20)
	sik := hmacSHA1(k, concat(rM, rB, []byte{privByte, byte(len(user))}, user))
	c.sik = sik
	c.k1 = hmacSHA1(sik, bytesRepeat(0x01, 20))
	k2 := hmacSHA1(sik, bytesRepeat(0x02, 20))
	c.aesKey = k2[:aesKeyLen]

	// 4) RAKP Message 3：auth3 = HMAC(K, R_B || localsid || priv || len || user)
	auth3 := hmacSHA1(k, concat(rB, le32(c.localsid), []byte{privByte, byte(len(user))}, user))
	m3 := []byte{c.msgTag, 0x00, 0x00, 0x00}
	m3 = append(m3, le32(pendingSID)...)
	m3 = append(m3, auth3...)
	if err := c.sendPayload(payloadRAKP3, m3, false); err != nil {
		return newErr(CodeConnect)
	}
	pt, r4, err := c.recvPayload()
	if err != nil {
		return newErr(CodeConnect)
	}
	if pt != payloadRAKP4 || len(r4) < 8+rakpAuthCodeLen || r4[1] != 0x00 {
		return newErr(CodeAuth)
	}
	expect4 := hmacSHA1(sik, concat(rM, le32(pendingSID), guid))[:rakpAuthCodeLen]
	if !hmac.Equal(expect4, r4[8:8+rakpAuthCodeLen]) {
		return newErr(CodeAuth)
	}

	c.sid = pendingSID
	c.seq = 0
	c.sessionUp = true
	// 激活会话权限：RAKP 建立的会话初始为最低权限，需显式请求 ADMIN（IPMI 2.0 §22.18）。
	comp, _, err := c.command(0x06, 0x3B, []byte{privAdmin})
	if err != nil || comp != 0x00 {
		return newErr(CodeAuth)
	}
	return nil
}

func bytesRepeat(b byte, n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = b
	}
	return out
}

func concat(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// ---- IPMI 报文构造 / 解析 ----

func buildIPMI(rsAddr, netfn, rqAddr byte, rqSeq int, cmd byte, data []byte) []byte {
	netfnByte := netfn << 2
	csum1 := byte(-(int(rsAddr) + int(netfnByte)) % 256)
	rqSeqByte := byte((rqSeq & 0x3F) << 2)
	csum2sum := int(rqAddr) + int(rqSeqByte) + int(cmd)
	for _, b := range data {
		csum2sum += int(b)
	}
	csum2 := byte(-csum2sum % 256)
	m := []byte{rsAddr, netfnByte, csum1, rqAddr, rqSeqByte, cmd}
	m = append(m, data...)
	m = append(m, csum2)
	return m
}

// parseIPMI 从 IPMI 响应报文抽取 completion code 与响应数据（去除首尾校验和）。
func parseIPMI(m []byte) (byte, []byte) {
	if len(m) < 7 {
		return 0xFF, nil
	}
	completion := m[6]
	resp := m[7:]
	if len(resp) > 0 {
		resp = resp[:len(resp)-1] // 去掉末尾 checksum2
	}
	return completion, resp
}

// ---- 会话内命令发送 / 接收 ----

func (c *realClient) sendSession(payloadType byte, payload []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seq++
	return c.sendPayload(payloadType, payload, true)
}

func (c *realClient) recvSession() (byte, []byte, error) {
	pt, payload, err := c.recvPayload()
	if err != nil {
		return 0, nil, err
	}
	return pt, payload, nil
}

// command 在已建会话内发送一条 IPMI 请求并返回 completion code 与响应数据。
func (c *realClient) command(netfn, cmd byte, data []byte) (byte, []byte, error) {
	ipmi := buildIPMI(0x20, netfn, 0x81, 0x08, cmd, data) // 目标=BMC 0x20，源=远端控制台 0x81
	c.rqSeq++
	if err := c.sendSession(0x00, ipmi); err != nil {
		return 0, nil, newErr(CodeConnect)
	}
	pt, body, err := c.recvSession()
	if err != nil {
		if e, ok := err.(*IPMIError); ok {
			return 0, nil, e
		}
		return 0, nil, newErr(CodeConnect)
	}
	if pt != 0x00 {
		return 0, nil, newErr(CodeCompletion)
	}
	completion, resp := parseIPMI(body)
	return completion, resp, nil
}

// ---- Client 接口实现 ----

// Power 执行机箱电源控制（netfn=0x00, cmd=0x02）。
func (c *realClient) Power(action string) error {
	var data byte
	switch action {
	case "on":
		data = 0x01
	case "off":
		data = 0x00
	case "cycle":
		data = 0x02
	case "reset":
		data = 0x03
	case "soft":
		data = 0x05
	default:
		return newErr(CodeGeneric)
	}
	comp, _, err := c.command(0x00, 0x02, []byte{data})
	if err != nil {
		return err
	}
	if comp != 0x00 {
		if comp == 0xD4 || comp == 0xCC { // 认证/鉴权失败（具体码按 BMC）
			return newErr(CodeAuth)
		}
		return newErr(CodeCompletion)
	}
	return nil
}

// PowerStatus 读取机箱当前电源状态（netfn=0x00, cmd=0x01 Get Chassis Status）。
func (c *realClient) PowerStatus() (string, error) {
	comp, resp, err := c.command(0x00, 0x01, nil)
	if err != nil {
		return "", err
	}
	if comp != 0x00 {
		return "", newErr(CodeCompletion)
	}
	return parseChassisStatus(resp)
}

// parseChassisStatus 解析 Get Chassis Status 响应的第 1 字节：
// bit0 = Current Power State（1 表示电源已开启，0 表示已关闭）。
func parseChassisStatus(resp []byte) (string, error) {
	if len(resp) < 1 {
		return "", newErr(CodeParse)
	}
	if resp[0]&0x01 != 0 {
		return "on", nil
	}
	return "off", nil
}

// Sensors 读取 SDR 仓库并逐条取读数：Get SDR Repository Info → Reserve → Get SDR
// （分片）→ Get Sensor Reading。记录类型只解析 0x01/0x02/0x03，locator 等忽略。
// 仓库为空或全部不可读时回退到 Get Device ID 的 BMC 基本信息（保持原有兜底）。
func (c *realClient) Sensors() ([]SensorReading, error) {
	info, err := c.sdrInfo()
	if err != nil || info.Count == 0 {
		return c.sensorsViaDeviceID()
	}
	resv, err := c.sdrReserve()
	if err != nil {
		resv = 0 // 不支持 Reserve 的 BMC 用 0 也能读，仅失去翻页一致性保护
	}
	out := make([]SensorReading, 0, int(info.Count))
	recordID := uint16(1)
	for i := 0; i < int(info.Count) && i < sdrMaxRecords; i++ {
		rec, next, err := c.sdrRecord(resv, recordID)
		if err != nil {
			// 动态 SDR 仓库会在过程里作废旧保留 ID（0xC5）。先重新 Reserve 重试，
			// 仍失败则用 0（规范允许 reservation=0 表示不做一致性校验，BMC 不校验）。
			if r2, rerr := c.sdrReserve(); rerr == nil {
				resv = r2
				rec, next, err = c.sdrRecord(resv, recordID)
			}
			if err != nil {
				rec, next, err = c.sdrRecord(0, recordID)
			}
		}
		if err != nil {
			break
		}
		if info2, ok := parseSensorRecord(rec); ok {
			reading, state, readable := c.sensorReading(info2.Number)
			value, status := "", "na"
			if readable {
				value = fmt.Sprintf("%d", reading)
				status = readingStatus(state)
			}
			out = append(out, SensorReading{
				Name:   info2.Name,
				Value:  value,
				Unit:   unitForSensorType(info2.Type),
				Status: status,
				Raw: fmt.Sprintf("sdr_type=0x%02x sensor_num=%d state=0x%02x",
					rec[3], info2.Number, state),
			})
		}
		if next == 0xFFFF || next == recordID {
			break
		}
		recordID = next
	}
	if len(out) == 0 {
		return c.sensorsViaDeviceID()
	}
	return out, nil
}

// sensorsViaDeviceID 是 SDR 不可用时的兜底：用 Get Device ID 给出 BMC 设备/固件读数。
func (c *realClient) sensorsViaDeviceID() ([]SensorReading, error) {
	comp, resp, err := c.command(0x06, 0x01, nil)
	if err != nil {
		return nil, err
	}
	if comp != 0x00 || len(resp) < 4 {
		return nil, newErr(CodeCompletion)
	}
	deviceID := resp[0]
	fw := fmt.Sprintf("%d.%d", resp[2], resp[3])
	return []SensorReading{
		{Name: "BMC 设备 ID", Value: fmt.Sprintf("%d", deviceID), Unit: "", Status: "ok", Raw: fmt.Sprintf("device_id=%d fw=%s", deviceID, fw)},
		{Name: "BMC 固件版本", Value: fw, Unit: "", Status: "ok", Raw: "Get Device ID"},
	}, nil
}

// FRU 读取 FRU 产品信息区（netfn=0x0A, cmd=0x11 Read FRU Data）。
func (c *realClient) FRU() (map[string]string, error) {
	common, err := c.readFRU(0, 8)
	if err != nil {
		return nil, err
	}
	if len(common) < 8 {
		return nil, newErr(CodeParse)
	}
	// Common Header 第 2/3/4 字节（下标 2/3/4）是各区起始位置，单位为 8 字节；
	// 不是区长度。区长度在各自的第 2 字节里。
	boardOff, productOff := fruAreaOffsets(common)
	if productOff > 0 {
		area, err := c.readFRUArea(productOff)
		if err != nil {
			return nil, err
		}
		return parseFRUProduct(area)
	}
	// 无产品区时回退到板卡区（部分 BMC 仅提供 Board Info Area）。
	if boardOff == 0 {
		return nil, newErr(CodeParse)
	}
	area, err := c.readFRUArea(boardOff)
	if err != nil {
		return nil, err
	}
	return parseFRUBoard(area)
}

// fruAreaOffsets 从 Common Header 解出板卡区与产品区的字节偏移。
// 头部存的是「以 8 字节为单位的起始位置」，值为 0 表示该区不存在。
func fruAreaOffsets(common []byte) (boardOff, productOff int) {
	if len(common) < 8 {
		return 0, 0
	}
	return int(common[3]) * 8, int(common[4]) * 8
}

// readFRUArea 读取一个完整信息区：先取头 2 字节得出区长度（单位 8 字节），
// 再按单次不超过 32 字节分块读完，避免只读到前半段字段导致截断。
func (c *realClient) readFRUArea(off int) ([]byte, error) {
	head, err := c.readFRU(off, 2)
	if err != nil {
		return nil, err
	}
	if len(head) < 2 {
		return nil, newErr(CodeParse)
	}
	total := int(head[1]) * 8
	if total < 8 || total > 256 {
		return nil, newErr(CodeParse)
	}
	buf := make([]byte, 0, total)
	for pos := 0; pos < total; {
		n := total - pos
		if n > 32 {
			n = 32
		}
		chunk, err := c.readFRU(off+pos, n)
		if err != nil {
			return nil, err
		}
		if len(chunk) == 0 {
			break
		}
		if len(chunk) > n {
			chunk = chunk[:n]
		}
		buf = append(buf, chunk...)
		pos += len(chunk)
	}
	if len(buf) < total {
		return nil, newErr(CodeParse)
	}
	return buf[:total], nil
}

func (c *realClient) readFRU(offset, count int) ([]byte, error) {
	comp, resp, err := c.command(0x0A, 0x11, []byte{0x00, byte(offset & 0xFF), byte(offset >> 8), byte(count & 0xFF)})
	if err != nil {
		return nil, err
	}
	if comp != 0x00 {
		return nil, newErr(CodeCompletion)
	}
	if len(resp) == 0 {
		return nil, newErr(CodeParse)
	}
	return resp[1:], nil // 响应首字节为实际返回的数据长度
}

// SolRead 在独立 goroutine 中把 BMC SOL 输出泵入 ch，连接关闭/停止即退出。
func (c *realClient) SolRead(ch chan<- []byte) error {
	// OpenIPMI lanserv 把 SOL 激活实现为 IPMI 命令 Activate Payload
	// （netfn 0x06 / cmd 0x48），data 至少 6 字节：payload 类型|实例 + 4 字节 aux。
	cc, _, err := c.command(0x06, 0x48, []byte{payloadSOL, 0x01, 0x00, 0x00, 0x00, 0x00})
	if err != nil {
		close(ch)
		return err
	}
	if cc != 0 {
		close(ch)
		return newErr(CodeCompletion)
	}
	c.solActive = true
	c.solSeq = 1
	go func() {
		defer close(ch)
		for {
			select {
			case <-c.solDone:
				return
		default:
			}
			pt, body, err := c.recvSession()
			if err != nil {
				return
			}
			if pt != payloadSOL || len(body) < 4 {
				continue
			}
			seq := body[0] & 0x0F
			data := body[4:]
			if seq == 0 {
				continue
			}
			dup := seq == c.solPeer
			if len(data) > 0 && !dup {
				ch <- data
			}
			c.solPeer = seq
			// ACK 帧：seq=0，ack=刚收到的包序号，accepted_count=实际接收字节数
			// （lanserv 用该计数裁剪 outbuf；填 0 会导致 BMC 无限重发同一包；
			//  重复包不再计数，避免重复裁剪）。
			acc := 0
			if !dup {
				acc = len(data)
			}
			c.sendMu.Lock()
			_ = c.sendSession(payloadSOL, []byte{0x00, c.solPeer, byte(acc), 0x00})
			c.sendMu.Unlock()
		}
	}()
	return nil
}

// SolWrite 把按键字节作为 SOL 载荷写入 BMC。
func (c *realClient) SolWrite(b []byte) error {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	payload := append([]byte{c.solSeq, c.solPeer, 0x00, 0x00}, b...)
	if err := c.sendSession(payloadSOL, payload); err != nil {
		return err
	}
	c.solSeq++
	if c.solSeq >= 16 {
		c.solSeq = 1
	}
	return nil
}

// deactivateSOL 尽力撤销 SOL payload 激活；失败不返回，仅用于释放 BMC 端占用。
func (c *realClient) deactivateSOL() {
	if !c.solActive {
		return
	}
	c.solActive = false
	_, _, _ = c.command(0x06, 0x49, []byte{payloadSOL, 0x01, 0x00, 0x00, 0x00, 0x00})
}

// Close 释放连接并 clear 口令与 SIK（安全核心）。
func (c *realClient) Close() error {
	// 会话断开时 lanserv 会回收关联的 SOL 占用，无需额外 Deactivate，
	// 避免与 SOL 读协程争抢响应包导致关闭阻塞。
	c.solActive = false
	if c.solDone != nil {
		select {
		case <-c.solDone:
		default:
			close(c.solDone)
		}
	}
	if c.conn != nil {
		_ = c.conn.Close()
	}
	c.clearSecrets()
	return nil
}

func (c *realClient) clearSecrets() {
	c.clearPassword()
	if c.sik != nil {
		for i := range c.sik {
			c.sik[i] = 0
		}
		c.sik = nil
	}
	if c.k1 != nil {
		for i := range c.k1 {
			c.k1[i] = 0
		}
		c.k1 = nil
	}
	if c.aesKey != nil {
		for i := range c.aesKey {
			c.aesKey[i] = 0
		}
		c.aesKey = nil
	}
}

// clearPassword 仅清除明文口令（会话建立后调用）；SIK 保留供会话完整性。
func (c *realClient) clearPassword() {
	if c.password != nil {
		for i := range c.password {
			c.password[i] = 0
		}
		c.password = nil
	}
}
