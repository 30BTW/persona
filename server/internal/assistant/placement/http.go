package placement

import (
	"errors"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
)

// BodyLimit bounds one placement action request body.
const BodyLimit = 16 << 10

// DecodeAction validates the required todo_id path value and decodes the strict JSON action body.
func DecodeAction(w http.ResponseWriter, r *http.Request, dst any) (string, bool) {
	todoID := strings.TrimSpace(r.PathValue("todo_id"))
	if todoID == "" {
		apierr.Write(w, http.StatusBadRequest, errors.New("todo_id is required"))
		return "", false
	}
	if err := DecodeStrictJSON(w, r.Body, BodyLimit, dst); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return "", false
	}
	return todoID, true
}
