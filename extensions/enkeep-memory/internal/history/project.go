package history

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

// History answer projection: the raw daily model answer (archived
// verbatim in the monthly gzip archive) is parsed leniently into history
// entries and settle records. Every produced evidence row is stamped
// entry.EraHistory. The projection is pure apart from the caller-supplied
// timestamp and never calls a model or touches state.json; the executor and
// the zero-model replay path share it.

// contractObsWire is the subset of schema.Observation plus the v2 contract
// envelope fields the history executor projects. Unknown fields are ignored;
// per-observation decoding keeps one malformed item from sinking the batch.
type contractObsWire struct {
	Facet        string   `json:"facet"`
	Type         string   `json:"type"`
	Text         string   `json:"text"`
	Situation    string   `json:"situation"`
	Choice       string   `json:"choice"`
	Rejected     string   `json:"rejected"`
	Why          string   `json:"why"`
	Exception    string   `json:"exception"`
	Object       string   `json:"object"`
	Pitfall      string   `json:"pitfall"`
	Fix          string   `json:"fix"`
	WorkflowKind string   `json:"workflow_kind"`
	TaskType     string   `json:"task_type"`
	TaskHint     string   `json:"task_hint"`
	Steps        []string `json:"steps"`
	AntiPatterns []string `json:"anti_patterns"`
	ExitCriteria string   `json:"exit_criteria"`
	Person       string   `json:"person"`
	Part         string   `json:"part"`
	Inferred     bool     `json:"inferred"`
	Reported     bool     `json:"reported"`
	ReportedBy   string   `json:"reported_by"`
	Domain       string   `json:"domain"`
	Sensitive    string   `json:"sensitive"`
	Impact       struct {
		Moment string `json:"moment"`
		Action string `json:"action"`
		Object string `json:"object"`
	} `json:"impact"`
	Evidence []struct {
		N       int    `json:"n"`
		Quote   string `json:"quote"`
		Speaker string `json:"speaker,omitempty"`
	} `json:"evidence"`

	// Contract v2 envelope fields.
	Kind string          `json:"kind"`
	Vt   *contractVTWire `json:"vt"`
	Qual string          `json:"qual"`
	Ctx  string          `json:"ctx"`
	Chg  bool            `json:"chg"`
	Unc  bool            `json:"unc"`
}

type contractVTWire struct {
	F string `json:"f,omitempty"`
	T string `json:"t,omitempty"`
	P string `json:"p,omitempty"`
	B string `json:"b,omitempty"`
}

type contractEvidenceWire struct {
	N       int    `json:"n"`
	Quote   string `json:"quote"`
	Speaker string `json:"speaker,omitempty"`
}

// contractFactWire is the history projection wire shape for one daily schema
// facts[] item (aligned with schema.Item and daily.schema.json $defs/fact).
// Per-fact and per-evidence decoding keeps one malformed item from sinking the
// batch.
type contractFactWire struct {
	Claim        string            `json:"claim"`
	About        string            `json:"about"`
	When         string            `json:"when"`
	Scope        string            `json:"scope"`
	Why          string            `json:"why"`
	Kind         string            `json:"kind"` // decision | commitment | evaluation | status | role | relationship | term | dependency
	Moment       string            `json:"moment"`
	Impact       string            `json:"impact"`
	ImpactObject string            `json:"impact_object"`
	Domain       string            `json:"domain"`
	Sensitive    string            `json:"sensitive"`
	Authority    string            `json:"authority"`
	ReportedBy   string            `json:"reported_by"`
	Confidence   string            `json:"confidence"`
	Evidence     []json.RawMessage `json:"evidence"`

	// Optional contract v2 envelope fields when present on a fact row.
	Vt   *contractVTWire `json:"vt,omitempty"`
	Qual string          `json:"qual,omitempty"`
	Ctx  string          `json:"ctx,omitempty"`
	Chg  bool            `json:"chg,omitempty"`
	Unc  bool            `json:"unc,omitempty"`
}

// ProjectOptions configures deterministic projection of a raw daily contract
// answer. LineWho and LineSpeaker come from the rendered input lines when
// available (fresh extraction or new archive with LineWho); when LineWho is
// nil (legacy archive replay), fact attribution degrades conservatively without
// trusting model-returned speaker strings as self.
type ProjectOptions struct {
	PromptVersion           string
	LineWho                 map[int]string
	LineSpeaker             map[int]string
	LineBody                map[int]string
	VerifyObservationQuotes bool
}

// SlotSettlement is one slot's pure settlement result for a unit/population.
type SlotSettlement struct {
	Slot     string          `json:"slot"`
	Core     bool            `json:"core"`
	Spec     settle.SlotSpec `json:"spec"`
	Records  []settle.Record `json:"records"`
	Decision settle.Decision `json:"decision"`
}

// UnitProjection is the deterministic result of projecting one archived or
// fresh contract answer.
type UnitProjection struct {
	Item             QueueItem          `json:"item"`
	AsOf             string             `json:"as_of"`
	RawAnswer        string             `json:"-"`
	ArchivedRaw      *RawEntry          `json:"-"`
	DoneRecord       *ExtractDoneRecord `json:"-"`
	IdentityVerified bool               `json:"-"`
	KBVerified       bool               `json:"-"`
	ViaDailyPipeline bool               `json:"-"`
	KBMeta           *KBMeta            `json:"-"`
	KBDay            *KBDay             `json:"-"`
	SourceKBDays     map[string]*KBDay  `json:"-"`
	AnswerBytes      int                `json:"answer_bytes"`
	Observations     int                `json:"observations"`
	Facts            int                `json:"facts,omitempty"`
	NonRealFiltered  int                `json:"non_real_filtered"`
	Entries          []*entry.Entry     `json:"entries"`
	SlotResults      []SlotSettlement   `json:"slot_results,omitempty"`
}

// unitRef returns the curate-style evidence unit reference for a queue chat id.
func unitRef(chat string) string {
	chat = strings.TrimSpace(chat)
	if strings.HasPrefix(chat, "chats/") || strings.HasPrefix(chat, "recordings/") {
		return chat
	}
	return "chats/" + chat
}

// whoFromSpeaker maps an answer-cited speaker label to the entry attribution
// vocabulary. It is a deterministic label map, not a speaker-resolution
// authority; the production sink may enrich rows through the curator speaker
// layer.
func whoFromSpeaker(speaker string) (who, role string) {
	switch strings.ToLower(strings.TrimSpace(speaker)) {
	case "我", "本人", "自己", "俺", "i", "me", "my", "myself", "the user", "user":
		return entry.WhoSelf, "user"
	case "助手", "助理", "ai", "assistant", "persona":
		return "", "assistant"
	default:
		return "", ""
	}
}

// historyEntryID builds the stable deterministic entry id for one observation.
// The same archived answer replayed after a rule change yields the same ids,
// which keeps purge, idempotent commits and replay alignment deterministic.
func historyEntryID(item QueueItem, obsIndex int, text string) string {
	h := sha256.New()
	_, _ = h.Write([]byte(QueueKey(item.Chat, item.Day, item.Fingerprint)))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(strconv.Itoa(obsIndex)))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(text))
	return "h3-" + hex.EncodeToString(h.Sum(nil))[:24]
}

// historyFactEntryID builds the stable deterministic entry id for one fact.
// A "fact" domain tag keeps fact IDs disjoint from observation IDs even when
// an observation and a fact at the same index share identical text.
func historyFactEntryID(item QueueItem, factIndex int, claim string) string {
	h := sha256.New()
	_, _ = h.Write([]byte("fact"))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(QueueKey(item.Chat, item.Day, item.Fingerprint)))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(strconv.Itoa(factIndex)))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(claim))
	return "h3-" + hex.EncodeToString(h.Sum(nil))[:24]
}

// normalizeFactSubject converts typed KB entity refs ("people/<id>",
// "projects/<id>") into entry subject refs ("person:<id>", "project:<id>"),
// matching curate.worldEntry.
func normalizeFactSubject(about string) string {
	subject := strings.TrimSpace(about)
	if id, ok := strings.CutPrefix(subject, "people/"); ok {
		if id = strings.TrimSpace(id); id != "" {
			return "person:" + id
		}
	}
	if id, ok := strings.CutPrefix(subject, "projects/"); ok {
		if id = strings.TrimSpace(id); id != "" {
			return "project:" + id
		}
	}
	return subject
}

// mapFacet validates the model's facet token against the seven entry facets;
// an unknown facet falls back to World (the assertion/fact channel).
func mapFacet(f string) entry.Facet {
	fc := entry.Facet(strings.TrimSpace(f))
	for _, known := range entry.Facets {
		if fc == known {
			return fc
		}
	}
	return entry.World
}

func mapDomain(d string) string {
	switch strings.ToLower(strings.TrimSpace(d)) {
	case entry.Work:
		return entry.Work
	case entry.Life:
		return entry.Life
	default:
		return ""
	}
}

func projectObservationWithOptions(item QueueItem, idx int, o contractObsWire, nowRFC string, opts ProjectOptions) *entry.Entry {
	evs := make([]entry.Evidence, 0, len(o.Evidence))
	for _, ce := range o.Evidence {
		quote := strings.TrimSpace(ce.Quote)
		if opts.VerifyObservationQuotes && opts.LineBody != nil {
			if ce.N <= 0 || quote == "" {
				continue
			}
			body, ok := opts.LineBody[ce.N]
			if !ok {
				continue
			}
			if hit, _ := norm.Match(quote, body); !hit {
				continue
			}
		}
		speakerLabel := strings.TrimSpace(ce.Speaker)
		var who, role string
		if opts.LineWho != nil {
			if verifiedWho, ok := opts.LineWho[ce.N]; ok && verifiedWho != "" {
				who = verifiedWho
				if actualSpeaker := strings.TrimSpace(opts.LineSpeaker[ce.N]); actualSpeaker != "" {
					speakerLabel = actualSpeaker
				}
				switch {
				case who == entry.WhoSelf:
					role = "user"
				case strings.HasPrefix(who, "person:"):
					role = "other"
				default:
					_, labelRole := whoFromSpeaker(speakerLabel)
					if labelRole == "assistant" {
						role = "assistant"
					}
				}
			} else if opts.VerifyObservationQuotes {
				if !ok {
					continue
				}
				if actualSpeaker := strings.TrimSpace(opts.LineSpeaker[ce.N]); actualSpeaker != "" {
					speakerLabel = actualSpeaker
				}
				_, labelRole := whoFromSpeaker(speakerLabel)
				if labelRole == "assistant" {
					role = "assistant"
				}
			} else {
				// P1-20: when LineWho is present, an empty or missing attribution
				// must never be upgraded to WhoSelf from a model-supplied speaker label.
				if actualSpeaker := strings.TrimSpace(opts.LineSpeaker[ce.N]); actualSpeaker != "" {
					speakerLabel = actualSpeaker
				}
				_, labelRole := whoFromSpeaker(speakerLabel)
				if labelRole == "assistant" {
					role = "assistant"
				}
			}
		} else {
			// R4-P1-20: when LineWho is absent/nil, keep unknown instead of
			// promoting a model-supplied speaker label to WhoSelf.
			if actualSpeaker := strings.TrimSpace(opts.LineSpeaker[ce.N]); actualSpeaker != "" {
				speakerLabel = actualSpeaker
			}
			_, labelRole := whoFromSpeaker(speakerLabel)
			if labelRole == "assistant" {
				role = "assistant"
			}
		}
		ev := entry.Evidence{
			Source:  entry.SrcChat,
			Ref:     unitRef(item.Chat),
			Day:     item.Day,
			N:       ce.N,
			Speaker: speakerLabel,
			Who:     who,
			Role:    role,
			Quote:   ce.Quote,
			Era:     entry.EraHistory, // stamp every history evidence row with EraHistory
			Chg:     o.Chg,
			Unc:     o.Unc,
		}
		if strings.HasPrefix(who, "person:") {
			ev.Authority = entry.AuthReportedByOther
			ev.Reported = true
		}
		evs = append(evs, ev)
	}
	e := &entry.Entry{
		ID:           historyEntryID(item, idx, o.Text),
		Facet:        mapFacet(o.Facet),
		Grain:        entry.Action,
		Type:         strings.TrimSpace(o.Type),
		Text:         strings.TrimSpace(o.Text),
		Situation:    strings.TrimSpace(o.Situation),
		Choice:       strings.TrimSpace(o.Choice),
		Rejected:     strings.TrimSpace(o.Rejected),
		Why:          strings.TrimSpace(o.Why),
		Exception:    strings.TrimSpace(o.Exception),
		Object:       strings.TrimSpace(o.Object),
		Pitfall:      strings.TrimSpace(o.Pitfall),
		Fix:          strings.TrimSpace(o.Fix),
		WorkflowKind: strings.TrimSpace(o.WorkflowKind),
		TaskType:     strings.TrimSpace(o.TaskType),
		TaskHint:     strings.TrimSpace(o.TaskHint),
		Steps:        append([]string(nil), o.Steps...),
		AntiPatterns: append([]string(nil), o.AntiPatterns...),
		ExitCriteria: strings.TrimSpace(o.ExitCriteria),
		Person:       strings.TrimSpace(o.Person),
		Part:         strings.TrimSpace(o.Part),
		Inferred:     o.Inferred,
		ReportedOnly: o.Reported,
		Domain:       mapDomain(o.Domain),
		Sensitive:    strings.TrimSpace(o.Sensitive),
		Impact: entry.Impact{
			Moment: strings.TrimSpace(o.Impact.Moment),
			Action: strings.TrimSpace(o.Impact.Action),
			Object: strings.TrimSpace(o.Impact.Object),
		},
		Evidence:      evs,
		First:         item.Day,
		Last:          item.Day,
		Count:         0, // Count tracks live (non-history) sightings only.
		Status:        entry.Candidate,
		Origin:        entry.Behavior,
		OriginVersion: historyOriginVersion(opts.PromptVersion),
		Updated:       nowRFC,
	}
	if k := entry.EntryKind(strings.TrimSpace(o.Kind)); k.Valid() {
		e.Kind = k
	}
	if o.Vt != nil && (strings.TrimSpace(o.Vt.F) != "" || strings.TrimSpace(o.Vt.T) != "") {
		e.Vt = &entry.ValidTime{
			F: strings.TrimSpace(o.Vt.F),
			T: strings.TrimSpace(o.Vt.T),
			P: strings.TrimSpace(o.Vt.P),
			B: strings.TrimSpace(o.Vt.B),
		}
	}
	e.Qual = strings.TrimSpace(o.Qual)
	e.SanitizeWorkflowStructure()
	return e
}

// validFactWire validates required fields and enum values of daily.schema.json
// $defs/fact so a recovered partial reply never admits schema-invalid facts.
func validFactWire(f contractFactWire) bool {
	if strings.TrimSpace(f.Claim) == "" {
		return false
	}
	if !slices.Contains(schema.FactKinds, strings.TrimSpace(f.Kind)) {
		return false
	}
	if !slices.Contains(entry.Moments, strings.TrimSpace(f.Moment)) {
		return false
	}
	if strings.TrimSpace(f.Impact) == "" {
		return false
	}
	if mapDomain(f.Domain) == "" {
		return false
	}
	if !slices.Contains([]string{"high", "medium", "low"}, strings.ToLower(strings.TrimSpace(f.Confidence))) {
		return false
	}
	if s := strings.TrimSpace(f.Sensitive); s != "" && !slices.Contains(entry.Sensitives, s) {
		return false
	}
	if a := strings.TrimSpace(f.Authority); a != "" {
		if _, ok := entry.ParseSpeakerAuthority(a); !ok {
			return false
		}
	}
	return true
}

// projectFact builds one history World entry from a daily contract facts[] row
// (or nil when the fact fails daily.schema.json required/enum validation or no
// valid evidence row survives). Every evidence row requires a positive line
// number and non-empty quote, is stamped EraHistory, verifies quote membership
// against opts.LineBody when present, and verifies speaker attribution against
// opts.LineWho / opts.LineSpeaker when present (degrading conservatively when
// absent so model-returned speaker labels are never trusted as self).
func projectFact(item QueueItem, idx int, f contractFactWire, nowRFC string, opts ProjectOptions) *entry.Entry {
	if !validFactWire(f) {
		return nil
	}
	claim := strings.TrimSpace(f.Claim)
	reportedBy := strings.TrimSpace(f.ReportedBy)
	parsedAuth, hasAuth := entry.ParseSpeakerAuthority(f.Authority)

	evs := make([]entry.Evidence, 0, len(f.Evidence))
	for _, rawEv := range f.Evidence {
		trimmed := bytes.TrimSpace(rawEv)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			continue
		}
		var ce contractEvidenceWire
		if err := json.Unmarshal(trimmed, &ce); err != nil {
			continue
		}
		quote := strings.TrimSpace(ce.Quote)
		if ce.N <= 0 || quote == "" {
			continue
		}
		if opts.LineBody != nil {
			body, ok := opts.LineBody[ce.N]
			if !ok {
				continue
			}
			if hit, _ := norm.Match(quote, body); !hit {
				// Reject wrong-line or hallucinated quotes so another speaker's
				// words cannot inherit line N's WhoSelf or direct_self_statement.
				continue
			}
		}

		speakerLabel := strings.TrimSpace(ce.Speaker)
		var who, role string
		if opts.LineWho != nil {
			verifiedWho, ok := opts.LineWho[ce.N]
			if !ok {
				// Cited line number was not part of the shown input; drop bad citation.
				continue
			}
			who = verifiedWho
			if actualSpeaker := strings.TrimSpace(opts.LineSpeaker[ce.N]); actualSpeaker != "" {
				speakerLabel = actualSpeaker
			}
			switch {
			case who == entry.WhoSelf:
				role = "user"
			case strings.HasPrefix(who, "person:"):
				role = "other"
			default:
				_, labelRole := whoFromSpeaker(speakerLabel)
				if labelRole == "assistant" {
					role = "assistant"
				}
			}
		} else {
			// Legacy archive without verified input line attribution: never trust
			// model-returned speaker labels to claim self authorship.
			if actualSpeaker := strings.TrimSpace(opts.LineSpeaker[ce.N]); actualSpeaker != "" {
				speakerLabel = actualSpeaker
			}
			_, labelRole := whoFromSpeaker(speakerLabel)
			if labelRole == "assistant" {
				role = "assistant"
			}
		}

		ev := entry.Evidence{
			Source:  entry.SrcChat,
			Ref:     unitRef(item.Chat),
			Day:     item.Day,
			N:       ce.N,
			Speaker: speakerLabel,
			Who:     who,
			Role:    role,
			Quote:   ce.Quote,
			Era:     entry.EraHistory, // stamp every history evidence row with EraHistory
			Chg:     f.Chg,
			Unc:     f.Unc,
		}
		if hasAuth {
			if parsedAuth.IsDirectUser() {
				if opts.LineWho != nil && who == entry.WhoSelf {
					ev.Authority = parsedAuth
				} else if strings.HasPrefix(who, "person:") {
					ev.Authority = entry.AuthReportedByOther
				}
			} else {
				ev.Authority = parsedAuth
			}
		} else if strings.HasPrefix(who, "person:") {
			ev.Authority = entry.AuthReportedByOther
		}
		if reportedBy != "" {
			ev.ReportedBy = reportedBy
		}
		if ev.Authority == entry.AuthReportedByOther || strings.HasPrefix(who, "person:") || (reportedBy != "" && who != entry.WhoSelf) {
			ev.Reported = true
		}
		evs = append(evs, ev)
	}
	if len(evs) == 0 {
		return nil
	}
	e := &entry.Entry{
		ID:           historyFactEntryID(item, idx, claim),
		Facet:        entry.World,
		Grain:        entry.Action,
		Type:         strings.TrimSpace(f.Kind),
		Text:         claim,
		Subject:      normalizeFactSubject(f.About),
		Why:          strings.TrimSpace(f.Why),
		SingleSource: true,
		Domain:       mapDomain(f.Domain),
		Sensitive:    strings.TrimSpace(f.Sensitive),
		Impact: entry.Impact{
			Moment: strings.TrimSpace(f.Moment),
			Action: strings.TrimSpace(f.Impact),
			Object: strings.TrimSpace(f.ImpactObject),
		},
		Evidence:      evs,
		First:         item.Day,
		Last:          item.Day,
		Count:         0, // Count tracks live (non-history) sightings only.
		Status:        entry.Candidate,
		ValidFrom:     strings.TrimSpace(f.When),
		Origin:        entry.Behavior,
		OriginVersion: historyOriginVersion(opts.PromptVersion),
		Updated:       nowRFC,
	}
	if f.Vt != nil && (strings.TrimSpace(f.Vt.F) != "" || strings.TrimSpace(f.Vt.T) != "") {
		e.Vt = &entry.ValidTime{
			F: strings.TrimSpace(f.Vt.F),
			T: strings.TrimSpace(f.Vt.T),
			P: strings.TrimSpace(f.Vt.P),
			B: strings.TrimSpace(f.Vt.B),
		}
	}
	e.Qual = strings.TrimSpace(f.Qual)
	return e
}

// CommitAction describes what a sink should do with one prepared history entry.
type CommitAction int

const (
	// CommitSkip means the incoming entry is blocked by a tombstone, deleted,
	// rejected/non-live, pinned, or user-edited entry and must not be written.
	CommitSkip CommitAction = iota
	// CommitUnchanged means the existing live entry already covers the incoming
	// dates and evidence idempotently; no store mutation is needed, preserving
	// lazy-evidence sidecar indices untouched.
	CommitUnchanged
	// CommitWrite means the returned entry and merged evidence slice should be
	// staged and persisted.
	CommitWrite
)

// IsProtectedHistoryEntry reports whether an existing entry must never be
// resurrected or overwritten by history-lane extraction or replay.
func IsProtectedHistoryEntry(e *entry.Entry) bool {
	if e == nil {
		return false
	}
	if e.Deleted || !e.Live() || entry.IsTrueUserOwned(e) {
		return true
	}
	if e.Export != nil && strings.TrimSpace(e.Export.User) != "" {
		return true
	}
	return false
}

// MatchesHistoryConflict reports whether cand represents the same extracted
// content or source evidence as incoming across ID changes (day-fingerprint
// changes, array reordering, or line-number shifts from backfilled messages).
func MatchesHistoryConflict(incoming, cand *entry.Entry, incomingEv, candEv []entry.Evidence) bool {
	if incoming == nil || cand == nil {
		return false
	}
	if cand.Facet != incoming.Facet || cand.Person != incoming.Person {
		return false
	}
	if inQ := norm.Q(incoming.Text); inQ != "" {
		if norm.Q(cand.Text) == inQ {
			return true
		}
		if cand.User != nil && norm.Q(cand.User.Text) == inQ {
			return true
		}
	}
	if sharesOriginEvidence(incomingEv, candEv) && cand.Subject == incoming.Subject && cand.Type == incoming.Type {
		return true
	}
	return false
}

// IsProtectedHistoryConflict reports whether cand (which may have a different
// ID after a day-fingerprint change, array reordering, or line shift) is a
// protected entry representing the same extracted content or source evidence as
// incoming.
func IsProtectedHistoryConflict(incoming, cand *entry.Entry, incomingEv, candEv []entry.Evidence) bool {
	if !IsProtectedHistoryEntry(cand) {
		return false
	}
	return MatchesHistoryConflict(incoming, cand, incomingEv, candEv)
}

func sharesOriginEvidence(a, b []entry.Evidence) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	for _, ea := range a {
		if ea.Ref == "" || ea.Day == "" {
			continue
		}
		for _, eb := range b {
			if ea.Ref != eb.Ref || ea.Day != eb.Day {
				continue
			}
			if ea.N > 0 && eb.N > 0 && ea.N == eb.N {
				return true
			}
			if sameEvidenceQuote(ea, eb) {
				return true
			}
		}
	}
	return false
}

func sameEvidenceQuote(a, b entry.Evidence) bool {
	qa, qb := strings.TrimSpace(a.Quote), strings.TrimSpace(b.Quote)
	if qa != "" && qb != "" {
		if na, nb := norm.Q(qa), norm.Q(qb); na != "" && na == nb {
			return true
		}
		return qa == qb
	}
	ra, rb := strings.TrimSpace(a.QuoteRef), strings.TrimSpace(b.QuoteRef)
	if ra == "" && qa != "" {
		ra = entry.QuoteRefFor(qa)
	}
	if rb == "" && qb != "" {
		rb = entry.QuoteRefFor(qb)
	}
	return ra != "" && ra == rb
}

func evidenceQuoteKey(ev entry.Evidence) string {
	if q := strings.TrimSpace(ev.Quote); q != "" {
		return entry.QuoteRefFor(q)
	}
	return strings.TrimSpace(ev.QuoteRef)
}

func evidenceRowKey(ev entry.Evidence) string {
	return ev.Source + "\x00" + ev.Ref + "\x00" + ev.Day + "\x00" + strconv.Itoa(ev.N) + "\x00" + evidenceQuoteKey(ev) + "\x00" + ev.Era
}

// PrepareEntryForCommit applies history-lane persistence invariants before an
// entry is written into store state:
//   - never resurrects a tombstoned, deleted, rejected/non-live, user-edited,
//     or user-pinned entry;
//   - when existing is a live entry, merges onto a clone of existing (preserving
//     all existing live evidence, Count, Status, Categories, Members, Scopes,
//     Claims, Verdicts, and metadata) or returns CommitUnchanged when existing
//     already covers incoming idempotently;
//   - preserves a newer Last date and an earlier First date.
//
// Evidence slices are passed and returned explicitly so callers reading hot
// entries through store.State.EntryEvidence remain lazy-evidence-safe.
func PrepareEntryForCommit(incoming, existing *entry.Entry, incomingEv, existingEv []entry.Evidence, tombstones []entry.Tombstone) (*entry.Entry, []entry.Evidence, CommitAction) {
	if incoming == nil {
		return nil, nil, CommitSkip
	}
	if key := norm.Q(incoming.Person + incoming.Text); key != "" {
		if slices.ContainsFunc(tombstones, func(t entry.Tombstone) bool {
			return t.Facet == incoming.Facet && t.Key == key
		}) {
			return nil, nil, CommitSkip
		}
	}
	if existing == nil {
		out := incoming.Clone()
		if out.Status == "" {
			out.Status = entry.Candidate
		}
		return out, append([]entry.Evidence(nil), incomingEv...), CommitWrite
	}
	if IsProtectedHistoryEntry(existing) {
		return nil, nil, CommitSkip
	}

	seen := make(map[string]bool, len(existingEv))
	for _, ev := range existingEv {
		seen[evidenceRowKey(ev)] = true
	}
	var addedEv []entry.Evidence
	for _, ev := range incomingEv {
		k := evidenceRowKey(ev)
		if !seen[k] {
			seen[k] = true
			addedEv = append(addedEv, ev)
		}
	}
	newerLast := incoming.Last != "" && incoming.Last > existing.Last
	earlierFirst := incoming.First != "" && (existing.First == "" || incoming.First < existing.First)

	// R3-P1-2: compute actual post-MergeCategories state on a clone first so
	// user-removed categories or work-method facets where MergeCategories is a
	// no-op never trigger spurious CommitWrite / undo journal records.
	out := existing.Clone()
	out.MergeCategories(incoming)
	catsOrSpaceChanged := out.OriginSpace != existing.OriginSpace ||
		!slices.Equal(out.Categories, existing.Categories) ||
		!slices.Equal(out.CatsRemoved, existing.CatsRemoved)
	if len(addedEv) == 0 && !newerLast && !earlierFirst && !catsOrSpaceChanged {
		return existing, nil, CommitUnchanged
	}

	if out.Status == "" {
		out.Status = entry.Candidate
	}
	if newerLast {
		out.Last = incoming.Last
	}
	if earlierFirst {
		out.First = incoming.First
	}
	if incoming.Updated != "" && incoming.Updated > out.Updated {
		out.Updated = incoming.Updated
	}
	mergedEv := make([]entry.Evidence, 0, len(existingEv)+len(addedEv))
	mergedEv = append(mergedEv, existingEv...)
	mergedEv = append(mergedEv, addedEv...)
	return out, mergedEv, CommitWrite
}

// extractContractJSON extracts the outermost balanced JSON object from a model
// answer that may be wrapped in a ```json fence or surrounded by prose. It
// scans from the first '{' and respects JSON strings, escapes and nested
// braces (unlike a naive first-'{'/last-'}' slice, a '}' inside a string does
// not close the object). When no balanced object is found it returns the
// trimmed raw text so the caller's Unmarshal reports the failure.
func extractContractJSON(raw string) string {
	s := strings.TrimSpace(raw)
	// Strip a leading markdown code fence if present (```json ... ``` or ```).
	if strings.HasPrefix(s, "```") {
		if nl := strings.IndexByte(s, '\n'); nl >= 0 {
			s = strings.TrimSpace(s[nl+1:])
		}
		if strings.HasSuffix(s, "```") {
			s = strings.TrimSpace(s[:len(s)-3])
		}
	}
	start := strings.IndexByte(s, '{')
	if start < 0 {
		return strings.TrimSpace(raw)
	}
	depth := 0
	inString := false
	escaped := false
	for i := start; i < len(s); i++ {
		c := s[i]
		if inString {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return s[start : i+1]
			}
		}
	}
	// No balanced object: fall back to the first-brace-to-last-brace slice.
	end := strings.LastIndexByte(s, '}')
	if end > start {
		return s[start : end+1]
	}
	return strings.TrimSpace(raw)
}

type parsedContractAnswer struct {
	Observations      []contractObsWire
	TotalObservations int
	Facts             []contractFactWire
	TotalFacts        int
}

// parseContractAnswer decodes both observations[] and facts[] arrays leniently
// so one malformed item in either array never sinks the batch.
func parseContractAnswer(raw string) (parsedContractAnswer, error) {
	var head struct {
		Observations []json.RawMessage `json:"observations"`
		Facts        []json.RawMessage `json:"facts"`
	}
	if err := json.Unmarshal([]byte(extractContractJSON(raw)), &head); err != nil {
		return parsedContractAnswer{}, err
	}
	out := parsedContractAnswer{
		Observations:      make([]contractObsWire, 0, len(head.Observations)),
		TotalObservations: len(head.Observations),
		Facts:             make([]contractFactWire, 0, len(head.Facts)),
		TotalFacts:        len(head.Facts),
	}
	for _, msg := range head.Observations {
		var o contractObsWire
		if err := json.Unmarshal(msg, &o); err != nil {
			// Skip one malformed observation; the raw answer stays archived.
			continue
		}
		out.Observations = append(out.Observations, o)
	}
	for _, msg := range head.Facts {
		var f contractFactWire
		if err := json.Unmarshal(msg, &f); err != nil {
			// Skip one malformed fact; the raw answer stays archived.
			continue
		}
		out.Facts = append(out.Facts, f)
	}
	return out, nil
}

// parseContractObservations decodes the observations array leniently.
func parseContractObservations(raw string) ([]contractObsWire, int, error) {
	parsed, err := parseContractAnswer(raw)
	if err != nil {
		return nil, 0, err
	}
	return parsed.Observations, parsed.TotalObservations, nil
}

// historyOriginVersion labels a projected history entry with the prompt that actually
// produced the answer. Legacy replays without prompt metadata pass an empty string: the
// unknown prompt segment is omitted rather than stamping the current version. The ruleset
// has no per-answer archive field, so the binary's current ruleset remains the best
// available label for that suffix.
func historyOriginVersion(promptVersion string) string {
	promptVersion = strings.TrimSpace(promptVersion)
	if promptVersion == "" {
		return schema.Ruleset + "+history-h3"
	}
	return promptVersion + "@" + schema.Ruleset + "+history-h3"
}

// ProjectUnit parses one raw contract answer and builds the history entries using the
// current daily prompt version. Callers replaying an archived answer should use
// ProjectUnitWithPrompt with the answer's stored version instead.
func ProjectUnit(item QueueItem, rawAnswer, nowRFC string) (*UnitProjection, error) {
	return ProjectUnitWithPrompt(item, rawAnswer, nowRFC, schema.DailyPrompt)
}

// ProjectUnitWithPrompt is ProjectUnit with the answer's original prompt version. An
// empty promptVersion means the version is unknown and is omitted from OriginVersion.
// Non-real ctx observations (hypothetical/quote/test/joke/fiction) are counted and
// excluded from entries exactly as the daily pipeline filters them; the raw answer
// remains in the archive for audit.
func ProjectUnitWithPrompt(item QueueItem, rawAnswer, nowRFC, promptVersion string) (*UnitProjection, error) {
	return ProjectUnitWithOptions(item, rawAnswer, nowRFC, ProjectOptions{PromptVersion: promptVersion})
}

// ProjectUnitWithOptions projects one raw contract answer with explicit prompt
// version and optional verified input line attribution.
func ProjectUnitWithOptions(item QueueItem, rawAnswer, nowRFC string, opts ProjectOptions) (*UnitProjection, error) {
	parsed, err := parseContractAnswer(rawAnswer)
	if err != nil {
		return nil, err
	}
	p := &UnitProjection{
		Item:         item,
		AsOf:         asOfDay(nowRFC),
		RawAnswer:    rawAnswer,
		AnswerBytes:  len(rawAnswer),
		Observations: parsed.TotalObservations,
		Facts:        parsed.TotalFacts,
		Entries:      []*entry.Entry{},
	}
	for i, o := range parsed.Observations {
		if settle.IsNonRealContext(o.Ctx) {
			p.NonRealFiltered++
			continue
		}
		if strings.TrimSpace(o.Text) == "" && len(o.Evidence) == 0 {
			continue
		}
		p.Entries = append(p.Entries, projectObservationWithOptions(item, i, o, nowRFC, opts))
	}
	for i, f := range parsed.Facts {
		if settle.IsNonRealContext(f.Ctx) {
			p.NonRealFiltered++
			continue
		}
		if strings.TrimSpace(f.Claim) == "" {
			continue
		}
		if fe := projectFact(item, i, f, nowRFC, opts); fe != nil {
			p.Entries = append(p.Entries, fe)
		}
	}
	return p, nil
}

// resolveHistorySlot delegates deterministic slot inference to the shared
// settle.ResolveEntrySlot resolver so history-lane projection uses the exact
// same explicit slot: flag, Subject+Predicate, weak-alias narrowing, and
// Subject/Person ownership guards as curate.ResolveEntrySlot.
func resolveHistorySlot(e *entry.Entry) (string, settle.SlotSpec, bool) {
	res, ok := settle.ResolveEntrySlot(e)
	if !ok {
		return "", settle.SlotSpec{}, false
	}
	return res.Slot, res.Spec, true
}

// asOfDay extracts the YYYY-MM-DD settlement day from an RFC3339 timestamp or
// accepts a bare YYYY-MM-DD string.
func asOfDay(nowRFC string) string {
	s := strings.TrimSpace(nowRFC)
	if len(s) >= 10 && s[4] == '-' && s[7] == '-' {
		return s[:10]
	}
	return s
}

// HistoryEntryToRecord projects one persisted/produced entry into a settle
// Record, copying the evidence and valid-time block so settlement never aliases
// the entry. It is the history-package counterpart of curate.EntryToSettleRecord.
//
// Intentional legacy valid-time reading: history-lane entries carry no
// post-hoc applicability corrections; claims wiring for history projection is
// tracked separately (listed in exit-audit not_seen).
func HistoryEntryToRecord(e *entry.Entry, slot string, spec settle.SlotSpec) settle.Record {
	val := settle.NormalizeValue(e.Target, nil)
	if strings.TrimSpace(val) == "" {
		val = settle.NormalizeValue(e.Text, nil)
	}
	return historyEntryToRecordWithValue(e, slot, val)
}

func historyEntryToRecord(e *entry.Entry, res settle.SlotResolution) settle.Record {
	val := strings.TrimSpace(res.Value)
	if val == "" {
		val = settle.NormalizeValue(e.Target, nil)
	}
	if strings.TrimSpace(val) == "" {
		val = settle.NormalizeValue(e.Text, nil)
	}
	return historyEntryToRecordWithValue(e, res.Slot, val)
}

func historyEntryToRecordWithValue(e *entry.Entry, slot, value string) settle.Record {
	rec := settle.Record{
		ID:    e.ID,
		Slot:  slot,
		Value: value,
		Kind:  e.Kind,
		Qual:  e.Qual,
		Evs:   append([]entry.Evidence(nil), e.Evidence...),
	}
	if e.Vt != nil {
		vt := *e.Vt
		rec.Vt = &vt
	}
	return rec
}

// populationSlotIndex caches resolved settle records per slot for a fixed
// existing population so multi-unit replays do not re-scan the entire store
// per unit.
type populationSlotIndex struct {
	bySlot map[string][]settle.Record
}

func indexPopulationBySlot(population []*entry.Entry) *populationSlotIndex {
	idx := &populationSlotIndex{bySlot: make(map[string][]settle.Record)}
	idx.appendEntries(population)
	return idx
}

func (idx *populationSlotIndex) appendEntries(entries []*entry.Entry) {
	if idx == nil || len(entries) == 0 {
		return
	}
	if idx.bySlot == nil {
		idx.bySlot = make(map[string][]settle.Record)
	}
	for _, e := range entries {
		res, ok := settle.ResolveEntrySlot(e)
		if !ok {
			continue
		}
		rec := historyEntryToRecord(e, res)
		recs := idx.bySlot[res.Slot]
		replaced := false
		if rec.ID != "" {
			for i := range recs {
				if recs[i].ID == rec.ID {
					recs[i] = rec
					replaced = true
					break
				}
			}
		}
		if !replaced {
			recs = append(recs, rec)
		}
		idx.bySlot[res.Slot] = recs
	}
}

// SettleUnitProjection runs the shared pure settler strictly for the slots
// touched by p.Entries, combining each touched slot's new records with any
// matching incumbents from population. Slots not referenced by p.Entries are
// skipped so per-unit settlement stays bounded regardless of population size.
// corrections is the shared corrections.jsonl log scoped by the settler itself.
// asOf is the deterministic settlement day (YYYY-MM-DD).
func SettleUnitProjection(p *UnitProjection, population []*entry.Entry, corrections []settle.CorrectionEvent, asOf string, aliases map[string]string) {
	if p == nil {
		return
	}
	type slotBucket struct {
		slot     string
		spec     settle.SlotSpec
		recs     []settle.Record
		unitRecs []settle.Record
	}
	buckets := map[string]*slotBucket{}
	var order []string
	for _, e := range p.Entries {
		res, ok := settle.ResolveEntrySlot(e)
		if !ok {
			continue
		}
		b, exists := buckets[res.Slot]
		if !exists {
			b = &slotBucket{slot: res.Slot, spec: res.Spec}
			buckets[res.Slot] = b
			order = append(order, res.Slot)
		}
		b.unitRecs = append(b.unitRecs, historyEntryToRecord(e, res))
	}
	if len(order) == 0 {
		p.SlotResults = []SlotSettlement{}
		return
	}
	for _, e := range population {
		res, ok := settle.ResolveEntrySlot(e)
		if !ok {
			continue
		}
		b, exists := buckets[res.Slot]
		if !exists {
			continue
		}
		b.recs = append(b.recs, historyEntryToRecord(e, res))
	}
	sort.Strings(order)
	p.SlotResults = make([]SlotSettlement, 0, len(order))
	for _, slot := range order {
		b := buckets[slot]
		recs := append(b.recs, b.unitRecs...)
		d := settle.Settle(settle.Input{
			Slot:          slot,
			Spec:          b.spec,
			Records:       recs,
			Corrections:   corrections,
			AsOf:          asOf,
			EntityAliases: aliases,
		})
		p.SlotResults = append(p.SlotResults, SlotSettlement{
			Slot:     slot,
			Core:     b.spec.IsCore(),
			Spec:     b.spec,
			Records:  recs,
			Decision: d,
		})
	}
}

func settleUnitProjectionWithIndex(p *UnitProjection, popIdx *populationSlotIndex, corrections []settle.CorrectionEvent, asOf string, aliases map[string]string) {
	if p == nil {
		return
	}
	type slotBucket struct {
		slot     string
		spec     settle.SlotSpec
		unitRecs []settle.Record
	}
	buckets := map[string]*slotBucket{}
	var order []string
	for _, e := range p.Entries {
		res, ok := settle.ResolveEntrySlot(e)
		if !ok {
			continue
		}
		b, exists := buckets[res.Slot]
		if !exists {
			b = &slotBucket{slot: res.Slot, spec: res.Spec}
			buckets[res.Slot] = b
			order = append(order, res.Slot)
		}
		b.unitRecs = append(b.unitRecs, historyEntryToRecord(e, res))
	}
	if len(order) == 0 {
		p.SlotResults = []SlotSettlement{}
		return
	}
	sort.Strings(order)
	p.SlotResults = make([]SlotSettlement, 0, len(order))
	for _, slot := range order {
		b := buckets[slot]
		var popRecs []settle.Record
		if popIdx != nil {
			popRecs = popIdx.bySlot[slot]
		}
		recs := make([]settle.Record, 0, len(popRecs)+len(b.unitRecs))
		recs = append(recs, popRecs...)
		recs = append(recs, b.unitRecs...)
		d := settle.Settle(settle.Input{
			Slot:          slot,
			Spec:          b.spec,
			Records:       recs,
			Corrections:   corrections,
			AsOf:          asOf,
			EntityAliases: aliases,
		})
		p.SlotResults = append(p.SlotResults, SlotSettlement{
			Slot:     slot,
			Core:     b.spec.IsCore(),
			Spec:     b.spec,
			Records:  recs,
			Decision: d,
		})
	}
}
