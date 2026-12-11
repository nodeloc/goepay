package worker

import "testing"

func TestIsSuccessAck(t *testing.T) {
	for body, want := range map[string]bool{
		"success":         true,
		" SUCCESS\n":      true,
		"\ufeffsuccess":   true,
		"success<br>":     true,
		"Success!":        true,
		"successful":      true,
		"":                false,
		"fail":            false,
		"unsuccess":       false,
		"ok":              false,
		"<html>success":   false,
		"succes":          false,
		"error: success?": false,
		"\ufeff  fail ":   false,
	} {
		if got := isSuccessAck([]byte(body)); got != want {
			t.Errorf("isSuccessAck(%q) = %v，期望 %v", body, got, want)
		}
	}
}
