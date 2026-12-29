package pushburst

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// CollapseID keeps alert namespaces and managers apart without exposing their IDs to the transport.
func CollapseID(namespace, manager, id string) string {
	sum := sha256.New()
	sum.Write([]byte(namespace + "\x00"))
	sum.Write(binary.AppendUvarint(nil, uint64(len(manager))))
	sum.Write([]byte(manager))
	sum.Write([]byte(id))
	return namespace + ":" + hex.EncodeToString(sum.Sum(nil)[:16])
}

// ManagerCollapseID namespaces repeat notices by manager, independently of cards and other push kinds.
func ManagerCollapseID(manager, id string) string {
	if id == "" {
		return ""
	}
	return CollapseID("push", cmp.Or(manager, assistantwire.AssistantID), id)
}

// ReplyKey deduplicates retries without suppressing a different question in the same session.
func ReplyKey(sessionID, text, given string) string {
	if given = strings.TrimSpace(given); given != "" {
		return given
	}
	sum := sha256.Sum256([]byte(sessionID + "\x00" + strings.TrimSpace(text)))
	return "reply:" + sessionID + ":" + hex.EncodeToString(sum[:8])
}
