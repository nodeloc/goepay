package secret

import (
	"bytes"
	"errors"
	"testing"
)

func TestSealBytesRoundTrip(t *testing.T) {
	b := newBox(t, 7)
	plain := bytes.Repeat([]byte{0xff, 0xd8, 0x00, 0x42}, 1000)
	sealed, err := b.SealBytes(plain)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, plain[:64]) {
		t.Fatal("密文中不应出现明文片段")
	}
	got, err := b.OpenBytes(sealed)
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("往返失败：%v", err)
	}
	// 每次加密的 nonce 不同
	again, _ := b.SealBytes(plain)
	if bytes.Equal(again, sealed) {
		t.Fatal("两次加密结果不应相同")
	}
	// 篡改、换钥、截断都必须失败
	bad := append([]byte(nil), sealed...)
	bad[len(bad)-1] ^= 1
	if _, err := b.OpenBytes(bad); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("篡改应失败：%v", err)
	}
	if _, err := newBox(t, 8).OpenBytes(sealed); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("换钥应失败：%v", err)
	}
	if _, err := b.OpenBytes(sealed[:10]); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("截断应失败：%v", err)
	}
	// 文本密文不能当二进制密文解开
	txt, _ := b.Seal("hello")
	if _, err := b.OpenBytes([]byte(txt)); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("文本密文不应被 OpenBytes 接受：%v", err)
	}
}
