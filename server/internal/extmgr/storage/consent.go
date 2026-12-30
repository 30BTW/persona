package storage

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
)

// ReadRequest accepts exactly one action. Unknown flags cannot expand its authority.
func ReadRequest(w http.ResponseWriter, r *http.Request, in any) bool {
	reader := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	reader.DisallowUnknownFields()
	return reader.Decode(in) == nil && reader.Decode(new(any)) == io.EOF
}

func RetentionChoice(r *http.Request, key string, body *bool, fallback bool) (bool, bool) {
	values, present := r.URL.Query()[key]
	if !present {
		if body != nil {
			return *body, true
		}
		return fallback, true
	}
	if body != nil || len(values) != 1 || !slices.Contains([]string{"1", "0", "true", "false"}, values[0]) {
		return false, false
	}
	return values[0] == "1" || values[0] == "true", true
}

// Consent keeps destruction separate from choosing an unused space.
func Consent(r *http.Request, preview, digest string, discard *bool, confirmation *extwire.StorageConfirmation) (extension.PreviewRef, bool) {
	purge, valid := RetentionChoice(r, "discard_retained", discard, false)
	ref := extension.PreviewRef{PreviewID: preview, Digest: digest, DiscardRetained: purge}
	if confirmation != nil {
		if purge || preview != "" || confirmation.PreviewID == "" || len(confirmation.Choices) == 0 {
			return ref, false
		}
		ref.PreviewID, ref.StorageChoices = string(confirmation.PreviewID), confirmation.Choices
	}
	return ref, valid
}
