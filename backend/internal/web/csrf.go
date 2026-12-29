package web

import (
	"crypto/rand"
	"encoding/base64"
	"sync"
)

// CSRFToken 是进程级单 token：启动生成一次、生命周期内不轮换、仅内存、
// 不写 DB / 日志 / CSV / API / health、不作为 Cookie。
type CSRFToken struct {
	mu    sync.RWMutex
	value string
}

func NewCSRFToken() (*CSRFToken, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	return &CSRFToken{value: base64.RawURLEncoding.EncodeToString(b)}, nil
}

func (t *CSRFToken) Token() string {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.value
}
