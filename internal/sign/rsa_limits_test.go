package sign

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"math/big"
	"testing"
	"time"
)

// fakeModulus 返回一个 bits 位的奇数（不必真的是两个素数的乘积：解析公钥时不会、也无法检查）。
func fakeModulus(t *testing.T, bits int) *big.Int {
	t.Helper()
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), uint(bits-1)))
	if err != nil {
		t.Fatal(err)
	}
	n.SetBit(n, bits-1, 1)
	n.SetBit(n, 0, 1)
	return n
}

func pkixB64(t *testing.T, pub *rsa.PublicKey) string {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(der)
}

// 回归（安全审查 D6）：超大的 RSA 公钥（几万位模长 + 巨大的指数）会让每次验签耗掉近百毫秒 CPU。
// 解析时只接受 2048~4096 位、指数 65537。
func TestPublicKeyLimits(t *testing.T) {
	good, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParsePublicKey(pkixB64(t, &good.PublicKey)); err != nil {
		t.Fatalf("2048 位、指数 65537 的公钥应接受：%v", err)
	}
	// 4096 位是上限（含）
	if _, err := ParsePublicKey(pkixB64(t, &rsa.PublicKey{N: fakeModulus(t, 4096), E: 65537})); err != nil {
		t.Fatalf("4096 位公钥应接受：%v", err)
	}
	for _, bits := range []int{4097, 8192, 48000} {
		in := pkixB64(t, &rsa.PublicKey{N: fakeModulus(t, bits), E: 65537})
		if _, err := ParsePublicKey(in); !errors.Is(err, ErrKeyTooLarge) {
			t.Errorf("%d 位公钥应被拒绝：%v", bits, err)
		}
		if _, err := NormalizePublicKey(in); !errors.Is(err, ErrKeyTooLarge) {
			t.Errorf("%d 位公钥不应能落库：%v", bits, err)
		}
		// PKCS#1 写法同样拒绝
		p1 := base64.StdEncoding.EncodeToString(x509.MarshalPKCS1PublicKey(&rsa.PublicKey{N: fakeModulus(t, bits), E: 65537}))
		if _, err := ParsePublicKey(p1); !errors.Is(err, ErrKeyTooLarge) {
			t.Errorf("%d 位 PKCS#1 公钥应被拒绝：%v", bits, err)
		}
	}
	for _, e := range []int{3, 17, 65539, 1<<31 - 1} {
		in := pkixB64(t, &rsa.PublicKey{N: good.N, E: e})
		if _, err := ParsePublicKey(in); !errors.Is(err, ErrKeyExponent) {
			t.Errorf("指数 %d 的公钥应被拒绝：%v", e, err)
		}
	}
	// 审计里的那把钥匙：48000 位模长 + 巨大的指数。解析必须立刻拒绝（不做任何模幂运算）
	huge := pkixB64(t, &rsa.PublicKey{N: fakeModulus(t, 48000), E: 1<<31 - 1})
	start := time.Now()
	for i := 0; i < 50; i++ {
		if _, err := ParsePublicKey(huge); err == nil {
			t.Fatal("超大公钥不应解析成功")
		}
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("拒绝超大公钥不应耗时：50 次用了 %v", d)
	}
}

// 私钥同样受限：指数不是 65537 的私钥拒绝（用一把真实可用的 e=3 密钥验证走的是参数检查而不是格式错误）。
func TestPrivateKeyLimits(t *testing.T) {
	three := big.NewInt(3)
	prime := func() *big.Int {
		for {
			p, err := rand.Prime(rand.Reader, 1024)
			if err != nil {
				t.Fatal(err)
			}
			// 要求 gcd(3, p-1) = 1
			if new(big.Int).Mod(new(big.Int).Sub(p, big.NewInt(1)), three).Sign() != 0 {
				return p
			}
		}
	}
	var key *rsa.PrivateKey
	for key == nil {
		p, q := prime(), prime()
		n := new(big.Int).Mul(p, q)
		if p.Cmp(q) == 0 || n.BitLen() != 2048 {
			continue
		}
		phi := new(big.Int).Mul(new(big.Int).Sub(p, big.NewInt(1)), new(big.Int).Sub(q, big.NewInt(1)))
		d := new(big.Int).ModInverse(three, phi)
		if d == nil {
			continue
		}
		key = &rsa.PrivateKey{PublicKey: rsa.PublicKey{N: n, E: 3}, D: d, Primes: []*big.Int{p, q}}
		key.Precompute()
	}
	p1 := base64.StdEncoding.EncodeToString(x509.MarshalPKCS1PrivateKey(key))
	if _, err := ParsePrivateKey(p1); !errors.Is(err, ErrKeyExponent) {
		t.Fatalf("指数为 3 的私钥应被拒绝：%v", err)
	}
	if _, err := ParsePublicKey(pkixB64(t, &key.PublicKey)); !errors.Is(err, ErrKeyExponent) {
		t.Fatalf("指数为 3 的公钥应被拒绝：%v", err)
	}
	// GenerateKeyPair 生成的密钥对满足限制
	priv, pub, err := GenerateKeyPair(0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParsePrivateKey(priv); err != nil {
		t.Fatal(err)
	}
	if _, err := ParsePublicKey(pub); err != nil {
		t.Fatal(err)
	}
}
