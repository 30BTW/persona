// Package closeguardadapt converts closeguard domain values to and from wire representations.
//
//persona:layer adapter
package closeguardadapt

import (
	"fmt"

	"github.com/nwverse/persona/server/internal/assistant/todo/closeguard"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

type firstFailCode struct{ code string }

func (f *firstFailCode) VisitInvalid(c fail.Code, _ fail.Part) {
	if f.code == "" {
		f.code = c.Wire()
	}
}
func (f *firstFailCode) VisitRefused(c fail.Code) {
	if f.code == "" {
		f.code = c.Wire()
	}
}
func (f *firstFailCode) VisitMissing(c fail.Code) {
	if f.code == "" {
		f.code = c.Wire()
	}
}
func (f *firstFailCode) VisitConflict(c fail.Code) {
	if f.code == "" {
		f.code = c.Wire()
	}
}

func failCode(f closeguard.Fail) string {
	var r firstFailCode
	f.Accept(&r)
	return r.code
}

// BlockerFromWire parses one wire close blocker into the domain Blocker value.
func BlockerFromWire(w assistantwire.TodoCloseBlocker) (closeguard.Blocker, error) {
	var zero closeguard.Blocker
	kind, err := kindFromWire(w.Kind)
	if err != nil {
		return zero, err
	}
	b, f := outcome.Unpack(closeguard.ParseBlocker(kind, w.Summary, w.Ref))
	if f != nil {
		return zero, fmt.Errorf("invalid close blocker: %s", failCode(f))
	}
	return b, nil
}

func kindFromWire(k assistantwire.TodoCloseBlockerKind) (closeguard.BlockerKind, error) {
	var zero closeguard.BlockerKind
	switch k {
	case assistantwire.TodoCloseBlockerActiveAgent:
		return closeguard.BlockerKindActiveAgent(), nil
	case assistantwire.TodoCloseBlockerExternalWait:
		return closeguard.BlockerKindExternalWait(), nil
	case assistantwire.TodoCloseBlockerOpenPR:
		return closeguard.BlockerKindOpenPR(), nil
	case assistantwire.TodoCloseBlockerExternalRun:
		return closeguard.BlockerKindExternalRun(), nil
	case assistantwire.TodoCloseBlockerActiveWatch:
		return closeguard.BlockerKindActiveWatch(), nil
	default:
		return zero, fmt.Errorf("unknown close blocker kind %q", k)
	}
}

// BlockersFromWire parses a slice of wire blockers into a domain Blockers value.
func BlockersFromWire(items []assistantwire.TodoCloseBlocker) (closeguard.Blockers, error) {
	if len(items) == 0 {
		return closeguard.NewBlockers(), nil
	}
	parsed := make([]closeguard.Blocker, 0, len(items))
	for _, it := range items {
		b, err := BlockerFromWire(it)
		if err != nil {
			return closeguard.NewBlockers(), err
		}
		parsed = append(parsed, b)
	}
	return closeguard.NewBlockers(parsed...), nil
}

// WireBlockers converts a domain Blockers sequence to wire DTOs.
func WireBlockers(bs closeguard.Blockers) []assistantwire.TodoCloseBlocker {
	var w blockerCollector
	bs.Accept(&w)
	return w.out
}

type blockerCollector struct {
	out []assistantwire.TodoCloseBlocker
}

func (c *blockerCollector) VisitBlockerItem(b closeguard.Blocker) {
	var item blockerReader
	b.Accept(&item)
	c.out = append(c.out, item.wire)
}

type blockerReader struct {
	wire assistantwire.TodoCloseBlocker
}

func (r *blockerReader) VisitBlocker(kind closeguard.BlockerKind, summary closeguard.Summary, ref opt.Option[closeguard.Ref]) {
	r.wire = assistantwire.TodoCloseBlocker{
		Kind:    assistantwire.TodoCloseBlockerKind(kind.Wire()),
		Summary: summary.Wire(),
		Ref:     opt.Fold(ref, func(v closeguard.Ref) string { return v.Wire() }, func() string { return "" }),
	}
}

// ParseForce parses force and force_reason from HTTP input and maps validation failures to contract errors.
func ParseForce(force bool, reason string) (closeguard.Force, error) {
	ov, f := outcome.Unpack(closeguard.ParseForce(force, reason))
	if f == nil {
		return ov, nil
	}
	code := failCode(f)
	switch code {
	case "closeguard.force_reason.without_force":
		return closeguard.ForceNone(), assistantwire.ErrForceReasonWithoutForce
	case "closeguard.force_reason.empty":
		return closeguard.ForceNone(), assistantwire.ErrForceReasonRequired
	case "closeguard.force_reason.too_long":
		return closeguard.ForceNone(), assistantwire.ErrForceReasonTooLong
	default:
		return closeguard.ForceNone(), fmt.Errorf("invalid force override: %s", code)
	}
}

// Effects handles the close-guard decision at the application boundary.
type Effects interface {
	Allow()
	Warn(blockers []assistantwire.TodoCloseBlocker)
	ForceAllowed(ack assistantwire.TodoCloseForceAck)
	Block(blockers []assistantwire.TodoCloseBlocker)
}

// Act evaluates closeguard in mode on wire blockers and dispatches the resulting decision to effects.
func Act(mode closeguard.Mode, items []assistantwire.TodoCloseBlocker, force closeguard.Force, effects Effects) error {
	bs, err := BlockersFromWire(items)
	if err != nil {
		return err
	}
	closeguard.Evaluate(mode, bs, force).Accept(effectAdapter{effects: effects})
	return nil
}

type effectAdapter struct{ effects Effects }

func (a effectAdapter) VisitAllow() { a.effects.Allow() }
func (a effectAdapter) VisitWarn(bs closeguard.Blockers) {
	a.effects.Warn(WireBlockers(bs))
}
func (a effectAdapter) VisitForceAllowed(reason closeguard.ForceReason, bs closeguard.Blockers) {
	a.effects.ForceAllowed(assistantwire.TodoCloseForceAck{Reason: reason.Wire(), Blockers: WireBlockers(bs)})
}
func (a effectAdapter) VisitBlock(bs closeguard.Blockers) {
	a.effects.Block(WireBlockers(bs))
}
