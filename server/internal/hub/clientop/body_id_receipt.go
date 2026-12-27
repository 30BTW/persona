package clientop

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/lazyre"
)

var uuidPattern = lazyre.New(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// IsUUID reports whether id has the form of an operation id.
func IsUUID(id string) bool { return uuidPattern.MatchString(id) }

// bodyIDLimit bounds the body read for its id.
const bodyIDLimit = 32 << 20

// BodyIDReceipt gives a call of kind the operation its body's id names, one per kind, and runs it through receipt.
// Such a call outlives its caller. A body that names no UUID goes to next as it came, for the manager to reject; one
// that cannot be read goes to refuse.
func BodyIDReceipt(kind string, receipt func(kind string, next http.HandlerFunc) http.HandlerFunc, refuse func(http.ResponseWriter, error), next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, bodyIDLimit))
		_ = r.Body.Close()
		if err != nil {
			refuse(w, err)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		var in struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(raw, &in) == nil && IsUUID(strings.TrimSpace(in.ID)) {
			sum := sha256.Sum256([]byte(compat.ReplyHashPrefix() + kind + ":" + strings.ToLower(strings.TrimSpace(in.ID))))
			sum[6], sum[8] = sum[6]&0x0f|0x80, sum[8]&0x3f|0x80
			r = r.Clone(context.WithoutCancel(r.Context()))
			r.Header.Set("X-Persona-Op-Id", fmt.Sprintf("%x-%x-%x-%x-%x", sum[:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16]))
			receipt(kind, next)(w, r)
			return
		}
		next(w, r)
	}
}
