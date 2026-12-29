// session.go —— Redfish Session 认证（X-Auth-Token）与 Basic 回退。
//
// 背景：DMTF 推荐先 POST /redfish/v1/SessionService/Sessions 换取 X-Auth-Token，
// 后续请求带 X-Auth-Token，避免每次请求都传 Basic。但不少 BMC（尤其国产与老固件）
// 关闭了 SessionService、或只接受 Basic，因此这里做「先试会话、失败静默回退」。
//
// 安全口径：明文口令只在 realClient 作用域内短暂存在，会话建立成功或回退 Basic 后
// 立即逐字节清零；token 仅在内存中，Close 时 DELETE 会话并清空。
package redfish

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// sessionAuthEnabled：OOB_REDFISH_AUTH=basic 可强制跳过会话，便于排障。
func sessionAuthEnabled() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("OOB_REDFISH_AUTH")))
	return v != "basic"
}

// withSessionCred 注入会话所需凭据（明文口令）。只在 openConn 作用域内调用；
// 口令所有权移交 client，由 ensureSession/Close 负责清零。
func (c *realClient) withSessionCred(user string, pass []byte) *realClient {
	if c == nil {
		return c
	}
	c.user = user
	c.pass = pass
	return c
}

// applyAuth 给请求挂认证头：已有会话用 X-Auth-Token，否则 Basic。
func (c *realClient) applyAuth(req *http.Request) {
	if c.token != "" {
		req.Header.Set("X-Auth-Token", c.token)
		return
	}
	if c.authHeader != "" {
		req.Header.Set("Authorization", c.authHeader)
	}
}

// ensureSession 懒建会话：只在第一次业务请求前尝试一次；失败则永久回退 Basic，
// 不重复发建会话请求，避免给不支持 SessionService 的 BMC 增加延迟。
func (c *realClient) ensureSession() {
	if c.token != "" {
		return
	}
	c.sessMu.Lock()
	defer c.sessMu.Unlock()
	if c.sessTried {
		return
	}
	c.sessTried = true
	if !sessionAuthEnabled() || c.user == "" || len(c.pass) == 0 {
		c.clearSessionPass()
		return
	}

	body := sessionBody(c.user, c.pass)
	req, err := http.NewRequest(http.MethodPost,
		c.baseURL+serviceRootPath+"/SessionService/Sessions", bytes.NewReader(body))
	if err != nil {
		c.clearSessionPass()
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if c.authHeader != "" {
		req.Header.Set("Authorization", c.authHeader)
	}
	client := *c.httpClient
	client.Timeout = c.timeout()
	resp, err := client.Do(req)
	if err != nil {
		c.clearSessionPass()
		return
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		c.clearSessionPass() // 404/405/501/401：该 BMC 不支持会话或凭据不被会话接受
		return
	}
	token := strings.TrimSpace(resp.Header.Get("X-Auth-Token"))
	if token == "" {
		c.clearSessionPass()
		return
	}
	uri := strings.TrimSpace(resp.Header.Get("Location"))
	if uri == "" {
		if m, err := ParseJSONMap(raw); err == nil {
			uri = strField(m, "@odata.id")
		}
	}
	if uri != "" && !strings.HasPrefix(uri, "/") && !strings.Contains(uri, "://") {
		uri = "/" + uri
	}
	c.token = token
	c.tokenURI = uri
	c.clearSessionPass()
}

// timeout 取 httpClient 的超时；未设置时回落到默认。
func (c *realClient) timeout() time.Duration {
	if c.httpClient != nil && c.httpClient.Timeout > 0 {
		return c.httpClient.Timeout
	}
	return redfishHTTPTimeout
}

// closeSession 尽力删除会话；失败不返回错误（BMC 可能不支持 DELETE）。
func (c *realClient) closeSession() {
	if c.token == "" || c.tokenURI == "" {
		return
	}
	target := c.tokenURI
	if !strings.Contains(target, "://") {
		target = c.baseURL + target
	}
	req, err := http.NewRequest(http.MethodDelete, target, nil)
	if err != nil {
		return
	}
	req.Header.Set("X-Auth-Token", c.token)
	client := *c.httpClient
	client.Timeout = c.timeout()
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
}

// clearSessionPass 逐字节清零会话口令，并置空引用。
func (c *realClient) clearSessionPass() {
	if c.pass != nil {
		for i := range c.pass {
			c.pass[i] = 0
		}
		c.pass = nil
	}
}

// clearToken 清空会话令牌。
func (c *realClient) clearToken() {
	c.token = ""
	c.tokenURI = ""
}

// sessionBody 手工拼 JSON，避免把口令转成不可清零的 string 副本。
func sessionBody(user string, pass []byte) []byte {
	b := []byte(`{"UserName":"`)
	b = appendJSONEscaped(b, []byte(user))
	b = append(b, `","Password":"`...)
	b = appendJSONEscaped(b, pass)
	b = append(b, `"}`...)
	return b
}

// appendJSONEscaped 按 JSON 规则转义单字节序列（口令仅含可打印 ASCII 时原样输出）。
func appendJSONEscaped(b, s []byte) []byte {
	for _, r := range s {
		switch r {
		case '"', '\\':
			b = append(b, '\\', r)
		case '\n':
			b = append(b, '\\', 'n')
		case '\r':
			b = append(b, '\\', 'r')
		case '\t':
			b = append(b, '\\', 't')
		default:
			if r < 0x20 {
				b = append(b, '\\', 'u', '0', '0', hexDigit(r>>4), hexDigit(r&0x0F))
			} else {
				b = append(b, r)
			}
		}
	}
	return b
}

func hexDigit(v byte) byte {
	if v < 10 {
		return '0' + v
	}
	return 'a' + (v - 10)
}
