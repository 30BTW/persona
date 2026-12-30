// Package syncstoretest is the host's structured record storage in memory, for the tests of what the Lark extension keeps.
//
//persona:layer testkit
package syncstoretest

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// ErrKilled is what a commit answers when the process ends in it.
var ErrKilled = errors.New("killed")

// Records is the host's record storage in memory, with its rules: every write names the revision it replaces, a commit is
// all or nothing, and a page cursor ends when its collection changes.
type Records struct {
	mu          sync.Mutex
	collections []string
	Colls       map[string]map[string]wire.StorageRecord
	high        map[string]int64
	seq         int64
	Commits     int
	// KillAt ends the process at that commit from now: before it is stored, or (After) once it is.
	KillAt int
	After  bool
	Most   int // operations in the largest commit so far
	// Before, when set, is called ahead of each commit with its number.
	Before func(commit int)
}

// New is an empty storage that takes the collections the manifest declares.
func New(collections []string) *Records {
	return &Records{collections: collections, Colls: map[string]map[string]wire.StorageRecord{}, high: map[string]int64{}}
}

func (r *Records) StorageRequest(context.Context) (wire.StorageRequestResult, error) {
	return wire.StorageRequestResult{RequestID: "r"}, nil
}

func (r *Records) RecordsGet(_ context.Context, p wire.RecordsGetParams) (wire.RecordsGetResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out wire.RecordsGetResult
	for _, k := range p.Keys[:min(len(p.Keys), 2)] { // as when the answer's size ends it early
		l := wire.RecordLookup{Key: k}
		if rec, ok := r.Colls[p.Collection][k]; ok {
			l.Found, l.Record = true, &rec
		}
		out.Results = append(out.Results, l)
		out.Consumed++
	}
	return out, nil
}

func (r *Records) RecordsScan(_ context.Context, p wire.RecordsScanParams) (wire.RecordsScanResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	lower, _ := base64.StdEncoding.DecodeString(p.LowerB64)
	upper, _ := base64.StdEncoding.DecodeString(p.UpperB64)
	from, high := string(lower), strconv.FormatInt(r.high[p.Collection], 10)
	skip := ""
	if p.Cursor != "" {
		at, last, _ := strings.Cut(p.Cursor, " ")
		if at != high {
			return wire.RecordsScanResult{}, errors.New("the page's collection changed")
		}
		from, skip = last, last
	}
	keys := slices.Sorted(maps.Keys(r.Colls[p.Collection]))
	var out wire.RecordsScanResult
	for _, k := range keys[sort.SearchStrings(keys, from):] {
		if k == skip && skip != "" {
			continue
		}
		if k >= string(upper) {
			break
		}
		if len(out.Records) == 3 {
			out.HasMore = true
			out.NextCursor = high + " " + out.Records[2].Key
			break
		}
		out.Records = append(out.Records, r.Colls[p.Collection][k])
	}
	return out, nil
}

func (r *Records) RecordsCommit(_ context.Context, b ext.RecordBatch) (wire.RecordsCommitResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Commits++
	if r.Before != nil {
		r.Before(r.Commits)
	}
	kill := r.KillAt > 0 && r.Commits == r.KillAt
	if r.KillAt > 0 && r.Commits > r.KillAt || kill && !r.After {
		return wire.RecordsCommitResult{}, ErrKilled
	}
	r.Most = max(r.Most, len(b.Ops))
	seen := map[string]bool{}
	for _, op := range b.Ops {
		have := r.Colls[op.Collection][op.Key].Revision
		if have == "" {
			have = "0"
		}
		if id := op.Collection + " " + op.Key; seen[id] || op.ExpectedRevision != have || len(op.Key) > ext.RecordKeyBytes ||
			op.Op == "remove" && have == "0" || !slices.Contains(r.collections, op.Collection) {
			return wire.RecordsCommitResult{}, fmt.Errorf("refused: %s %s expects %s, has %s", op.Op, id, op.ExpectedRevision, have)
		} else {
			seen[id] = true
		}
	}
	for _, op := range b.Ops {
		if op.Op == "check" {
			continue
		}
		r.seq++
		r.high[op.Collection] = r.seq
		if op.Op == "remove" {
			delete(r.Colls[op.Collection], op.Key)
			continue
		}
		if r.Colls[op.Collection] == nil {
			r.Colls[op.Collection] = map[string]wire.StorageRecord{}
		}
		at := strconv.FormatInt(r.seq, 10)
		r.Colls[op.Collection][op.Key] = wire.StorageRecord{Key: op.Key, Revision: at, Seq: at, SortKeyB64: *op.SortKeyB64, DataB64: *op.DataB64}
	}
	if kill {
		return wire.RecordsCommitResult{}, ErrKilled
	}
	return wire.RecordsCommitResult{}, nil
}

// Put stores one record as the host itself does, whatever is there.
func (r *Records) Put(collection, key string, data []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	r.high[collection] = r.seq
	if r.Colls[collection] == nil {
		r.Colls[collection] = map[string]wire.StorageRecord{}
	}
	at := strconv.FormatInt(r.seq, 10)
	r.Colls[collection][key] = wire.StorageRecord{Key: key, Revision: at, Seq: at, SortKeyB64: base64.StdEncoding.EncodeToString([]byte(key)), DataB64: base64.StdEncoding.EncodeToString(data)}
}
