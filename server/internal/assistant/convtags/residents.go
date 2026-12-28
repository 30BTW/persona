package convtags

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// ResidentTransition records the profile-side resident mutations prepared inside one group/tag CAS proposal.
// Fields are unexported so this application-layer coordination token stays opaque outside convtags.
type ResidentTransition struct {
	promoted       map[string]string
	ended          []string
	unpinned       []string
	prevSeats      []string
	nextSeats      []string
	profileChanged bool
}

// ProfileChanged reports whether the CAS proposal mutated profile resident fields (leaders, pins, or placements).
func (t ResidentTransition) ProfileChanged() bool { return t.profileChanged }

// IsGrouped reports whether id currently carries a tag belonging to any sidebar group in groups/filters.
func (b *Book[P]) IsGrouped(ctx context.Context, host platform.Base, groups []assistantwire.ConversationGroup, filters []string, id string) bool {
	effective := Groups(groups, filters)
	if len(effective) == 0 {
		return false
	}
	records, ok := b.Records(ctx, host)
	return ok && GroupOf(records.TagsOf(id), effective) != ""
}

// IsOutsideDirection caches store.OutsideDirections reads across a candidate batch in SyncResidents.
func NewOutsideChecker(ctx context.Context, store any, directionOutside func(string) bool) func(string) (bool, error) {
	var outside map[string]db.OutsideDirection
	var loaded bool
	return func(id string) (bool, error) {
		if !loaded {
			if st, ok := store.(interface {
				OutsideDirections(context.Context) (map[string]db.OutsideDirection, error)
			}); ok {
				rows, err := st.OutsideDirections(ctx)
				if err != nil {
					return false, err
				}
				outside = rows
			}
			loaded = true
		}
		if _, ok := outside[id]; ok {
			return true, nil
		}
		return directionOutside(id), nil
	}
}

// SyncResidentSeats aligns leaders, pins, and placements with sidebar group membership in one CAS proposal.
// It unpins chats entering a sidebar group while keeping them continuously in leaders, promotes eligible
// chats entering a sidebar group from Recent, and removes chats leaving all sidebar groups from leaders
// non-destructively (unless pinned or an outside reporting direction).
func SyncResidentSeats(
	ctx context.Context,
	mainID, bgID string,
	prevGroups, nextGroups []assistantwire.ConversationGroup,
	prevRecords, nextRecords Records,
	touchedIDs []string,
	leaders *[]string,
	pins *[]assistantwire.ConversationPin,
	placed *[]assistantwire.ConversationPlacement,
	maxLeaders int,
	dropPin func(*[]assistantwire.ConversationPin, string) bool,
	hasPin func([]assistantwire.ConversationPin, string) bool,
	dropPlacement func(*[]assistantwire.ConversationPlacement, string) bool,
	endLeader func(*[]string, string) bool,
	canPromote func(string) (string, bool),
	isOutside func(string) (bool, error),
	limitErr func(int) error,
) (ResidentTransition, error) {
	var tr ResidentTransition
	seen := make(map[string]bool, len(touchedIDs)+len(prevRecords)+len(nextRecords))
	candidates := make([]string, 0, len(touchedIDs)+len(prevRecords)+len(nextRecords))
	addCandidate := func(id string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		candidates = append(candidates, id)
	}
	for _, id := range touchedIDs {
		addCandidate(id)
	}
	if !slices.Equal(prevGroups, nextGroups) {
		for id := range prevRecords {
			addCandidate(id)
		}
		for id := range nextRecords {
			addCandidate(id)
		}
	}
	if len(candidates) == 0 {
		return tr, nil
	}
	slices.Sort(candidates)

	tr.prevSeats = slices.Clone(*leaders)
	nextLeaders := slices.Clone(*leaders)
	nextPins := slices.Clone(*pins)
	nextPlaced := slices.Clone(*placed)
	changed := false

	for _, id := range candidates {
		if id == mainID || id == bgID {
			continue
		}
		prevGroup := GroupOf(prevRecords.TagsOf(id), prevGroups)
		nextGroup := GroupOf(nextRecords.TagsOf(id), nextGroups)

		if nextGroup != "" {
			if dropPin(&nextPins, id) {
				tr.unpinned = append(tr.unpinned, id)
				changed = true
			}
			if dropPlacement(&nextPlaced, id) {
				changed = true
			}
			if slices.Contains(nextLeaders, id) {
				continue
			}
			machine, ok := canPromote(id)
			if !ok {
				continue
			}
			if len(nextLeaders) >= maxLeaders {
				return ResidentTransition{}, limitErr(maxLeaders)
			}
			nextLeaders = append(nextLeaders, id)
			if tr.promoted == nil {
				tr.promoted = make(map[string]string)
			}
			tr.promoted[id] = machine
			changed = true
			continue
		}

		if prevGroup != "" && slices.Contains(nextLeaders, id) && !hasPin(nextPins, id) {
			ext, err := isOutside(id)
			if err != nil {
				return ResidentTransition{}, err
			}
			if !ext && endLeader(&nextLeaders, id) {
				tr.ended = append(tr.ended, id)
				changed = true
			}
		}
	}

	if changed {
		*leaders = nextLeaders
		*pins = nextPins
		*placed = nextPlaced
		tr.profileChanged = true
	}
	tr.nextSeats = slices.Clone(*leaders)
	return tr, nil
}

// FinishResidentTransition runs post-commit seat refresh, role notifications, direction promotion,
// and non-destructive direction ending after a committed CAS transaction mutated resident seats.
func FinishResidentTransition(
	prevMain, prevBg, nextMain, nextBg string,
	tr ResidentTransition,
	seatsChanged func(main, bg string, seats []string),
	rolesChanged func(prev, next []string),
	promote func(id, machine string),
	end func(id string),
	directionsSoon func(),
) {
	if !slices.Equal(tr.prevSeats, tr.nextSeats) || prevMain != nextMain || prevBg != nextBg {
		seatsChanged(nextMain, nextBg, tr.nextSeats)
	}
	if len(tr.prevSeats) != len(tr.nextSeats) || slices.ContainsFunc(tr.prevSeats, func(id string) bool { return !slices.Contains(tr.nextSeats, id) }) {
		rolesChanged(tr.prevSeats, tr.nextSeats)
	}
	for id, machine := range tr.promoted {
		promote(id, machine)
	}
	for _, id := range tr.ended {
		end(id)
	}
	if len(tr.ended) > 0 {
		directionsSoon()
	}
}
