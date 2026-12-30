package kbhistory

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestBuiltinRequiresMarketProgram(t *testing.T) {
	w := httptest.NewRecorder()
	program().HTTP.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/step", nil))
	if w.Code != http.StatusUpgradeRequired {
		t.Fatalf("built-in replied %d", w.Code)
	}
}
