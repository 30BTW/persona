package hub

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHubClientRejectsOversizedResponseAndRedactsToken(t *testing.T) {
	const secretTok = "hub-secret-bearer-token-998877"

	t.Run("oversized body fails explicitly instead of truncating", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"` + strings.Repeat("x", hubResponseLimit+64) + `"}`))
		}))
		defer srv.Close()

		c := New(srv.URL, secretTok)
		_, err := c.GetSessionInfo(context.Background(), SessionRef{MachineID: "m1", SessionID: "s1"})
		if err == nil || !strings.Contains(err.Error(), "exceeded") {
			t.Fatalf("expected response size limit error, got %v", err)
		}
	})

	t.Run("error response redacts bearer token and clips oversized body", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("failed with token=" + secretTok + " " + strings.Repeat("E", 2000)))
		}))
		defer srv.Close()

		c := New(srv.URL, secretTok)
		_, err := c.StartConversation(context.Background(), StartRequest{Prompt: "hi"})
		if err == nil {
			t.Fatal("expected HTTP 500 error")
		}
		if strings.Contains(err.Error(), secretTok) {
			t.Fatalf("hub error leaked bearer token: %v", err)
		}
		if len([]rune(err.Error())) > maxHubErrorBodyRunes+128 {
			t.Fatalf("hub error snippet not bounded: len=%d", len([]rune(err.Error())))
		}
	})
}
