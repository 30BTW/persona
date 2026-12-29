package sidebar

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// DirectionTreeETag builds a deterministic weak ETag for a settled direction-tree result.
// Mixing the process instance, generation, content digest, and layout mode ensures restarts,
// generation bumps, content changes, and conversation_homes layout switches never alias.
func DirectionTreeETag(instance string, gen uint64, digest [sha256.Size]byte, conversationHomes bool) string {
	h := sha256.New()
	writeDigestString(h, "dt1")
	writeDigestString(h, instance)
	writeDigestU64(h, gen)
	writeDigestBytes(h, digest[:])
	if conversationHomes {
		writeDigestU64(h, 1)
	} else {
		writeDigestU64(h, 0)
	}
	sum := h.Sum(nil)
	return `W/"dt1-` + hex.EncodeToString(sum[:16]) + `"`
}

// WriteDirectionTree serves a cached direction-tree JSON body with conditional ETag 304 handling.
// When tag is empty (e.g. a partial/degraded build), no ETag is emitted and the full body is written.
func WriteDirectionTree(w http.ResponseWriter, r *http.Request, body []byte, tag string) {
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	if tag != "" {
		h.Set("Cache-Control", "private, no-cache")
		h.Set("ETag", tag)
		if assistantwire.WeakETagMatches(r.Header.Values("If-None-Match"), tag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	_, _ = w.Write(body)
}
