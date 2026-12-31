package history

import (
	"context"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/speaker"
)

// DailyChunk is one token-bounded, optionally overlapping slice of a unit's
// shown lines produced by DailyPipeline.ChunkLines (reusing curate.dailyParts).
type DailyChunk struct {
	Part  string
	Shown map[int]bool
}

// DailyVerifyRequest passes one rendered daily extraction unit (either a single
// day or a same-chat multi-day composite pack) and its raw model answer to the
// shared daily pipeline verifier (verify.Window + curate gates).
type DailyVerifyRequest struct {
	Chat          string
	ChatName      string
	Kind          string
	Source        string
	Entity        string
	MailSourceID  string
	Tags          []string
	Space         string
	Day           string
	Language      string
	PromptVersion string
	NowRFC        string

	OwnerNames []string
	Members    []speaker.Person
	Projects   []schema.Entity

	Lines         []norm.Line
	Shown         map[int]bool
	Who           map[int]string
	WhoAuthority  map[int]entry.SpeakerAuthority
	WhoReportedBy map[int]string

	// LineDay and LineOrigN map composite window line numbers back to each line's
	// original YYYY-MM-DD day and day-local line number when packing multiple days
	// of one chat. Nil for the single-day special case.
	LineDay   map[int]string
	LineOrigN map[int]int

	RawAnswer string
}

// DailyVerifyResult is the deterministic output of DailyPipeline.VerifyAndProject.
type DailyVerifyResult struct {
	Observations    int
	Facts           int
	NonRealFiltered int
	// NonRealByDay attributes non-real filtered items to their cited calendar day
	// (YYYY-MM-DD) for multi-day composite packs so per-day done/projection counts
	// reconcile with NonRealFiltered.
	NonRealByDay map[string]int
	Rejected     int
	// NeedsBisect signals that a multi-day composite answer encountered a
	// citation-mapping/anchor/quote or item parse rejection and should trigger
	// bounded date-bisect retry before marking any day done.
	NeedsBisect bool
	Entries     []*entry.Entry
}

// DailyPipeline is the narrow port injected into internal/history by the app
// wiring (implemented in internal/curate without introducing circular imports).
// It reuses the live daily pipeline's chunking (dailyParts), citation
// verification (verify.Window with per-line day/origN mapping), observation/fact
// gating, and Curator.Observe ingestion.
type DailyPipeline interface {
	// ChunkLines splits shown lines using curate's dailyParts token budget and overlap.
	ChunkLines(lines []norm.Line) []DailyChunk
	// VerifyAndProject runs verify.Window and curate's daily observation/fact gates
	// to produce Era=history, Candidate, Count=0 entries without mutating store state.
	VerifyAndProject(req DailyVerifyRequest) (*DailyVerifyResult, error)
	// ObserveHistory ingests verified history entries through Curator.Observe while
	// preserving Candidate, Era=history, Count=0, newer Last dates, and never
	// resurrecting deleted, rejected, or user-edited entries.
	ObserveHistory(ctx context.Context, entries []*entry.Entry, runID string) ([]*entry.Entry, error)
}

// ParseKBMessages parses raw KB messages into norm.Line values using the shared
// deterministic line parser.
func ParseKBMessages(msgs []KBMessage) []norm.Line {
	out := make([]norm.Line, 0, len(msgs))
	for _, m := range msgs {
		l := norm.Parse(m.N, m.Text)
		l.AutomatedAuthor = m.AutomatedAuthor
		out = append(out, l)
	}
	return out
}
