package memoryapp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	turnMemorySummaryMaxRunes = 220
	turnMemoryMatchBefore     = 15 * time.Second
	turnMemoryMatchAfter      = 3 * time.Minute
	sessionMethodItems        = "session.items"
	sessionMethodItem         = "session.item"
)

// Defense-in-depth patterns for user-visible memory summaries. Entries reaching
// MainFacts have already passed kbtools and sensitivity screening; these guards
// ensure raw credentials, tokens, or internal IDs never leak to the chat UI.
var (
	turnMemoryTagRe      = lazyre.New(`(?s)<persona-[a-z0-9_-]+\b[^>]*>.*?</persona-[a-z0-9_-]+>|<[^>]+>`)
	turnMemorySecretRe   = lazyre.New(`(?i)\b(?:bearer\s+[a-z0-9._\-]{8,}|sk-[a-z0-9]{16,}|gh[pousr]_[a-z0-9]{16,}|xox[baprs]-[a-z0-9\-]{10,}|akia[0-9a-z]{16}|[a-z][a-z0-9+.\-]*://[^/\s:@]+:[^/\s@]+@|(?:api[_-]?key|access[_-]?token|refresh[_-]?token|client[_-]?secret|app[_-]?secret|password|passwd|dbpwd|private[_-]?key|authorization)\s*[:=]\s*\S+)`)
	turnMemoryInternalRe = lazyre.New(`(?i)\b(?:machine_id|session_id|conversation_id|entry_id|ext_id|node_id)\s*[:=]\s*[a-z0-9._:/-]+`)
	turnMemoryLeadingXML = lazyre.New(`(?s)^\s*(?:<persona-context\b[^>]*>.*?</persona-context>\s*)+`)
)

// TurnMemoryStore persists and lists per-turn injected reference memories.
type TurnMemoryStore interface {
	UpsertTurnMemoryInjection(ctx context.Context, rec proto.TurnMemoryRecord) error
	ListTurnMemoryInjections(ctx context.Context, conversationID string, limit int) ([]proto.TurnMemoryRecord, error)
}

// ClassifyInjectionSource maps a delivered memory entry onto a closed UI source label.
func ClassifyInjectionSource(e Entry) proto.MemoryInjectionSource {
	src := strings.ToLower(strings.TrimSpace(e.source))
	if e.workerShared {
		return proto.MemoryInjectionSourceProjectShared
	}
	if src != "" && src != "archive" && src != "local" && src != "kb" && src != "local_kb" {
		return proto.MemoryInjectionSourceExtension
	}
	return proto.MemoryInjectionSourceLocalKB
}

// SanitizeTurnMemorySummary strips control markup, blocks raw credentials, removes
// internal machine/session key-value fragments, and bounds the summary length for UI display.
func SanitizeTurnMemorySummary(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// Restore escaped angle brackets only to strip markup cleanly.
	s = strings.ReplaceAll(s, "&lt;", "<")
	s = strings.ReplaceAll(s, "&gt;", ">")
	s = turnMemoryTagRe.ReplaceAllString(s, " ")
	s = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) || (unicode.IsControl(r) && r != '\n' && r != '\t') {
			return -1
		}
		return r
	}, s)
	s = textfmt.OneLine(s)
	if s == "" || turnMemorySecretRe.MatchString(s) {
		return ""
	}
	s = strings.TrimSpace(turnMemoryInternalRe.ReplaceAllString(s, ""))
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return ""
	}
	if utf8.RuneCountInString(s) > turnMemorySummaryMaxRunes {
		runes := []rune(s)
		s = strings.TrimSpace(string(runes[:turnMemorySummaryMaxRunes-1])) + "…"
	}
	return s
}

// MainFactsWithInjections renders policy-selected facts for the model prompt and
// returns matching summary-free TurnMemoryInjection records carrying only closed
// source labels (never content summaries, raw text, match terms, scores, or paths).
// Both hold the same entries, without a count or size limit of their own.
// An optional callback receives the closed reason when nothing survives; it
// never receives entry text or source ids.
func MainFactsWithInjections(entries []Entry, lang string, dedup *memrecall.TurnDedup, norm func(string) string, note ...func(reason string)) (string, []proto.AssistantEntry, []proto.TurnMemoryInjection) {
	d := prompts.StandingMemory{Language: lang}
	var sent []proto.AssistantEntry
	var injected []proto.TurnMemoryInjection
	skippedDedup, skippedContent := 0, 0
	for _, e := range entries {
		id, key := ExtensionEntryIDPrefix+e.ID(), norm(e.record.Text)
		if key == "" || dedup.Has(id, key) {
			skippedDedup++
			continue
		}
		if SanitizeTurnMemorySummary(e.Guarded(lang)) == "" { // a secret or bare markup: neither the model nor the owner sees it
			skippedContent++
			continue
		}
		d.Entries = append(d.Entries, prompts.MemoryEntry{Text: FactLine(e.PromptText(lang))})
		dedup.Add(id, key)
		sent = append(sent, proto.AssistantEntry{ID: proto.AssistantEntryID(id), MemoryExtension: e.source})
		injected = append(injected, proto.TurnMemoryInjection{Source: ClassifyInjectionSource(e)})
	}
	section := ""
	if len(d.Entries) > 0 {
		section = prompts.RenderReferenceFacts(d)
	}
	if len(injected) == 0 && len(entries) > 0 && len(note) > 0 {
		reason := "candidates_filtered"
		switch {
		case skippedContent > 0 && skippedDedup == 0:
			reason = "content_rejected"
		case skippedDedup > 0:
			reason = "already_injected"
		}
		note[0](reason)
	}
	return section, sent, injected
}

func normalizeInjectionSource(src proto.MemoryInjectionSource) proto.MemoryInjectionSource {
	switch strings.ToLower(strings.TrimSpace(string(src))) {
	case "", string(proto.MemoryInjectionSourceLocalKB), "archive", "local", "kb":
		return proto.MemoryInjectionSourceLocalKB
	case string(proto.MemoryInjectionSourceProjectShared):
		return proto.MemoryInjectionSourceProjectShared
	default:
		return proto.MemoryInjectionSourceExtension
	}
}

func sanitizeRecordTurnMemoryInjections(items proto.TurnMemoryInjections) proto.TurnMemoryInjections {
	if len(items) == 0 {
		return nil
	}
	out := make(proto.TurnMemoryInjections, 0, len(items))
	for _, it := range items {
		out = append(out, proto.TurnMemoryInjection{Source: normalizeInjectionSource(it.Source)})
	}
	return out
}

// ProjectTurnMemoryInjections filters turn memory entries down to items backed by
// reliable provenance for UI display. Legacy content summaries and source-only
// records lack verifiable provenance and are hidden without affecting chat text.
func ProjectTurnMemoryInjections(proto.TurnMemoryInjections) proto.TurnMemoryInjections {
	return nil
}

// TurnQueryHash produces a deterministic normalized digest of a user's turn text
// so historical transcripts from older nodes (without client_msg_id) can still match
// their recorded turn memory injections without persisting raw user text.
func TurnQueryHash(query string) string {
	cleaned := turnMemoryLeadingXML.ReplaceAllString(query, "")
	cleaned = strings.Join(strings.Fields(strings.TrimSpace(cleaned)), " ")
	if cleaned == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(cleaned))
	return hex.EncodeToString(sum[:16])
}

// RecordTurnMemoryInjection persists summary-free turn injection metadata when a
// backing TurnMemoryStore is present. Content summaries, raw text, match terms,
// scores, and private paths are always stripped before persistence.
func RecordTurnMemoryInjection(ctx context.Context, store any, conversationID, machineID, sessionID string, clientMsgID wireids.ClientMsgID, query string, items proto.TurnMemoryInjections, logf func(string, ...any)) {
	clean := sanitizeRecordTurnMemoryInjections(items)
	if len(clean) == 0 || conversationID == "" {
		return
	}
	st, ok := store.(TurnMemoryStore)
	if !ok || st == nil {
		return
	}
	rec := proto.TurnMemoryRecord{
		ConversationID: wireids.ConversationID(conversationID),
		MachineID:      wireids.MachineID(machineID),
		SessionID:      wireids.SessionID(sessionID),
		ClientMsgID:    wireids.ClientMsgID(strings.TrimSpace(clientMsgID.String())),
		QueryHash:      TurnQueryHash(query),
		DeliveredAt:    time.Now().UTC(),
		Items:          clean,
	}
	if err := st.UpsertTurnMemoryInjection(ctx, rec); err != nil && logf != nil {
		logf("memory: record turn injections: %v", err)
	}
}

type sessionItemsReq struct {
	SessionID  string `json:"session_id"`
	UserInputs bool   `json:"user_inputs"`
	Strict     bool   `json:"strict"`
	StrictRead bool   `json:"strict_read"`
}

// SessionItemsID extracts session_id from a session.items request payload.
func SessionItemsID(reqRaw json.RawMessage) string {
	var p sessionItemsReq
	if json.Unmarshal(reqRaw, &p) != nil {
		return ""
	}
	return p.SessionID
}

// IsSessionReadMethod reports whether method returns transcript items that must
// pass through turn-memory stripping and projection before leaving the manager.
func IsSessionReadMethod(method string) bool {
	switch method {
	case sessionMethodItems, sessionMethodItem, proto.MethodSessionItemsWindow:
		return true
	default:
		return false
	}
}

// ProjectSessionReadTurnMemory strips any upstream-attached turn memory capsules
// from session.items, session.items_window, and session.item responses (including
// archived-item and direct-node fallbacks) before deciding whether to project
// persisted records. Disabling memory_turn_display never bypasses stripping.
func ProjectSessionReadTurnMemory(ctx context.Context, store any, enabled func(context.Context) bool, resolveConversation func(context.Context, string) string, method string, reqRaw, respRaw json.RawMessage) json.RawMessage {
	if len(respRaw) == 0 || !IsSessionReadMethod(method) {
		return respRaw
	}
	on := enabled != nil && enabled(ctx)
	var req sessionItemsReq
	_ = json.Unmarshal(reqRaw, &req)
	strict := req.Strict || req.StrictRead
	convID := ""
	if on && !req.UserInputs && !strict && req.SessionID != "" && resolveConversation != nil {
		convID = resolveConversation(ctx, req.SessionID)
	}
	if method == sessionMethodItem {
		return overlaySingleTurnMemoryItem(ctx, store, on && !strict, convID, respRaw)
	}
	return overlayTurnMemoryList(ctx, store, on && !req.UserInputs && !strict, convID, respRaw)
}

// OverlayTurnMemoryInjections strips any upstream-attached turn memory capsules
// and projects eligible persisted records onto a session.items response.
// Disabling memory_turn_display never bypasses stripping of legacy summaries.
func OverlayTurnMemoryInjections(ctx context.Context, store any, enabled bool, conversationID string, reqRaw, respRaw json.RawMessage) json.RawMessage {
	if len(respRaw) == 0 {
		return respRaw
	}
	var req sessionItemsReq
	_ = json.Unmarshal(reqRaw, &req)
	canProject := enabled && conversationID != "" && req.SessionID != "" && !req.UserInputs && !req.Strict && !req.StrictRead
	return overlayTurnMemoryList(ctx, store, canProject, conversationID, respRaw)
}

func stripItemsListMemoryInjections(respRaw json.RawMessage) (map[string]json.RawMessage, []json.RawMessage, bool, bool) {
	var doc map[string]json.RawMessage
	if json.Unmarshal(respRaw, &doc) != nil || doc == nil {
		return nil, nil, false, false
	}
	turnOriginStripped := false
	if originRaw, ok := doc["turn_origin"]; ok && len(originRaw) > 0 {
		if strippedOrigin, changed := proto.StripTurnOriginMemoryInjectionsJSON(originRaw); changed {
			doc["turn_origin"] = strippedOrigin
			turnOriginStripped = true
		}
	}
	rawItems, ok := doc["items"]
	if !ok || len(rawItems) == 0 {
		return doc, nil, false, turnOriginStripped
	}
	var rawList []json.RawMessage
	if json.Unmarshal(rawItems, &rawList) != nil || len(rawList) == 0 {
		return doc, nil, false, turnOriginStripped
	}
	itemsStripped := false
	for i, elem := range rawList {
		if encoded, changed := proto.StripItemMemoryInjectionsJSON(elem); changed {
			rawList[i] = encoded
			itemsStripped = true
		}
	}
	return doc, rawList, itemsStripped, turnOriginStripped
}

func overlaySingleTurnMemoryItem(ctx context.Context, store any, canProject bool, conversationID string, respRaw json.RawMessage) json.RawMessage {
	if !canProject && !proto.HasEncodedMemoryInjectionsKey(respRaw) {
		return respRaw
	}
	strippedRaw, _ := proto.StripItemMemoryInjectionsJSON(respRaw)
	if !canProject || conversationID == "" {
		return strippedRaw
	}
	st, ok := store.(TurnMemoryStore)
	if !ok || st == nil {
		return strippedRaw
	}
	var item proto.Item
	if json.Unmarshal(strippedRaw, &item) != nil || !eligibleTurnMemoryItem(item) {
		return strippedRaw
	}
	records, err := st.ListTurnMemoryInjections(ctx, conversationID, 200)
	if err != nil || len(records) == 0 {
		return strippedRaw
	}
	one := []proto.Item{item}
	if !ApplyTurnMemoryRecords(one, records) || len(one[0].MemoryInjections) == 0 {
		return strippedRaw
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(strippedRaw, &obj) != nil || obj == nil {
		return strippedRaw
	}
	enc, err := json.Marshal(one[0].MemoryInjections)
	if err != nil {
		return strippedRaw
	}
	obj["memory_injections"] = enc
	out, err := json.Marshal(obj)
	if err != nil {
		return strippedRaw
	}
	return out
}

func overlayTurnMemoryList(ctx context.Context, store any, canProject bool, conversationID string, respRaw json.RawMessage) json.RawMessage {
	if !canProject && !proto.HasEncodedMemoryInjectionsKey(respRaw) {
		return respRaw
	}
	doc, rawList, itemsStripped, turnOriginStripped := stripItemsListMemoryInjections(respRaw)
	if doc == nil {
		return respRaw
	}
	finish := func(itemsChanged bool) json.RawMessage {
		if !itemsChanged && !turnOriginStripped {
			return respRaw
		}
		if itemsChanged {
			encodedItems, err := json.Marshal(rawList)
			if err != nil {
				return respRaw
			}
			doc["items"] = encodedItems
		}
		out, err := json.Marshal(doc)
		if err != nil {
			return respRaw
		}
		return out
	}
	if len(rawList) == 0 || !canProject || conversationID == "" {
		return finish(itemsStripped)
	}
	st, ok := store.(TurnMemoryStore)
	if !ok || st == nil {
		return finish(itemsStripped)
	}
	items := make([]proto.Item, len(rawList))
	hasEligibleUser := false
	for i, elem := range rawList {
		if json.Unmarshal(elem, &items[i]) == nil && eligibleTurnMemoryItem(items[i]) {
			hasEligibleUser = true
		}
	}
	if !hasEligibleUser {
		return finish(itemsStripped)
	}
	records, err := st.ListTurnMemoryInjections(ctx, conversationID, 200)
	if err != nil || len(records) == 0 {
		return finish(itemsStripped)
	}
	if !ApplyTurnMemoryRecords(items, records) {
		return finish(itemsStripped)
	}
	projected := false
	for i, it := range items {
		if len(it.MemoryInjections) == 0 {
			continue
		}
		var obj map[string]json.RawMessage
		if json.Unmarshal(rawList[i], &obj) != nil || obj == nil {
			continue
		}
		enc, err := json.Marshal(it.MemoryInjections)
		if err != nil {
			continue
		}
		obj["memory_injections"] = enc
		if elem, err := json.Marshal(obj); err == nil {
			rawList[i] = elem
			projected = true
		}
	}
	return finish(itemsStripped || projected)
}

func eligibleTurnMemoryItem(it proto.Item) bool {
	return it.Role == "user" && it.Kind == proto.KindText && !it.Withdrawn && it.Injected == nil && it.Source == nil && len(it.MemoryInjections) == 0
}

// ApplyTurnMemoryRecords strips any pre-attached memory capsules from items and
// matches only provenance-backed recorded turn injections onto eligible user items.
// Legacy records without reliable provenance are hidden without mutating records or text.
func ApplyTurnMemoryRecords(items []proto.Item, records []proto.TurnMemoryRecord) bool {
	if len(items) == 0 {
		return false
	}
	changed := false
	for i := range items {
		if len(items[i].MemoryInjections) > 0 {
			items[i].MemoryInjections = nil
			changed = true
		}
	}
	if len(records) == 0 {
		return changed
	}
	projected := make([]proto.TurnMemoryInjections, len(records))
	used := make([]bool, len(records))
	byClient := make(map[string]int, len(records))
	hasProjectable := false
	for i, r := range records {
		p := ProjectTurnMemoryInjections(r.Items)
		if len(p) == 0 {
			continue
		}
		projected[i] = p
		hasProjectable = true
		if r.ClientMsgID != "" {
			byClient[r.ClientMsgID.String()] = i
		}
	}
	if !hasProjectable {
		return changed
	}
	// Pass 1: exact ClientMsgID match (preferred, immune to duplicate wording).
	for i := range items {
		if !eligibleTurnMemoryItem(items[i]) || items[i].ClientMsgID == "" {
			continue
		}
		idx, ok := byClient[items[i].ClientMsgID]
		if !ok || used[idx] {
			continue
		}
		items[i].MemoryInjections = projected[idx]
		used[idx] = true
		changed = true
	}
	// Pass 2: fallback match by normalized query hash + delivery timestamp window.
	for i := range items {
		if !eligibleTurnMemoryItem(items[i]) {
			continue
		}
		h := TurnQueryHash(items[i].Text)
		if h == "" {
			continue
		}
		for idx, r := range records {
			if used[idx] || len(projected[idx]) == 0 || r.QueryHash == "" || r.QueryHash != h {
				continue
			}
			if !items[i].TS.IsZero() && !r.DeliveredAt.IsZero() {
				delta := items[i].TS.Sub(r.DeliveredAt)
				if delta < -turnMemoryMatchBefore || delta > turnMemoryMatchAfter {
					continue
				}
			}
			items[i].MemoryInjections = projected[idx]
			used[idx] = true
			changed = true
			break
		}
	}
	return changed
}
