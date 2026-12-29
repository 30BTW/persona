package archiveread

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/settingshape"
)

// Settings says when a closed session is archived by itself: a segment of the flat assistant profile.
type Settings struct{ v stored }

// stored is the persisted shape; a member that was never set is left out. It stays unnamed (an alias), so a decode error
// names only the member.
type stored = struct {
	// ArchiveClosedDays: a closed session idle this many days, on no to-do or only on done ones, is archived; 0 never.
	ArchiveClosedDays *int `json:"archive_closed_days,omitempty"`
	// KeepOpenPRSessions is on unless set to false: a session with an observed open PR is not archived.
	KeepOpenPRSessions *bool `json:"keep_open_pr_sessions,omitempty"`
	// ArchiveMergedPRHours: a closed session whose delivery PRs are all observed merged is archived sooner; 0 never.
	ArchiveMergedPRHours *int `json:"archive_merged_pr_hours,omitempty"`
}

var _ settingshape.Segment = (*Settings)(nil)

func (s Settings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *Settings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*Settings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// ClosedAfter and MergedAfter are the idle times in effect, 0 when that rule is off.
func (s Settings) ClosedAfter() time.Duration { return archiveClosedAfter(s.v.ArchiveClosedDays) }
func (s Settings) MergedAfter() time.Duration { return archiveMergedPRAfter(s.v.ArchiveMergedPRHours) }

// KeepsOpenPRs reports whether a session with an open PR is spared.
func (s Settings) KeepsOpenPRs() bool {
	return s.v.KeepOpenPRSessions == nil || *s.v.KeepOpenPRSessions
}

// Policy is the automatic archiving in effect.
func (s Settings) Policy() AutoArchivePolicy {
	idle := s.ClosedAfter()
	if idle <= 0 {
		return AutoArchivePolicy{}
	}
	return AutoArchivePolicy{Idle: idle, KeepOpenPRs: s.KeepsOpenPRs(), MergedPRGrace: s.MergedAfter()}
}

// Check refuses a patch whose numbers may not be saved.
func (s Settings) Check() error {
	if d := s.v.ArchiveClosedDays; d != nil && (*d < 0 || *d > MaxArchiveClosedDays) {
		return errors.New("archive_closed_days must be 0–3650")
	}
	if h := s.v.ArchiveMergedPRHours; h != nil && (*h < 0 || *h > MaxArchiveMergedPRHours) {
		return errors.New("archive_merged_pr_hours must be 0–8760")
	}
	return nil
}

// SetClosedDays, SetMergedHours and KeepOpenPRs save a value the settings tool checked.
func (s *Settings) SetClosedDays(n int)  { s.v.ArchiveClosedDays = &n }
func (s *Settings) SetMergedHours(n int) { s.v.ArchiveMergedPRHours = &n }
func (s *Settings) KeepOpenPRs(on bool)  { s.v.KeepOpenPRSessions = &on }

// The images are the saved values as an undo compares them: null tells "never set" from a saved default.
func (s Settings) ClosedDaysImage() json.RawMessage { return settingshape.Image(s.v.ArchiveClosedDays) }
func (s Settings) MergedHoursImage() json.RawMessage {
	return settingshape.Image(s.v.ArchiveMergedPRHours)
}
func (s Settings) KeepOpenPRsImage() json.RawMessage {
	return settingshape.Image(s.v.KeepOpenPRSessions)
}

// Apply takes every member patch sets.
func (s *Settings) Apply(patch Settings) {
	settingshape.Take(&s.v.ArchiveClosedDays, patch.v.ArchiveClosedDays)
	settingshape.Take(&s.v.KeepOpenPRSessions, patch.v.KeepOpenPRSessions)
	settingshape.Take(&s.v.ArchiveMergedPRHours, patch.v.ArchiveMergedPRHours)
}
