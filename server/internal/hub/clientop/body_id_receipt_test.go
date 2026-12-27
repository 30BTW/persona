package clientop_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/clientop"
	"github.com/nwverse/persona/server/internal/hub/clientop/clientoptest"
)

func TestBodyIDReceiptDerivesTheOperation(t *testing.T) {
	refuse := func(w http.ResponseWriter, err error) {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
	}
	clientoptest.CheckBodyIDDerivation(t, func(kind string, next http.HandlerFunc) http.HandlerFunc {
		return clientop.BodyIDReceipt(kind, func(got string, next http.HandlerFunc) http.HandlerFunc {
			if got != kind {
				t.Errorf("receipt kind %q, want %q", got, kind)
			}
			return next
		}, refuse, next)
	})
}

func TestReclaim(t *testing.T) {
	const again, once = "runs_again", "runs_once"
	clientoptest.CheckReclaim(t, again, once, func(store *clientoptest.ReclaimStore, op *db.ClientOp) bool {
		if store == nil {
			return clientop.Reclaim(nil, op, op.Kind == again)
		}
		return clientop.Reclaim(store, op, op.Kind == again)
	})
}
