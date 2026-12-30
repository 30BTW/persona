package tuisubmit

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

func (in tuiPendingInput) orderTime() time.Time {
	return cmp.Or(in.Order, in.Sent)
}

// Cache only the last ordering time. A collision or restart just requires
// reading the pending records again. Never use this hint for ownership.
var inputClocks [64]struct {
	sync.Mutex
	path   string
	launch string
	last   time.Time
}

func nextInputOrder(path, launch string, sent time.Time) time.Time {
	slot := &inputClocks[sha256.Sum256([]byte(path))[0]%64]
	slot.Lock()
	defer slot.Unlock()
	if slot.path != path || slot.launch != launch {
		slot.path, slot.launch, slot.last = path, launch, latestInputOrder(path)
	}
	if sent.After(slot.last) {
		slot.last = sent
		return time.Time{} // Sent already sorts correctly.
	}
	if next := slot.last.Add(time.Nanosecond); next.Year() <= 9999 {
		slot.last = next
	}
	return slot.last
}

// A best-effort seed must neither quarantine files outside the journal
// lock nor prevent accepting a tracked message when a read fails.
func latestInputOrder(path string) time.Time {
	var last time.Time
	consider := func(in tuiPendingInput) {
		if at := in.orderTime(); in.Status == "" && at.After(last) {
			last = at
		}
	}
	inputs, _ := readTUIInputs(path)
	for _, in := range inputs {
		consider(in)
	}
	dir := acceptedDir(path)
	files, _ := os.ReadDir(dir)
	for _, f := range files {
		if f.Type().IsRegular() && strings.HasSuffix(f.Name(), ".json") {
			raw, err := os.ReadFile(filepath.Join(dir, f.Name()))
			var in tuiPendingInput
			if err == nil && json.Unmarshal(raw, &in) == nil {
				consider(in)
			}
		}
	}
	return last
}

// heldInput is the accepted record of line's own attempt. It is zero when there is none.
func heldInput(path string, line []byte) tuiPendingInput {
	in, ok := ownedInput(line)
	if !ok || path == "" {
		return tuiPendingInput{}
	}
	if held, ok := readAccepted(path, in.ID); ok && held.Token == in.Token {
		return held
	}
	return tuiPendingInput{}
}

// reacceptInput puts back the record held before line was released, when nothing took it after all. Accepting the line
// anew would give it a place behind the messages sent after it. A new attempt accepted meanwhile stays.
func reacceptInput(path string, line []byte, held tuiPendingInput) error {
	if held.ID == "" {
		return AcceptInput(path, line)
	}
	if now, ok := readAccepted(path, held.ID); ok && !now.olderThan(held) {
		return nil
	}
	raw, err := json.Marshal(held)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(acceptedDir(path), 0o700); err != nil {
		return err
	}
	return writeTUIInputFile(acceptedFile(path, held.ID), raw)
}

// Start with acceptance order. Reorder only the slots with hub times so
// mixed receipts never require a pairwise choice between different clocks.
func orderInputs(inputs []tuiPendingInput) {
	slices.SortFunc(inputs, func(a, b tuiPendingInput) int {
		return cmp.Or(a.orderTime().Compare(b.orderTime()), cmp.Compare(a.ID, b.ID))
	})
	var known []tuiPendingInput
	for _, in := range inputs {
		if !in.HubAt.IsZero() {
			known = append(known, in)
		}
	}
	slices.SortStableFunc(known, func(a, b tuiPendingInput) int { return a.HubAt.Compare(b.HubAt) })
	for i := range inputs {
		if !inputs[i].HubAt.IsZero() {
			inputs[i], known = known[0], known[1:]
		}
	}
}
