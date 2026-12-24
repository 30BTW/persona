package taskapp

import (
	"context"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// MaxRoundReads bounds how many workers' latest turns one decision reads, and RoundReadBudget how long all of its
// reads may take together: past either, the round counts as unread.
const (
	MaxRoundReads   = 8
	RoundReadBudget = 20 * time.Second
)

// RoundStop is what a resumed round shows of how it ended, read before an explicit acceptance may stand on an earlier
// round's end. Three cases refuse, because nothing shows that the round finished:
//   - interrupted: the task ledger, or a worker's latest turn, ended with the interrupted notice since resumed_at;
//   - open: a worker wrote in its latest turn since resumed_at, and that turn has no end;
//   - unread: a worker's latest turn could not be read, or there were more workers or reads than the bounds allow.
//
// A round whose runtime was lost before it wrote anything refuses none of these ways: each worker's transcript reads,
// and nothing in its latest turn is from after resumed_at. That round stays reviewable on the stop proof (#38776),
// as does one whose workers' latest turns ended natively.
type RoundStop struct {
	interrupted bool
	open        string // whose turn since resumed_at has no end
	unread      string // whose transcript could not be read
}

// Refuses reports whether the round may not stand on an earlier round's end.
func (r RoundStop) Refuses() bool { return r.interrupted || r.open != "" || r.unread != "" }

// reason says why, for the supervisor's refusal; "" when the round does not refuse.
func (r RoundStop) reason() string {
	switch {
	case r.interrupted:
		return "the latest round was interrupted before it ended, so an earlier round's end cannot stand for it"
	case r.open != "":
		return "the latest round has no end of its own (" + r.open + " stopped in the middle of its turn), so an earlier round's end cannot stand for it"
	case r.unread != "":
		return "could not read " + r.unread + " to tell whether the latest round finished, so an earlier round's end cannot stand for it"
	}
	return ""
}

// InterruptedRound is the RoundStop of a round the ledger alone shows interrupted.
func InterruptedRound() RoundStop { return RoundStop{interrupted: true} }

// ResumedRoundStop reads how the round resumed at since ended. ledgerInterrupted is the task ledger's own
// interruption. Otherwise each linked worker that may have worked in the round (worker gives its machine, session
// and release; one released before the round is skipped) has its latest turn read (read; ok false when the node
// could not be asked), at most MaxRoundReads of them, all within RoundReadBudget. A worker that cannot be read is
// named in the refusal, unless its row (row: the hub's last copy, kept while its computer is offline) was last
// updated before the round began: it did nothing the hub heard of in this round, like an earlier round's worker whose
// computer went offline before other workers ran this one.
func ResumedRoundStop[A any](ctx context.Context, ledgerInterrupted bool, agents []A,
	worker func(A) (machine, sid string, released *time.Time),
	read func(ctx context.Context, machine, sid string) ([]proto.Item, bool),
	row func(machine, sid string) (proto.Session, bool, error), since time.Time) RoundStop {
	if ledgerInterrupted {
		return InterruptedRound()
	}
	ctx, cancel := context.WithTimeout(ctx, RoundReadBudget) // one deadline for every read of this decision
	defer cancel()
	reads, from := 0, since.Add(-time.Second)
	for _, a := range agents {
		machine, sid, released := worker(a)
		if released != nil && released.Before(from) {
			continue
		}
		if reads++; reads > MaxRoundReads {
			return RoundStop{unread: fmt.Sprintf("the transcripts of more than %d workers", MaxRoundReads)}
		}
		if ctx.Err() != nil {
			return RoundStop{unread: fmt.Sprintf("every worker's transcript within %s", RoundReadBudget)}
		}
		items, ok := read(ctx, machine, sid)
		if !ok {
			if r, found, err := row(machine, sid); err == nil && found && !r.UpdatedAt.IsZero() && r.UpdatedAt.Before(from) {
				continue
			}
			return RoundStop{unread: "the transcript of " + machine + " / " + sid}
		}
		switch written, ended, interrupted := TurnSince(items, since); {
		case interrupted:
			return InterruptedRound()
		case written && !ended:
			return RoundStop{open: machine + " / " + sid}
		}
	}
	return RoundStop{}
}

// TurnSince reads a worker's latest turn, as its node pages it, against since (less a second for the computer's
// clock): written, the agent itself wrote in the turn from then on (a reply, a tool call or its result, thinking;
// the prompt that started the round is not the agent's); ended, the turn's last boundary is an end from then on,
// a native end or the interrupted notice, with nothing of a turn after it; interrupted, that end is the notice.
func TurnSince(items []proto.Item, since time.Time) (written, ended, interrupted bool) {
	from := since.Add(-time.Second)
	for _, it := range items {
		if !it.TS.Before(from) && (it.Role == "assistant" || it.Kind == proto.KindToolUse || it.Kind == proto.KindToolResult || it.Kind == proto.KindThinking) {
			written = true
			break
		}
	}
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		switch {
		case it.Kind == "turn_duration", it.Kind == proto.KindNotice && it.Text == transcript.InterruptedNotice:
			ended = !it.TS.Before(from)
			// An abort right after a turn's native end belongs to that closed turn (IsLateNativeAbortAfterTurnEnd), as settling reads it.
			return written, ended, ended && it.Kind == proto.KindNotice && !IsLateNativeAbortAfterTurnEnd(items)
		case it.Kind == proto.KindText, it.Kind == proto.KindToolUse, it.Kind == proto.KindToolResult, it.Kind == proto.KindThinking,
			it.Kind == proto.KindImage, it.Role == "user", it.Wake, it.Task != nil, it.Injected != nil:
			return written, false, false // the turn is still open
		}
	}
	return written, false, false
}
