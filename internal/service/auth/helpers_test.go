package auth

import (
	"encoding/base64"
	"fmt"
	"testing"

	"golang.org/x/crypto/argon2"
)

func makeArgon2(t *testing.T, pw string, memory, time uint32, threads uint8) string {
	t.Helper()
	salt := []byte("fixed-test-salt!")
	key := argon2.IDKey([]byte(pw), salt, time, memory, threads, 32)
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s", memory, time, threads,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key))
}
