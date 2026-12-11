package secret

import (
	"bytes"
	"crypto/rand"
)

// binPrefix 是二进制密文的版本前缀（与文本密文 enc:v1: 同一把密钥、同一种算法，只是不做 base64）。
var binPrefix = []byte("encb1")

// binAAD 把二进制密文绑定到「文件内容」这一用途，防止与文本密文互相替换后被误解密。
var binAAD = []byte("github.com/nodeloc/goepay/secret/bytes/v1")

// SealBytes 加密任意二进制内容（如进件证件照片），输出：encb1 | nonce(12) | ciphertext+tag。
// 适合存入 BYTEA 列；比文本密文省去 base64 带来的三分之一体积。
func (b *Box) SealBytes(plain []byte) ([]byte, error) {
	ns := b.aead.NonceSize()
	out := make([]byte, len(binPrefix)+ns, len(binPrefix)+ns+len(plain)+b.aead.Overhead())
	copy(out, binPrefix)
	nonce := out[len(binPrefix):]
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return b.aead.Seal(out, nonce, plain, binAAD), nil
}

// OpenBytes 解密 SealBytes 的输出；格式不对或校验失败返回 ErrDecrypt。
func (b *Box) OpenBytes(sealed []byte) ([]byte, error) {
	ns := b.aead.NonceSize()
	if !bytes.HasPrefix(sealed, binPrefix) || len(sealed) < len(binPrefix)+ns+b.aead.Overhead() {
		return nil, ErrDecrypt
	}
	rest := sealed[len(binPrefix):]
	plain, err := b.aead.Open(nil, rest[:ns], rest[ns:], binAAD)
	if err != nil {
		return nil, ErrDecrypt
	}
	return plain, nil
}
