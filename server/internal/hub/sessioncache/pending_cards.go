package sessioncache

import (
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// PendingCards owns the hub's copy of the interactions managers reported as pending, including the
// display-only mirrors other managers' cards show on another machine. The hub only keeps these copies; the
// manager decides how a card is asked, answered, upgraded or withdrawn. Every read and write is a named
// operation on a detached copy, so callers never reach the table or its lock.
type PendingCards struct {
	mu   sync.Mutex
	byID map[string]proto.Interaction
}

// cardChange is the final retained card of a full snapshot together with what the snapshot changed.
type cardChange struct {
	Card    proto.Interaction
	Publish bool
	Raised  bool
}

// ReservedOriginal reports whether ix is a reserved authoritative ID that a display mirror may not use.
func ReservedOriginal(ix proto.Interaction) bool {
	return ix.MirrorOf == "" && strings.HasPrefix(ix.ID, proto.ApprovalMirrorIDPrefix)
}

// validDisplayMirror rejects orphaned, nested, private or same-conversation copies. A mirror is display state
// only and never substitutes for its origin.
func validDisplayMirror(origin, mirror proto.Interaction) bool {
	return mirror.ID != "" && mirror.ID == proto.ApprovalMirrorID(origin.ID, origin.CreatedAt) && mirror.MirrorOf == origin.ID && mirror.ID != origin.ID &&
		!ReservedOriginal(origin) && origin.MirrorOf == "" && origin.MirrorMain && !mirror.MirrorMain && origin.Kind == proto.IxPermission && !origin.Private && !mirror.Private &&
		origin.Manager == mirror.Manager &&
		(origin.MachineID != mirror.MachineID || origin.SessionID != mirror.SessionID)
}

// refreshedDisplayMirror applies an original card's new deadline, text and choices to an existing copy
// without moving that copy out of its destination.
func refreshedDisplayMirror(origin, mirror proto.Interaction) proto.Interaction {
	out := origin
	out.ID = mirror.ID
	out.MirrorOf = mirror.MirrorOf
	out.MirrorMain = false
	out.MachineID = mirror.MachineID
	out.SessionID = mirror.SessionID
	out.Manager = mirror.Manager
	out.FoldedUnder, out.FoldedAs, out.FoldedSide = mirror.FoldedUnder, mirror.FoldedAs, mirror.FoldedSide
	out.Muted = mirror.Muted
	return out
}

// cloneCard returns a detached copy of ix: nested slices, pointers and byte fields are copied so a caller can
// keep or mutate its input after the call without reaching the table. Nil and empty slices stay distinct.
func cloneCard(ix proto.Interaction) proto.Interaction {
	out := ix
	out.NativeQuestionIndices = slices.Clone(ix.NativeQuestionIndices)
	out.Questions = cloneQuestions(ix.Questions)
	out.ContextView = slices.Clone(ix.ContextView)
	out.ToolInput = slices.Clone(ix.ToolInput)
	out.SenderOptions = slices.Clone(ix.SenderOptions)
	out.Fields = slices.Clone(ix.Fields)
	out.OwnerApprovalPhrases = slices.Clone(ix.OwnerApprovalPhrases)
	out.AlwaysKeys = slices.Clone(ix.AlwaysKeys)
	out.FamilyKeys = slices.Clone(ix.FamilyKeys)
	out.AutoAllowOptions = slices.Clone(ix.AutoAllowOptions)
	out.SeenAt = cloneTimePtr(ix.SeenAt)
	out.ReviewCount = cloneIntPtr(ix.ReviewCount)
	out.ReviewBlockingCount = cloneIntPtr(ix.ReviewBlockingCount)
	out.AlwaysHonored = cloneBoolPtr(ix.AlwaysHonored)
	out.Deadline = cloneTimePtr(ix.Deadline)
	out.Reversible = cloneBoolPtr(ix.Reversible)
	if ix.GatedCommand != nil {
		gc := *ix.GatedCommand
		gc.References = slices.Clone(ix.GatedCommand.References)
		gc.Interpreters = slices.Clone(ix.GatedCommand.Interpreters)
		out.GatedCommand = &gc
	}
	if ix.MessagePreview != nil {
		mp := *ix.MessagePreview
		mp.Mentions = slices.Clone(ix.MessagePreview.Mentions)
		mp.Attachments = slices.Clone(ix.MessagePreview.Attachments)
		out.MessagePreview = &mp
	}
	if ix.Elicitation != nil {
		el := *ix.Elicitation
		el.RequestedSchema = slices.Clone(ix.Elicitation.RequestedSchema)
		out.Elicitation = &el
	}
	if ix.LintReport != nil {
		lr := *ix.LintReport
		lr.HardBlocks = slices.Clone(ix.LintReport.HardBlocks)
		lr.SoftHints = slices.Clone(ix.LintReport.SoftHints)
		lr.AutoFixes = slices.Clone(ix.LintReport.AutoFixes)
		lr.Observations = slices.Clone(ix.LintReport.Observations)
		out.LintReport = &lr
	}
	if ix.Dialog != nil {
		dl := *ix.Dialog
		dl.Options = cloneDialogOptions(ix.Dialog.Options)
		dl.Steps = slices.Clone(ix.Dialog.Steps)
		if ix.Dialog.Held != nil {
			held := *ix.Dialog.Held
			dl.Held = &held
		}
		out.Dialog = &dl
	}
	if ix.Delegate != nil {
		dg := *ix.Delegate
		dg.Links = slices.Clone(ix.Delegate.Links)
		dg.Deadline = cloneTimePtr(ix.Delegate.Deadline)
		out.Delegate = &dg
	}
	if ix.Suggestion != nil {
		sg := *ix.Suggestion
		sg.Scope.Conditions = slices.Clone(ix.Suggestion.Scope.Conditions)
		out.Suggestion = &sg
	}
	return out
}

func cloneQuestions(in []proto.Question) []proto.Question {
	if in == nil {
		return nil
	}
	out := make([]proto.Question, len(in))
	for i, q := range in {
		q.Options = slices.Clone(q.Options)
		out[i] = q
	}
	return out
}

func cloneDialogOptions(in []dialogwire.Option) []dialogwire.Option {
	if in == nil {
		return nil
	}
	out := make([]dialogwire.Option, len(in))
	for i, o := range in {
		o.Keys = slices.Clone(o.Keys)
		out[i] = o
	}
	return out
}

func cloneTimePtr(in *time.Time) *time.Time {
	if in == nil {
		return nil
	}
	v := *in
	return &v
}

func cloneIntPtr(in *int) *int {
	if in == nil {
		return nil
	}
	v := *in
	return &v
}

func cloneBoolPtr(in *bool) *bool {
	if in == nil {
		return nil
	}
	v := *in
	return &v
}

func sameJSON(a, b proto.Interaction) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// Announce accepts one live fleet.interaction event. A same-id card of another manager or an older occurrence
// is rejected without changing the table. A mirror must name a valid, existing original and is refreshed from
// it first. updated starts with the announced card and continues with refreshed mirrors of the same manager;
// mirrors that became invalid are withdrawn. raised is true only for a new card or a different occurrence.
func (b *PendingCards) Announce(ix proto.Interaction) (updated, withdrawn []proto.Interaction, raised bool) {
	ix = cloneCard(ix)
	b.mu.Lock()
	defer b.mu.Unlock()
	raised = true
	if current, ok := b.byID[ix.ID]; ok {
		if current.Manager != ix.Manager {
			return nil, nil, false
		}
		if !ix.CreatedAt.IsZero() && !current.CreatedAt.IsZero() && ix.CreatedAt.Before(current.CreatedAt) {
			return nil, nil, false
		}
		raised = !current.CreatedAt.Equal(ix.CreatedAt)
	}
	if ix.MirrorOf != "" {
		origin, ok := b.byID[ix.MirrorOf]
		if !ok || !validDisplayMirror(origin, ix) {
			return nil, nil, false
		}
		ix = refreshedDisplayMirror(origin, ix)
	}
	if b.byID == nil {
		b.byID = map[string]proto.Interaction{}
	}
	b.byID[ix.ID] = ix
	updated = []proto.Interaction{cloneCard(ix)}
	if ix.MirrorOf == "" {
		for id, mirror := range b.byID {
			if mirror.MirrorOf != ix.ID || mirror.Manager != ix.Manager {
				continue
			}
			mirror = refreshedDisplayMirror(ix, mirror)
			if !validDisplayMirror(ix, mirror) {
				delete(b.byID, id)
				withdrawn = append(withdrawn, cloneCard(mirror))
				continue
			}
			b.byID[id] = mirror
			updated = append(updated, cloneCard(mirror))
		}
	}
	return updated, withdrawn, raised
}

// Resolve removes the card and the same-manager mirrors matching the occurrence. When the card is already gone
// the first result is still the ID and the message occurrence so callers can tell clients it is over.
func (b *PendingCards) Resolve(owner, id string, occurrence time.Time) (ended []proto.Interaction, existed bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	current, exists := b.byID[id]
	if exists && current.Manager != owner {
		return nil, false
	}
	if exists && !occurrence.IsZero() && !current.CreatedAt.Equal(occurrence) {
		return nil, false
	}
	delete(b.byID, id)
	resolved := proto.Interaction{ID: id, CreatedAt: occurrence}
	if exists {
		resolved = current
	}
	ended = []proto.Interaction{cloneCard(resolved)}
	for mirrorID, ix := range b.byID {
		if ix.MirrorOf == id && ix.Manager == owner &&
			(occurrence.IsZero() || ix.CreatedAt.Equal(occurrence)) {
			delete(b.byID, mirrorID)
			ended = append(ended, cloneCard(ix))
		}
	}
	return ended, exists
}

// Replace swaps the owner's whole set with the manager's reconnect snapshot while leaving other managers' cards
// untouched. It keeps the last duplicate position, fences older occurrences, retains still-live mirrors the
// snapshot omitted and drops invalid ones. gone are the owner's previous cards absent from the snapshot; ordered
// is every retained card in final order with its change flags computed after the lock is released.
func (b *PendingCards) Replace(owner string, list []proto.Interaction) (gone []proto.Interaction, ordered []cardChange) {
	list = cloneCards(list)
	b.mu.Lock()
	if b.byID == nil {
		b.byID = map[string]proto.Interaction{}
	}
	// Another manager's card with the same id stays its (it is not this one's to replace).
	list = slices.DeleteFunc(list, func(ix proto.Interaction) bool {
		current, ok := b.byID[ix.ID]
		return ok && current.Manager != owner && current.Manager != ""
	})
	// A malformed snapshot cannot make two entries with one display ID race for which content is shown. The
	// map below has always used the last entry; keep that entry's position and content in the ordered list too.
	last := make(map[string]int, len(list))
	for i, ix := range list {
		last[ix.ID] = i
	}
	deduped := make([]proto.Interaction, 0, len(list))
	for i, ix := range list {
		if last[ix.ID] == i {
			deduped = append(deduped, ix)
		}
	}
	list = deduped
	now := make(map[string]proto.Interaction, len(list))
	for i := range list {
		list[i].Manager = owner
		now[list[i].ID] = list[i]
	}
	// A delayed reconnect snapshot has the same occurrence fence as a live event: keep the newer card in both
	// the map and the ordered list.
	for i, ix := range list {
		current, ok := b.byID[ix.ID]
		if ok && !ix.CreatedAt.IsZero() && !current.CreatedAt.IsZero() && ix.CreatedAt.Before(current.CreatedAt) {
			list[i] = current
			now[ix.ID] = current
		}
	}
	// Keep an already-published mirror when the snapshot contains its still-live original but omits the copy.
	for id, previous := range b.byID {
		if previous.MirrorOf == "" || previous.Manager != owner {
			continue
		}
		if _, supplied := now[id]; supplied {
			continue
		}
		if origin, ok := now[previous.MirrorOf]; ok && origin.MirrorOf == "" {
			refreshed := refreshedDisplayMirror(origin, previous)
			now[id] = refreshed
			list = append(list, refreshed)
		}
	}
	for id, mirror := range now {
		if mirror.MirrorOf == "" {
			continue
		}
		origin, ok := now[mirror.MirrorOf]
		if !ok || !validDisplayMirror(origin, mirror) {
			delete(now, id)
			continue
		}
		refreshed := refreshedDisplayMirror(origin, mirror)
		now[id] = refreshed
		for i := range list {
			if list[i].ID == id {
				list[i] = refreshed
			}
		}
	}
	list = slices.DeleteFunc(list, func(ix proto.Interaction) bool {
		_, ok := now[ix.ID]
		return !ok
	})
	old := map[string]proto.Interaction{}
	all := make(map[string]proto.Interaction, len(b.byID)+len(now))
	for id, ix := range b.byID {
		if ix.Manager == owner || ix.Manager == "" {
			old[id] = ix
		} else {
			all[id] = ix
		}
	}
	for id, ix := range now {
		all[id] = ix
	}
	b.byID = all
	gone = make([]proto.Interaction, 0)
	for id, ix := range old {
		if _, ok := now[id]; !ok {
			gone = append(gone, cloneCard(ix))
		}
	}
	ordered = make([]cardChange, 0, len(list))
	for _, ix := range list {
		ordered = append(ordered, cardChange{Card: cloneCard(ix)})
	}
	b.mu.Unlock()
	// JSON comparison stays outside the table lock.
	for i := range ordered {
		oldCard, ok := old[ordered[i].Card.ID]
		ordered[i].Publish = !ok || !sameJSON(oldCard, ordered[i].Card)
		ordered[i].Raised = !ok || !oldCard.CreatedAt.Equal(ordered[i].Card.CreatedAt)
	}
	return gone, ordered
}

// Retract removes owner's card id and its same-manager mirrors. An id owned by another manager yields no change;
// an unknown id still returns the ID-only card so callers can withdraw it from clients.
func (b *PendingCards) Retract(owner, id string) []proto.Interaction {
	b.mu.Lock()
	defer b.mu.Unlock()
	ix, ok := b.byID[id]
	other := ok && managerOrAssistant(ix.Manager) != owner
	if other {
		return nil
	}
	ids := []proto.Interaction{{ID: id}}
	if ok {
		ids[0] = cloneCard(ix)
		delete(b.byID, id)
		for copyID, mirror := range b.byID {
			if mirror.MirrorOf == id && mirror.Manager == ix.Manager {
				delete(b.byID, copyID)
				ids = append(ids, cloneCard(mirror))
			}
		}
	}
	return ids
}

// MoveMachine removes cards of managers other than to that name mid, or an empty-machine card naming one of
// the machine's sessions, together with their mirrors even when the mirror lives elsewhere. It only withdraws;
// the caller broadcasts.
func (b *PendingCards) MoveMachine(mid, to string, sessions map[string]bool) []proto.Interaction {
	b.mu.Lock()
	defer b.mu.Unlock()
	var gone []proto.Interaction
	withdrawn := map[string]bool{}
	for id, ix := range b.byID {
		if managerOrAssistant(ix.Manager) == to {
			continue
		}
		if ix.MachineID == mid || (ix.MachineID == "" && ix.SessionID != "" && sessions[ix.SessionID]) {
			gone = append(gone, cloneCard(ix))
			withdrawn[id] = true
			delete(b.byID, id)
		}
	}
	for id, ix := range b.byID {
		if withdrawn[ix.MirrorOf] {
			// A display copy lives at Main's destination, not on the moved machine. It must end with its
			// authoritative card nonetheless.
			gone = append(gone, cloneCard(ix))
			delete(b.byID, id)
		}
	}
	return gone
}

// ForgetManager removes every card exactly owned by manager and returns the removed cards.
func (b *PendingCards) ForgetManager(manager string) []proto.Interaction {
	b.mu.Lock()
	defer b.mu.Unlock()
	var gone []proto.Interaction
	for id, ix := range b.byID {
		if ix.Manager == manager {
			delete(b.byID, id)
			gone = append(gone, cloneCard(ix))
		}
	}
	return gone
}

// PublishConfirmation stores a web-publishing confirmation card under manager, dropping any mirror origin. A
// same-id card owned by a different non-empty manager is rejected. Unlike a live event this source has no
// occurrence rejection.
func (b *PendingCards) PublishConfirmation(manager string, ix proto.Interaction) (proto.Interaction, bool) {
	ix = cloneCard(ix)
	ix.Manager = manager
	ix.MirrorOf = ""
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.byID == nil {
		b.byID = map[string]proto.Interaction{}
	}
	if existing, exists := b.byID[ix.ID]; exists && existing.Manager != "" && existing.Manager != manager {
		return proto.Interaction{}, false
	}
	b.byID[ix.ID] = ix
	return cloneCard(ix), true
}

// EndConfirmation removes a relayed artifact confirmation card. Empty manager/id, missing or foreign cards and
// unequal non-zero occurrences leave the table untouched.
func (b *PendingCards) EndConfirmation(manager, id string, at time.Time) (proto.Interaction, bool) {
	if manager == "" || id == "" {
		return proto.Interaction{}, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	current, exists := b.byID[id]
	if !exists || current.Manager != manager {
		return proto.Interaction{}, false
	}
	if !at.IsZero() && !current.CreatedAt.IsZero() && !current.CreatedAt.Equal(at) {
		return proto.Interaction{}, false
	}
	delete(b.byID, id)
	return cloneCard(current), true
}

// Find returns a detached copy of card id and whether it is pending.
func (b *PendingCards) Find(id string) (proto.Interaction, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	ix, ok := b.byID[id]
	if !ok {
		return proto.Interaction{}, false
	}
	return cloneCard(ix), true
}

// Snapshot returns all cards oldest first. initialized reports whether the table was ever received; an
// explicitly received empty snapshot is initialized with a non-nil empty slice.
func (b *PendingCards) Snapshot() (cards []proto.Interaction, initialized bool) {
	b.mu.Lock()
	initialized = b.byID != nil
	cards = make([]proto.Interaction, 0, len(b.byID))
	for _, ix := range b.byID {
		cards = append(cards, cloneCard(ix))
	}
	b.mu.Unlock()
	sort.Slice(cards, func(i, j int) bool { return cards[i].CreatedAt.Before(cards[j].CreatedAt) })
	return cards, initialized
}

// ActionTarget resolves a request's card id to the authoritative target id and occurrence time. A direct card
// returns itself; a valid mirror returns its origin. Missing, invalid or stale occurrences fail, and an omitted
// occurrence header follows the legacy behavior of accepting the current card.
func (b *PendingCards) ActionTarget(id, supplied string) (target string, at time.Time, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	mirror, exists := b.byID[id]
	if !exists {
		return "", time.Time{}, false
	}
	matches := func(ix proto.Interaction) bool {
		if supplied == "" {
			return true
		}
		at, err := time.Parse(time.RFC3339Nano, supplied)
		return err == nil && ix.CreatedAt.Equal(at)
	}
	if mirror.MirrorOf == "" {
		if !matches(mirror) {
			return "", time.Time{}, false
		}
		return mirror.ID, mirror.CreatedAt, true
	}
	origin, exists := b.byID[mirror.MirrorOf]
	if !exists || !matches(origin) || !validDisplayMirror(origin, mirror) {
		return "", time.Time{}, false
	}
	return origin.ID, origin.CreatedAt, true
}

func cloneCards(in []proto.Interaction) []proto.Interaction {
	if in == nil {
		return nil
	}
	out := make([]proto.Interaction, len(in))
	for i, ix := range in {
		out[i] = cloneCard(ix)
	}
	return out
}

func managerOrAssistant(manager string) string {
	if manager == "" {
		return assistantwire.AssistantID
	}
	return manager
}
