package outboundcomposeadapt

import (
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/settingshape"
)

// Settings are the composing modes of outbound messages and documents: a segment of the flat assistant profile.
type Settings struct{ v stored }

// stored is the persisted shape; a member that was never set is left out. It stays unnamed (an alias), so a decode error
// names only the member.
type stored = struct {
	OutboundComposeMode  *string `json:"outbound_compose_mode,omitempty"`
	OutboundDocBriefMode *string `json:"outbound_doc_brief_mode,omitempty"`
}

var _ settingshape.Segment = (*Settings)(nil)

func (s Settings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *Settings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*Settings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// Compose is the message mode in effect; fallback is manager.json's.
func (s Settings) Compose(fallback string) outboundcompose.Mode {
	return outboundcompose.ResolveMode(s.v.OutboundComposeMode, fallback)
}

// DocBrief is the document mode in effect; fallback is manager.json's.
func (s Settings) DocBrief(fallback string) outboundcompose.Mode {
	return outboundcompose.ResolveMode(s.v.OutboundDocBriefMode, fallback)
}

// Check refuses a request for an unknown mode. A mode with spaces around it is unknown here.
func (s Settings) Check() error {
	switch {
	case !accepts(s.v.OutboundComposeMode):
		return errors.New("outbound_compose_mode must be off, shadow or enforce")
	case !accepts(s.v.OutboundDocBriefMode):
		return errors.New("outbound_doc_brief_mode must be off, shadow or enforce")
	}
	return nil
}

func accepts(mode *string) bool {
	if mode == nil {
		return true
	}
	m, ok := outboundcompose.ParseMode(*mode)
	return ok && m.String() == *mode
}

// Sent reports whether a request's settings carry a mode.
func (s Settings) Sent() bool { return s.v.OutboundComposeMode != nil || s.SentDocBrief() }

// SentDocBrief reports whether they carry the document mode.
func (s Settings) SentDocBrief() bool { return s.v.OutboundDocBriefMode != nil }

// SetCompose saves the message mode.
func (s *Settings) SetCompose(mode string) { s.v.OutboundComposeMode = &mode }

// SetDocBrief saves the document mode.
func (s *Settings) SetDocBrief(mode string) { s.v.OutboundDocBriefMode = &mode }

// Apply takes every member patch sets.
func (s *Settings) Apply(patch Settings) {
	settingshape.Take(&s.v.OutboundComposeMode, patch.v.OutboundComposeMode)
	settingshape.Take(&s.v.OutboundDocBriefMode, patch.v.OutboundDocBriefMode)
}
