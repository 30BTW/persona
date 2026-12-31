package main

import (
	"crypto/rand"
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	// entriesPageBytes keeps a page below the host's 128 KiB answer limit,
	// with room for the page's own fields.
	entriesPageBytes = 96 << 10
	// A host read follows its cursors at once. Held text should not outlive it.
	heldRecallTTL  = 10 * time.Second
	heldRecallMost = 32
)

// heldRecalls keeps the provider's answer for a read that needs another page,
// so its cursor does not repeat the recall. The random token exists only in
// that read's cursor. The held answer grants nothing: each page checks it
// against the current ledger and the grant of the request that presents it.
// The cursor fingerprint then rejects any different request or result. A nil
// heldRecalls holds nothing.
type heldRecalls struct {
	ledger atomic.Pointer[recallLedger]
	mu     sync.Mutex
	held   map[string]heldRecall
}

type heldRecall struct {
	response recallResponse
	expires  time.Time
}

func (h *heldRecalls) hold(res recallResponse) string {
	if h == nil {
		return ""
	}
	token, now := rand.Text(), time.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.held == nil {
		h.held = map[string]heldRecall{}
	}
	if len(h.held) >= heldRecallMost {
		oldest := ""
		for id, r := range h.held {
			if oldest == "" || r.expires.Before(h.held[oldest].expires) {
				oldest = id
			}
		}
		delete(h.held, oldest)
	}
	h.held[token] = heldRecall{res, now.Add(heldRecallTTL)}
	time.AfterFunc(heldRecallTTL, func() { h.drop(token) })
	return token
}

func (h *heldRecalls) get(token string) *recallResponse {
	if h == nil || token == "" {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	r, ok := h.held[token]
	if !ok || !time.Now().Before(r.expires) {
		return nil
	}
	return &r.response
}

func (h *heldRecalls) drop(token string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.held, token)
}

// entriesPageEnd returns the end of the page starting at start: at most limit
// entries within entriesPageBytes, and always at least one.
func entriesPageEnd(entries []wire.MemoryEntry, labels []entryLabels, start, limit int) (int, error) {
	size, end := 0, start
	for end < len(entries) && end-start < limit {
		var row any = entries[end]
		if labels != nil {
			row = labeledEntry{entries[end], labels[end]}
		}
		raw, err := json.Marshal(row)
		if err != nil {
			return 0, err
		}
		size += len(raw) + 1
		if end > start && size > entriesPageBytes {
			break
		}
		end++
	}
	return end, nil
}

type labeledEntry struct {
	wire.MemoryEntry
	entryLabels
}
