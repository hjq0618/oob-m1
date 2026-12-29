package cred

import (
	"encoding/base64"
	"os"
	"testing"

	"oob-m1/internal/config"
)

func TestLoadMasterKey_EnvPriorityAndFailClosed(t *testing.T) {
	t.Setenv(config.EnvMasterKey, "")
	t.Setenv(config.EnvAllowEphemeral, "")
	mk, err := LoadMasterKey(config.Config{})
	if err != ErrMasterKeyMissing || mk != nil {
		t.Fatalf("无 env / 无密钥链 / 无开关时必须 fail-closed，得到 mk=%v err=%v", mk, err)
	}
}

func TestLoadMasterKey_ValidEnv(t *testing.T) {
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = byte(i)
	}
	t.Setenv(config.EnvMasterKey, base64.StdEncoding.EncodeToString(raw))
	mk, err := LoadMasterKey(config.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if mk.Source != SourceEnv || mk.Ephemeral {
		t.Fatalf("应标记为 env 来源且非临时密钥，得到 %+v", mk.Source)
	}
	mk.Wipe()
}

func TestLoadMasterKey_RejectsMalformedEnv(t *testing.T) {
	cases := []string{"not-base64!!", base64.StdEncoding.EncodeToString([]byte("short")), base64.StdEncoding.EncodeToString(make([]byte, 64))}
	for _, v := range cases {
		t.Setenv(config.EnvMasterKey, v)
		_, err := LoadMasterKey(config.Config{})
		if err != ErrMasterKeyInvalid {
			t.Fatalf("非法主密钥必须按 T-20 拒绝，得到 %v", err)
		}
	}
}

func TestLoadMasterKey_EphemeralIsMemoryOnlyAndNonDeterministic(t *testing.T) {
	t.Setenv(config.EnvMasterKey, "")
	t.Setenv(config.EnvAllowEphemeral, "1")
	a, err := LoadMasterKey(config.Config{AllowEphemeral: true})
	if err != nil {
		t.Fatal(err)
	}
	b, err := LoadMasterKey(config.Config{AllowEphemeral: true})
	if err != nil {
		t.Fatal(err)
	}
	if !a.Ephemeral || !b.Ephemeral || a.Source != SourceEphemeral {
		t.Fatal("临时密钥必须标记为 ephemeral")
	}
	if a.key == b.key {
		t.Fatal("两次临时密钥不得相同（重启/重载即失效语义）")
	}
	if _, err := os.Stat("oob-master-key.key"); err == nil {
		t.Fatal("临时密钥绝不允许落盘")
	}
	a.Wipe()
	b.Wipe()
}
