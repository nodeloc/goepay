package worker

import "testing"

func TestIsSuccessAck(t *testing.T) {
	// 默认：与易支付一致，响应中包含 success / SUCCESS / Success 即成功
	for body, want := range map[string]bool{
		"success":                     true,
		" SUCCESS\n":                  true,
		"\ufeffsuccess":               true,
		"success<br>":                 true,
		"Success!":                    true,
		"successful":                  true,
		"<html>success":               true,
		"ok, result=SUCCESS":          true,
		"unsuccess":                   true, // 易支付同样视为成功
		"error: success?":             true,
		"":                            false,
		"fail":                        false,
		"ok":                          false,
		"succes":                      false,
		"sUcCeSs":                     false,
		"\ufeff  fail ":               false,
		"{\"code\":0,\"msg\":\"ok\"}": false,
	} {
		if got := isSuccessAck([]byte(body), false); got != want {
			t.Errorf("isSuccessAck(%q) = %v，期望 %v", body, got, want)
		}
	}
	// 严格模式：去空白后以 success 开头（不区分大小写）
	for body, want := range map[string]bool{
		"success":         true,
		" SUCCESS\n":      true,
		"\ufeffsuccess":   true,
		"success<br>":     true,
		"Success!":        true,
		"successful":      true,
		"sUcCeSs":         true,
		"":                false,
		"fail":            false,
		"unsuccess":       false,
		"ok":              false,
		"<html>success":   false,
		"succes":          false,
		"error: success?": false,
		"\ufeff  fail ":   false,
	} {
		if got := isSuccessAck([]byte(body), true); got != want {
			t.Errorf("严格模式 isSuccessAck(%q) = %v，期望 %v", body, got, want)
		}
	}
}
