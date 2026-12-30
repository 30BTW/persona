// Package donealerttest provides test helpers for the donealert package that
// root-package tests cannot declare without reaching into private state.
//
//persona:layer testkit
package donealerttest

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/donealert"
)

// HandoverGen reads the turn generation for key from a book's handover snapshot.
func HandoverGen(t testing.TB, b *donealert.Book, key string) (int, bool) {
	t.Helper()
	raw, err := b.HandoverSnapshot(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var snap map[string]struct {
		Gen int `json:"gen"`
	}
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatal(err)
	}
	v, ok := snap[key]
	return v.Gen, ok
}
