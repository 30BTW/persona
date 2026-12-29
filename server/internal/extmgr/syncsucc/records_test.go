package syncsucc_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
	"github.com/nwverse/persona/server/internal/extmgr/syncsucc"
)

// The host's own commit is held to the same guards and operations as the extension's.
func TestACommitKeepsItsGuards(t *testing.T) {
	store, ctx := openStore(t), t.Context()
	at := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	rec := extension.Record{ID: "example", Source: extension.SourceInstalled, Version: "1.0.0", Manifest: json.RawMessage(`{"id":"example"}`), Enabled: true,
		Granted: extension.Permissions{Storage: &extension.StoragePermission{Records: []string{"notes"}}}, InstalledAt: at, UpdatedAt: at}
	if err := store.PutExtension(ctx, rec); err != nil {
		t.Fatal(err)
	}
	h, err := syncsucc.BindHostRun(ctx, store, rec)
	if err != nil {
		t.Fatal(err)
	}
	b64 := func(s string) *string { s = base64.StdEncoding.EncodeToString([]byte(s)); return &s }
	put := func(key string) wire.RecordOperation {
		return wire.RecordOperation{Op: "put", Collection: "notes", Key: key, ExpectedRevision: "0", SortKeyB64: b64(key), DataB64: b64(key)}
	}
	commit := func(guards []wire.RecordGuard, ops ...wire.RecordOperation) (wire.RecordsCommitResult, error) {
		return h.RecordsCommit(ctx, wire.RecordsCommitParams{Guards: guards, Ops: ops})
	}
	found := func(key string) *wire.StorageRecord {
		t.Helper()
		got, err := h.RecordsGet(ctx, wire.RecordsGetParams{Collection: "notes", Keys: []string{key}})
		if err != nil || len(got.Results) != 1 {
			t.Fatalf("%+v %v", got, err)
		}
		return got.Results[0].Record
	}
	first, err := commit(nil, put("a"))
	if err != nil || len(first.Heads) != 1 {
		t.Fatalf("%+v %v", first, err)
	}
	if _, err := commit([]wire.RecordGuard{{Collection: "notes", ExpectedHighSeq: "0"}}, put("b")); !errors.Is(storage.MapRecordError(err), storage.ErrConflict) || found("b") != nil {
		t.Fatalf("a commit that came too late: %v, stored %v", err, found("b") != nil)
	}
	if _, err := commit([]wire.RecordGuard{{Collection: "notes", ExpectedHighSeq: first.Heads[0].HighSeq}}, put("b")); err != nil || found("b") == nil {
		t.Fatalf("its guard holds: %v", err)
	}
	if _, err := commit([]wire.RecordGuard{{Collection: "others", ExpectedHighSeq: "0"}}, put("c")); !errors.Is(err, storage.ErrDenied) || found("c") != nil {
		t.Fatalf("a guard on a collection it may not read: %v", err)
	}
	// A check only looks. An operation nobody knows is refused, not taken for a removal.
	if _, err := commit(nil, wire.RecordOperation{Op: "check", Collection: "notes", Key: "a", ExpectedRevision: found("a").Revision}, put("d")); err != nil || found("a") == nil || found("d") == nil {
		t.Fatalf("check: %v, still there %v", err, found("a") != nil)
	}
	if _, err := commit(nil, wire.RecordOperation{Op: "unknown", Collection: "notes", Key: "a", ExpectedRevision: found("a").Revision}); !errors.Is(err, storage.ErrInvalid) || found("a") == nil {
		t.Fatalf("an unknown operation: %v, still there %v", err, found("a") != nil)
	}
}

func putNote(t *testing.T, h *syncsucc.Handle) {
	t.Helper()
	note := base64.StdEncoding.EncodeToString([]byte("kept"))
	if _, err := h.RecordsCommit(t.Context(), wire.RecordsCommitParams{Ops: []wire.RecordOperation{
		{Op: "put", Collection: "notes", Key: "note", ExpectedRevision: "0", SortKeyB64: &note, DataB64: &note}}}); err != nil {
		t.Fatal(err)
	}
}

func hasNote(t *testing.T, h *syncsucc.Handle) bool {
	t.Helper()
	got, err := h.RecordsGet(t.Context(), wire.RecordsGetParams{Collection: "notes", Keys: []string{"note"}})
	if err != nil {
		t.Fatal(err)
	}
	return len(got.Results) == 1 && got.Results[0].Record != nil
}
