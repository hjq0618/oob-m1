package pxe

// tftp_oack_test.go —— RFC2347 选项协商（OACK）自测：UEFI 固件的 PXE 客户端
// 会用 blksize=1468 / tsize=0 发 RRQ，服务端必须回 OACK 并等 ACK(0)，否则固件
// 判定传输不合规、中止（VMware 侧表现为 "No Media" 回 Boot Manager）。

import (
	"bytes"
	"context"
	"encoding/binary"
	"net"
	"strings"
	"testing"
)

// rrqWithOptions 构造带选项的 RRQ（name\0mode\0k\0v\0...）。
func rrqWithOptions(name, mode string, pairs ...string) []byte {
	b := buildRRQ(name, mode)
	for _, p := range pairs {
		b = append(b, []byte(p)...)
		b = append(b, 0)
	}
	return b
}

func TestTFTP_ParseAndNegotiateOptions(t *testing.T) {
	rrq := rrqWithOptions("boot/ipxe.efi", "octet", "blksize", "1468", "tsize", "0")
	m := parseTFTPOptions(rrq)
	if m["blksize"] != "1468" || m["tsize"] != "0" {
		t.Fatalf("选项解析不符: %v", m)
	}
	if got := parseTFTPOptions(buildRRQ("boot/undionly.kpxe", "octet")); got != nil {
		t.Fatalf("无选项 RRQ 应返回 nil，得到 %v", got)
	}

	cases := []struct {
		name string
		opts map[string]string
		ack  bool
		bs   int
		size bool
	}{
		{"无选项", nil, false, tftpBlockSize, false},
		{"blksize=1468", map[string]string{"blksize": "1468"}, true, 1468, false},
		{"blksize 超上限", map[string]string{"blksize": "9000"}, true, tftpMaxBlockSize, false},
		{"blksize 过小", map[string]string{"blksize": "100"}, true, tftpBlockSize, false},
		{"blksize 非数字", map[string]string{"blksize": "abc"}, true, tftpBlockSize, false},
		{"只有 tsize", map[string]string{"tsize": "0"}, true, tftpBlockSize, true},
		{"未知选项", map[string]string{"timeout": "3"}, false, tftpBlockSize, false},
	}
	for _, tc := range cases {
		got := negotiateTFTPOpts(tc.opts)
		if got.ack != tc.ack || got.blockSize != tc.bs || got.tsize != tc.size {
			t.Errorf("%s: 期望 ack=%v bs=%d tsize=%v，得到 %+v", tc.name, tc.ack, tc.bs, tc.size, got)
		}
	}
}

func TestTFTP_OACKHandshakeThenNegotiatedBlocks(t *testing.T) {
	payload := make([]byte, tftpMaxBlockSize+32) // 1468 + 32 → 2 块
	for i := range payload {
		payload[i] = byte(i % 97)
	}
	blocks := make(chan []byte, 3)
	blocks <- payload[:tftpMaxBlockSize]
	blocks <- payload[tftpMaxBlockSize:]
	close(blocks)

	tid := newMemPacketConn()
	tid.feed(buildAck(0)) // OACK 应答
	tid.feed(buildAck(1))
	tid.feed(buildAck(2))
	oack := buildOACK([]string{"blksize", "1468", "tsize", "1500"})
	if err := serveTFTPTransferOpts(context.Background(), tid, loopbackAddr, blocks, tftpMaxBlockSize, oack, NewDiag()); err != nil {
		t.Fatalf("协商传输应成功: %v", err)
	}
	sent := tid.sent()
	if len(sent) != 3 {
		t.Fatalf("应为 1 个 OACK + 2 个 DATA，实际 %d 包", len(sent))
	}
	first := sent[0].data
	if binary.BigEndian.Uint16(first[0:2]) != opOACK {
		t.Fatalf("首包应为 OACK，实际 opcode=%d", binary.BigEndian.Uint16(first[0:2]))
	}
	if s := string(first[2:]); !strings.Contains(s, "blksize") || !strings.Contains(s, "1468") ||
		!strings.Contains(s, "tsize") || !strings.Contains(s, "1500") {
		t.Fatalf("OACK 内容不符: %q", s)
	}
	if !bytes.Equal(sent[1].data[4:], payload[:tftpMaxBlockSize]) {
		t.Fatal("第 1 块 DATA 载荷不符")
	}
	if len(sent[2].data[4:]) != 32 {
		t.Fatalf("末块长度应为 32，实际 %d", len(sent[2].data[4:]))
	}
}

func TestTFTP_OACKNoAckMeansTimeout(t *testing.T) {
	blocks := make(chan []byte)
	close(blocks)
	// 必须用真实 UDP socket：内存 PacketConn 不实现 deadline，读会永久阻塞。
	tid, err0 := net.ListenPacket("udp4", "127.0.0.1:0")
	if err0 != nil {
		t.Fatalf("无法创建 UDP socket: %v", err0)
	}
	defer tid.Close()
	// 指向同机一个未被监听的端口：写成功、读必然超时。
	dead, errA := net.ResolveUDPAddr("udp4", "127.0.0.1:1")
	if errA != nil {
		t.Fatalf("解析目标地址失败: %v", errA)
	}
	diag := NewDiag()
	oack := buildOACK([]string{"blksize", "1468"})
	if err := serveTFTPTransferOpts(context.Background(), tid, dead, blocks, tftpMaxBlockSize, oack, diag); err == nil {
		t.Fatal("OACK 未被 ACK 应返回超时错误")
	}
	if diag.Snapshot()[DiagTFTPTimeout] < 1 {
		t.Fatal("应计一次 TFTP 超时诊断")
	}
}
