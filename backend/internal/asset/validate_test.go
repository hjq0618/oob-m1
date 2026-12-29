package asset

import (
	"reflect"
	"testing"
)

func validInput() Input {
	return Input{
		Name: "资产A", BMCIp: "192.0.2.1", Protocol: "ipmi",
		Vendor: "Dell", Username: "admin", Password: "pw",
		Group: "机房A", Port: "623", Tags: "prod;idrac",
	}
}

func TestV01_Name(t *testing.T) {
	cases := []struct {
		name string
		in   string
		ok   bool
	}{
		{"正常", "资产A", true},
		{"首尾空白归一", "  资产A  ", true},
		{"空", "   ", false},
		{"64 字符上界", string(make([]rune, 0)) + repeatRune('x', 64), true},
		{"65 字符越界", repeatRune('x', 65), false},
		{"控制字符", "资\x00产", false},
		{"换行", "资产\nA", false},
	}
	for _, tc := range cases {
		in := validInput()
		in.Name = tc.in
		_, errs := Validate(in)
		if got := errs["name"] == ""; got != tc.ok {
			t.Fatalf("V-01 %q: ok=%v errs=%v", tc.name, got, errs)
		}
	}
	in := validInput()
	in.Name = "  资产A  "
	c, _ := Validate(in)
	if c.Name != "资产A" {
		t.Fatal("name 应去首尾空白后存储")
	}
}

func repeatRune(r rune, n int) string {
	out := make([]rune, n)
	for i := range out {
		out[i] = r
	}
	return string(out)
}

func TestV02_IPLiteralOnly(t *testing.T) {
	valid := []string{"192.0.2.1", "10.0.0.1", "255.255.255.255", "2001:db8::1", "::1", "fe80::abcd"}
	for _, ip := range valid {
		in := validInput()
		in.BMCIp = ip
		_, errs := Validate(in)
		if errs["bmc_ip"] != "" {
			t.Fatalf("合法 IP 字面量 %q 被拒绝: %v", ip, errs)
		}
	}
	invalid := []string{
		"", "bmc.example.com", "http://192.0.2.1", "192.0.2.1/24",
		"192.0.2.1:623", "192.0.2.1;rm -rf /", "192.0.2.1 && id",
		"192.0.2.1 ", " 192.0.2.1", "999.1.1.1", "192.0.2",
		"192.0.2.1#x", "$HOME", "127.0.0.1|cat", "192.0.2.1\n",
	}
	for _, ip := range invalid {
		in := validInput()
		in.BMCIp = ip
		_, errs := Validate(in)
		if errs["bmc_ip"] != CodeT02 {
			t.Fatalf("非法目标 %q 必须按 T-02 拒绝（防 SSRF/命令注入），得到 %v", ip, errs)
		}
	}
}

func TestV04_ProtocolCaseInsensitive(t *testing.T) {
	for raw, want := range map[string]string{
		"ipmi": "IPMI", "IPMI": "IPMI", "IpMi": "IPMI",
		"redfish": "Redfish", "REDFISH": "Redfish", "RedFish": "Redfish",
	} {
		in := validInput()
		in.Protocol = raw
		c, errs := Validate(in)
		if len(errs) != 0 || c.Protocol != want {
			t.Fatalf("protocol %q 应归一为 %q，得到 %q errs=%v", raw, want, c.Protocol, errs)
		}
	}
	in := validInput()
	in.Protocol = "SSH"
	_, errs := Validate(in)
	if errs["protocol"] != CodeT04 {
		t.Fatal("非枚举协议必须 T-04")
	}
}

func TestV05ToV10(t *testing.T) {
	in := validInput()
	in.Vendor = repeatRune('v', 65)
	_, errs := Validate(in)
	if errs["vendor"] != CodeT05 {
		t.Fatal("V-05 厂商超长")
	}

	in = validInput()
	in.Username = ""
	_, errs = Validate(in)
	if errs["username"] != CodeT06 {
		t.Fatal("V-06 口令非空时账号必填")
	}
	in = validInput()
	in.Password = ""
	_, errs = Validate(in)
	if errs["username"] != "" {
		t.Fatal("口令为空时账号可留空")
	}

	in = validInput()
	in.Password = repeatRune('p', 257)
	_, errs = Validate(in)
	if errs["password"] != CodeT07 {
		t.Fatal("V-07 口令 256 上限")
	}
	in = validInput()
	in.Password = "ab\x00cd"
	_, errs = Validate(in)
	if errs["password"] != CodeT07 {
		t.Fatal("V-07 口令不得含 NUL")
	}

	in = validInput()
	in.Group = repeatRune('g', 65)
	_, errs = Validate(in)
	if errs["group"] != CodeT08 {
		t.Fatal("V-08 分组超长")
	}

	in = validInput()
	in.Tags = "a;b;c;d;e;f;g;h;i;j;k"
	_, errs = Validate(in)
	if errs["tags"] != CodeT09 {
		t.Fatal("V-09 标签最多 10 个")
	}
	in = validInput()
	in.Tags = repeatRune('t', 33)
	_, errs = Validate(in)
	if errs["tags"] != CodeT09 {
		t.Fatal("V-09 单标签 ≤32")
	}
	in = validInput()
	in.Tags = "prod; prod ;idrac;;"
	c, errs := Validate(in)
	if errs["tags"] != "" || c.Tags != "prod;idrac" {
		t.Fatalf("V-09 应去空片段并去重，得到 %q errs=%v", c.Tags, errs)
	}

	for _, p := range []string{"0", "-1", "70000", "443.5", "abc", "+443", " 443x"} {
		in = validInput()
		in.Port = p
		_, errs = Validate(in)
		if errs["port"] != CodeT10 {
			t.Fatalf("V-10 端口 %q 必须拒绝", p)
		}
	}
	in = validInput()
	in.Port = ""
	c, errs = Validate(in)
	if errs["port"] != "" || c.Port != nil {
		t.Fatal("port 留空应为 NULL，不回写协议推导值")
	}
	in = validInput()
	in.Port = "65535"
	c, errs = Validate(in)
	if errs["port"] != "" || c.Port == nil || *c.Port != 65535 {
		t.Fatal("port 上界 65535 应通过")
	}
}

func TestV12_ReadOnlyFieldsAreNotPartOfInput(t *testing.T) {
	// Input 结构体只含 9 个可写字段：id / 时间戳 / 探活结果 /
	// password_enc / has_credential 无法进入写模型，天然静默忽略。
	rt := reflect.TypeOf(Input{})
	if rt.NumField() != 9 {
		t.Fatalf("写模型应恰好 9 个可写字段，得到 %d", rt.NumField())
	}
	for _, forbidden := range []string{
		"ID", "Id", "CreatedAt", "UpdatedAt", "ProbeStatus",
		"LastProbeAt", "PasswordEnc", "HasCredential",
	} {
		if _, ok := rt.FieldByName(forbidden); ok {
			t.Fatalf("只读字段 %q 不应出现在写模型中", forbidden)
		}
	}
}
