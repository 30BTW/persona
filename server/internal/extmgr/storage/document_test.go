package storage_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
)

type storedDocument struct {
	data, next json.RawMessage
	revision   int
}

func storageMemoryScope() storage.Scope {
	at := time.Now().UTC()
	return storage.Scope{Plugin: "fixture-storage", PublicID: "fixture-storage", InstalledAt: at, UpdatedAt: at, Run: "fixture-run", Granted: &extension.StoragePermission{Patterns: []string{"state/*"}}}
}

// storageMemoryCall runs a guest call the way storageCall does, minus the
// process run identity, which only the trusted transport can set.
func storageMemoryCall(t testing.TB, backend *storedDocument, scope storage.Scope, method string, params any) any {
	t.Helper()
	raw, err := json.Marshal(params)
	if err != nil || wire.ValidateParams(method, raw) != nil {
		t.Fatal("invalid fixture params", method, err)
	}
	next, value, changed, err := storage.CallUpdate(scope, method, raw)(backend.data, scope.Run)
	if err != nil {
		t.Fatal(method, err)
	}
	backend.next = next
	if changed {
		backend.data = next
		backend.revision++
	}
	return value
}

func TestStorageCallReadsHandTheStoredDocumentBackAndWritesPersist(t *testing.T) {
	scope := storageMemoryScope()
	state := storage.NewState()
	state.Entries["state/progress"] = storage.Entry{Revision: "fixture-revision", Data: base64.StdEncoding.EncodeToString([]byte("stored progress"))}
	// Indented, so an encoded copy of the state cannot pass for these bytes.
	document, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	backend := &storedDocument{data: document}
	unchanged := func(method string, revision int, data json.RawMessage) {
		t.Helper()
		if backend.revision != revision || !bytes.Equal(backend.data, data) {
			t.Fatal(method, "wrote the document", backend.revision, revision)
		}
		if !bytes.Equal(backend.next, data) {
			t.Fatal(method, "handed back a re-encoded document instead of the stored one")
		}
	}
	reads := func(want storage.Entry) {
		t.Helper()
		revision, data := backend.revision, backend.data
		if value, ok := storageMemoryCall(t, backend, scope, "storage.get", wire.StorageKeyParams{Key: "state/progress"}).(storage.Entry); !ok || value != want {
			t.Fatal("get returned", value, "want", want)
		}
		unchanged("storage.get", revision, data)
		list, _ := storageMemoryCall(t, backend, scope, "storage.list", wire.StorageListParams{Prefix: "state/"}).(map[string]any)
		if items, _ := list["items"].([]storage.Item); !slices.Equal(items, []storage.Item{{Key: "state/progress", Revision: want.Revision}}) || list["more"] != false {
			t.Fatal("list returned", list)
		}
		unchanged("storage.list", revision, data)
	}
	reads(state.Entries["state/progress"])

	id, _ := storageMemoryCall(t, backend, scope, "storage.request", wire.StorageEmptyParams{}).(map[string]string)
	if id["request_id"] == "" {
		t.Fatal("request returned no request ID", id)
	}
	unchanged("storage.request", 0, document)
	put := wire.StorageTransactionParams{RequestID: id["request_id"], Operations: []wire.StorageOperation{{Kind: "put", Key: "state/progress", Data: base64.StdEncoding.EncodeToString([]byte("new progress"))}}}
	storageMemoryCall(t, backend, scope, "storage.transaction", put)
	saved, err := storage.Load(backend.data)
	if err != nil || backend.revision != 1 || saved.Entries["state/progress"].Data != put.Operations[0].Data || len(saved.Receipts) != 1 {
		t.Fatal("put did not persist", backend.revision, saved, err)
	}
	reads(saved.Entries["state/progress"])
	// The replayed put answers from its receipt and writes nothing.
	storageMemoryCall(t, backend, scope, "storage.transaction", put)
	unchanged("replayed storage.transaction", 1, backend.data)
	restored, _, _, err := storage.RestoreState(backend.data)
	if err != nil {
		t.Fatal(err)
	}
	next, err := storage.Load(restored)
	if err != nil || len(next.Receipts) != 0 || next.Entries["state/progress"] != saved.Entries["state/progress"] {
		t.Fatal("restore must retain the entry and retire the old request namespace", err)
	}
}

// BenchmarkStorageCallRead reads from a ~4.3 MB document, a third of what one
// space may hold, the way storageCall runs inside its Postgres transaction.
func BenchmarkStorageCallRead(b *testing.B) {
	scope := storageMemoryScope()
	state := storage.NewState()
	for i := range 50 {
		data := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{byte(i)}, storage.ValueMost))
		state.Entries[fmt.Sprintf("state/%02d", i)] = storage.Entry{Revision: fmt.Sprintf("revision-%02d", i), Data: data}
	}
	if err := state.Validate(); err != nil {
		b.Fatal(err)
	}
	document, err := json.Marshal(state)
	if err != nil {
		b.Fatal(err)
	}
	backend := &storedDocument{data: document}
	for _, read := range []struct {
		method string
		params any
	}{{"storage.get", wire.StorageKeyParams{Key: "state/07"}}, {"storage.list", wire.StorageListParams{Prefix: "state/"}}} {
		b.Run(read.method, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				storageMemoryCall(b, backend, scope, read.method, read.params)
			}
			b.ReportMetric(float64(len(document)), "doc-bytes")
			if backend.revision != 0 {
				b.Fatal("a read wrote the document")
			}
		})
	}
}
