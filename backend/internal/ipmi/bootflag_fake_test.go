package ipmi

// bootflag_fake_test.go —— 同包不同文件为 fakeClient 追加方法（原 client.go 零改动）。
// 覆盖：能力就绪成功 / BMC 失败 / 能力未就绪（老 fake 不实现）/ 非 IPMI。

import "testing"

var _ BootDevSetter = (*fakeClient)(nil)

// scenario:
//
//	"bootfail" —— 模拟 BMC 拒绝设置启动项（T-58 completion）
//	其它       —— 成功
func (f *fakeClient) SetBootDevPxeOnce() error {
	if f.scenario == "bootfail" {
		return newErr(CodeCompletion)
	}
	return nil
}

var _ BootDevOnce = (*fakeClient)(nil)

// fakeClient 的 SetBootDevOnce / BootDev 实现在 fake_bootdev.go（生产文件），
// 因为 web 包测试也要注入 fakeClient 并命中 BootDevOnce 断言。

// legacyClient 刻意不实现 BootDevSetter：只嵌入 Client 接口，方法集里没有// SetBootDevPxeOnce，用来验证类型断言失败 → 能力未就绪（A-PXE-04，不编造能力）。
type legacyClient struct{ Client }

func TestSetBootPxeOnce_Success(t *testing.T) {
	db := testDB(t)
	tc := testCipher(t)
	s := NewService(db, tc)
	s.SetClientForTest(func() Client { return newFakeClient("ok") })
	id := insertAsset(t, db, tc, "IPMI-BOOT", "10.9.0.1", "IPMI", true)
	r, err := s.SetBootPxeOnce(id)
	if err != nil || r.Status != "ok" || r.Detail != "ok" {
		t.Fatalf("SetBootPxeOnce(ok) 应成功，err=%v res=%+v", err, r)
	}
}

func TestSetBootPxeOnce_BMCFail(t *testing.T) {
	db := testDB(t)
	tc := testCipher(t)
	s := NewService(db, tc)
	s.SetClientForTest(func() Client { return newFakeClient("bootfail") })
	id := insertAsset(t, db, tc, "IPMI-BOOTFAIL", "10.9.0.2", "IPMI", true)
	r, err := s.SetBootPxeOnce(id)
	if err == nil || r.Status != "fail" || AsCode(err) != CodeCompletion {
		t.Fatalf("BMC 失败应返回 completion 码，err=%v res=%+v", err, r)
	}
}

func TestSetBootPxeOnce_CapabilityNotReady(t *testing.T) {
	db := testDB(t)
	tc := testCipher(t)
	s := NewService(db, tc)
	// 老 fake 未实现独立能力接口 → 类型断言失败，不得 panic、不得编造成功。
	s.SetClientForTest(func() Client { return legacyClient{Client: newFakeClient("ok")} })
	id := insertAsset(t, db, tc, "IPMI-LEGACY", "10.9.0.3", "IPMI", true)
	r, err := s.SetBootPxeOnce(id)
	if err == nil || r.Status != "fail" {
		t.Fatalf("能力未就绪应返回失败，err=%v res=%+v", err, r)
	}
}

func TestSetBootPxeOnce_ProtocolAndCredentialGuards(t *testing.T) {
	db := testDB(t)
	tc := testCipher(t)
	s := NewService(db, tc)
	s.SetClientForTest(func() Client { return newFakeClient("ok") })
	// 非 IPMI → T-50
	notIPMI := insertAsset(t, db, tc, "RF", "10.9.0.4", "Redfish", true)
	if _, err := s.SetBootPxeOnce(notIPMI); AsCode(err) != CodeNotIPMI {
		t.Fatalf("非 IPMI 应 T-50，得到 %v", err)
	}
	// 无凭据 → T-51
	noCred := insertAsset(t, db, tc, "NoCred", "10.9.0.5", "IPMI", false)
	if _, err := s.SetBootPxeOnce(noCred); AsCode(err) != CodeNoCred {
		t.Fatalf("无凭据应 T-51，得到 %v", err)
	}
}

func TestRealClientImplementsBootDevSetter(t *testing.T) {
	// 编译期断言已由 var _ BootDevSetter = (*realClient)(nil) 覆盖；
	// 此处再以接口赋值验证一次，防止后续重构丢失能力。
	var c BootDevSetter = (*realClient)(nil)
	if c == nil {
		t.Fatal("realClient 应实现 BootDevSetter")
	}
}

// ---- Hdd 启动覆盖（BootDevOnce） ----

func TestBootFlagSelector(t *testing.T) {
	cases := map[string]byte{"pxe": 0x04, "hdd": 0x08}
	for dev, want := range cases {
		got, ok := bootFlagSelector(dev)
		if !ok || got != want {
			t.Fatalf("%s selector 应为 0x%02X，得到 0x%02X ok=%v", dev, want, got, ok)
		}
	}
	if _, ok := bootFlagSelector("cdrom"); ok {
		t.Fatal("未支持的设备必须拒绝，不做猜测")
	}
}

func TestBootDevName(t *testing.T) {
	cases := map[byte]string{0x00: "none", 0x04: "pxe", 0x08: "hdd", 0x14: "other"}
	for flags, want := range cases {
		if got := bootDevName(flags); got != want {
			t.Fatalf("flags 0x%02X 应解析为 %s，得到 %s", flags, want, got)
		}
	}
	// 高位（persistent/valid）不得影响设备判定
	if got := bootDevName(0xC8); got != "hdd" {
		t.Fatalf("0xC8 应仍判为 hdd，得到 %s", got)
	}
}

func TestSetBootHddOnce_Success(t *testing.T) {
	db := testDB(t)
	tc := testCipher(t)
	s := NewService(db, tc)
	s.SetClientForTest(func() Client { return newFakeClient("ok") })
	id := insertAsset(t, db, tc, "HDD-BOOT", "10.9.1.1", "IPMI", true)
	r, err := s.SetBootHddOnce(id)
	if err != nil || r.Status != "ok" {
		t.Fatalf("下发并读回一致应成功，err=%v res=%+v", err, r)
	}
}

func TestSetBootHddOnce_BMCFail(t *testing.T) {
	db := testDB(t)
	tc := testCipher(t)
	s := NewService(db, tc)
	s.SetClientForTest(func() Client { return newFakeClient("bootfail") })
	id := insertAsset(t, db, tc, "HDD-BOOTFAIL", "10.9.1.2", "IPMI", true)
	if _, err := s.SetBootHddOnce(id); AsCode(err) != CodeCompletion {
		t.Fatalf("BMC 拒绝应 T-58，得到 %v", err)
	}
}

func TestSetBootHddOnce_ReadbackMismatch(t *testing.T) {
	db := testDB(t)
	tc := testCipher(t)
	s := NewService(db, tc)
	s.SetClientForTest(func() Client { return newFakeClient("bootmismatch") })
	id := insertAsset(t, db, tc, "HDD-MISMATCH", "10.9.1.3", "IPMI", true)
	r, err := s.SetBootHddOnce(id)
	if err == nil || r.Status != "fail" || AsCode(err) != CodeCompletion {
		t.Fatalf("读回不是 hdd 必须判失败（T-58），得到 err=%v res=%+v", err, r)
	}
}

func TestSetBootHddOnce_CapabilityNotReady(t *testing.T) {
	db := testDB(t)
	tc := testCipher(t)
	s := NewService(db, tc)
	s.SetClientForTest(func() Client { return legacyClient{Client: newFakeClient("ok")} })
	id := insertAsset(t, db, tc, "HDD-LEGACY", "10.9.1.4", "IPMI", true)
	if _, err := s.SetBootHddOnce(id); err == nil {
		t.Fatal("能力未就绪必须失败，不得编造成功")
	}
}
