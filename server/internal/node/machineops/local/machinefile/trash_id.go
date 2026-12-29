package machinefile

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sync"
)

// TrashID is the opaque identifier file.trash returns and file.restore reads.
// It is the single codec shared by the file owner and the storage usage flow;
// the wire format is base64 URL-safe JSON of {"n","r","s"}.
type TrashID struct {
	Name  string `json:"n"`
	Real  string `json:"r"`
	Shown string `json:"s"`
}

func (t TrashID) Encode() string {
	b, _ := json.Marshal(t)
	return base64.RawURLEncoding.EncodeToString(b)
}

// DecodeTrashID parses and validates a trash id: the name must be a legal entry
// name and Real must be an absolute clean path that is not a volume root.
func DecodeTrashID(s string) (TrashID, error) {
	var t TrashID
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err == nil {
		err = json.Unmarshal(b, &t)
	}
	if err != nil || CheckEntryName(t.Name) != nil || !filepath.IsAbs(t.Real) ||
		filepath.Clean(t.Real) != t.Real || filepath.Dir(t.Real) == t.Real ||
		CheckEntryName(filepath.Base(t.Real)) != nil {
		return TrashID{}, fmt.Errorf("bad trash_id")
	}
	return t, nil
}

// trashRecordMost is how many items the usage flow remembers for purge.
const trashRecordMost = 2000

type trashedRecord struct {
	real  string
	bytes int64
}

// TrashLedger remembers only the items this flow moved into the trash, so purge
// can delete exactly those and nothing the user put in the trash themselves.
type TrashLedger struct {
	mu      sync.Mutex
	trashed map[string]trashedRecord
	order   []string
}

// Remember records an id this flow put in the trash, evicting the oldest past
// trashRecordMost.
func (l *TrashLedger) Remember(id, real string, bytes int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.trashed == nil {
		l.trashed = map[string]trashedRecord{}
	}
	if _, ok := l.trashed[id]; !ok {
		l.order = append(l.order, id)
	}
	l.trashed[id] = trashedRecord{real: real, bytes: bytes}
	for len(l.order) > trashRecordMost {
		delete(l.trashed, l.order[0])
		l.order = l.order[1:]
	}
}

// Take forgets id and reports whether this flow had put it in the trash.
func (l *TrashLedger) Take(id string) (real string, bytes int64, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	t, ok := l.trashed[id]
	if ok {
		delete(l.trashed, id)
		l.order = deleteFromSlice(l.order, id)
	}
	return t.real, t.bytes, ok
}

func deleteFromSlice(in []string, want string) []string {
	out := in[:0]
	for _, x := range in {
		if x != want {
			out = append(out, x)
		}
	}
	return out
}
