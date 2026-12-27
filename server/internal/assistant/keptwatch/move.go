package keptwatch

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// A quiet message as the timed wake and the owner's "deliver now" move it into the queue (conversation/relay does the
// moving): which of a sender's are due, what several become, and what stays of them when the relay refuses the wake.

// Due splits what is kept for a receiver into sender's messages whose wake is due at now and the rest. next is the
// earliest wake_by deadline among sender's that are not due yet, zero for none. wakeOf tells who sent a message, whether
// it waits to wake its receiver, and its deadline (zero for one the wake cap held back).
func Due[M any](quiet []M, sender string, now time.Time, wakeOf func(M) (from string, waits bool, at time.Time)) (due, rest []M, next time.Time) {
	var later []time.Time
	for _, m := range quiet {
		from, waits, at := wakeOf(m)
		mine := waits && from == sender
		if mine && !at.After(now) {
			due = append(due, m)
			continue
		}
		rest = append(rest, m)
		if mine {
			later = append(later, at)
		}
	}
	return due, rest, EarliestFutureWakeAt(later, now)
}

// Joined is several messages of one sender as one: their texts in order, under the newest title the sender had. Only what
// was kept goes into it, so the same messages give the same words after a restart.
func Joined[M any](due []M, wordsOf func(M) (title, text string)) (title, text string) {
	parts := make([]string, 0, len(due))
	for _, m := range due {
		named, words := wordsOf(m)
		if named != "" {
			title = named
		}
		parts = append(parts, words)
	}
	return title, strings.Join(parts, "\n\n")
}

// Unwoken is quiet once the relay refused sender's wake for good: sender's messages stay, wake nobody, and are to be read
// by lookBy (told to someone then, see the package comment). changed is those messages.
func Unwoken[M any](quiet []M, sender string, now time.Time, wakeOf func(M) (from string, waits bool, at time.Time), keep func(m M, lookBy time.Time) M) (kept, changed []M) {
	kept = slices.Clone(quiet)
	for i, m := range kept {
		if from, waits, _ := wakeOf(m); waits && from == sender {
			kept[i] = keep(m, now.Add(LookBy))
			changed = append(changed, kept[i])
		}
	}
	return kept, changed
}

// WakeSenders is the senders of items that wait to wake their receiver, each once (wakeSender: "" for one that does not).
func WakeSenders[M any](items []M, wakeSender func(M) string) []string {
	var senders []string
	for _, m := range items {
		if from := wakeSender(m); from != "" && !slices.Contains(senders, from) {
			senders = append(senders, from)
		}
	}
	return senders
}

// AnyCarried reports whether a delivery in sends has set any of quiet aside to take along.
func AnyCarried[S, M any](sends map[string]S, itemsOf func(S) []M, quiet []M, same func(a, b M) bool) bool {
	for _, send := range sends {
		for _, carried := range itemsOf(send) {
			if slices.ContainsFunc(quiet, func(m M) bool { return same(carried, m) }) {
				return true
			}
		}
	}
	return false
}

// EncodeKept is the rows of quiet, kept for conv. A message without a row of its own, or that cannot be written, has none.
func EncodeKept[M any](conv string, quiet []M, idOf func(M) int64, encode func(conv string, m M, legacyKey string) (db.RelayLaterRow, error)) []db.RelayLaterRow {
	var rows []db.RelayLaterRow
	for _, m := range quiet {
		if row, err := encode(conv, m, ""); err == nil && idOf(m) > 0 {
			rows = append(rows, row)
		}
	}
	return rows
}
