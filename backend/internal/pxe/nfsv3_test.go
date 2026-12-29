package pxe

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// rpcCall 构造一个 RPC CALL 报文（AUTH_NULL 凭据）。
func rpcCall(prog, vers, proc uint32, body []byte) []byte {
	var w xdrWriter
	w.u32(0x1234) // xid
	w.u32(0)      // CALL
	w.u32(2)      // rpcvers
	w.u32(prog)
	w.u32(vers)
	w.u32(proc)
	w.u32(0) // cred flavor AUTH_NULL
	w.u32(0) // cred len
	w.u32(0) // verf flavor
	w.u32(0) // verf len
	w.buf = append(w.buf, body...)
	return w.buf
}

func fhOpaque(h []byte) []byte {
	var w xdrWriter
	w.opaque(h)
	return w.buf
}

// acceptBody 跳过 RPC 应答头，返回过程返回值部分。
func acceptBody(t *testing.T, resp []byte) *xdrReader {
	t.Helper()
	r := &xdrReader{b: resp}
	_ = r.u32() // xid
	if m := r.u32(); m != 1 {
		t.Fatalf("回复不是 REPLY: %d", m)
	}
	if st := r.u32(); st != 0 {
		t.Fatalf(" REPLY 不是 MSG_ACCEPTED: %d", st)
	}
	r.skipFlavor() // verifier
	if code := r.u32(); code != 0 {
		t.Fatalf(" accept_stat != SUCCESS: %d", code)
	}
	if r.err != nil {
		t.Fatalf("应答头解析失败: %v", r.err)
	}
	return r
}

func TestNFSv3MountAndRead(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "casper"), 0o755); err != nil {
		t.Fatal(err)
	}
	content := []byte("hello nfs")
	if err := os.WriteFile(filepath.Join(root, "casper", "marker.txt"), content, 0o644); err != nil {
		t.Fatal(err)
	}

	s, err := NewNFSv3Server(root, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	// READ 走文件句柄缓存（真机 squashfs 随机读需要），测试结束必须 Close
	// 释放句柄，否则 Windows 上 t.TempDir 的 RemoveAll 会因占用失败。
	defer func() { _ = s.Close() }()

	// ① MOUNT v3 MNT "/"
	{
		var w xdrWriter
		w.str("/")
		resp, err := s.handle(rpcCall(rpcProgMount, rpcVersMount, 1, w.buf))
		if err != nil {
			t.Fatal(err)
		}
		r := acceptBody(t, resp)
		if st := r.u32(); st != mountOK {
			t.Fatalf("MNT 失败: %d", st)
		}
		fh := r.opaque()
		if len(fh) != 8 {
			t.Fatalf("句柄长度异常: %d", len(fh))
		}

		// ② NFS GETATTR 根
		resp, err = s.handle(rpcCall(rpcProgNFS, rpcVersNFS, 1, fhOpaque(fh)))
		if err != nil {
			t.Fatal(err)
		}
		r = acceptBody(t, resp)
		if st := r.u32(); st != nfsOK {
			t.Fatalf("GETATTR 失败: %d", st)
		}
		if ft := r.u32(); ft != nfsTypeDir {
			t.Fatalf("根不是目录: type=%d", ft)
		}

		// ③ LOOKUP casper
		var lw xdrWriter
		lw.opaque(fh)
		lw.str("casper")
		resp, err = s.handle(rpcCall(rpcProgNFS, rpcVersNFS, 3, lw.buf))
		if err != nil {
			t.Fatal(err)
		}
		r = acceptBody(t, resp)
		if st := r.u32(); st != nfsOK {
			t.Fatalf("LOOKUP casper 失败: %d", st)
		}
		dirFH := r.opaque()

		// ④ LOOKUP marker.txt → READ
		lw = xdrWriter{}
		lw.opaque(dirFH)
		lw.str("marker.txt")
		resp, err = s.handle(rpcCall(rpcProgNFS, rpcVersNFS, 3, lw.buf))
		if err != nil {
			t.Fatal(err)
		}
		r = acceptBody(t, resp)
		if st := r.u32(); st != nfsOK {
			t.Fatalf("LOOKUP marker.txt 失败: %d", st)
		}
		fileFH := r.opaque()

		var rw xdrWriter
		rw.opaque(fileFH)
		rw.u64(0)
		rw.u32(64)
		resp, err = s.handle(rpcCall(rpcProgNFS, rpcVersNFS, 6, rw.buf))
		if err != nil {
			t.Fatal(err)
		}
		r = acceptBody(t, resp)
		if st := r.u32(); st != nfsOK {
			t.Fatalf("READ 失败: %d", st)
		}
		// attr 是 post_op_attr：先 1 个 boolean，再 fattr3
		if present := r.u32(); present != 1 {
			t.Fatalf("READ 的 obj_attributes 应为 present")
		}
		_ = r.u32() // attr: type
		// 跳过 fattr3 剩余 80 字节
		r.off += 80
		n := r.u32()
		eofNow := r.u32()
		data := r.opaque()
		if int(n) != len(data) || string(data) != string(content) {
			t.Fatalf("读到的内容不符: n=%d data=%q want=%q", n, data, content)
		}
		if eofNow != 1 {
			t.Fatalf("小文件应返回 eof: %d", eofNow)
		}
	}
}

func TestNFSv3ReaddirAndGuards(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"a.txt", "b.txt"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	s, err := NewNFSv3Server(root, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	var id [8]byte
	binary.BigEndian.PutUint64(id[:], NFSRootHandle)

	// READDIR：应列出 . / .. / a.txt / b.txt
	var rw xdrWriter
	rw.opaque(id[:])
	rw.u64(0) // cookie
	rw.u32(0) // cookieverf
	rw.u32(0)
	rw.u32(4096) // count
	resp, err := s.handle(rpcCall(rpcProgNFS, rpcVersNFS, 16, rw.buf))
	if err != nil {
		t.Fatal(err)
	}
	r := acceptBody(t, resp)
	if st := r.u32(); st != nfsOK {
		t.Fatalf("READDIR 失败: %d", st)
	}
	if present := r.u32(); present != 1 {
		t.Fatalf("READDIR 的 dir_attributes 应为 present")
	}
	r.off += 84 // dir attr（fattr3）
	r.off += 8  // cookieverf
	names := map[string]bool{}
	// 每条 entry 前是 item_present=1，dirlist 结束时是 item_absent=0
	for {
		if present := r.u32(); present == 0 {
			break
		}
		_ = r.u64() // fileid
		name := r.str()
		_ = r.u64() // cookie
		names[name] = true
	}
	_ = r.u32() // eof
	for _, want := range []string{".", "..", "a.txt", "b.txt"} {
		if !names[want] {
			t.Errorf("READDIR 缺少 %q，实际=%v", want, names)
		}
	}

	// 越界 LOOKUP ".." 必须被拒
	var lw xdrWriter
	lw.opaque(id[:])
	lw.str("..")
	resp, _ = s.handle(rpcCall(rpcProgNFS, rpcVersNFS, 3, lw.buf))
	r = acceptBody(t, resp)
	if st := r.u32(); st == nfsOK {
		t.Fatal("LOOKUP .. 不应成功")
	}

	// 写操作必须 ROFS
	var ww xdrWriter
	ww.opaque(id[:])
	resp, _ = s.handle(rpcCall(rpcProgNFS, rpcVersNFS, 7, ww.buf))
	r = acceptBody(t, resp)
	if st := r.u32(); st != nfsErrROFS {
		t.Fatalf("WRITE 应返回 ROFS，实际 %d", st)
	}

	// 未知程序应回复 PROG_UNAVAIL（不 panic）
	resp, err = s.handle(rpcCall(999999, 3, 0, nil))
	if err != nil || resp == nil {
		t.Fatalf("未知 prog 应返回拒绝应答: err=%v resp=%v", err, resp)
	}
}
