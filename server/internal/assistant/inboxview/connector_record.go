package inboxview

import (
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/extwire"
)

// ConnectorRecord projects one move and preserves the thread's established release.
func ConnectorRecord(t connector.InboxThing, previous *assistantwire.InboxConnector) *assistantwire.InboxConnector {
	rule := t.Tier
	if rule == "" && t.Extra != nil && connector.Tier(t.Extra.RuleTier).Known() {
		rule = connector.Tier(t.Extra.RuleTier) // its fallback (capability fallback): the model still sorts it first
	}
	release := ValidReleaseEntity(t.ReleaseEntity)
	if previous != nil && previous.ReleaseEntity.Key() != "" {
		release = ValidReleaseEntity(previous.ReleaseEntity) // a stable source thread cannot be reassigned to another release
	}
	record := &assistantwire.InboxConnector{ReleaseEntity: release, Thread: t.Thread, Label: t.Label, URL: t.URL, ThreadState: t.ThreadState, HeadOID: t.HeadOID, OpenURL: t.OpenURL, ReplyTo: t.ReplyTo, CanReply: t.CanReply,
		PreviewMedia: slices.Clone(t.PreviewMedia), Avatar: ThingAvatar(t), RuleTier: string(rule), OwnerAssigned: t.OwnerAssigned, ContentCoverage: t.ContentCoverage, ContentCoverageReason: t.ContentCoverageReason, Oncall: clonePtr(t.Oncall), OncallCandidate: clonePtr(t.OncallCandidate), Tags: slices.Clone(t.Tags), OwnerPromise: clonePtr(t.OwnerPromise)}
	if ch, ok := t.Channel.Usable(); ok {
		record.Channel = &ch
	}
	return record
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	cp := *p
	return &cp
}

// MoveCount is how many messages a thing's move brings: its extra.count where its source says what that is
// (InboxSource.Counts; collectSource clears it elsewhere), else one.
func MoveCount(t connector.InboxThing) int {
	if t.Extra != nil && t.Extra.Count > 1 {
		return t.Extra.Count
	}
	return 1
}

// ThingAvatar is the thing's picture the item keeps: none for a value that names none (extwire.AvatarUsable: empty,
// past extwire.AvatarValueMost, an http:// address).
func ThingAvatar(t connector.InboxThing) string {
	if !extwire.AvatarUsable(t.Avatar) {
		return ""
	}
	return t.Avatar
}

// ValidReleaseEntity copies the release identity only when it has a stable key.
func ValidReleaseEntity(e *connectorwire.ReleaseEntity) *connectorwire.ReleaseEntity {
	if e.Key() == "" {
		return nil
	}
	copy := *e
	return &copy
}
