package history

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/prompts"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/provenance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/speaker"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Shared daily extraction contract reuse: the history executor
// does NOT define a second prompt or answer cache. Every fresh
// extraction uses the exact daily extraction contract — the embedded
// internal/prompts/daily.md prompt and daily.schema.json — through the same
// model.Model routing the daily lane uses. Raw answers are packed into the
// existing monthly archive (rawarchive.go); there is no new answer cache.

// HistoryDailyMaxTokens mirrors the daily lane's per-unit answer ceiling used when no
// lane-specific ceiling is configured. It is the fallback for direct callers of the
// adapter; the runtime history lane wiring always passes HistoryLaneConfig.MaxTokens
// (default 16384, contract floor 8192).
const HistoryDailyMaxTokens = 12000

// HistoryLaneDefaultMaxTokens is the lane's own default answer ceiling for the
// dedicated history lane model.
const HistoryLaneDefaultMaxTokens = 16384

// ContractRequest is the rendered daily extraction request handed to a
// ContractCaller. The executor's rate gate wraps the CallContract invocation.
type ContractRequest struct {
	Step      string          `json:"step"`
	System    string          `json:"system"`
	UserJSON  string          `json:"user_json"`
	Schema    json.RawMessage `json:"schema"`
	MaxTokens int             `json:"max_tokens"`
	// Multiple reports that this execution has at least two selected units. The adapter uses it together with
	// the step's cache policy; a single-unit run leaves the cache breakpoint off.
	Multiple bool `json:"-"`
	// Identity fields for logging/report correlation (not sent separately).
	Chat string `json:"-"`
	Day  string `json:"-"`

	lowEffort bool
}

// ContractCaller is the model-call port the executor depends on. The production
// adapter is ModelContractCaller over model.Model; tests inject a fake that
// returns synthetic contract JSON and counts calls.
type ContractCaller interface {
	CallContract(ctx context.Context, req ContractRequest) (rawAnswer string, err error)
}

// ModelContractCaller adapts the extension's routed model.Model to the history executor
// contract port. It uses the same "daily" step, prompt and schema as the live
// daily digest, so history extraction shares the exact daily extraction contract.
type ModelContractCaller struct {
	Model     model.Model
	MaxTokens int
	// LaneModel, when non-empty, is the History Lane's dedicated model id. Every
	// contract request then carries Models: []string{LaneModel}, which overrides
	// the main Route's Sonnet/Haiku chain for THIS caller only; the online
	// Curator's model is untouched. Empty inherits the configured route.
	LaneModel string
	// Effort is the optional reasoning-effort hint ("low"|"medium"|"high") passed
	// on model.Request. A capable hub sends it on each candidate of the lane's
	// model.complete chain; older hubs keep the legacy models request.
	Effort string
	// Tier overrides the call tier; zero defaults to model.Small (the daily
	// digest class per model.Request documentation).
	Tier model.Tier
}

// CallContract implements ContractCaller.
func (c *ModelContractCaller) CallContract(ctx context.Context, req ContractRequest) (string, error) {
	if c == nil || c.Model == nil {
		return "", ErrContractModelMissing
	}
	maxTokens := c.MaxTokens
	if maxTokens <= 0 {
		maxTokens = HistoryLaneDefaultMaxTokens
	}
	tier := c.Tier
	if tier == "" {
		tier = model.Small
	}
	mr := model.Request{
		Step:                 req.Step,
		Tier:                 tier,
		System:               req.System,
		User:                 req.UserJSON,
		MaxTokens:            maxTokens,
		Schema:               req.Schema,
		Effort:               c.Effort,
		CacheSystem:          model.BatchCache(req.Step, req.Multiple),
		RequireValidOutput:   true,
		RecoverInvalidOutput: validateRecoveredDailyEnvelope,
	}
	if req.lowEffort {
		mr.Effort = "low"
	}
	// A dedicated lane model is an explicit single-candidate chain: the Hub tries
	// exactly that model via model.complete's "models" field and never falls back
	// to the online route chain for the lane call.
	if lane := strings.TrimSpace(c.LaneModel); lane != "" {
		mr.Models = []string{lane}
	}
	resp, err := c.Model.Complete(ctx, mr)
	if err != nil {
		return "", err
	}
	if resp.Nonconforming != "" && !isTruncatedOutputProblem(resp.Nonconforming) && validateRecoveredDailyEnvelope(resp.Text) {
		resp.Nonconforming = ""
	}
	if err := resp.OutputError(); err != nil {
		return "", err
	}
	return resp.Text, nil
}

func isTruncatedOutputProblem(problem string) bool {
	low := strings.ToLower(problem)
	return strings.Contains(low, "cut off at max_tokens") ||
		strings.Contains(low, "output token limit") ||
		strings.Contains(low, "truncated")
}

// validateRecoveredDailyEnvelope checks whether a complete valid JSON object
// returned via ModelErrorCodeInvalidOutput still carries the required top-level
// daily contract arrays (summary, facts, mentions, assertions, observations).
// This keeps missing top-level fields, wrong top-level types, and truncated
// outputs unreadable while allowing responses with only individual malformed
// elements inside facts[] or observations[] to reach lenient per-element
// projection.
func validateRecoveredDailyEnvelope(raw string) bool {
	var env struct {
		Summary      []json.RawMessage `json:"summary"`
		Facts        []json.RawMessage `json:"facts"`
		Mentions     []json.RawMessage `json:"mentions"`
		Assertions   []json.RawMessage `json:"assertions"`
		Observations []json.RawMessage `json:"observations"`
	}
	if err := json.Unmarshal([]byte(raw), &env); err != nil {
		return false
	}
	return env.Summary != nil && env.Facts != nil && env.Mentions != nil && env.Assertions != nil && env.Observations != nil
}

func privatePersonRef(id string, keywords []string) bool {
	if len(keywords) == 0 {
		return false
	}
	bare := strings.TrimSpace(id)
	bare = strings.TrimPrefix(bare, "people/")
	bare = strings.TrimPrefix(bare, "person:")
	if bare == "" {
		return false
	}
	return triage.PrivateLine(bare, keywords) ||
		triage.PrivateLine("people/"+bare, keywords) ||
		triage.PrivateLine("person:"+bare, keywords)
}

func privateProjectRef(id string, keywords []string) bool {
	if len(keywords) == 0 {
		return false
	}
	bare := strings.TrimSpace(id)
	bare = strings.TrimPrefix(bare, "projects/")
	if bare == "" {
		return false
	}
	return triage.PrivateLine(bare, keywords) ||
		triage.PrivateLine("projects/"+bare, keywords)
}

// canLowerEffort reports when a retry can ask the hub for less reasoning.
func (c *ModelContractCaller) canLowerEffort() bool {
	hub, ok := c.Model.(model.Hub)
	if !ok || !hub.SupportsCandidateEffort || (c.LaneModel == "" && !hub.HasActiveRoute()) {
		return false
	}
	return c.Effort == "medium" || c.Effort == "high"
}

// ErrContractModelMissing is returned when the production caller has no model.
var ErrContractModelMissing = contractError("history: contract model is not configured")

type contractError string

func (e contractError) Error() string { return string(e) }

// BuildDailyInput maps one queued history unit and its KB day into
// schema.DailyInput. The KB day's normalized line text already carries the
// speaker prefix the curator parser uses (see KBMessage.Text); the extraction contract
// prompt documents those prefixes directly. language is a BCP-47 tag
// ("en", "zh-Hans"); the production wiring passes the configured target
// language, tests pass "en".
//
// prov is the deterministic birth-context block shared with the archived raw
// row (executor.archiveProvenance) and the live evidence stamping; the same
// pointer is attached here so the model input and the archive row share one
// caliber. A nil prov omits the optional field, keeping the legacy wire JSON.
//
// The optional privacy argument applies the lane's privacy-keyword and blocked-
// sender predicates before rendering lines. Omitting it, or passing a zero
// InputPrivacy, preserves the legacy input exactly.
func BuildDailyInput(item QueueItem, day KBDay, kind, language string, prov *schema.Provenance, privacy ...InputPrivacy) schema.DailyInput {
	if language == "" {
		language = "en"
	}
	var pf InputPrivacy
	if len(privacy) > 0 {
		pf = privacy[0]
	}
	lines := make([]schema.MsgLine, 0, len(day.Messages))
	for _, m := range day.Messages {
		if !pf.admit(m) {
			continue
		}
		// Reuse the daily lane's deterministic line parser: KB row text has the
		// "HH:MM speaker: body" prefix; unparseable rows keep their full text.
		l := norm.Parse(m.N, m.Text)
		lines = append(lines, schema.MsgLine{N: m.N, Time: l.Time, Speaker: l.Speaker, Text: l.Body})
	}
	if kind == "" {
		kind = item.Source
	}
	chat := item.Chat
	chatName := item.Chat
	if chatPrivate, namePrivate := pf.privateChatIdentity(item.Chat); namePrivate {
		chatName = ""
		if chatPrivate {
			// The stable id is also a model-facing field; blank it when it
			// itself contains a configured privacy keyword.
			chat = ""
		}
	}
	in := schema.DailyInput{
		Day:      item.Day,
		Chat:     chat,
		ChatName: chatName,
		Kind:     kind,
		Source:   item.Source,
		Lines:    lines,
		Language: language,
		UserWord: UserWordFor(language),
		Graph:    false,
	}
	in.Provenance = prov
	return in
}

// DailyInputContext carries resolved speaker attribution and chat metadata for
// one history extraction unit, aligning history requests with the daily lane's
// ChatName, Kind, Owner, Known and per-line Who context. Missing fields degrade
// gracefully without error.
type DailyInputContext struct {
	// ChatName is the readable chat display name (meta.Name). When empty,
	// BuildDailyInputWithContext falls back to item.Chat.
	ChatName string
	// Kind is the conversation kind from chat metadata ("dm", "group", "mail",
	// "bot", etc.). When empty, falls back to item.Source.
	Kind string
	// Source overrides item.Source for speaker resolution when meta.Source is known.
	Source string
	// Entity overrides the KB entity kind (default "chats") for speaker resolution.
	Entity string
	// MailSourceID is meta.source_id for mail units.
	MailSourceID string
	// Tags are chat metadata tags for speaker resolution.
	Tags []string
	// Owner is the resolved user identity (kb.owner + owner_aliases) used by
	// speaker.Resolve.
	Owner speaker.Owner
	// OwnerNames is the deduplicated display name list emitted as owner_names;
	// when empty, Owner.Names is used.
	OwnerNames []string
	// Members are the resolved unit members (meta.people) used by speaker.Resolve
	// and to populate known_entities.
	Members []speaker.Person
	// Projects are resolved project entities (meta.projects) emitted in known_entities.
	Projects []schema.Entity
}

// BuildDailyInputWithContext maps one queued history unit, its KB day and its
// resolved speaker/chat context into schema.DailyInput. It mirrors the daily
// pipeline's speaker attribution (Lines[i].Who via speaker.Resolve, Owner,
// Known, ChatName and Kind) while preserving privacy filtering and graceful
// fallback when metadata is absent.
func BuildDailyInputWithContext(item QueueItem, day KBDay, ictx DailyInputContext, language string, prov *schema.Provenance, privacy ...InputPrivacy) schema.DailyInput {
	if language == "" {
		language = "en"
	}
	var pf InputPrivacy
	if len(privacy) > 0 {
		pf = privacy[0]
	}
	if pf.DisplayName == "" && strings.TrimSpace(ictx.ChatName) != "" {
		pf.DisplayName = strings.TrimSpace(ictx.ChatName)
	}

	parsedLines := make([]norm.Line, 0, len(day.Messages))
	for _, m := range day.Messages {
		if !pf.admit(m) {
			continue
		}
		l := norm.Parse(m.N, m.Text)
		l.AutomatedAuthor = m.AutomatedAuthor
		parsedLines = append(parsedLines, l)
	}

	entityKind, chatID, normRef := provenance.SplitRef(item.Chat)
	if strings.TrimSpace(ictx.Entity) != "" {
		entityKind = strings.TrimSpace(ictx.Entity)
	}
	if entityKind == "" {
		entityKind = "chats"
	}
	if chatID == "" {
		chatID = item.Chat
	}
	if normRef == "" {
		normRef = unitRef(item.Chat)
	}
	src := strings.TrimSpace(ictx.Source)
	if src == "" {
		src = strings.TrimSpace(item.Source)
	}
	if src == "" && entityKind == "chats" {
		s, _, _ := strings.Cut(chatID, "-")
		src = s
	}

	metaKind := strings.TrimSpace(ictx.Kind)
	resolved := speaker.Resolve(speaker.Unit{
		Entity:       entityKind,
		Source:       src,
		Kind:         metaKind,
		ID:           chatID,
		MailSourceID: strings.TrimSpace(ictx.MailSourceID),
		Tags:         ictx.Tags,
		Members:      ictx.Members,
		Lines:        parsedLines,
	}, ictx.Owner)

	privatePersonID := map[string]bool{}
	if len(pf.Keywords) > 0 {
		for _, m := range ictx.Members {
			if m.ID == "" {
				continue
			}
			if privatePersonRef(m.ID, pf.Keywords) || triage.PrivateLine(m.Name, pf.Keywords) {
				privatePersonID[m.ID] = true
			}
		}
	}

	lines := make([]schema.MsgLine, 0, len(parsedLines))
	speakers := make(map[string]bool, len(parsedLines))
	whoPeople := make(map[string]bool)
	var bodies strings.Builder
	for _, l := range parsedLines {
		who := resolved.Who[l.N]
		if len(pf.Keywords) > 0 && who != "" {
			if pid := speaker.PersonID(who); pid != "" && (privatePersonID[pid] || privatePersonRef(pid, pf.Keywords)) {
				who = ""
			} else if triage.PrivateLine(who, pf.Keywords) {
				who = ""
			}
		}
		lines = append(lines, schema.MsgLine{
			N:       l.N,
			Time:    l.Time,
			Speaker: l.Speaker,
			Text:    l.Body,
			Who:     who,
		})
		if q := norm.Q(l.Speaker); q != "" {
			speakers[q] = true
		}
		if pid := speaker.PersonID(who); pid != "" {
			whoPeople[pid] = true
		}
		bodies.WriteString(l.Body)
		bodies.WriteByte('\n')
	}

	kind := metaKind
	if kind == "" {
		kind = item.Source
	}
	chat := item.Chat
	chatName := strings.TrimSpace(ictx.ChatName)
	if chatName == "" {
		chatName = item.Chat
	}
	chatPrivate, namePrivate := pf.privateChatIdentity(item.Chat)
	if namePrivate {
		chatName = ""
		if chatPrivate {
			chat = ""
		}
	}

	ownerNames := ictx.OwnerNames
	if len(ownerNames) == 0 {
		ownerNames = ictx.Owner.Names
	}
	var filteredOwner []string
	for _, n := range ownerNames {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		if len(pf.Keywords) > 0 && triage.PrivateLine(n, pf.Keywords) {
			continue
		}
		filteredOwner = append(filteredOwner, n)
	}

	var known []schema.Entity
	canonText := ""
	canonReady := false
	rawBodies := bodies.String()
	seenPeople := map[string]bool{}
	for _, m := range ictx.Members {
		if m.ID == "" || seenPeople[m.ID] {
			continue
		}
		name := strings.TrimSpace(m.Name)
		if name == "" {
			continue
		}
		if len(pf.Keywords) > 0 && (privatePersonID[m.ID] || privatePersonRef(m.ID, pf.Keywords) || triage.PrivateLine(name, pf.Keywords)) {
			continue
		}
		qName := norm.Q(name)
		matched := whoPeople[m.ID] || speakers[qName]
		if !matched && utf8.RuneCountInString(name) >= 2 && qName != "" {
			if !canonReady {
				canonText = norm.Q(rawBodies)
				canonReady = true
			}
			matched = strings.Contains(canonText, qName)
		}
		if !matched {
			continue
		}
		seenPeople[m.ID] = true
		var aliases []string
		for _, a := range m.Aliases {
			a = strings.TrimSpace(a)
			if a == "" {
				continue
			}
			if len(pf.Keywords) > 0 && triage.PrivateLine(a, pf.Keywords) {
				continue
			}
			aliases = append(aliases, a)
		}
		known = append(known, schema.Entity{
			ID:      "people/" + m.ID,
			Type:    "person",
			Name:    name,
			Aliases: aliases,
		})
	}
	for _, proj := range ictx.Projects {
		id := strings.TrimSpace(proj.ID)
		name := strings.TrimSpace(proj.Name)
		if id == "" || name == "" {
			continue
		}
		if len(pf.Keywords) > 0 && (privateProjectRef(id, pf.Keywords) || triage.PrivateLine(name, pf.Keywords)) {
			continue
		}
		if !strings.HasPrefix(id, "projects/") {
			id = "projects/" + id
		}
		known = append(known, schema.Entity{ID: id, Type: "project", Name: name})
	}
	if entityKind == "chats" && !chatPrivate && !(len(pf.Keywords) > 0 && triage.PrivateLine(normRef, pf.Keywords)) {
		known = append(known, schema.Entity{ID: normRef, Type: "chat", Name: chatName})
	}

	in := schema.DailyInput{
		Day:        item.Day,
		Chat:       chat,
		ChatName:   chatName,
		Kind:       kind,
		Owner:      filteredOwner,
		Lines:      lines,
		Known:      known,
		Language:   language,
		UserWord:   UserWordFor(language),
		Source:     item.Source,
		Graph:      false,
		Provenance: prov,
	}
	return in
}

// ownerNamesOf extracts the deduplicated owner display-name list from kb.owner
// and configured OwnerAliases, matching curate.ownerNames.
func ownerNamesOf(o wire.KBOwner, extra []string) []string {
	var out []string
	out = append(out, o.Name)
	out = append(out, o.Aliases...)
	for _, h := range o.Handles {
		if h.Kind == "email" {
			if local, _, ok := strings.Cut(h.Value, "@"); ok && len(local) >= 3 {
				out = append(out, local)
			}
		}
	}
	out = append(out, extra...)
	var clean []string
	for _, n := range out {
		n = strings.TrimSpace(n)
		if n != "" && !slices.ContainsFunc(clean, func(x string) bool { return norm.Q(x) == norm.Q(n) }) {
			clean = append(clean, n)
		}
	}
	return voice.Names(clean)
}

// historyFullMembers mirrors curate.fullMembers: chats up to this size resolve
// per-member details (aliases and handles); larger groups fall back to the
// single ListPeople map so a huge group never triggers thousands of RPCs.
const historyFullMembers = 400

// speakerContextCache caches owner, people and project metadata across one
// RunExecute round so concurrent workers share lookups without redundant RPCs.
// All lookups degrade gracefully when the KB reader does not implement
// SpeakerContextReader or when individual entities are missing.
type speakerContextCache struct {
	reader       SpeakerContextReader
	ownerAliases []string

	ownerOnce  sync.Once
	owner      speaker.Owner
	ownerNames []string
	ownerKnown bool

	peopleListOnce sync.Once
	peopleNames    map[string]string

	mu       sync.Mutex
	people   map[string]speaker.Person
	projects map[string]string
}

func newSpeakerContextCache(kb KBReader, ownerAliases []string) *speakerContextCache {
	var r SpeakerContextReader
	if kb != nil {
		r, _ = kb.(SpeakerContextReader)
	}
	return &speakerContextCache{
		reader:       r,
		ownerAliases: append([]string(nil), ownerAliases...),
		people:       map[string]speaker.Person{},
		projects:     map[string]string{},
	}
}

func (c *speakerContextCache) resolveOwner(ctx context.Context) (speaker.Owner, []string) {
	c.ownerOnce.Do(func() {
		var o wire.KBOwner
		fetchedOK := false
		if c.reader != nil {
			if fetched, err := c.reader.GetOwner(ctx); err == nil {
				o = fetched
				fetchedOK = true
			}
		}
		rawOwner := speaker.OwnerOf(o, nil)
		c.owner = speaker.OwnerOf(o, c.ownerAliases)
		c.ownerNames = ownerNamesOf(o, c.ownerAliases)
		c.ownerKnown = fetchedOK && (len(rawOwner.Names) > 0 || len(rawOwner.Handles) > 0)
	})
	return c.owner, c.ownerNames
}

// resolveOwnerWithStatus returns the resolved owner identity and whether owner
// attribution was actually fetched and populated (so callers can fail open when
// owner metadata is unavailable or unconfigured).
func (c *speakerContextCache) resolveOwnerWithStatus(ctx context.Context) (speaker.Owner, bool) {
	owner, _ := c.resolveOwner(ctx)
	return owner, c.ownerKnown
}

func (c *speakerContextCache) listPeople(ctx context.Context) map[string]string {
	c.peopleListOnce.Do(func() {
		if c.reader == nil {
			return
		}
		if names, err := c.reader.ListPeople(ctx); err == nil {
			c.peopleNames = names
		}
	})
	return c.peopleNames
}

func (c *speakerContextCache) resolveMembers(ctx context.Context, ids []string, full bool) []speaker.Person {
	if len(ids) == 0 {
		return nil
	}
	var names map[string]string
	if !full {
		names = c.listPeople(ctx)
	}
	out := make([]speaker.Person, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		c.mu.Lock()
		p, cached := c.people[id]
		c.mu.Unlock()
		if cached {
			out = append(out, p)
			continue
		}
		if !full || c.reader == nil {
			out = append(out, speaker.Person{ID: id, Name: names[id]})
			continue
		}
		fetched, err := c.reader.GetPerson(ctx, id)
		if err != nil {
			// Never cache failed reads; fall back gracefully.
			out = append(out, speaker.Person{ID: id})
			continue
		}
		if fetched.ID == "" {
			fetched.ID = id
		}
		c.mu.Lock()
		c.people[id] = fetched
		c.mu.Unlock()
		out = append(out, fetched)
	}
	return out
}

func (c *speakerContextCache) resolveProjects(ctx context.Context, ids []string) []schema.Entity {
	if len(ids) == 0 || c.reader == nil {
		return nil
	}
	out := make([]schema.Entity, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		c.mu.Lock()
		name, cached := c.projects[id]
		c.mu.Unlock()
		if !cached {
			fetched, err := c.reader.GetProjectName(ctx, id)
			if err != nil {
				continue
			}
			name = strings.TrimSpace(fetched)
			c.mu.Lock()
			c.projects[id] = name
			c.mu.Unlock()
		}
		if name != "" {
			out = append(out, schema.Entity{ID: "projects/" + id, Type: "project", Name: name})
		}
	}
	return out
}

func (c *speakerContextCache) resolveUnit(ctx context.Context, meta KBMeta) DailyInputContext {
	owner, ownerNames := c.resolveOwner(ctx)
	full := len(meta.People) <= historyFullMembers || meta.Kind == "dm" || meta.Kind == "mail"
	return DailyInputContext{
		ChatName:     meta.Name,
		Kind:         meta.Kind,
		Source:       meta.Source,
		MailSourceID: meta.SourceID,
		Tags:         meta.Tags,
		Owner:        owner,
		OwnerNames:   ownerNames,
		Members:      c.resolveMembers(ctx, meta.People, full),
		Projects:     c.resolveProjects(ctx, meta.Projects),
	}
}

// collectInputMeta snapshots the deduplicated metadata tokens actually sent in
// a DailyInput (Chat, ChatName, Owner, Known IDs/Names/Aliases, and Who/Speaker
// labels) so policy-change replays can re-evaluate newly added privacy lists
// against the exact extraction-time metadata even after renames or deletions.
func collectInputMeta(in schema.DailyInput) []string {
	seen := map[string]bool{}
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		out = append(out, s)
	}
	add(in.Chat)
	add(in.ChatName)
	for _, n := range in.Owner {
		add(n)
	}
	for _, k := range in.Known {
		add(k.ID)
		add(k.Name)
		for _, a := range k.Aliases {
			add(a)
		}
	}
	for _, l := range in.Lines {
		add(l.Who)
		add(l.Speaker)
	}
	return out
}

// ArchivedMetadataMatchesPrivacy checks the extraction-time metadata snapshot
// recorded on an archived RawEntry against the active privacy lists.
func ArchivedMetadataMatchesPrivacy(archived RawEntry, pf InputPrivacy) bool {
	return archivedMetadataMatchesPrivacy(archived, pf)
}

// archivedMetadataMatchesPrivacy checks the extraction-time metadata snapshot
// recorded on an archived RawEntry against the active privacy lists.
func archivedMetadataMatchesPrivacy(archived RawEntry, pf InputPrivacy) bool {
	if !pf.contentActive() {
		return false
	}
	if len(pf.Keywords) > 0 {
		for _, tok := range archived.InputMeta {
			if triage.PrivateLine(tok, pf.Keywords) {
				return true
			}
			if pid := speaker.PersonID(tok); pid != "" && privatePersonRef(pid, pf.Keywords) {
				return true
			}
			if strings.HasPrefix(tok, "people/") && privatePersonRef(tok, pf.Keywords) {
				return true
			}
			if strings.HasPrefix(tok, "projects/") && privateProjectRef(tok, pf.Keywords) {
				return true
			}
		}
		for _, who := range archived.LineWho {
			if who == "" {
				continue
			}
			if triage.PrivateLine(who, pf.Keywords) {
				return true
			}
			if pid := speaker.PersonID(who); pid != "" && privatePersonRef(pid, pf.Keywords) {
				return true
			}
		}
		for _, sp := range archived.LineSpeaker {
			if sp != "" && triage.PrivateLine(sp, pf.Keywords) {
				return true
			}
		}
	}
	if len(pf.BlockSenders) > 0 {
		for _, sp := range archived.LineSpeaker {
			if sp != "" && triage.BlockedSender(sp, pf.BlockSenders) {
				return true
			}
		}
		for _, tok := range archived.InputMeta {
			if tok != "" && triage.BlockedSender(tok, pf.BlockSenders) {
				return true
			}
		}
	}
	return false
}

// contextHasPrivacyMatchStrict checks current chat/speaker/entity metadata
// against active privacy lists, returning an error on any KB metadata lookup
// failure (owner, people, projects) so policy-change replay fails closed when
// safety cannot be established.
func (c *speakerContextCache) contextHasPrivacyMatchStrict(ctx context.Context, meta KBMeta, pf InputPrivacy) (bool, error) {
	if !pf.contentActive() {
		return false, nil
	}
	if len(pf.Keywords) > 0 && meta.Name != "" && triage.PrivateLine(meta.Name, pf.Keywords) {
		return true, nil
	}
	if c.reader != nil {
		if o, err := c.reader.GetOwner(ctx); err != nil {
			if !errors.Is(err, kbsrc.ErrNotFound) {
				return false, err
			}
		} else if len(pf.Keywords) > 0 {
			for _, n := range ownerNamesOf(o, c.ownerAliases) {
				if triage.PrivateLine(n, pf.Keywords) {
					return true, nil
				}
			}
		}
	} else if len(pf.Keywords) > 0 {
		for _, n := range ownerNamesOf(wire.KBOwner{}, c.ownerAliases) {
			if triage.PrivateLine(n, pf.Keywords) {
				return true, nil
			}
		}
	}

	if len(pf.Keywords) > 0 {
		for _, pid := range meta.People {
			if privatePersonRef(pid, pf.Keywords) {
				return true, nil
			}
		}
		for _, pid := range meta.Projects {
			if privateProjectRef(pid, pf.Keywords) {
				return true, nil
			}
		}
	}
	if c.reader == nil {
		return false, nil
	}

	full := len(meta.People) <= historyFullMembers || meta.Kind == "dm" || meta.Kind == "mail"
	var peopleList map[string]string
	if len(meta.People) > 0 && !full {
		var err error
		peopleList, err = c.reader.ListPeople(ctx)
		if err != nil {
			return false, err
		}
	}
	for _, pid := range meta.People {
		pid = strings.TrimSpace(pid)
		if pid == "" {
			continue
		}
		var m speaker.Person
		if full {
			var err error
			m, err = c.reader.GetPerson(ctx, pid)
			if err != nil {
				return false, err
			}
		} else {
			m = speaker.Person{ID: pid, Name: peopleList[pid]}
		}
		if len(pf.Keywords) > 0 {
			if privatePersonRef(m.ID, pf.Keywords) || triage.PrivateLine(m.Name, pf.Keywords) {
				return true, nil
			}
			for _, a := range m.Aliases {
				if triage.PrivateLine(a, pf.Keywords) {
					return true, nil
				}
			}
		}
		if len(pf.BlockSenders) > 0 {
			if m.Name != "" && triage.BlockedSender(m.Name, pf.BlockSenders) {
				return true, nil
			}
			for _, a := range m.Aliases {
				if a != "" && triage.BlockedSender(a, pf.BlockSenders) {
					return true, nil
				}
			}
		}
	}
	for _, pid := range meta.Projects {
		pid = strings.TrimSpace(pid)
		if pid == "" {
			continue
		}
		name, err := c.reader.GetProjectName(ctx, pid)
		if err != nil {
			return false, err
		}
		if len(pf.Keywords) > 0 && (privateProjectRef(pid, pf.Keywords) || triage.PrivateLine(name, pf.Keywords)) {
			return true, nil
		}
	}
	return false, nil
}

// UserWordFor returns the prompt's word for the user in the target language.
// It is a small deterministic subset of the curate norm.UserWord mapping for
// the languages the history fixtures and deployments use; unknown tags fall
// back to the English "the user".
func UserWordFor(language string) string {
	switch {
	case len(language) >= 2 && (language[:2] == "zh" || language == "zh-Hans" || language == "zh-Hant"):
		return "用户"
	case len(language) >= 2 && language[:2] == "ja":
		return "ユーザー"
	case len(language) >= 2 && language[:2] == "ko":
		return "사용자"
	default:
		return "the user"
	}
}

// RenderContractRequest renders the fixed daily extraction prompt/schema request for
// one daily input. The returned request's System/Schema are the embedded
// contract bytes (identical for every caller and replay).
func RenderContractRequest(item QueueItem, in schema.DailyInput) (ContractRequest, error) {
	userJSON, err := json.Marshal(in)
	if err != nil {
		return ContractRequest{}, err
	}
	return ContractRequest{
		Step:      "daily",
		System:    prompts.Daily,
		UserJSON:  string(userJSON),
		Schema:    append(json.RawMessage(nil), prompts.DailySchema...),
		MaxTokens: HistoryDailyMaxTokens,
		Chat:      item.Chat,
		Day:       item.Day,
	}, nil
}
