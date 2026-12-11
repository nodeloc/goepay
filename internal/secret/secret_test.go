package secret

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

func newBox(t *testing.T, fill byte) *Box {
	t.Helper()
	b, err := New(bytes.Repeat([]byte{fill}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSealOpenRoundTrip(t *testing.T) {
	b := newBox(t, 1)
	for _, plain := range []string{"a", "中文密钥 with spaces", strings.Repeat("x", 5000), `{"appid":"wx1","key":"k"}`} {
		ct, err := b.Seal(plain)
		if err != nil {
			t.Fatal(err)
		}
		// 单字符明文碰巧出现在 base64 密文里不说明任何问题，只对足够长的明文做包含检查
		if !strings.HasPrefix(ct, "enc:v1:") || (len(plain) >= 8 && strings.Contains(ct, plain)) {
			t.Fatalf("密文格式不对：%q", ct)
		}
		got, err := b.Open(ct)
		if err != nil || got != plain {
			t.Fatalf("got %q err=%v", got, err)
		}
	}
}

func TestSealIsRandomized(t *testing.T) {
	b := newBox(t, 1)
	a1, _ := b.Seal("same")
	a2, _ := b.Seal("same")
	if a1 == a2 {
		t.Fatal("同一明文两次加密结果应不同（随机 nonce）")
	}
}

func TestEmptyAndPlaintextPassThrough(t *testing.T) {
	b := newBox(t, 1)
	if ct, err := b.Seal(""); err != nil || ct != "" {
		t.Fatalf("空串应原样返回：%q %v", ct, err)
	}
	for _, s := range []string{"", "plain-legacy-key", "0123456789abcdef0123456789abcdef"} {
		got, err := b.Open(s)
		if err != nil || got != s {
			t.Fatalf("明文应原样返回：%q %v", got, err)
		}
	}
	if IsSealed("plain") || !IsSealed(b.MustSeal("x")) {
		t.Fatal("IsSealed 判断错误")
	}
}

func TestOpenRejectsTamperingAndWrongKey(t *testing.T) {
	b := newBox(t, 1)
	ct := b.MustSeal("secret-value")

	if _, err := newBox(t, 2).Open(ct); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("错误主密钥应失败：%v", err)
	}
	raw, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(ct, Prefix))
	raw[len(raw)-1] ^= 0x01
	if _, err := b.Open(Prefix + base64.StdEncoding.EncodeToString(raw)); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("篡改应失败：%v", err)
	}
	for _, bad := range []string{"enc:v1:", "enc:v1:!!!notbase64", "enc:v1:AAAA", "enc:v9:" + strings.TrimPrefix(ct, Prefix)} {
		if _, err := b.Open(bad); !errors.Is(err, ErrDecrypt) {
			t.Errorf("%q 应返回 ErrDecrypt，实际 %v", bad, err)
		}
	}
}

func TestNewRejectsBadKey(t *testing.T) {
	for _, n := range []int{0, 16, 31, 33} {
		if _, err := New(make([]byte, n)); err == nil {
			t.Errorf("长度 %d 的密钥应被拒绝", n)
		}
	}
	k, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(k)
	if err != nil || len(raw) != 32 {
		t.Fatalf("GenerateKey 输出不合法：%q", k)
	}
}

func TestJSONHelpers(t *testing.T) {
	b := newBox(t, 3)
	in := map[string]string{"appid": "2021", "private_key": "MIIE..."}
	ct, err := b.SealJSON(in)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]string
	if err := b.OpenJSON(ct, &out); err != nil || out["appid"] != "2021" || out["private_key"] != "MIIE..." {
		t.Fatalf("out=%v err=%v", out, err)
	}
	// 明文 JSON（导入/测试）同样可读
	out = nil
	if err := b.OpenJSON(`{"a":"b"}`, &out); err != nil || out["a"] != "b" {
		t.Fatalf("out=%v err=%v", out, err)
	}
	out = map[string]string{"keep": "1"}
	if err := b.OpenJSON("", &out); err != nil || out["keep"] != "1" {
		t.Fatalf("空串应保持 dst 不变：%v %v", out, err)
	}
	if err := b.OpenJSON("not json", &out); err == nil {
		t.Fatal("非法 JSON 应报错")
	}
}

func TestMask(t *testing.T) {
	cases := map[string]string{"": "", "abc": "****", "abcdefgh": "****", "abcdefghi": "abcd****fghi"}
	for in, want := range cases {
		if got := Mask(in, 4); got != want {
			t.Errorf("Mask(%q)=%q，期望 %q", in, got, want)
		}
	}
	if Mask("abcdef", 0) != "****" {
		t.Error("keep=0 应全部掩掉")
	}
}
