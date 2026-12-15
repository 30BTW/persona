package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/behaviorevents"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// cardDecisionDefaultTTL bounds interactive question-card decisions unless superseded earlier.
	cardDecisionDefaultTTL  = 14 * 24 * time.Hour
	entryTagTodoPrefix      = "todo:"
	entryTagDirectionPrefix = "direction:"
)

func interactionTodoID(ix proto.Interaction) string {
	if id := strings.TrimSpace(string(ix.TodoID)); id != "" {
		return id
	}
	if len(ix.ToolInput) > 0 {
		var raw struct {
			TodoID string `json:"todo_id"`
		}
		if json.Unmarshal(ix.ToolInput, &raw) == nil {
			if id := strings.TrimSpace(raw.TodoID); id != "" {
				return id
			}
		}
	}
	return ""
}

func (s *Service) cardDecisionScopeAndMeta(ctx context.Context, ix proto.Interaction) (projects []string, tags []string, expiresAt time.Time) {
	addProject := func(slug string) {
		slug = strings.TrimSpace(slug)
		if slug != "" && !slices.Contains(projects, slug) {
			projects = append(projects, slug)
		}
	}
	addTag := func(tag string) {
		tag = strings.TrimSpace(tag)
		if tag != "" && !slices.Contains(tags, tag) {
			tags = append(tags, tag)
		}
	}

	todoID := interactionTodoID(ix)
	if todoID == "" && ix.MachineID != "" && ix.SessionID != "" {
		s.todos.mu.RLock()
		todoID = strings.TrimSpace(s.todos.activeBySession[[2]string{ix.MachineID, ix.SessionID}])
		s.todos.mu.RUnlock()
	}
	if todoID != "" {
		addTag(entryTagTodoPrefix + todoID)
		if s.todoDB() != nil {
			_ = s.ensureTodosLoaded(ctx)
		}
		if todo, ok := s.todoNow(todoID); ok {
			addProject(todo.Project)
			sup := ""
			if todo.Supervision != nil {
				sup = strings.TrimSpace(todo.Supervision.Supervisor)
			}
			if sup != "" && s.supervisionRoleOf(ctx, sup).IsLeader() {
				addTag(entryTagDirectionPrefix + sup)
				if len(projects) == 0 {
					slug, _ := s.leaderBoundProject(ctx, sup)
					addProject(slug)
				}
			} else if d := strings.TrimSpace(todo.DirectionID); d != "" {
				addTag(entryTagDirectionPrefix + d)
			}
		}
	}
	if s.supervisionRoleOf(ctx, ix.SessionID).IsLeader() {
		addTag(entryTagDirectionPrefix + ix.SessionID)
		if len(projects) == 0 {
			slug, _ := s.leaderBoundProject(ctx, ix.SessionID)
			addProject(slug)
		}
	}
	// Derive TTL deterministically from card timestamps so idempotent replays produce identical immutable content.
	baseAt := ix.CreatedAt
	if baseAt.IsZero() {
		baseAt = ix.ExpiresAt
	}
	if !baseAt.IsZero() {
		expiresAt = baseAt.UTC().Truncate(time.Microsecond).Add(cardDecisionDefaultTTL)
	}
	return projects, tags, expiresAt
}

// These are trusted card resolutions. Model-supplied quotes enter as inferred
// until the source messages verify them.
func (s *Service) ledgerCardDecisions(ctx context.Context, ix proto.Interaction, r proto.Resolution, status string) error {
	st := s.entries().DB()
	if st == nil || ix.Kind != proto.IxQuestion || ix.Secret || len(ix.Fields) > 0 || r.Dismiss || r.Cancel || (status != "resolved" && !(status == "expired" && r.AnsweredBy == proto.AnsweredByDefault)) {
		return nil
	}
	if s.isGuest(ctx, ix.MachineID, ix.SessionID) {
		return nil
	}
	if ix.ID != "" && len(r.Answers) > 0 {
		behaviorevents.New(func() any { return s.store() }, s.logf).RecordAskBehavior(ctx, ix, r.AnsweredBy)
	}
	if r.AnsweredBy != "" || status != "resolved" {
		return nil
	}
	for _, q := range ix.Questions {
		answer, ok := r.Answers[q.Question]
		if !ok || strings.TrimSpace(answer) == "" {
			continue
		}
		options := []string{}
		selected := []string{}
		rejected := []string{}
		for _, o := range q.Options {
			options = append(options, o.Label)
		}
		// Resolution answers are display text, possibly a free-form answer or a
		// multi-selection. Preserve the exact answer rather than guessing splits.
		if !slices.Contains(options, answer) {
			options = append(options, answer)
		}
		selected = append(selected, answer)
		if !q.MultiSelect {
			for _, o := range q.Options {
				if o.Label != answer {
					rejected = append(rejected, o.Label)
				}
			}
		}
		projects, tags, expiresAt := s.cardDecisionScopeAndMeta(ctx, ix)
		e := proto.AssistantEntry{ID: proto.AssistantEntryID(entrySourceID("card", ix.MachineID, ix.ID, q.Question)), Type: "decision", Text: q.Question + ": " + answer, Quote: answer,
			OriginSpace: s.entriesSourceSpace(ctx, ix.MachineID, ix.SessionID), Source: proto.AssistantEntrySource{Machine: ix.MachineID, Session: ix.SessionID, Card: proto.AssistantEntryCardID(ix.ID)}, Scope: proto.AssistantEntryScope{Executor: "system", Machine: []string{ix.MachineID}, Project: projects, Personal: true},
			ExpiresAt: expiresAt, Tag: tags,
			Trust: "user_verbatim", By: "user", Status: "active", Decision: &proto.AssistantEntryDecision{Options: options, Selected: selected, Rejected: rejected, Reason: r.Reason, Reversible: ix.Reversible}}
		if _, err := st.AppendAssistantEntry(ctx, e); err != nil {
			return err
		}
	}
	return nil
}

func entrySourceID(parts ...string) string {
	b, _ := json.Marshal(parts)
	sum := sha256.Sum256(b)
	return "entry_" + hex.EncodeToString(sum[:16])
}

func (s *Service) toolEntries(ctx context.Context, machine, session, name string, args json.RawMessage) (string, error) {
	// Only private assistant sessions have these tools; still enforce the boundary
	// here so a direct call cannot bypass the catalog.
	_, guest, err := s.guestOf(ctx, machine, session)
	if err != nil || guest || isOutwardReader(ctx) {
		return "", errors.New("entries are only available in the owner's assistant conversations")
	}
	if name == "decisions_query" {
		var p proto.AssistantEntriesParams
		if err := strictParams(name, args, &p); err != nil {
			return "", err
		}
		p.Type = "decision"
		personal := machine != "" && machine == s.settings(ctx).MachineID
		out, err := s.entries().List(ctx, p, personal)
		if err != nil {
			return "", err
		}
		// A recall (scene 2, memory_assemble.go): what the conversation's track said, general entries from elsewhere,
		// and sensitive ones from elsewhere only when the conversation carries their categories. Filtered after the
		// page is read, so the cursor and has_more stay the ledger's.
		out.Entries = s.recallMemory(ctx, session, out.Entries).Entries
		if out.Entries == nil {
			out.Entries = []proto.AssistantEntry{}
		}
		// The memory extension's entries a recall returns, on the first page and beside the ledger's, so the cursor
		// stays the ledger's (memory_extension_source.go). Filters the extension's entries have no field for (who wrote
		// one, how far it is trusted, a status other than active) leave them out.
		var memory []recalledMemory
		var memoryOmitted string
		if personal && p.After == "" {
			if p.By != "" || p.Trust != "" || (p.Status != "" && p.Status != "active") {
				memoryOmitted = "ledger_filters"
			} else {
				projectSlug, projectName := s.resolveRecallProject(ctx, machine, session, p.Project, p.Tag)
				memory = s.recallExtensionMemoryFor(ctx, session, p.Tag, projectSlug, projectName)
			}
			if len(memory) > 0 {
				delivered := make([]proto.AssistantEntry, 0, len(memory))
				for _, m := range memory {
					delivered = append(delivered, proto.AssistantEntry{ID: proto.AssistantEntryID(m.ID), MemoryExtension: m.Extension})
				}
				s.journalMemory(ctx, session, "", "recall", delivered)
			}
		}
		b, err := json.Marshal(struct {
			proto.AssistantEntriesResult
			Memory        []recalledMemory `json:"memory,omitempty"`
			MemoryOmitted string           `json:"memory_omitted,omitempty"`
		}{out, memory, memoryOmitted})
		return string(b), err
	}
	var in struct {
		Entry      json.RawMessage   `json:"entry"`
		UserQuotes []json.RawMessage `json:"user_quotes"`
	}
	if err := strictParams(name, args, &in); err != nil {
		return "", err
	}
	// The outer decoder's DisallowUnknownFields stops at AssistantEntry's
	// custom UnmarshalJSON, so the envelope keeps the raw entry bytes and each
	// one is decoded strictly here: a misspelt field inside entry or a nested
	// user quote must fail the call, never be silently dropped. The ledger's
	// storage read path still uses the lenient decoder.
	var entry proto.AssistantEntry
	if len(in.Entry) > 0 {
		if err := entry.UnmarshalJSONStrict(in.Entry); err != nil {
			return "", conversationsInvalid(name, err.Error())
		}
	}
	quotes := make([]proto.AssistantEntry, 0, len(in.UserQuotes))
	for _, raw := range in.UserQuotes {
		var q proto.AssistantEntry
		if err := q.UnmarshalJSONStrict(raw); err != nil {
			return "", conversationsInvalid(name, err.Error())
		}
		quotes = append(quotes, q)
	}
	st := s.entries().DB()
	if st == nil {
		return "", errors.New("entries require the manager database")
	}
	e := entry
	e.ID = "entry_pending"
	e.Type = "decision"
	e.By = "agent"
	e.Trust = "agent"
	e.Status = "active"
	e.ExtID = ""
	if e.Quote != "" {
		e.By = "user"
		e.Trust = "inferred"
	}
	if e.Source.Machine == "" {
		e.Source.Machine = machine
	}
	if e.Source.Session == "" {
		e.Source.Session = session
	}
	if e.Scope.Executor == "" {
		e.Scope.Executor = "assistant"
	}
	if e.Scope.Personal && machine != s.settings(ctx).MachineID {
		return "", errors.New("personal entries require the owner's machine")
	}
	// Validate every quote before making any writes. user_quotes is a bounded
	// source inlet; it cannot publish verified user trust or invoke I6.
	if len(quotes) > 20 {
		return "", errors.New("at most 20 user_quotes")
	}
	for i := range quotes {
		q := &quotes[i]
		q.ID = proto.AssistantEntryID(entrySourceID("quote", q.Source.Machine, q.Source.Session, q.Source.Message, q.Quote))
		q.By = "user"
		q.Trust = "inferred"
		q.Status = "active"
		q.Supersedes = ""
		q.ExtID = ""
		if q.Type == "" {
			q.Type = "fact"
		}
		if q.Text == "" {
			q.Text = q.Quote
		}
		if q.Scope.Executor == "" {
			q.Scope.Executor = "assistant"
		}
		if q.Scope.Personal && machine != s.settings(ctx).MachineID {
			return "", errors.New("personal quotes require the owner's machine")
		}
		q.OriginSpace = s.recordedSpace(ctx, machine, session, q.Source)
		if err := db.ValidateAssistantEntry(*q); err != nil {
			return "", err
		}
	}
	e.OriginSpace = s.recordedSpace(ctx, machine, session, e.Source)
	if err := db.ValidateAssistantEntry(e); err != nil {
		return "", err
	}
	if e.Supersedes != "" {
		previous, err := st.AssistantEntry(ctx, e.Supersedes)
		if err != nil {
			return "", err
		}
		if previous.By != "agent" || previous.Trust != "agent" {
			return "", errors.New("a model cannot supersede user or verified entries")
		}
	}
	// Bind replays to the complete normalized request, before the server assigns at.
	db.NormalizeAssistantEntry(&e)
	rawEntry, _ := json.Marshal(e)
	e.ID = proto.AssistantEntryID(entrySourceID("decision", machine, session, string(rawEntry)))
	e, err = st.AppendAssistantEntry(ctx, e)
	if err != nil {
		return "", err
	}
	for _, q := range quotes {
		if _, err := st.AppendAssistantEntry(ctx, q); err != nil {
			return "", err
		}
	}
	b, err := json.Marshal(map[string]any{"entry": e})
	return string(b), err
}

// recordedSpace is the track an entry conversation machine/session records from source was said in (#13532): the hub's,
// never what the model states (a model could otherwise move a finance space's entry into a general one). The
// recording conversation's space when it is in one, so that what a space's conversation records stays its own,
// else the space of the conversation the entry names as its source ("" the main track, or one not found).
func (s *Service) recordedSpace(ctx context.Context, machine, session string, source proto.AssistantEntrySource) string {
	if own := s.entriesSourceSpace(ctx, machine, session); own != "" {
		return own
	}
	if source.Machine == machine && source.Session == session {
		return ""
	}
	return s.entriesSourceSpace(ctx, source.Machine, source.Session)
}

func (s *Service) entriesSourceSpace(ctx context.Context, machine, session string) string {
	if row, ok := s.session(ctx, machine, session); ok {
		return spaceOf(row)
	}
	return ""
}
