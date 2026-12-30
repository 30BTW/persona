package tuisubmit

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
)

// StageQueueChange saves a non-replayable copy before the first destructive
// request. The existing reporter sees it only after the writer lock is released,
// including when a process dies without calling finish.
func StageQueueChange(ctx context.Context, path string, lines []json.RawMessage) (finish func([]string) error, err error) {
	if path == "" {
		return func([]string) error { return nil }, nil
	}
	j, err := OpenInputJournalContext(ctx, path)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			j.Close()
		}
	}()
	if j.Quarantined() {
		return nil, errors.New("cannot stage queue change in a damaged input journal")
	}
	original := slices.Clone(j.inputs)
	pending := make([]tuiPendingInput, len(lines))
	for i, line := range lines {
		in, ok := ownedInput(line)
		if !ok {
			return nil, errors.New("missing original queue identity")
		}
		in.Status = tuiInputUnconfirmed
		pending[i] = in
	}
	if err = j.save(append(slices.Clone(original), pending...)); err != nil {
		return nil, err
	}
	return func(unresolved []string) error {
		defer j.Close()
		for _, in := range pending {
			if slices.Contains(unresolved, in.ID) {
				original = append(original, in)
			}
		}
		return j.save(original)
	}, nil
}

// QueuePath keeps print-mode rewrites out of the interactive bridge's
// lifetime lock, replay scan and acknowledgement history. It is empty where
// journals cannot be locked: queue changes still work there, unrecorded.
func QueuePath(path string) string {
	if path == "" || !journalLocks {
		return ""
	}
	return path + ".queue"
}
