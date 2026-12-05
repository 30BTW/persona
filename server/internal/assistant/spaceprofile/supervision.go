package spaceprofile

import (
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

const (
	supervisionOptionNone    uint8 = 1
	supervisionOptionEnabled uint8 = 2
	maxSupervisorIDLen             = 200
)

// SupervisorID is the conversation id that supervises a space ("" for none). The zero SupervisorID is no supervisor;
// SupervisorIDNone and ParseSupervisorID return it for empty text.
type SupervisorID struct{ supervisorID string }

// SupervisorIDNone is the absence of a space-level supervisor conversation.
func SupervisorIDNone() SupervisorID { return SupervisorID{} }

// ParseSupervisorID parses raw as a space supervisor conversation id: empty text means none; a non-empty id has at
// most 200 bytes and contains no whitespace.
func ParseSupervisorID(raw string) (out outcome.Of[SupervisorID, Fail]) {
	if raw == "" {
		return out.Ok(SupervisorIDNone())
	}
	var parts []fail.Invalid
	ok := len(raw) <= maxSupervisorIDLen && strings.IndexFunc(raw, unicode.IsSpace) < 0
	parts = wrong(parts, ok, "spaceprofile.supervisor.invalid", "supervisor")
	if len(parts) > 0 {
		return out.Err(invalidParts(parts))
	}
	return out.Ok(SupervisorID{supervisorID: raw})
}

// IsNone reports whether id names no supervisor conversation.
func (id SupervisorID) IsNone() bool { return id.supervisorID == "" }

// IsSame reports whether id and other name the same supervisor conversation.
func (id SupervisorID) IsSame(other SupervisorID) bool { return id.supervisorID == other.supervisorID }

// Wire is the supervisor conversation id as configuration carries it ("" for none). Adapters only.
func (id SupervisorID) Wire() string { return id.supervisorID }

// SupervisionOption says whether a space kind allows a space-level supervisor conversation ("none" switches it off;
// any other option such as "leaders" or "routine" enables an explicit track override). The zero SupervisionOption is
// invalid; only its constructors and ParseSupervisionOption make one, and every method raises a defect on it.
type SupervisionOption struct{ supervisionOption uint8 }

// SupervisionOptionNone switches off space-level supervision for a space kind.
func SupervisionOptionNone() SupervisionOption {
	return SupervisionOption{supervisionOption: supervisionOptionNone}
}

// SupervisionOptionEnabled allows a track's supervisor override to supervise the space.
func SupervisionOptionEnabled() SupervisionOption {
	return SupervisionOption{supervisionOption: supervisionOptionEnabled}
}

// ParseSupervisionOption parses a track kind's supervision option into a SupervisionOption. Only "none" switches off
// space-level supervision; any other value permits a configured supervisor override.
func ParseSupervisionOption(raw string) (out outcome.Of[SupervisionOption, Fail]) {
	if raw == "none" {
		return out.Ok(SupervisionOptionNone())
	}
	return out.Ok(SupervisionOptionEnabled())
}

// SupervisionOptionVisitor is told whether space-level supervision is off or enabled.
type SupervisionOptionVisitor interface {
	VisitSupervisionNone()
	VisitSupervisionEnabled()
}

// Accept tells v which supervision option o represents; the zero SupervisionOption is a defect.
func (o SupervisionOption) Accept(v SupervisionOptionVisitor) {
	switch o.supervisionOption {
	case supervisionOptionNone:
		v.VisitSupervisionNone()
	case supervisionOptionEnabled:
		v.VisitSupervisionEnabled()
	default:
		defect.Raise("spaceprofile.SupervisionOption.Accept", "the zero SupervisionOption")
	}
}

// IsNone reports whether o switches off space-level supervision.
func (o SupervisionOption) IsNone() bool {
	o.known("spaceprofile.SupervisionOption.IsNone")
	return o == SupervisionOptionNone()
}

func (o SupervisionOption) known(where string) {
	var zero SupervisionOption
	if o == zero {
		defect.Raise(where, "the zero SupervisionOption")
	}
}

// ResolveSupervisor resolves a space's effective supervisor from its kind's supervision option and its track override.
// When option is none, no supervisor applies even if the override names one. A zero option is a defect.
func ResolveSupervisor(option SupervisionOption, override SupervisorID) SupervisorID {
	option.known("spaceprofile.ResolveSupervisor")
	if option.IsNone() {
		return SupervisorIDNone()
	}
	return override
}
