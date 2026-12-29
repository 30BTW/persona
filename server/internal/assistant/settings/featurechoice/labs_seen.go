package featurechoice

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
)

const maxLabsSeen = 64

var (
	labsID = lazyre.New(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	// ErrLabsSeenLimit reports an oversized receipt list.
	ErrLabsSeenLimit = i18n.Err("assistant-profile.too_many_labs_seen")
)

// LabsSeen are the acknowledged experiments, sorted.
func (s Settings) LabsSeen() []string { return s.v.LabsSeen }

// Receipts validates and deduplicates the experiments a request acknowledges; nil when it names no list.
func (s Settings) Receipts() ([]string, error) {
	if s.v.LabsSeen == nil {
		return nil, nil
	}
	if len(s.v.LabsSeen) > maxLabsSeen {
		return nil, ErrLabsSeenLimit
	}
	clean := make([]string, 0, len(s.v.LabsSeen))
	for _, id := range s.v.LabsSeen {
		id = strings.TrimSpace(id)
		if !labsID.MatchString(id) {
			return nil, i18n.Err("assistant-profile.bad_labs_seen_id")
		}
		if !slices.Contains(clean, id) {
			clean = append(clean, id)
		}
	}
	return clean, nil
}

// Acknowledge adds receipts and reports whether any is new.
func (s *Settings) Acknowledge(receipts []string) (bool, error) {
	var added []string
	for _, id := range receipts {
		if !slices.Contains(s.v.LabsSeen, id) {
			added = append(added, id)
		}
	}
	if len(added) == 0 {
		return false, nil
	}
	if len(s.v.LabsSeen)+len(added) > maxLabsSeen {
		return false, ErrLabsSeenLimit
	}
	merged := append(slices.Clone(s.v.LabsSeen), added...)
	slices.Sort(merged)
	s.v.LabsSeen = merged
	return true, nil
}
