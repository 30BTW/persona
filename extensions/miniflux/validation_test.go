package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

var (
	bidiALM = string(rune(0x061C)) // Arabic Letter Mark
	bidiRLO = string(rune(0x202E))
	bidiLRE = string(rune(0x202A))
	bidiLRI = string(rune(0x2066))
)

func TestValidRequestIDRejectsControlBidiAndInvalidUTF8(t *testing.T) {
	bad := []string{
		"a\x00b",
		"a\x1fb",
		"a" + bidiALM + "b",
		"a" + bidiRLO + "b",
		"a" + bidiLRE + "b",
		"a" + bidiLRI + "b",
		string([]byte{0xff}),
		"   ",
	}
	for _, id := range bad {
		if err := validRequestID(id); err == nil {
			t.Fatalf("invalid request id %q accepted", id)
		}
	}
	if err := validRequestID("req-42:ok"); err != nil {
		t.Fatalf("plain id rejected: %v", err)
	}
}

func TestValidDraftIDRejectsWhitespaceAndControls(t *testing.T) {
	for _, draft := range []string{
		"a b", "a\tb", " a", "a ", "a\x00", "a" + bidiALM, "a" + bidiRLO, string([]byte{0xff}),
	} {
		if validDraftID(draft) {
			t.Fatalf("invalid draft id %q accepted", draft)
		}
	}
	if !validDraftID("") || !validDraftID("0123456789abcdef0123456789abcdef") {
		t.Fatal("empty or hex draft should be valid")
	}
}

func TestReadStateRejectsBadDraftID(t *testing.T) {
	for _, draft := range []string{"a b", "a\tb", "a\x00", "a" + bidiRLO} {
		st := pageState{Mode: "detail", EntryID: 42, DraftID: draft}
		r := &ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(st)}}
		if _, err := readState(r); err == nil {
			t.Fatalf("readState accepted draft %q", draft)
		}
	}
}

func TestOpenWriteStoreMissingFileReturnsEmpty(t *testing.T) {
	dir := t.TempDir()
	s, err := openWriteStore(dir)
	if err != nil || s == nil {
		t.Fatalf("missing file should open as empty store: s=%v err=%v", s, err)
	}
	if len(s.entries) != 0 {
		t.Fatalf("expected no entries, got %d", len(s.entries))
	}
	if _, err := os.Stat(filepath.Join(dir, "write-receipts.json")); !os.IsNotExist(err) {
		t.Fatalf("receipt file should not exist yet, stat err=%v", err)
	}
}
