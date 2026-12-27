package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestStrictJSONRejectsDuplicateAndFoldedKeys(t *testing.T) {
	t.Run("args exact duplicate", func(t *testing.T) {
		var in createArgs
		if err := decode([]byte(`{"text":"a","text":"b","title":"t"}`), &in); err == nil {
			t.Fatal("decode accepted exact duplicate key")
		}
	})
	t.Run("args folded duplicate", func(t *testing.T) {
		var in noteArgs
		if err := decode([]byte(`{"highlight_id":42,"Highlight_ID":43,"note":"n"}`), &in); err == nil {
			t.Fatal("decode accepted folded duplicate key")
		}
	})
	t.Run("state duplicate mode", func(t *testing.T) {
		_, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: `{"m":"","m":"detail"}`}})
		if err == nil {
			t.Fatal("page state accepted duplicate mode key")
		}
	})
	t.Run("receipts duplicate id", func(t *testing.T) {
		dir := t.TempDir()
		raw := `{"r1":{"key":"k","status":"done","started_at":"2026-12-27T00:00:00Z","text":"a"},` +
			`"r1":{"key":"k2","status":"pending","started_at":"2026-12-27T00:00:00Z"}}`
		if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("receipt store accepted duplicate receipt id")
		}
	})
	t.Run("connector duplicate request id", func(t *testing.T) {
		a := newApp()
		if _, err := a.connector(context.Background(), "status", json.RawMessage(`{"request_id":"a","request_id":"b"}`)); err == nil {
			t.Fatal("connector envelope accepted duplicate request_id")
		}
	})
}

func TestFoldJSONKeyCoversUnicodeOrbits(t *testing.T) {
	if got, want := foldJSONKey("Ⱥ"), foldJSONKey("ⱥ"); got != want {
		t.Fatalf("U+023A orbit folded to %q, U+2C65 to %q", got, want)
	}
	if foldJSONKey("args") != foldJSONKey("argſ") {
		t.Fatal("U+017F long-s did not fold to ASCII s")
	}

	orbits := 0
	for r := rune(0); r <= unicode.MaxRune; r++ {
		next := unicode.SimpleFold(r)
		if next != r && foldJSONKey(string(r)) == foldJSONKey(string(next)) {
			orbits++
		}
	}
	if orbits < 1000 {
		t.Fatalf("anti-vacuity gate: only %d SimpleFold orbits checked", orbits)
	}
}

func TestOpenWriteStorePreservesCaseSensitiveRequestIDs(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "write-receipts.json")
	raw := `{"Req-1":{"key":"k1","status":"done","started_at":"2026-12-27T00:00:00Z","text":"one"},` +
		`"req-1":{"key":"k2","status":"done","started_at":"2026-12-27T00:00:00Z","text":"two"}}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("case-sensitive request IDs were rejected: %v", err)
	}
	if len(store.entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(store.entries))
	}

	nestedFold := `{"Req-1":{"key":"k","KEY":"k2","status":"done","started_at":"2026-12-27T00:00:00Z"}}`
	if err := os.WriteFile(path, []byte(nestedFold), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir); err == nil {
		t.Fatal("nested folded receipt field keys were accepted")
	}
}

func TestInitWithoutTokenClearsPreviousCredential(t *testing.T) {
	dir := t.TempDir()
	a := newApp()
	initWithToken := &ext.Init{InitializeParams: wire.InitializeParams{
		Secrets:   map[string]string{"access_token": testToken},
		Extension: &wire.ExtensionInfo{DataDir: dir},
	}}
	if _, err := a.init(t.Context(), initWithToken, nil); err != nil {
		t.Fatal(err)
	}
	if got := a.status()["state"]; got != "ok" {
		t.Fatalf("configured state = %v, want ok", got)
	}

	withoutToken := &ext.Init{InitializeParams: wire.InitializeParams{
		Secrets:   map[string]string{},
		Extension: &wire.ExtensionInfo{DataDir: dir},
	}}
	if _, err := a.init(t.Context(), withoutToken, nil); err != nil {
		t.Fatal(err)
	}
	if got := a.status()["state"]; got != "not_configured" {
		t.Fatalf("removed token state = %v, want not_configured", got)
	}
	a.mu.RLock()
	token := a.client.token
	hub := a.hub
	a.mu.RUnlock()
	if token != "" {
		t.Fatalf("old token remained in memory: %q", token)
	}
	if hub != nil {
		t.Fatalf("hub remained after credential removal: %#v", hub)
	}
}

func TestInitTypedNilHubStaysNilInterface(t *testing.T) {
	dir := t.TempDir()
	a := newApp()
	var nilHub *ext.Hub
	if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
		Secrets:   map[string]string{"access_token": testToken},
		Extension: &wire.ExtensionInfo{DataDir: dir},
	}}, nilHub); err != nil {
		t.Fatal(err)
	}
	a.mu.RLock()
	hub := a.hub
	a.mu.RUnlock()
	if hub != nil {
		t.Fatalf("hub interface = %#v, want nil for typed-nil pointer", hub)
	}
}

func TestDoneWriteFailureRollsBackToPending(t *testing.T) {
	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	_, err = store.commit(context.Background(), "receipt-1", "readwise_library_create_highlight:key", func() (string, error) {
		calls++
		dir := filepath.Dir(store.path)
		if err := os.RemoveAll(dir); err != nil {
			return "", err
		}
		if err := os.WriteFile(dir, []byte("not a directory"), 0o600); err != nil {
			return "", err
		}
		return "created", nil
	})
	if err == nil {
		t.Fatal("expected final receipt write failure")
	}
	if got := store.entries["receipt-1"].Status; got != "pending" {
		t.Fatalf("in-memory status after write failure = %q, want pending", got)
	}
	_, err = store.commit(context.Background(), "receipt-1", "readwise_library_create_highlight:key", func() (string, error) {
		calls++
		return "created twice", nil
	})
	if err == nil {
		t.Fatal("retried a receipt whose done write failed; want unknown-outcome error")
	}
	if calls != 1 {
		t.Fatalf("external function ran %d times, want 1", calls)
	}
}

func TestReceiptPathSymlinkIsRejected(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.json")
	if err := os.WriteFile(target, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "write-receipts.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir); err == nil {
		t.Fatal("accepted a symbolic-link receipt file")
	}
}

func overflowLibraryServer(t *testing.T, mode string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		items := make([]any, 0, 310)
		for i := 0; i < 310; i++ {
			if mode == "books" {
				items = append(items, map[string]any{"id": i + 1, "title": "Book", "author": "A"})
			} else {
				items = append(items, map[string]any{"id": i + 1, "text": "Highlight", "book_id": 7})
			}
		}
		_ = json.NewEncoder(w).Encode(page[any]{Count: len(items), Results: items})
	}))
}

func readwiseViewText(v *wire.View) string {
	var b strings.Builder
	for _, section := range v.Sections {
		for _, item := range section.Items {
			b.WriteString(item.Title)
			b.WriteString("\n")
			b.WriteString(item.Text)
			b.WriteString("\n")
		}
	}
	return b.String()
}

func TestListTruncationIsDisclosedAndCountMatchesShown(t *testing.T) {
	for _, mode := range []string{"books", "highlights"} {
		t.Run(mode, func(t *testing.T) {
			srv := overflowLibraryServer(t, mode)
			t.Cleanup(srv.Close)
			a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}

			var v *wire.View
			var err error
			if mode == "books" {
				v, err = a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{})
			} else {
				v, err = a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "highlights", BookID: 7})
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("CheckView: %v", err)
			}
			shown := 0
			for _, s := range v.Sections {
				for _, item := range s.Items {
					if item.Type == wire.ComponentRow {
						shown++
					}
				}
			}
			if shown != maxViewRecords {
				t.Fatalf("shown rows = %d, want %d", shown, maxViewRecords)
			}
			// The final page (no Next link) that exceeds the cap must still disclose truncation.
			want := fmt.Sprintf("Only the first %d", maxViewRecords)
			if !strings.Contains(readwiseViewText(v), want) {
				t.Fatalf("truncation not disclosed on final over-cap page:\n%s", readwiseViewText(v))
			}
		})
	}
}

func TestTruncationNotesAreTrilingualAndPassViewCheck(t *testing.T) {
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		t.Run(locale, func(t *testing.T) {
			texts := textsFor(locale)
			if texts.booksTruncated == "" || texts.highlightsTruncated == "" {
				t.Fatal("missing localized truncation copy")
			}
			if locale == "zh-Hans" && texts.books == "Books" {
				t.Fatal("Chinese book title still contains the English fallback")
			}
			if locale == "ja" && texts.books == "Books" {
				t.Fatal("Japanese book title still contains the English fallback")
			}

			for _, mode := range []string{"books", "highlights"} {
				srv := overflowLibraryServer(t, mode)
				a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
				var v *wire.View
				var err error
				if mode == "books" {
					v, err = a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{})
				} else {
					v, err = a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{Mode: "highlights", BookID: 7})
				}
				srv.Close()
				if err != nil {
					t.Fatal(err)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("%s %s CheckView: %v", locale, mode, err)
				}
				want := fmt.Sprintf(texts.booksTruncated, maxViewRecords)
				if mode == "highlights" {
					want = fmt.Sprintf(texts.highlightsTruncated, maxViewRecords)
				}
				if !strings.Contains(readwiseViewText(v), want) {
					t.Fatalf("%s %s missing %q in:\n%s", locale, mode, want, readwiseViewText(v))
				}
			}
		})
	}
}

func TestPageHardCapRejectsOversizedState(t *testing.T) {
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: fmt.Sprintf(`{"m":"highlights","b":7,"p":%d}`, maxPage+1)}}); err == nil {
		t.Fatal("state accepted a page beyond the hard cap")
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: fmt.Sprintf(`{"m":"highlights","b":7,"p":%d}`, maxPage)}}); err != nil {
		t.Fatalf("page at the cap was rejected: %v", err)
	}
}

func TestReadEmptyBodyAndDuplicateKeysFailClosed(t *testing.T) {
	t.Run("empty 200 body", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(srv.Close)
		if _, err := newClient(srv.URL, testToken).books(t.Context(), "articles", 1); err == nil {
			t.Fatal("empty 200 response for a read endpoint was treated as an empty list")
		}
	})
	t.Run("duplicate json key", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"count":1,"results":[],"results":[]}`))
		}))
		t.Cleanup(srv.Close)
		if _, err := newClient(srv.URL, testToken).books(t.Context(), "articles", 1); err == nil {
			t.Fatal("duplicate key in read response was accepted")
		}
	})
}

func TestWriteAcceptsEmpty200And204(t *testing.T) {
	for _, code := range []int{http.StatusNoContent, http.StatusOK} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if code == http.StatusNoContent {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			w.WriteHeader(http.StatusOK)
		}))
		c := newClient(srv.URL, testToken)
		if err := c.createHighlight(t.Context(), "text", "title", "", "", ""); err != nil {
			t.Fatalf("status %d create: %v", code, err)
		}
		srv.Close()
	}
}

func TestExactTopLevelKeyMatching(t *testing.T) {
	var in noteArgs
	// A single folded key must not be silently matched to the exact snake_case tag.
	if err := decode([]byte(`{"Highlight_ID":42,"note":"n"}`), &in); err == nil {
		t.Fatal("decode accepted a case/Unicode-folded top-level key")
	}
	if err := decode([]byte(`{"highlight_id":42,"note":"n"}`), &in); err != nil {
		t.Fatalf("exact canonical key rejected: %v", err)
	}
}

func TestReceiptDirectorySymlinkAndPathIsFileRejected(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "real")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(link); err == nil {
		t.Fatal("accepted a symlinked receipt directory")
	}

	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "write-receipts.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir); err == nil {
		t.Fatal("accepted a directory as the receipt file")
	}
}

func TestValidateOpenedReceiptClosesLstatOpenGap(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "write-receipts.json")
	if err := os.WriteFile(path, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	// Lstat reported absence but Open succeeded: a file appeared in the gap.
	if err := validateOpenedReceipt(f, nil, false); err == nil {
		t.Fatal("accepted a file that was absent at Lstat time")
	}
	// Same regular inode observed by Lstat and Open: trusted.
	if err := validateOpenedReceipt(f, info, true); err != nil {
		t.Fatalf("same inode was rejected: %v", err)
	}

	other := filepath.Join(dir, "other.json")
	if err := os.WriteFile(other, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	otherInfo, err := os.Lstat(other)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateOpenedReceipt(f, otherInfo, true); err == nil {
		t.Fatal("accepted an inode swapped after Lstat")
	}

	big := filepath.Join(dir, "big.json")
	if err := os.WriteFile(big, bytes.Repeat([]byte(" "), maxReceiptBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	bigInfo, err := os.Lstat(big)
	if err != nil {
		t.Fatal(err)
	}
	bigFile, err := os.Open(big)
	if err != nil {
		t.Fatal(err)
	}
	defer bigFile.Close()
	if err := validateOpenedReceipt(bigFile, bigInfo, true); err == nil {
		t.Fatal("accepted a receipt larger than the byte limit")
	}
}
