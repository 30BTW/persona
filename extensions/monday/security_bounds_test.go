package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"unicode"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestMutationNullDataIsRejected(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
	}{
		{name: "create", path: "create_item"},
		{name: "update", path: "change_multiple_column_values"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"data":{"` + tc.path + `":null}}`))
			}))
			t.Cleanup(srv.Close)
			c := newClient(srv.URL, testToken)
			var err error
			if tc.name == "create" {
				_, err = c.createItem(t.Context(), 7, "item")
			} else {
				_, err = c.updateStatusColumn(t.Context(), 7, 42, "status", "Done")
			}
			if err == nil {
				t.Fatal("null mutation result was reported as success")
			}
		})
	}
}

func TestInitWithoutTokenClearsPreviousCredential(t *testing.T) {
	dir := t.TempDir()
	a := newApp()
	initWithToken := &ext.Init{InitializeParams: wire.InitializeParams{
		Secrets:   map[string]string{"api_token": testToken},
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
	a.mu.RUnlock()
	if token != "" {
		t.Fatalf("old token remained in memory: %q", token)
	}
}

func TestWriteStoreDoneWriteFailureRollsBackToPending(t *testing.T) {
	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	_, err = store.commit(context.Background(), "receipt-1", "monday_create_item:key", func() (string, error) {
		calls.Add(1)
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

	_, err = store.commit(context.Background(), "receipt-1", "monday_create_item:key", func() (string, error) {
		calls.Add(1)
		return "created twice", nil
	})
	if err == nil {
		t.Fatal("retried a receipt whose disk write failed; want unknown-outcome error")
	}
	if calls.Load() != 1 {
		t.Fatalf("external function ran %d times, want 1", calls.Load())
	}
}

func TestStrictJSONRejectsDuplicateAndFoldedKeys(t *testing.T) {
	t.Run("args exact duplicate", func(t *testing.T) {
		var args createArgs
		if err := decode([]byte(`{"board_id":7,"board_id":8}`), &args); err == nil {
			t.Fatal("decode accepted exact duplicate key")
		}
	})
	t.Run("args folded duplicate", func(t *testing.T) {
		var args createArgs
		if err := decode([]byte(`{"board_id":7,"Board_ID":8}`), &args); err == nil {
			t.Fatal("decode accepted Unicode/ASCII folded duplicate key")
		}
	})
	t.Run("state duplicate", func(t *testing.T) {
		_, err := readState(&ext.UIRequest{UIParams: wire.UIParams{
			State: `{"m":"items","m":"detail","b":7}`,
		}})
		if err == nil {
			t.Fatal("page state accepted duplicate mode key")
		}
	})
	t.Run("receipts duplicate id", func(t *testing.T) {
		dir := t.TempDir()
		receiptPath := filepath.Join(dir, "write-receipts.json")
		raw := `{"r1":{"key":"k","status":"done","started_at":"2026-12-27T00:00:00Z","text":"a"},` +
			`"r1":{"key":"k2","status":"pending","started_at":"2026-12-27T00:00:00Z"}}`
		if err := os.WriteFile(receiptPath, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("receipt store accepted duplicate receipt ID")
		}
	})
	t.Run("connector duplicate request id", func(t *testing.T) {
		a := newApp()
		if _, err := a.connector(context.Background(), "status", json.RawMessage(`{"request_id":"a","request_id":"b"}`)); err == nil {
			t.Fatal("connector envelope accepted duplicate request_id")
		}
	})
}

func TestGraphQLResponseRejectsDuplicateDataKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"me":{"id":1,"name":"A"}},"data":{"me":{"id":2,"name":"B"}}}`))
	}))
	t.Cleanup(srv.Close)
	if _, err := newClient(srv.URL, testToken).me(t.Context()); err == nil {
		t.Fatal("GraphQL decoder accepted duplicate data key")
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

func TestBoardListTruncationIsDisclosed(t *testing.T) {
	a := &app{client: newClient(documentedBoards(t, 400).URL, testToken), receipts: newWriteStore("")}
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{})
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	for _, section := range v.Sections {
		for _, item := range section.Items {
			text.WriteString(item.Title)
			text.WriteString("\n")
			text.WriteString(item.Text)
			text.WriteString("\n")
		}
	}
	if !strings.Contains(text.String(), "Only the first 250 boards") {
		t.Fatalf("board truncation was not disclosed (items=%d)", len(v.Sections[0].Items))
	}
}

func TestEditDoesNotSilentlySwitchToAnotherStatusColumn(t *testing.T) {
	b := sampleBoard()
	b.Columns = append(b.Columns, column{
		ID: "priority", Title: "Priority", Type: "status",
		SettingsStr: `{"labels":{"0":"High","1":"Low"}}`,
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": boardPage{Boards: []board{b}}})
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}

	_, err := a.editorView(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{
		Mode: "edit", BoardID: 7, ItemID: 42, ColumnID: "deleted-column", DraftID: "draft-1",
	})
	if err == nil {
		t.Fatal("editor silently fell back to another status column")
	}
}

func TestTruncationNotesAreTrilingualAndPassViewCheck(t *testing.T) {
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		t.Run(locale, func(t *testing.T) {
			texts := textsFor(locale)
			if texts.boardsTruncated == "" || texts.labelsTruncated == "" {
				t.Fatal("missing localized truncation copy")
			}

			boardApp := &app{client: newClient(documentedBoards(t, 400).URL, testToken), receipts: newWriteStore("")}
			boardView, err := boardApp.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{})
			if err != nil {
				t.Fatal(err)
			}
			if err := wire.CheckView(boardView); err != nil {
				t.Fatalf("board view: %v", err)
			}
			if !viewContains(boardView, fmt.Sprintf(texts.boardsTruncated, maxBoards)) {
				t.Fatalf("missing board note in %s", locale)
			}

			labels := map[string]string{}
			for i := 0; i <= maxStatusChoices; i++ {
				labels[strconv.Itoa(i)] = fmt.Sprintf("Label %d", i)
			}
			settings, _ := json.Marshal(map[string]any{"labels": labels})
			b := sampleBoard()
			b.Columns[0].SettingsStr = string(settings)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"data": boardPage{Boards: []board{b}}})
			}))
			t.Cleanup(srv.Close)
			editApp := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
			editView, err := editApp.editorView(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{
				Mode: "edit", BoardID: 7, ItemID: 42, ColumnID: "status", Label: "Label 50", DraftID: "draft-1",
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := wire.CheckView(editView); err != nil {
				t.Fatalf("edit view: %v", err)
			}
			if !viewContains(editView, fmt.Sprintf(texts.labelsTruncated, maxStatusChoices)) {
				t.Fatalf("missing label note in %s", locale)
			}
			if locale == "zh-Hans" && texts.boards == "Boards" {
				t.Fatal("Chinese board title still contains English fallback")
			}
		})
	}
}

func viewContains(v *wire.View, want string) bool {
	for _, section := range v.Sections {
		for _, item := range section.Items {
			if strings.Contains(item.Title, want) || strings.Contains(item.Text, want) {
				return true
			}
		}
	}
	return false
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

func TestStatusChoicesPreserveHiddenSelectionAndDiscloseCap(t *testing.T) {
	labels := map[string]string{}
	for i := 0; i <= 50; i++ {
		labels[strconv.Itoa(i)] = fmt.Sprintf("Label %d", i)
	}
	settings, err := json.Marshal(map[string]any{"labels": labels})
	if err != nil {
		t.Fatal(err)
	}
	b := sampleBoard()
	b.Columns[0].SettingsStr = string(settings)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": boardPage{Boards: []board{b}}})
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}

	v, err := a.editorView(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{
		Mode: "edit", BoardID: 7, ItemID: 42, ColumnID: "status", Label: "Label 50", DraftID: "draft-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	var field *wire.Component
	var text strings.Builder
	for _, section := range v.Sections {
		for i := range section.Items {
			item := &section.Items[i]
			text.WriteString(item.Title)
			text.WriteString("\n")
			text.WriteString(item.Text)
			text.WriteString("\n")
			if item.Type == wire.ComponentField && item.Name == "label" {
				field = item
			}
		}
	}
	if field == nil {
		t.Fatalf("label field missing: %+v", v)
	}
	if field.Value != "Label 50" {
		t.Fatalf("selected label = %q, want hidden Label 50", field.Value)
	}
	if !strings.Contains(text.String(), "Only the first 50 status labels") {
		t.Fatalf("status label truncation was not disclosed:\n%s", text.String())
	}
}

func TestStatusChoicesKeepHardLimitAndCurrentSelection(t *testing.T) {
	labels := map[string]string{}
	for i := 0; i <= 50; i++ {
		labels[strconv.Itoa(i)] = fmt.Sprintf("Label %d", i)
	}
	settings, err := json.Marshal(map[string]any{"labels": labels})
	if err != nil {
		t.Fatal(err)
	}
	b := sampleBoard()
	b.Columns[0].SettingsStr = string(settings)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": boardPage{Boards: []board{b}}})
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}

	v, err := a.editorView(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{
		Mode: "edit", BoardID: 7, ItemID: 42, ColumnID: "status", Label: "Label 50", DraftID: "draft-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("view failed CheckView: %v", err)
	}
	var field *wire.Component
	for _, section := range v.Sections {
		for i := range section.Items {
			if section.Items[i].Type == wire.ComponentField && section.Items[i].Name == "label" {
				field = &section.Items[i]
			}
		}
	}
	if field == nil {
		t.Fatal("label field missing")
	}
	if len(field.Choices) > maxStatusChoices {
		t.Fatalf("choices = %d, want at most %d", len(field.Choices), maxStatusChoices)
	}
	if field.Value != "Label 50" {
		t.Fatalf("selected label = %q, want Label 50", field.Value)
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

func TestInitTypedNilHubDoesNotBecomeNonNilInterface(t *testing.T) {
	dir := t.TempDir()
	a := newApp()
	var nilHub *ext.Hub
	if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
		Secrets:   map[string]string{"api_token": testToken},
		Extension: &wire.ExtensionInfo{DataDir: dir},
	}}, nilHub); err != nil {
		t.Fatal(err)
	}

	a.mu.RLock()
	hub := a.hub
	a.mu.RUnlock()
	if hub != nil {
		t.Fatalf("hub interface = %#v, want nil", hub)
	}
}
