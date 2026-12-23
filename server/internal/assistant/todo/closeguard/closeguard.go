package closeguard

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

const maxForceReasonRunes = 500

// BlockerKind is why an open to-do still holds an active commitment: an active Agent, an external wait, an open
// pull request, an active external workflow run, or an active park watch. The zero BlockerKind is no blocker kind;
// only its constructors make one, and Accept raises a defect on it.
type BlockerKind struct{ blockerKind string }

// BlockerKindActiveAgent is an active Agent turn, background work, wake timer, or recent owner input.
func BlockerKindActiveAgent() BlockerKind { return BlockerKind{blockerKind: "active_agent"} }

// BlockerKindExternalWait is an open external wait (parked hold, structured external wait, or runtime wait).
func BlockerKindExternalWait() BlockerKind { return BlockerKind{blockerKind: "external_wait"} }

// BlockerKindOpenPR is a fresh open non-draft linked pull request waiting to merge.
func BlockerKindOpenPR() BlockerKind { return BlockerKind{blockerKind: "open_pr"} }

// BlockerKindExternalRun is an active linked external workflow run (running or waiting).
func BlockerKindExternalRun() BlockerKind { return BlockerKind{blockerKind: "external_run"} }

// BlockerKindActiveWatch is an active unstopped park watch monitoring an external condition.
func BlockerKindActiveWatch() BlockerKind { return BlockerKind{blockerKind: "active_watch"} }

// BlockerKindVisitor is told which blocker kind it is.
type BlockerKindVisitor interface {
	VisitActiveAgent()
	VisitExternalWait()
	VisitOpenPR()
	VisitExternalRun()
	VisitActiveWatch()
}

// Accept tells v which blocker kind it is; the zero BlockerKind is a defect.
func (k BlockerKind) Accept(v BlockerKindVisitor) {
	switch k.blockerKind {
	case "active_agent":
		v.VisitActiveAgent()
	case "external_wait":
		v.VisitExternalWait()
	case "open_pr":
		v.VisitOpenPR()
	case "external_run":
		v.VisitExternalRun()
	case "active_watch":
		v.VisitActiveWatch()
	default:
		defect.Raise("closeguard.BlockerKind.Accept", "the zero BlockerKind")
	}
}

// Wire is the canonical blocker kind string. Adapters only.
func (k BlockerKind) Wire() string { return k.blockerKind }

// Summary is a non-empty trimmed description of one close blocker. The zero Summary is empty; ParseBlocker never
// makes one.
type Summary struct{ summary string }

// Wire is the summary text. Adapters only.
func (s Summary) Wire() string { return s.summary }

// Ref is an optional non-empty trimmed reference (URL, session, or run identifier) for one close blocker.
// The zero Ref is absent; ParseBlocker uses opt.Option[Ref] where a reference may be omitted.
type Ref struct{ ref string }

// Wire is the reference text. Adapters only.
func (r Ref) Wire() string { return r.ref }

// Blocker is one active commitment that opposes closing an open to-do. The zero Blocker is missing its kind and
// summary; ParseBlocker never makes one, and Accept raises a defect on it.
type Blocker struct {
	kind    BlockerKind
	summary Summary
	ref     opt.Option[Ref]
}

// BlockerVisitor receives the parts of one close blocker.
type BlockerVisitor interface {
	VisitBlocker(kind BlockerKind, summary Summary, ref opt.Option[Ref])
}

// ParseBlocker builds a Blocker from its closed kind, non-empty summary, and optional reference.
func ParseBlocker(kind BlockerKind, rawSummary, rawRef string) (out outcome.Of[Blocker, Fail]) {
	summary := strings.TrimSpace(rawSummary)
	refText := strings.TrimSpace(rawRef)
	var parts []fail.Invalid
	parts = wrong(parts, kind != (BlockerKind{}), "closeguard.blocker.no_kind", "kind")
	parts = wrong(parts, summary != "", "closeguard.blocker.empty_summary", "summary")
	if len(parts) > 0 {
		return out.Err(invalidParts(parts))
	}
	var ref opt.Option[Ref]
	if refText != "" {
		ref = opt.Some(Ref{ref: refText})
	}
	return out.Ok(Blocker{kind: kind, summary: Summary{summary: summary}, ref: ref})
}

// Accept tells v the blocker's kind, summary, and optional reference; the zero Blocker is a defect.
func (b Blocker) Accept(v BlockerVisitor) {
	if b.kind == (BlockerKind{}) || b.summary == (Summary{}) {
		defect.Raise("closeguard.Blocker.Accept", "the zero Blocker")
	}
	v.VisitBlocker(b.kind, b.summary, b.ref)
}

// Blockers is an immutable sequence of close blockers. The zero Blockers is empty, meaning no blockers are present.
type Blockers struct{ blockers []Blocker }

// BlockersVisitor receives each blocker in order.
type BlockersVisitor interface {
	VisitBlockerItem(blocker Blocker)
}

// NewBlockers copies items into an immutable Blockers value. Passing a zero Blocker raises a defect.
func NewBlockers(items ...Blocker) Blockers {
	if len(items) == 0 {
		return Blockers{}
	}
	copied := slices.Clone(items)
	for _, b := range copied {
		if b.kind == (BlockerKind{}) || b.summary == (Summary{}) {
			defect.Raise("closeguard.NewBlockers", "a zero Blocker")
		}
	}
	return Blockers{blockers: copied}
}

// IsEmpty reports whether no blockers are present.
func (bs Blockers) IsEmpty() bool { return len(bs.blockers) == 0 }

// Accept passes every blocker to v in order.
func (bs Blockers) Accept(v BlockersVisitor) {
	for _, b := range bs.blockers {
		v.VisitBlockerItem(b)
	}
}

// ForceReason is the caller's explicit justification for forcing closure past active commitments.
// The zero ForceReason is empty; ParseForce never makes one.
type ForceReason struct{ forceReason string }

// Wire is the trimmed force reason text. Adapters only.
func (r ForceReason) Wire() string { return r.forceReason }

// Force is whether the caller explicitly forced closure with a validated reason: none or forced with a reason.
// The zero Force is nil; only ParseForce or ForceNone makes one.
type Force interface {
	Accept(v ForceVisitor)
	force()
}

// ForceVisitor is told whether the caller forced closure and, if so, with what reason.
type ForceVisitor interface {
	VisitNoForce()
	VisitForced(reason ForceReason)
}

type forceNone struct{}
type forceWithReason struct{ reason ForceReason }

func (forceNone) Accept(v ForceVisitor)         { v.VisitNoForce() }
func (f forceWithReason) Accept(v ForceVisitor) { v.VisitForced(f.reason) }
func (forceNone) force()                        {}
func (forceWithReason) force()                  {}

// ForceNone is the unforced close intent.
func ForceNone() Force { return forceNone{} }

// ParseForce parses force and reason once at the boundary so an unreasoned force cannot be constructed.
func ParseForce(force bool, rawReason string) (out outcome.Of[Force, Fail]) {
	trimmed := strings.TrimSpace(rawReason)
	if !force {
		if trimmed != "" {
			return out.Err(invalidParts(wrong(nil, false, "closeguard.force_reason.without_force", "forceReason")))
		}
		return out.Ok(forceNone{})
	}
	var parts []fail.Invalid
	parts = wrong(parts, trimmed != "", "closeguard.force_reason.empty", "forceReason")
	parts = wrong(parts, utf8.RuneCountInString(trimmed) <= maxForceReasonRunes, "closeguard.force_reason.too_long", "forceReason")
	if len(parts) > 0 {
		return out.Err(invalidParts(parts))
	}
	return out.Ok(forceWithReason{reason: ForceReason{forceReason: trimmed}})
}

// Mode chooses how Evaluate treats active commitments: automatic close (never forced), strict manual close (blocked
// unless forced with a reason), or owner manual close (allowed with warnings, or forced with a reason).
// The zero Mode is no mode; only its constructors make one.
type Mode struct{ mode uint8 }

// ModeAuto blocks whenever any blocker exists and ignores force overrides.
func ModeAuto() Mode { return Mode{mode: 1} }

// ModeManualStrict blocks whenever any blocker exists unless a valid Force with reason is supplied.
func ModeManualStrict() Mode { return Mode{mode: 2} }

// ModeManualOwner warns on active commitments when not forced and records ForceAllowed when forced.
func ModeManualOwner() Mode { return Mode{mode: 3} }

// Decision is the close guard's closed outcome: Allow, Warn, ForceAllowed, or Block. The zero Decision is nil; only
// Evaluate makes one.
type Decision interface {
	Accept(v DecisionVisitor)
	decision()
}

// DecisionVisitor handles every possible close-guard outcome exhaustively.
type DecisionVisitor interface {
	VisitAllow()
	VisitWarn(blockers Blockers)
	VisitForceAllowed(reason ForceReason, blockers Blockers)
	VisitBlock(blockers Blockers)
}

type decisionAllow struct{}
type decisionWarn struct{ blockers Blockers }
type decisionForceAllowed struct {
	reason   ForceReason
	blockers Blockers
}
type decisionBlock struct{ blockers Blockers }

func (decisionAllow) Accept(v DecisionVisitor)          { v.VisitAllow() }
func (d decisionWarn) Accept(v DecisionVisitor)         { v.VisitWarn(d.blockers) }
func (d decisionForceAllowed) Accept(v DecisionVisitor) { v.VisitForceAllowed(d.reason, d.blockers) }
func (d decisionBlock) Accept(v DecisionVisitor)        { v.VisitBlock(d.blockers) }
func (decisionAllow) decision()                         {}
func (decisionWarn) decision()                          {}
func (decisionForceAllowed) decision()                  {}
func (decisionBlock) decision()                         {}

// Evaluate decides whether closing an open to-do is allowed, warned, force-allowed, or blocked under mode.
func Evaluate(mode Mode, blockers Blockers, force Force) Decision {
	switch mode.mode {
	case 1, 2, 3:
	default:
		defect.Raise("closeguard.Evaluate", "the zero Mode")
	}
	if force == nil {
		defect.Raise("closeguard.Evaluate", "the zero Force")
	}
	if blockers.IsEmpty() {
		return decisionAllow{}
	}
	if mode.mode == 1 {
		return decisionBlock{blockers: blockers}
	}
	if forced, ok := force.(forceWithReason); ok {
		return decisionForceAllowed{reason: forced.reason, blockers: blockers}
	}
	if mode.mode == 2 {
		return decisionBlock{blockers: blockers}
	}
	return decisionWarn{blockers: blockers}
}
