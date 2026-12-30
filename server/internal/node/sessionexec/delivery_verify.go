package sessionexec

import (
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Delivery verifier input/output rules shared by the node's delivery gate.

type deliveryVerifierInput struct {
	Version    int    `json:"version"`
	Repository string `json:"repository"`
	Commit     string `json:"commit"`
}

// MarshalDeliveryVerifierInput encodes the verifier input document.
func MarshalDeliveryVerifierInput(repository, sha string) ([]byte, error) {
	return json.Marshal(deliveryVerifierInput{Version: 1, Repository: repository, Commit: sha})
}

// SafeDeliveryURL returns the http(s) URL a verifier may report, or "" for an
// unsafe or malformed value.
func SafeDeliveryURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 2048 || strings.ContainsAny(raw, "[]\"'\\\r\n\t") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Scheme != "https" && u.Scheme != "http" {
		return ""
	}
	return u.String()
}

// ClipDeliveryText trims and truncates verifier text to limit runes.
func ClipDeliveryText(s string, limit int) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return s
}

// GitMissingObject reports whether a git cat-file error names a missing object.
func GitMissingObject(err error) bool {
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "not a valid object name") || strings.Contains(text, "could not get object info") ||
		strings.Contains(text, "bad object") || strings.Contains(text, "missing object")
}

// FullSHA validates a full 40-character hexadecimal commit SHA.
func FullSHA(s string) bool {
	if len(s) != 40 {
		return false
	}
	for _, r := range s {
		if !unicode.Is(unicode.Hex_Digit, r) {
			return false
		}
	}
	return true
}

// SHAPrefix validates a 7..40 character hexadecimal commit prefix.
func SHAPrefix(s string) bool {
	if len(s) < 7 || len(s) > 40 {
		return false
	}
	for _, r := range s {
		if !unicode.Is(unicode.Hex_Digit, r) {
			return false
		}
	}
	return true
}

// DeliveryCheckoutRefusal classifies a checkout path error into the code the
// manager's delivery report shows.
func DeliveryCheckoutRefusal(err, offLimits, iCloud error) error {
	switch {
	case errors.Is(err, offLimits), errors.Is(err, iCloud):
		return &rpc.Error{Code: repositorywire.DeliveryCheckoutOffLimits, Message: "the task checkout is off limits on this computer"}
	case errors.Is(err, os.ErrNotExist):
		return &rpc.Error{Code: proto.CodeNoFolder, Message: "the task checkout folder is not there"}
	}
	return &rpc.Error{Code: proto.CodeNoFolder, Message: "the task checkout folder cannot be resolved"}
}
