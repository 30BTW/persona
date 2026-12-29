package memoryapp

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// StandingScopeKey returns a canonical scope key combining conversation role, caller scene,
// and visibility scope (space, domain, receiver domain, assembly mode, projects, authorized tiers,
// confirmed topics, task context, language, applicability check).
// Conversations with different visibility scopes never share a key. Unverified, outward,
// handoff, lockscreen, or third-party scenes return "" so callers remain strictly isolated per session.
func (s Scene) StandingScopeKey(role, lang string, spaceKnown, memoryCheck bool) string {
	sc := s.CallerScene()
	if !spaceKnown || sc == "" {
		return ""
	}
	switch sc {
	case wire.MemoryCallerSceneOutward,
		wire.MemoryCallerSceneDevAgentHandoff,
		wire.MemoryCallerSceneLockscreenPush,
		wire.MemoryCallerSceneThirdPartyExt:
		return ""
	}
	projects := s.Projects()
	slices.Sort(projects)
	tiers := s.AuthorizedTiers()
	slices.Sort(tiers)
	topics := slices.Clone(s.confirmedTopics)
	slices.Sort(topics)
	check := "0"
	if memoryCheck {
		check = "1"
	}
	task := "0"
	if s.taskContext {
		task = "1"
	}
	return "role=" + role +
		"|scene=" + string(sc) +
		"|space=" + s.params.Space +
		"|domain=" + s.params.Domain +
		"|rdom=" + s.receiverDomain +
		"|asm=" + s.assembly +
		"|projects=" + strings.Join(projects, ",") +
		"|tiers=" + strings.Join(tiers, ",") +
		"|topics=" + strings.Join(topics, ",") +
		"|task=" + task +
		"|lang=" + lang +
		"|check=" + check
}

// StandingOnly never edits the shared pool, which also serves dynamic recall.
func StandingOnly(entries []Entry) []Entry {
	var out []Entry
	for _, e := range entries {
		if e.IsStanding() {
			out = append(out, e)
		}
	}
	return out
}

func standingText(e proto.AssistantEntry) string {
	return textfmt.OneLine(prompts.ContextBody(e.Text))
}

func standingLine(e proto.AssistantEntry) string {
	return "[" + strings.TrimPrefix(string(e.ID), ExtensionEntryIDPrefix) + "] " + standingText(e)
}

// Standing charges the localized heading and stable row IDs before delivery
// accounting. Skipped rows remain available to dynamic recall.
func Standing(entries []proto.AssistantEntry, lang string, limit int) (string, []proto.AssistantEntry) {
	return StandingWithActiveRecall(entries, lang, limit, memrecall.ActiveRecallEnabled(os.Getenv))
}

// StandingAll renders every selected standing entry without a byte ceiling. The caller applies scene, sensitivity
// and applicability selection first; an over-threshold result is reported separately and still sent in full.
func StandingAll(entries []proto.AssistantEntry, lang string) (string, []proto.AssistantEntry) {
	d := prompts.StandingMemory{Language: lang, ActiveRecall: memrecall.ActiveRecallEnabled(os.Getenv)}
	for _, e := range entries {
		d.Entries = append(d.Entries, prompts.MemoryEntry{Text: standingLine(e)})
	}
	return prompts.RenderStandingMemory(d), entries
}

// StandingWithActiveRecall renders standing memory with an explicit active-recall
// toggle so callers and tests share the same budget accounting and template path.
func StandingWithActiveRecall(entries []proto.AssistantEntry, lang string, limit int, activeRecall bool) (string, []proto.AssistantEntry) {
	d := prompts.StandingMemory{Language: lang, Entries: []prompts.MemoryEntry{{Text: "x"}}, ActiveRecall: activeRecall}
	left := limit - len(prompts.RenderStandingMemory(d)) + len("x") + len("\n  - ")
	var kept []proto.AssistantEntry
	for i := len(entries) - 1; i >= 0; i-- {
		cost := len(standingLine(entries[i])) + len("\n  - ")
		if cost <= left {
			kept = append(kept, entries[i])
			left -= cost
		}
	}
	slices.Reverse(kept)
	d.Entries = nil
	for _, e := range kept {
		d.Entries = append(d.Entries, prompts.MemoryEntry{Text: standingLine(e)})
	}
	return prompts.RenderStandingMemory(d), kept
}

// Pins remembers the selected text and order, never authorization. Each turn
// must still find an active entry from the same source under current policy.
type Pins struct {
	mu       sync.Mutex
	sessions map[[2]string]*Version
	order    [][2]string
}
type pinned struct {
	id, source, text, domain string
	unverified               bool
}

func (p *Pins) Reset(machine, session string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	key := [2]string{machine, session}
	delete(p.sessions, key)
	if i := slices.Index(p.order, key); i >= 0 {
		p.order = slices.Delete(p.order, i, i+1)
	}
}

type pinnedState struct {
	fingerprint [sha256.Size]byte
	turn        uint64
	rows        []pinned
}

// Version is a checkpointed standing pin. It stays locked while the active
// standing set's content fingerprint is unchanged, and refreshes on the next
// turn whenever standing entries are added, removed, revoked, or edited.
type Version struct {
	checkpoint  string
	nextTurn    atomic.Uint64
	state       atomic.Pointer[pinnedState]
	mu          sync.Mutex
	appliedTurn uint64
}

// StandingTurn reserves a monotonic turn number on a Version before candidates
// are read so a delayed earlier turn cannot overwrite a newer pin.
type StandingTurn struct {
	version *Version
	turn    uint64
	used    *atomic.Bool
}

// PinSnapshot is a one-time credential returned by StandingTurn.Select carrying
// the normalized candidate snapshot, monotonic turn number, and any reused pin
// observed at select time.
type PinSnapshot struct {
	version     *Version
	turn        uint64
	fingerprint [sha256.Size]byte
	entries     []Entry
	reused      *pinnedState
	used        *atomic.Bool
}

// Begin reserves the next monotonic turn number before reading standing candidates.
func (v *Version) Begin() StandingTurn {
	if v == nil {
		return StandingTurn{}
	}
	return StandingTurn{
		version: v,
		turn:    v.nextTurn.Add(1),
		used:    new(atomic.Bool),
	}
}

// Select applies a previously pinned version for this reserved turn and returns
// the ordered entries alongside a one-time snapshot credential for Remember.
// Calling Select more than once on the same turn returns a read-only result
// with an empty non-writable credential.
func (t StandingTurn) Select(entries []Entry) ([]Entry, PinSnapshot) {
	if t.version == nil {
		return normalizeStandingIDs(entries), PinSnapshot{}
	}
	if t.turn == 0 || t.turn > t.version.nextTurn.Load() || t.used == nil || !t.used.CompareAndSwap(false, true) {
		out, _, _ := t.version.selectEntries(entries)
		return out, PinSnapshot{}
	}
	return t.version.selectTurn(t.turn, entries)
}

// Remember records the delivered standing rows using this reserved turn's
// matching one-time snapshot credential.
func (t StandingTurn) Remember(snap PinSnapshot, selected []proto.AssistantEntry) {
	if t.version == nil || t.turn == 0 || snap.version != t.version || snap.turn != t.turn {
		return
	}
	t.version.remember(snap, selected)
}

// RememberEmpty advances the turn watermark and clears any prior pin when
// confirmed is true and the snapshot has no standing candidates, leaving
// cold-cache, failed, or stale-invalidation reads untouched.
func (t StandingTurn) RememberEmpty(snap PinSnapshot, confirmed bool) {
	if !confirmed || hasStanding(snap.entries) {
		return
	}
	t.Remember(snap, nil)
}

// RememberResult commits delivered standing rows, or advances/clears the pin
// for an empty standing result only when confirmedEmpty is true.
func (t StandingTurn) RememberResult(snap PinSnapshot, selected []proto.AssistantEntry, confirmedEmpty bool) {
	if len(selected) == 0 && !confirmedEmpty {
		return
	}
	t.Remember(snap, selected)
}

func hasStanding(entries []Entry) bool {
	for _, e := range entries {
		if e.IsStanding() {
			return true
		}
	}
	return false
}

// Open reuses the current version on ordinary turns and recovery retries.
func (p *Pins) Open(machine, session, checkpoint string) *Version {
	if session == "" {
		return &Version{}
	}
	key := [2]string{machine, session}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sessions == nil {
		p.sessions = map[[2]string]*Version{}
	}
	if v := p.sessions[key]; v != nil {
		// A busy conversation can outlive many short-lived sessions.
		i := slices.Index(p.order, key)
		copy(p.order[i:], p.order[i+1:])
		p.order[len(p.order)-1] = key
		if checkpoint == "" || v.checkpoint == checkpoint {
			return v
		}
	} else {
		if len(p.order) >= 1024 {
			delete(p.sessions, p.order[0])
			p.order = p.order[1:]
		}
		p.order = append(p.order, key)
	}
	v := &Version{checkpoint: checkpoint}
	p.sessions[key] = v
	return v
}

// normalizeStandingIDs keeps one whole record per standing ID. Well-formed
// batches keep their original order; batches with duplicates use ID order.
func normalizeStandingIDs(entries []Entry) []Entry {
	byID := make(map[string]int)
	standing := 0
	for i, e := range entries {
		if !e.IsStanding() {
			continue
		}
		standing++
		if prev, ok := byID[e.ID()]; !ok || compareStandingCopies(e, entries[prev]) < 0 {
			byID[e.ID()] = i
		}
	}
	if len(byID) == standing {
		return entries
	}
	out := make([]Entry, 0, len(entries)-standing+len(byID))
	for _, i := range byID {
		out = append(out, entries[i])
	}
	slices.SortFunc(out, compareStandingID)
	for _, e := range entries {
		if !e.IsStanding() {
			out = append(out, e)
		}
	}
	return out
}

func compareStandingID(a, b Entry) int { return strings.Compare(a.ID(), b.ID()) }

func compareStandingCopies(a, b Entry) int {
	if c := strings.Compare(a.record.Text, b.record.Text); c != 0 {
		return c
	}
	// Equal text can still carry different scope or provenance. Compare the
	// whole record rather than taking either copy's metadata by input order.
	return bytes.Compare(standingCopyKey(a), standingCopyKey(b))
}

func standingCopyKey(e Entry) []byte {
	// These fields contain only JSON-encodable values.
	key, _ := json.Marshal(struct {
		Record                   wire.MemoryEntry
		ID, Source               string
		WorkerShared, SceneMatch bool
		Where                    *proto.AssistantEntryWhere
		Who                      *proto.AssistantEntryWho
		When                     *proto.AssistantEntryWhen
	}{
		Record: e.record, ID: e.id, Source: e.source,
		WorkerShared: e.workerShared, SceneMatch: e.sceneMatched,
		Where: e.where, Who: e.who, When: e.when,
	})
	return key
}

// Select applies a previously pinned version when the active standing entries'
// content fingerprint is unchanged. Direct calls on Version are read-only and
// never issue a writable snapshot credential; writers must reserve a turn with Begin.
func (v *Version) Select(entries []Entry) []Entry {
	if v == nil {
		return normalizeStandingIDs(entries)
	}
	out, _, _ := v.selectEntries(entries)
	return out
}

func (v *Version) selectTurn(turn uint64, entries []Entry) ([]Entry, PinSnapshot) {
	out, fp, reused := v.selectEntries(entries)
	snap := PinSnapshot{
		version:     v,
		turn:        turn,
		fingerprint: fp,
		entries:     slices.Clone(out),
		reused:      reused,
		used:        new(atomic.Bool),
	}
	return out, snap
}

func (v *Version) selectEntries(entries []Entry) ([]Entry, [sha256.Size]byte, *pinnedState) {
	entries = normalizeStandingIDs(entries)
	fp := standingFingerprint(entries)
	st := v.state.Load()
	if st == nil || fp != st.fingerprint {
		return entries, fp, nil
	}
	version := st.rows
	wanted := make(map[string]int, len(version))
	for i, p := range version {
		wanted[p.id] = i
	}
	providerOrder := make(map[string]int)
	current := make([]Entry, len(version))
	var out []Entry
	for _, e := range entries {
		if !e.IsStanding() {
			continue
		}
		pk := standingProviderKey(e)
		if _, ok := providerOrder[pk]; !ok {
			providerOrder[pk] = len(providerOrder)
		}
		if i, ok := wanted[e.ID()]; ok {
			current[i] = e
		} else {
			out = append(out, e)
		}
	}
	// Preserve merge provider priority and assembly rank order (higher rank later
	// because budgeted rendering spends from the end); ID is only a deterministic fallback.
	slices.SortFunc(out, func(a, b Entry) int {
		if c := cmp.Compare(providerOrder[standingProviderKey(a)], providerOrder[standingProviderKey(b)]); c != 0 {
			return c
		}
		if c := cmp.Compare(a.record.Rank, b.record.Rank); c != 0 {
			return c
		}
		return compareStandingID(a, b)
	})
	for i, p := range version {
		if e := current[i]; e.record.ID != "" && e.source == p.source && e.domain() == p.domain {
			if p.unverified {
				no := false
				e.record.SpeakerVerified = &no
			}
			e.record.Text, e.record.Standing = p.text, true
			out = append(out, e)
		}
	}
	return out, fp, st
}

func standingProviderKey(e Entry) string {
	if e.id != "" && strings.HasSuffix(e.id, e.record.ID) {
		return e.id[:len(e.id)-len(e.record.ID)]
	}
	return e.source
}

func (version *Version) remember(snap PinSnapshot, selected []proto.AssistantEntry) {
	if version == nil || snap.version != version || snap.turn == 0 || snap.used == nil || snap.turn > version.nextTurn.Load() {
		return
	}
	if !snap.used.CompareAndSwap(false, true) {
		return
	}
	version.mu.Lock()
	defer version.mu.Unlock()
	cur := version.state.Load()
	if snap.turn < version.appliedTurn {
		return
	}
	if !hasStanding(snap.entries) && cur == nil {
		version.appliedTurn = snap.turn
		return
	}
	if cur != nil && snap.reused == cur {
		version.appliedTurn = snap.turn
		return
	}
	chosen := make(map[string]bool, len(selected))
	for _, e := range selected {
		chosen[strings.TrimPrefix(string(e.ID), ExtensionEntryIDPrefix)] = true
	}
	var rows []pinned
	for _, e := range snap.entries {
		if chosen[e.ID()] && e.IsStanding() {
			rows = append(rows, pinned{id: e.ID(), source: e.source, text: e.record.Text, domain: e.domain(), unverified: e.record.SpeakerVerified != nil && !*e.record.SpeakerVerified})
		}
	}
	next := &pinnedState{
		fingerprint: snap.fingerprint,
		turn:        snap.turn,
		rows:        rows,
	}
	version.appliedTurn = snap.turn
	version.state.Store(next)
}

func standingFingerprint(entries []Entry) [sha256.Size]byte {
	var standing []Entry
	for _, e := range entries {
		if e.IsStanding() {
			standing = append(standing, e)
		}
	}
	slices.SortFunc(standing, compareStandingID)
	h := sha256.New()
	var lenBuf [8]byte
	writeStr := func(s string) {
		binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(s)))
		_, _ = h.Write(lenBuf[:])
		_, _ = h.Write([]byte(s))
	}
	writeCount := func(n int) {
		binary.LittleEndian.PutUint64(lenBuf[:], uint64(n))
		_, _ = h.Write(lenBuf[:])
	}
	writeCount(len(standing))
	for _, e := range standing {
		writeStr(e.ID())
		writeStr(e.source)
		writeStr(e.domain())
		writeStr(e.record.Text)
		writeStr(e.record.OriginSpace)
		if e.record.SpeakerVerified != nil && !*e.record.SpeakerVerified {
			_, _ = h.Write([]byte{1})
		} else {
			_, _ = h.Write([]byte{0})
		}
		writeCount(len(e.record.Categories))
		for _, c := range e.record.Categories {
			writeStr(c)
		}
		writeCount(len(e.record.Subjects))
		for _, s := range e.record.Subjects {
			writeStr(s)
		}
		if e.where != nil {
			writeStr(string(e.where.Mode))
			writeCount(len(e.where.Places))
			for _, p := range e.where.Places {
				writeStr(string(p.Kind))
				writeStr(string(p.ID))
			}
		} else {
			writeStr("")
		}
	}
	var sum [sha256.Size]byte
	copy(sum[:], h.Sum(nil))
	return sum
}
