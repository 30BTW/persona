package spacework

import (
	"context"
	"sync"
)

// RefNoteReader reads the persisted notes for exact (machine, session) pairs. The concrete store
// (the database) implements it; a nil reader means only the in-memory cache can answer.
type RefNoteReader interface {
	ConversationSpacesByRefs(ctx context.Context, refs [][2]string) (map[[2]string]string, error)
}

// RefNotes returns the exact (machine, session) notes for refs from the pair-keyed cache, then
// batch-loads the misses through reader and merges successful rows back into cache. A present value,
// even "", is a note and marks the ref known; only absent pairs are loaded. cache is lazily
// initialized under mu. A load error returns the cached hits and the error so the caller can log;
// the caller still treats the cached answer as fail-closed upstream.
func RefNotes(ctx context.Context, refs [][2]string, cache *map[[2]string]string, mu *sync.Mutex, reader RefNoteReader) (map[[2]string]string, error) {
	out := map[[2]string]string{}
	mu.Lock()
	if *cache == nil {
		*cache = map[[2]string]string{}
	}
	miss := make([][2]string, 0)
	for _, k := range refs {
		if sp, ok := (*cache)[k]; ok {
			out[k] = sp
		} else {
			miss = append(miss, k)
		}
	}
	mu.Unlock()
	if reader == nil || len(miss) == 0 {
		return out, nil
	}
	got, err := reader.ConversationSpacesByRefs(ctx, miss)
	if err != nil {
		return out, err
	}
	mu.Lock()
	for k, sp := range got {
		out[k] = sp
		(*cache)[k] = sp
	}
	mu.Unlock()
	return out, nil
}
