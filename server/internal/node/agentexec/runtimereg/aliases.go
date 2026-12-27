package runtimereg

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"sync"
)

// forkLineMost bounds how far back a transcript's line is followed;
// forkHeadMost how much of a transcript's first record is read for the session
// it was forked from (a first prompt may carry an image, and forkedFrom is its
// last key).
const (
	forkLineMost       = 64
	forkHeadMost       = 8 << 20
	forkLineCacheLimit = 4000
)

// ForkLineCache caches each transcript's line (ForkLine), by its path: the
// first records it is read from never change.
type ForkLineCache struct {
	mu  sync.Mutex
	of  map[string][]string
	max int
}

// NewForkLineCache returns a cache that retains at most max entries (0 uses the
// default bound).
func NewForkLineCache(max int) *ForkLineCache {
	if max <= 0 {
		max = forkLineCacheLimit
	}
	return &ForkLineCache{of: map[string][]string{}, max: max}
}

// Line is ForkLine for transcript path p, resolving parent transcript paths via
// ownPath (the node maps a session id to its transcript file).
func (c *ForkLineCache) Line(p string, ownPath func(string) string, validID func(string) bool) []string {
	if c == nil || p == "" {
		return nil
	}
	c.mu.Lock()
	line, ok := c.of[p]
	if ok {
		line = slices.Clone(line)
	}
	c.mu.Unlock()
	if ok {
		return line
	}
	seenPath := map[string]bool{p: true}
	seenID := map[string]bool{}
	for at := p; at != "" && len(line) < forkLineMost; {
		parent, whole := ForkedFrom(at, validID)
		if !whole {
			return line // being written: not kept
		}
		if parent == "" || seenID[parent] {
			break
		}
		seenID[parent] = true
		line = append(line, parent)
		if ownPath == nil {
			break
		}
		next := ownPath(parent)
		if next == "" || seenPath[next] {
			break
		}
		seenPath[next] = true
		at = next
	}
	c.mu.Lock()
	if c.of == nil {
		c.of = map[string][]string{}
	}
	limit := c.max
	if limit <= 0 {
		limit = forkLineCacheLimit
	}
	if _, exists := c.of[p]; !exists && len(c.of) >= limit {
		clear(c.of)
	}
	c.of[p] = slices.Clone(line)
	c.mu.Unlock()
	return line
}

// ForkedFrom is the session the transcript at path was forked from (its first
// record's forkedFrom.sessionId), "" for none; whole is false while that record
// is still being written (no end of line yet, within forkHeadMost).
func ForkedFrom(path string, validID func(string) bool) (parent string, whole bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", true // nothing to read: the line ends here
	}
	defer f.Close()
	line, err := bufio.NewReaderSize(io.LimitReader(f, forkHeadMost), 64<<10).ReadBytes('\n')
	if errors.Is(err, io.EOF) {
		return "", len(line) >= forkHeadMost // past the bound: given up on, not waited for
	}
	if err != nil {
		return "", true
	}
	line = bytes.TrimPrefix(line, []byte{0xEF, 0xBB, 0xBF})
	var r struct {
		ForkedFrom struct {
			SessionID string `json:"sessionId"`
		} `json:"forkedFrom"`
	}
	if json.Unmarshal(line, &r) != nil || r.ForkedFrom.SessionID == "" || (validID != nil && !validID(r.ForkedFrom.SessionID)) {
		return "", true
	}
	return r.ForkedFrom.SessionID, true
}

// AliasesOf is what the conversation of a runtime's row under id, transcript t
// here, is known by besides id: t, then the sessions t was forked from, newest
// first, back to id or to a session another row lists (listed), where its line
// is another conversation's; then the sessions the row says it ran in before t
// (earlier), but one another row lists.
func AliasesOf(id, t string, earlier []string, listed func(string) bool, forkLine []string) []string {
	isListed := func(s string) bool { return listed != nil && listed(s) }
	out := []string{t}
	for _, s := range forkLine {
		if s == id || isListed(s) {
			break
		}
		out = append(out, s)
	}
	for _, s := range earlier {
		if s != id && !isListed(s) && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}
