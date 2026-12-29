package pxe

// util.go —— 包内共享的 stdlib 小工具（零新增依赖）。
// 全部只处理字节/路径，绝不接触凭据、绝不输出用户输入值。

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
)

var errTooLarge = errors.New("pxe: input exceeds size limit")

// readLimited 用 io.LimitReader 强制大小上限；超限返回 errTooLarge。
// max<=0 表示不限制（仅用于校验阶段，分发阶段必传 >0）。
func readLimited(r io.Reader, max int64) ([]byte, error) {
	if max <= 0 {
		return io.ReadAll(r)
	}
	lr := io.LimitReader(r, max+1)
	b, err := io.ReadAll(lr)
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, errTooLarge
	}
	return b, nil
}

func hexDecode(s string) ([]byte, error) { return hex.DecodeString(s) }

func hexEncode(b []byte) string { return hex.EncodeToString(b) }

// verifyWithKey 常量时间比对（密钥为空 → false）。
func verifyWithKey(key, b, mac []byte) bool {
	if len(key) != hmacKeyLen || len(mac) != sha256.Size {
		return false
	}
	m := hmac.New(sha256.New, key)
	_, _ = m.Write(b)
	return hmac.Equal(m.Sum(nil), mac)
}

// atomicWriteBytes 写临时文件 → fsync 语义的 Rename 原子落盘。
// 失败删除临时文件，不落半成品（DEC-M4-06）。
func atomicWriteBytes(dest string, data []byte) error {
	_, err := atomicWrite(dest, bytesReader(data), int64(len(data))+1)
	return err
}

// stageWrite 把数据写进 target 同目录的临时文件，但**不改名到 target**，
// 返回临时路径与内容 SHA256。配合「先更新清单、再 rename」的发布顺序使用：
// 目标名下永远是完整文件（旧版或新版），不存在被截断的半成品。
func stageWrite(target string, data []byte) (tmpPath string, sha string, err error) {
	dir := filepath.Dir(target)
	if err := ensureDir(dir); err != nil {
		return "", "", err
	}
	if info, lerr := os.Lstat(target); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
		return "", "", errArtifactSymlink
	}
	tmp, err := os.CreateTemp(dir, ".oob-pxe-*")
	if err != nil {
		return "", "", err
	}
	cleanup := func() { _ = tmp.Close(); _ = os.Remove(tmp.Name()) }
	h := sha256.New()
	if _, err = io.Copy(io.MultiWriter(tmp, h), bytesReader(data)); err != nil {
		cleanup()
		return "", "", err
	}
	if err = tmp.Sync(); err != nil {
		cleanup()
		return "", "", err
	}
	if err = tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())
		return "", "", err
	}
	return tmp.Name(), hex.EncodeToString(h.Sum(nil)), nil
}

// bytesReader 把 []byte 包成 io.Reader（避免引入 bytes 包到调用点）。
func bytesReader(b []byte) io.Reader { return &sliceReader{b: b} }

type sliceReader struct {
	b []byte
	i int
}

func (r *sliceReader) Read(p []byte) (int, error) {
	if r.i >= len(r.b) {
		return 0, io.EOF
	}
	n := copy(p, r.b[r.i:])
	r.i += n
	return n, nil
}

// ensureDir 创建目录（已存在且非符号链接则复用）。
func ensureDir(dir string) error {
	info, err := os.Lstat(dir)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return errors.New("pxe: output dir is not a plain directory")
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.MkdirAll(dir, 0o700)
}

// safeJoin 把「固定根 + 清单精确相对名」拼成安全路径；拒绝符号链接目标。
func safeJoin(root, rel string) (string, error) {
	clean, ok := safeManifestName(rel)
	if !ok {
		return "", errArtifactName
	}
	full := filepath.Join(root, filepath.FromSlash(clean))
	if info, err := os.Lstat(full); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return "", errArtifactSymlink
	}
	return full, nil
}
