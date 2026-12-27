package botguard

import (
	crand "crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	mrand "math/rand/v2"
	"time"
)

// MaxUUID is the open platform's uuid length cap on the send/reply message APIs.
const MaxUUID = 50

// ReplyUUID is the deterministic idempotency key for a reply: same parent message, same purpose
// (kind: c card, f rich-text fallback, t plain text, n note) and same content replay the same key
// even across a restart; different content gets a different key, so the gateway does not dedupe it.
// inThread distinguishes a thread reply from a plain reply to the same parent with the same text.
func ReplyUUID(messageID, kind, content string, inThread bool) string {
	if inThread {
		content = "thread\x00" + content
	}
	sum := sha256.Sum256([]byte(content))
	fp := hex.EncodeToString(sum[:6])
	u := "r:" + messageID + ":" + kind + fp
	if len(u) <= MaxUUID {
		return u
	}
	keep := MaxUUID - len("r:") - len(":"+kind) - len(fp)
	if keep < 1 {
		keep = 1
	}
	return "r:" + messageID[:keep] + ":" + kind + fp
}

// SendUUID is a one-logical-send key for sends without a parent message to anchor to: random per
// call, never content-derived, so two legitimate sends are never deduped while retries replay it.
func SendUUID() string {
	var b [8]byte
	if _, err := crand.Read(b[:]); err != nil {
		binary.LittleEndian.PutUint64(b[:], uint64(time.Now().UnixNano())^mrand.Uint64())
	}
	return "s:" + hex.EncodeToString(b[:6])
}
