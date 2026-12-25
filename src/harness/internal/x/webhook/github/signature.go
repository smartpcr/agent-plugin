package github

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// verify reports whether signature, "sha256=" and 64 hexadecimal digits, is the
// HMAC-SHA256 of body under key. An empty key verifies nothing.
func verify(key string, body []byte, signature string) bool {
	digits, ok := strings.CutPrefix(signature, "sha256=")
	if !ok || key == "" || len(digits) != hex.EncodedLen(sha256.Size) {
		return false
	}
	got, err := hex.DecodeString(digits)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write(body)
	return hmac.Equal(got, mac.Sum(nil))
}
