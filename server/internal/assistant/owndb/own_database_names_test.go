package owndb

import (
	"strings"
	"testing"
)

func TestOwnDatabaseNames(t *testing.T) {
	if n := OwnDatabaseName("postgres://u:p@[fd00::20]:5432/jarvis?sslmode=disable"); n != "jarvis_manager" {
		t.Errorf("second database %s", n)
	}
	if n := OwnDatabaseName("postgres://u:p@[fd00::20]:5432/" + strings.Repeat("x", 70)); len(n) > 63 {
		t.Errorf("too long: %d", len(n))
	}
}
