package linksadapt

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/links"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// Record is the persisted lifecycle shape of a task link, owned by this adapter for storage callers.
type Record struct {
	State      string
	SourceKind string
	Confidence string
	RejectedAt *time.Time
}

// StateFromRaw parses a stored lifecycle state string into the core State, returning None on empty or invalid input.
func StateFromRaw(raw string) opt.Option[links.State] {
	state, invalid := outcome.Unpack(links.ParseState(strings.TrimSpace(raw)))
	if invalid != nil {
		return opt.None[links.State]()
	}
	return opt.Some(state)
}

// ConfidenceFromRaw normalizes a classifier confidence tier into the core Confidence value.
func ConfidenceFromRaw(raw string) links.Confidence {
	conf, invalid := outcome.Unpack(links.ParseConfidence(strings.ToLower(strings.TrimSpace(raw))))
	if invalid != nil {
		return links.ConfidenceNone()
	}
	return conf
}

// GovernedRecord builds the storage Record with the initial lifecycle state decided by the core.
func GovernedRecord(source links.SourceKind, confidence links.Confidence) Record {
	var sv stateWriter
	links.InitialState(source).Accept(&sv)
	var kv sourceWriter
	source.Accept(&kv)
	var cv confidenceWriter
	confidence.Accept(&cv)
	return Record{
		State:      sv.value,
		SourceKind: kv.value,
		Confidence: cv.value,
	}
}

// TransitionRecord builds the storage Record produced by a core Transition.
func TransitionRecord(tr links.Transition, existingRejectedAt opt.Option[instant.Instant], now instant.Instant) Record {
	w := transitionWriter{now: time.Unix(0, now.Wire()).UTC()}
	opt.Fold(existingRejectedAt, func(at instant.Instant) struct{} {
		t := time.Unix(0, at.Wire()).UTC()
		w.record.RejectedAt = &t
		return struct{}{}
	}, func() struct{} { return struct{}{} })
	tr.Accept(&w)
	return w.record
}

type stateWriter struct{ value string }

func (w *stateWriter) VisitSuggested() { w.value = "suggested" }
func (w *stateWriter) VisitConfirmed() { w.value = "confirmed" }
func (w *stateWriter) VisitRejected()  { w.value = "rejected" }

type sourceWriter struct{ value string }

func (w *sourceWriter) VisitManual()  { w.value = "manual" }
func (w *sourceWriter) VisitURL()     { w.value = "url" }
func (w *sourceWriter) VisitJudge()   { w.value = "judge" }
func (w *sourceWriter) VisitForward() { w.value = "forward" }
func (w *sourceWriter) VisitHandoff() { w.value = "handoff" }
func (w *sourceWriter) VisitPlan()    { w.value = "plan" }
func (w *sourceWriter) VisitBinding() { w.value = "binding" }

type confidenceWriter struct{ value string }

func (w *confidenceWriter) VisitNone()   { w.value = "" }
func (w *confidenceWriter) VisitHigh()   { w.value = "high" }
func (w *confidenceWriter) VisitMedium() { w.value = "medium" }
func (w *confidenceWriter) VisitLow()    { w.value = "low" }

type transitionWriter struct {
	record Record
	now    time.Time
}

func (w *transitionWriter) VisitTransition(state links.State, source links.SourceKind, confidence links.Confidence, rejection links.RejectionChange) {
	var sv stateWriter
	state.Accept(&sv)
	var kv sourceWriter
	source.Accept(&kv)
	var cv confidenceWriter
	confidence.Accept(&cv)
	w.record.State = sv.value
	w.record.SourceKind = kv.value
	w.record.Confidence = cv.value
	rejection.Accept(w)
}

func (w *transitionWriter) VisitKeepRejection() {}

func (w *transitionWriter) VisitSetRejection() {
	if w.record.RejectedAt == nil {
		t := w.now
		w.record.RejectedAt = &t
	}
}

func (w *transitionWriter) VisitClearRejection() {
	w.record.RejectedAt = nil
}
