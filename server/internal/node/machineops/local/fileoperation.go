package local

// File operations registry: a bounded, pollable record of long copy/zip/move
// operations. The node owns the RPC lifecycle and its cancellation test hook;
// this package holds the concurrency-safe bookkeeping and state transitions so
// the engine is standalone and testable without a Node.

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// fileOperationKeep is how long a settled operation stays briefly so a client
// polling around the long POST's return can read the final state.
const fileOperationKeep = 10 * time.Minute

type fileOperationEntry struct {
	op      proto.FileOperation
	updated time.Time
}

// OperationRegistry tracks in-flight and recently settled file operations.
type OperationRegistry struct {
	mu      sync.Mutex
	entries map[string]*fileOperationEntry
}

// OperationReporter updates one operation's progress and final state.
type OperationReporter struct {
	ops *OperationRegistry
	id  string
}

// Start registers id/kind as a running operation. Ids are unique within the
// registry and bounded to 128 bytes.
func (o *OperationRegistry) Start(id, kind string) (*OperationReporter, error) {
	if len(id) == 0 || len(id) > 128 {
		return nil, fmt.Errorf("operation_id must have 1 to 128 bytes")
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	now := time.Now()
	for key, entry := range o.entries {
		if entry.op.State != proto.FileOperationRunning && now.Sub(entry.updated) > fileOperationKeep {
			delete(o.entries, key)
		}
	}
	if o.entries == nil {
		o.entries = map[string]*fileOperationEntry{}
	}
	if _, exists := o.entries[id]; exists {
		return nil, &rpc.Error{Code: proto.CodeExists, Message: "operation id is already in use"}
	}
	o.entries[id] = &fileOperationEntry{op: proto.FileOperation{ID: id, Kind: kind, State: proto.FileOperationRunning}, updated: now}
	return &OperationReporter{ops: o, id: id}, nil
}

// Get returns the operation record for id.
func (o *OperationRegistry) Get(id string) (proto.FileOperation, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	entry, ok := o.entries[id]
	if !ok {
		return proto.FileOperation{}, false
	}
	return entry.op, true
}

// Update applies fn to the operation under the registry lock.
func (r *OperationReporter) Update(fn func(*proto.FileOperation)) {
	if r == nil {
		return
	}
	r.ops.mu.Lock()
	defer r.ops.mu.Unlock()
	if entry := r.ops.entries[r.id]; entry != nil {
		fn(&entry.op)
		entry.updated = time.Now()
	}
}

// Totals sets the total file and byte counts.
func (r *OperationReporter) Totals(files int, bytes int64) {
	r.Update(func(op *proto.FileOperation) { op.FilesTotal, op.BytesTotal = files, bytes })
}

// Bytes adds completed bytes.
func (r *OperationReporter) Bytes(n int64) {
	r.Update(func(op *proto.FileOperation) { op.BytesDone += n })
}

// FileDone increments the completed-file count.
func (r *OperationReporter) FileDone() {
	r.Update(func(op *proto.FileOperation) { op.FilesDone++ })
}

// Finish transitions the operation to done/cancelled/failed from err.
func (r *OperationReporter) Finish(err error) {
	r.Update(func(op *proto.FileOperation) {
		switch {
		case err == nil:
			op.State = proto.FileOperationDone
		case errors.Is(err, context.Canceled):
			op.State = proto.FileOperationCancelled
		default:
			op.State = proto.FileOperationFailed
		}
	})
}

// Operations owns the pollable copy/zip operation registry and the optional
// per-node write-cancellation test hook.
type operations struct {
	reg        OperationRegistry
	afterWrite func()
}

// NewOperations builds an empty operation store.
func newOperations() *operations { return &operations{} }

// Get returns the current operation record.
func (o *operations) Get(id string) (proto.FileOperation, bool) { return o.reg.Get(id) }

// Run starts id/kind, runs fn with its reporter and records the final state.
func (o *operations) Run(id, kind string, run func(*OperationReporter) (any, error)) (out any, err error) {
	reporter, err := o.reg.Start(id, kind)
	if err != nil {
		return nil, err
	}
	defer func() { reporter.Finish(err) }()
	return run(reporter)
}

// ProgressReporter adapts the operation reporter and the cancellation test
// hook to the copy/zip engine Progress interface.
type ProgressReporter struct {
	r          *OperationReporter
	afterWrite func()
}

// NewProgressReporter builds the engine progress reporter.
func NewProgressReporter(r *OperationReporter, afterWrite func()) Progress {
	return ProgressReporter{r: r, afterWrite: afterWrite}
}

func (p ProgressReporter) Totals(files int, bytes int64) {
	if p.r != nil {
		p.r.Totals(files, bytes)
	}
}

func (p ProgressReporter) FileDone() {
	if p.r != nil {
		p.r.FileDone()
	}
}

func (p ProgressReporter) Bytes(n int64) {
	if p.r != nil {
		p.r.Bytes(n)
	}
	// The cancellation tests hold a write via the per-node hook; the leaf owns
	// the progress writer, so the adapter fires the hook on each chunk.
	if n > 0 && p.afterWrite != nil {
		p.afterWrite()
	}
}
