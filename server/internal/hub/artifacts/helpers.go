package artifacts

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
)

const roleFull = "full"

func hashToken(tok string) string {
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:])
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
