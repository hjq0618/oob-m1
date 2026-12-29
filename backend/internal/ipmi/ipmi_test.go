package ipmi

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"oob-m1/internal/config"
	"oob-m1/internal/cred"
	"oob-m1/internal/store"
)

// testCipher 构造与 web_test 同口径的主密钥 + 密码机（环境注入 + 合法信封）。
func testCipher(t *testing.T) *cred.Cipher {
	t.Helper()
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = byte(i + 7)
	}
	t.Setenv(config.EnvMasterKey, base64.StdEncoding.EncodeToString(raw))
	mk, err := cred.LoadMasterKey(config.Config{})
	if err != nil {
		t.Fatal(err)
	}
	return cred.NewCipher(mk)
}

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := store.Open(t.TempDir() + "/ipmi-test.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// insertAsset 插入一个资产；withCred 时写入合法 envelope 密文，否则密文为空。
func insertAsset(t *testing.T, db *sql.DB, tc *cred.Cipher, name, ip, proto string, withCred bool) int64 {
	t.Helper()
	var enc string
	if withCred {
		e, err := tc.Encrypt("test-pw")
		if err != nil {
			t.Fatal(err)
		}
		enc = e
	}
	id, err := store.Insert(db, store.AssetWrite{
		Name: name, BMCIp: ip, Protocol: proto, Username: "admin", PasswordEnc: enc, Group: "G",
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestFakeClient_PowerScenarios(t *testing.T) {
	cases := map[string]string{
		"ok":       "",
		"authfail": CodeAuth,
		"timeout":  CodeTimeout,
		"connect":  CodeConnect,
	}
	for scen, want := range cases {
		c := newFakeClient(scen)
		err := c.Power("on")
		if want == "" {
			if err != nil {
				t.Fatalf("scenario=%s 期望成功，得到 %v", scen, err)
			}
			continue
		}
		got := AsCode(err)
		if got != want {
			t.Fatalf("scenario=%s 期望错误码 %q，得到 %q", scen, want, got)
		}
	}
}

func TestFakeClient_SensorsAndFRU(t *testing.T) {
	ok := newFakeClient("ok")
	rs, err := ok.Sensors()
	if err != nil || len(rs) == 0 {
		t.Fatalf("Sensors(ok) 应返回归一化行，得到 err=%v len=%d", err, len(rs))
	}
	fr, err := ok.FRU()
	if err != nil || len(fr) == 0 {
		t.Fatalf("FRU(ok) 应返回字段，得到 err=%v", err)
	}
	pf := newFakeClient("parsefail")
	if _, err := pf.Sensors(); AsCode(err) != CodeParse {
		t.Fatalf("Sensors(parsefail) 应 T-55，得到 %v", err)
	}
	if _, err := pf.FRU(); AsCode(err) != CodeParse {
		t.Fatalf("FRU(parsefail) 应 T-55，得到 %v", err)
	}
}

func TestFakeClient_SolReadPumpsLines(t *testing.T) {
	c := newFakeClient("sol")
	ch := make(chan []byte, 16)
	if err := c.SolRead(ch); err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	for b := range ch {
		got.Write(b)
	}
	if !bytes.Contains(got.Bytes(), []byte("iDRAC6 Login")) {
		t.Fatalf("SOL 回显应包含示例串口行，得到 %q", got.String())
	}
}

// TestService_BusinessErrorMapping 覆盖 MTC-06 / MTC-07：非 IPMI → T-50；无凭据 → T-51。
func TestService_BusinessErrorMapping(t *testing.T) {
	db := testDB(t)
	tc := testCipher(t)
	s := NewService(db, tc)
	s.clientForTest = func() Client { return newFakeClient("ok") }

	// 非 IPMI 资产（有凭据也应先判协议）
	idRedfish := insertAsset(t, db, tc, "Redfish-1", "10.0.0.1", "Redfish", true)
	if _, err := s.Power(idRedfish, "on"); AsCode(err) != CodeNotIPMI {
		t.Fatalf("非 IPMI 应 T-50，得到 %v", err)
	}

	// 无凭据的 IPMI 资产（密文为空）
	idNoCred := insertAsset(t, db, tc, "NoCred", "10.0.0.2", "IPMI", false)
	if _, err := s.Power(idNoCred, "on"); AsCode(err) != CodeNoCred {
		t.Fatalf("无凭据应 T-51，得到 %v", err)
	}

	// 正常 IPMI 资产（有凭据）→ 走 fakeClient(ok)
	idOK := insertAsset(t, db, tc, "OK", "10.0.0.3", "IPMI", true)
	res, err := s.Power(idOK, "on")
	if err != nil || res.Status != "ok" {
		t.Fatalf("正常 IPMI 应成功，得到 err=%v res=%+v", err, res)
	}

	// 业务失败映射（authfail）
	s.clientForTest = func() Client { return newFakeClient("authfail") }
	if _, err := s.Power(idOK, "on"); AsCode(err) != CodeAuth {
		t.Fatalf("认证失败应 T-53，得到 %v", err)
	}

	// 电源状态查询（action=status）：不动作，只读当前状态。
	s.clientForTest = func() Client { return newFakeClient("ok") }
	st, err := s.Power(idOK, "status")
	if err != nil || st.Status != "ok" || st.PowerState != "on" {
		t.Fatalf("status 应返回 on，得到 err=%v res=%+v", err, st)
	}
	s.clientForTest = func() Client { return newFakeClient("authfail") }
	if _, err := s.Power(idOK, "status"); AsCode(err) != CodeAuth {
		t.Fatalf("status 认证失败应 T-53，得到 %v", err)
	}
}

func TestParseChassisStatus(t *testing.T) {
	if st, err := parseChassisStatus([]byte{0x01, 0x00}); err != nil || st != "on" {
		t.Fatalf("bit0=1 应为 on，得到 %q err=%v", st, err)
	}
	if st, err := parseChassisStatus([]byte{0x00, 0x00}); err != nil || st != "off" {
		t.Fatalf("bit0=0 应为 off，得到 %q err=%v", st, err)
	}
	// 其他位不应影响判定（仅看 bit0）。
	if st, _ := parseChassisStatus([]byte{0xFE}); st != "off" {
		t.Fatalf("bit0=0 且其他位为 1 时仍应判 off，得到 %q", st)
	}
	if _, err := parseChassisStatus(nil); AsCode(err) != CodeParse {
		t.Fatalf("空响应应 T-55")
	}
}

// TestService_SolLifecycle 覆盖 SOL 会话管理（开启/复用/状态/输入/流/SSE/关闭）。
func TestService_SolLifecycle(t *testing.T) {
	db := testDB(t)
	tc := testCipher(t)
	s := NewService(db, tc)
	s.clientForTest = func() Client { return newFakeClient("sol") }
	id := insertAsset(t, db, tc, "SOL", "10.0.0.4", "IPMI", true)

	sess, err := s.SolStart(id)
	if err != nil || sess.Status != "active" {
		t.Fatalf("SolStart 应成功且 active，得到 err=%v sess=%+v", err, sess)
	}
	if _, ok := s.GetSession(id); !ok {
		t.Fatal("GetSession 应命中已开启会话")
	}
	// 单资产复用：再次开启返回同一会话而非新建。
	sess2, err := s.SolStart(id)
	if err != nil || sess2.ID != sess.ID {
		t.Fatal("单资产应复用既有会话")
	}
	// 输入透传不应报错。
	if err := s.SolInput(id, []byte("ls\r")); err != nil {
		t.Fatalf("SolInput 不应报错，得到 %v", err)
	}
	// 流：读取 SSE，会话关闭后 readCh 关闭 → SolStream 自然结束。
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	done := make(chan struct{})
	go func() { s.SolStream(id, rec, req); close(done) }()
	time.Sleep(20 * time.Millisecond)
	if err := s.SolStop(id); err != nil {
		t.Fatalf("SolStop 应成功，得到 %v", err)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("SolStream 未在会话关闭后及时结束")
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("iDRAC6 Login")) {
		t.Fatalf("SSE 应回显 SOL 数据，得到 %q", rec.Body.String())
	}
	if _, ok := s.GetSession(id); ok {
		t.Fatal("关闭后 GetSession 应未命中")
	}
	s.CloseAll()
}

// TestService_SolLimit 覆盖 MTC-11：并发上限 4，第 5 个 → T-57。
func TestService_SolLimit(t *testing.T) {
	db := testDB(t)
	tc := testCipher(t)
	s := NewService(db, tc)
	s.clientForTest = func() Client { return newFakeClient("ok") }
	var ids []int64
	for i := 0; i < 5; i++ {
		ids = append(ids, insertAsset(t, db, tc, "LIM", "10.1."+strconv.Itoa(i+1)+".9", "IPMI", true))
	}
	for i := 0; i < 4; i++ {
		if _, err := s.SolStart(ids[i]); err != nil {
			t.Fatalf("前 4 个会话应成功，#%d 得到 %v", i, err)
		}
	}
	if _, err := s.SolStart(ids[4]); AsCode(err) != CodeSolLimit {
		t.Fatalf("第 5 个会话应 T-57，得到 %v", err)
	}
	s.CloseAll()
}

// TestService_SolStopIdempotent 覆盖 MTC-12 幂等：关闭不存在的会话返回 T-56。
func TestService_SolStopIdempotent(t *testing.T) {
	db := testDB(t)
	tc := testCipher(t)
	s := NewService(db, tc)
	if err := s.SolStop(99999); AsCode(err) != CodeSolNotFound {
		t.Fatalf("关闭不存在会话应 T-56，得到 %v", err)
	}
}

// TestService_SolIdleTimeout 覆盖 MTC-12：空闲定时器（此处用极短超时验证释放逻辑）。
func TestService_SolIdleTimeout(t *testing.T) {
	db := testDB(t)
	tc := testCipher(t)
	s := NewService(db, tc)
	s.clientForTest = func() Client { return newFakeClient("ok") }
	s.idleTimeout = 30 * time.Millisecond // 覆盖默认 30min，使定时器可观测
	id := insertAsset(t, db, tc, "TO", "10.2.2.2", "IPMI", true)
	if _, err := s.SolStart(id); err != nil {
		t.Fatal(err)
	}
	// 不调用 SolStop/CloseAll，等待空闲定时器自动释放。
	deadline := time.Now().Add(1500 * time.Millisecond)
	for {
		if _, ok := s.GetSession(id); !ok {
			break // 空闲定时器已释放会话
		}
		if time.Now().After(deadline) {
			t.Fatal("空闲定时器未在预期内释放会话")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
