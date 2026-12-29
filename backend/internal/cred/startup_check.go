package cred

// VerifyEnvelope 是启动期密文解密自检（A-03 / T-21）。
// 取库中任一条非空 password_enc 走完整解密流程：
//   - 成功 → 当前主密钥匹配；
//   - 任何失败（NoIdentityMatch / 格式错 / 版本未知 / 篡改）→ ErrMasterKeyMismatch。
//
// 本函数只读，绝不删改任何密文，也不落任何明文。
func (c *Cipher) VerifyEnvelope(envelope string) error {
	plain, err := c.Decrypt(envelope)
	if err != nil {
		return ErrMasterKeyMismatch
	}
	clear(plain)
	return nil
}
