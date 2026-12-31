package kbtools

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/meetingtools"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/memorycontrols"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbrel"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/lazyre"
)

const narrowLocalKBEnv = "PERSONA_MEMORY_NARROW_LOCAL_KB"

// NarrowLocalKBEnabled opts in to local fallback without a primary reader.
func NarrowLocalKBEnabled() bool {
	return memorycontrols.RecallSwitchOn(os.Getenv(narrowLocalKBEnv))
}

const (
	semanticUnavailable        = "unavailable"
	semanticConfirmedEmpty     = "confirmed_empty"
	semanticCandidatesFiltered = "candidates_filtered"
	semanticHasResults         = "results"
)

// A timed-out branch publishes the zero value. Derive the state so a
// completed empty read cannot be confused with an unavailable provider.
type semanticFacts struct {
	completed bool
	// filtered marks a provider answer that carried candidates but every one
	// was removed by Core sensitivity, source or visibility checks.
	filtered bool
	entries  []memoryapp.Entry
}

func (r semanticFacts) state() string {
	if !r.completed {
		return semanticUnavailable
	}
	if r.filtered {
		return semanticCandidatesFiltered
	}
	if len(r.entries) == 0 {
		return semanticConfirmedEmpty
	}
	return semanticHasResults
}

const mainFactTimeout = memoryapp.MainReadTimeout

// Reserve time for final checks or a fast fallback after an engine timeout.
const mainFactFinish = 150 * time.Millisecond

// memoryQueryAllowed accepts any readable, non-empty text.
func memoryQueryAllowed(query string) bool {
	return strings.TrimSpace(query) != "" && utf8.ValidString(query) && !strings.ContainsRune(query, 0)
}

// MainFacts serves authenticated owner turns in main and direction conversations.
// Keep this read separate from shared scene reads and the standing cache.
func (c *Component) MainFacts(ctx context.Context, query string) []memoryapp.Entry {
	ctx, finish := BeginAutoInject(ctx)
	entries := c.mainFacts(ctx, query, localMainFacts)
	if len(entries) > 0 {
		// A caller that drops these later records its own reason.
		injectTraceFrom(ctx).clearReason()
	}
	finish(c.logf, len(entries))
	return entries
}

func (c *Component) mainFacts(ctx context.Context, query string, search func(context.Context, *kb.Engine, string) []memoryapp.Entry) []memoryapp.Entry {
	ctx = withInjectTrace(ctx)
	reader, ok := c.memorySource.(memorySearchReader)
	query = strings.TrimSpace(query)
	personal, _ := ctx.Value(memoryPersonalKey{}).(bool)
	if !ok || !reader.PrimaryMemoryConfigured() {
		if !NarrowLocalKBEnabled() || !personal {
			noteInjectReason(ctx, injectCallerDenied)
			return nil
		}
		reader = nil
	}
	if ctx.Err() != nil {
		noteInjectReason(ctx, injectTimeout)
		return nil
	}
	if c.host.OutwardReader(ctx) {
		noteInjectReason(ctx, injectCallerDenied)
		return nil
	}
	caller := kbrel.CallerFromContext(ctx)
	if ctx.Value(guestMemoryKey{}) != nil || !memoryPersonal(ctx) || requestrole.Outward(ctx) || meetingtools.IsRoomScope(ctx) || caller != nil && (!caller.Known || caller.Guest || caller.Space != "") {
		noteInjectReason(ctx, injectCallerDenied)
		return nil
	}
	asked := len(query)
	if !utf8.ValidString(query) || strings.ContainsRune(query, 0) || strings.Contains(strings.ToLower(query), "<context>") {
		noteInjectReason(ctx, injectQueryFiltered)
		return nil
	}
	query = stripQuotedReply(memoryapp.TurnEntityQuery(query))
	if query == "" {
		noteInjectReason(ctx, injectQueryFiltered)
		return nil
	}
	trace := injectTraceFrom(ctx)
	trace.queries(asked, len(query))
	ctx, cancel := context.WithTimeout(ctx, mainFactTimeout)
	defer cancel()
	e, err := c.host.Knowledge(ctx)
	if err != nil || e == nil || e.Store == nil || ctx.Err() != nil {
		noteInjectReason(ctx, injectKnowledgeDown)
		return nil
	}
	project, _ := ctx.Value(memoryProjectKey{}).(string)
	if project != "" && (!workerProject(e, project) || e.ArchiveHidden(kb.KindProject, project)) {
		noteInjectReason(ctx, injectProjectHidden)
		return nil
	}
	deadline, _ := ctx.Deadline()
	deadline = deadline.Add(-mainFactFinish)
	semanticCtx, stop := context.WithDeadline(ctx, deadline)
	defer stop()
	// The provider branch keeps its own reason. After a timeout it may still be
	// running and must not write to a finished round.
	provider := &injectTrace{start: time.Now()}
	semanticCtx = context.WithValue(semanticCtx, injectTraceKey{}, provider)
	trace.branchesStarted()
	result := readMainBranch(semanticCtx, func() semanticFacts {
		return semanticMainFacts(semanticCtx, c.sessionPlaces, e, reader, query, personal)
	})
	reason := provider.reasonOr("")
	state := result.state()
	if !result.completed {
		if semanticCtx.Err() != nil {
			reason = injectTimeout
		}
		if reason != "" {
			state = reason
		}
	}
	trace.semanticDone(state, len(result.entries))
	noteInjectReason(ctx, reason)
	if ctx.Err() != nil {
		return nil
	}
	if result.completed || !personal {
		return result.entries
	}
	// Only a failed read can use the archive. A healthy empty answer is final.
	archiveCtx, stopArchive := context.WithTimeout(ctx, 525*time.Millisecond)
	defer stopArchive()
	rows := readMainBranch(archiveCtx, func() []memoryapp.Entry { return search(archiveCtx, e, query) })
	trace.localDone(len(rows))
	return rows[:min(len(rows), memoryapp.FactCount)]
}

// Bound a reader even if it ignores cancellation.
func readMainBranch[T any](ctx context.Context, read func() T) T {
	var zero T
	if ctx.Err() != nil {
		return zero
	}
	results := make(chan T, 1)
	go func() { results <- read() }()
	select {
	case rows := <-results:
		if ctx.Err() == nil {
			return rows
		}
	case <-ctx.Done():
	}
	return zero
}

func semanticMainFacts(ctx context.Context, lookup sessionPlaceLookup, e *kb.Engine, reader memorySearchReader, query string, personal bool) semanticFacts {
	if reader == nil {
		return semanticFacts{}
	}
	params := wire.MemoryEntriesParams{Query: query, Layers: []string{"fact"}}
	project, leader := ctx.Value(memoryProjectKey{}).(string)
	main := personal && !leader && ctx.Value(ownerMainKey{}) != nil
	if leader {
		params.CallerScene = wire.MemoryCallerSceneOwnerLeader
		if project != "" {
			params.Projects = []string{project}
		}
	} else if main {
		params.CallerScene = wire.MemoryCallerSceneOwnerMain
		params.Layers = nil
	}
	bounds := extmgr.DefaultMemoryReadBounds()
	bounds.TotalMost, bounds.AnswerMost, bounds.MaxPages = 256<<10, 128<<10, 0
	bounds.TimeoutScope = extwire.MemoryTimeoutScopeMain
	reads := reader.PrimaryMemorySceneReads(ctx, bounds, params, personal)
	classifyPrimaryReads(ctx, reads)
	if main {
		// Reject malformed conditional entries without changing the provider's shared pages.
		reads = slices.Clone(reads)
		for i, read := range reads {
			reads[i].Pages = slices.Clone(read.Pages)
			for j, page := range read.Pages {
				reads[i].Pages[j].Entries = slices.DeleteFunc(slices.Clone(page.Entries), func(row wire.MemoryEntry) bool {
					_, _, _, valid := memoryapp.Decode(row)
					return !valid
				})
			}
		}
	}
	merged, ok := mergePrimaryRecall(ctx, reads, true)
	if !ok {
		return semanticFacts{}
	}
	if project != "" && (!workerProject(e, project) || e.ArchiveHidden(kb.KindProject, project)) {
		return semanticFacts{completed: true, filtered: true}
	}
	checks := projectChecks{}
	var chats map[kbwire.SourceID]string
	var out []memoryapp.Entry
	places := lookup.conversationPlaces(ctx, merged.Entries())
	for _, entry := range merged.Entries() {
		if ctx.Err() != nil {
			noteInjectReason(ctx, injectTimeout)
			return semanticFacts{}
		}
		if project == "" && !entry.AutoFact(main) || project != "" && !entry.WorkerFact(project) {
			continue
		}
		fact := entry.Assistant("")
		if kb.AutomatedStatus(fact.Text) {
			continue
		}
		if main && entry.StandaloneWorkflow() {
			out = append(out, entry)
			continue
		}
		shared := true
		if entry.AllSources(func(src string) bool {
			original := src // Resolve access by project, but keep revision checks on the original source.
			if p := places[conversationSource{fact.MemoryExtension, src}]; strings.HasPrefix(src, "conversation:") {
				if p.Project == "" || !personal || !main && !leader {
					shared = false
					return personal && main && p.Main
				}
				src = "project:" + p.Project
			}
			kind, id, known := kb.SummarySourceEntity(src)
			if !known {
				kind, id, known = retainedSourceEntity(src)
			}
			if known && (e.ArchiveHidden(kind, id) || kind == kb.KindProject && project != "" && id != project) {
				return false
			}
			if rel, ok := strings.CutPrefix(src, kb.KindProject+"/"); ok {
				slug, _, _ := strings.Cut(rel, "/")
				if project != "" && slug != project || !workerProject(e, slug) || e.ArchiveHidden(kb.KindProject, slug) {
					return false
				}
			}
			if !searchSourceMatches(src, "", "", true) || !visibleRecallEntry(ctx, e, src, fact.Text, &chats) {
				return false
			}
			// visibleRecallEntry checks the live document grant and revision
			// for shared coordinates. Mixed evidence is never wholly shared.
			shared = shared && known && kind == kb.KindDoc && strings.HasPrefix(src, "shared:")
			stamp, valid := checks.verify(e, original, fact.Text)
			entry = entry.AtObservation(stamp)
			return valid
		}) {
			if shared {
				entry = entry.WithVerifiedWorkerShare()
			}
			out = append(out, entry)
		}
	}
	if ctx.Err() != nil {
		noteInjectReason(ctx, injectTimeout)
		return semanticFacts{}
	}
	// A nonempty provider response can lose every candidate to host checks.
	filtered := len(out) == 0 && len(merged.Entries()) > 0
	if len(out) == 0 {
		noteInjectReason(ctx, injectCandidatesFiltered)
	}
	return semanticFacts{completed: true, filtered: filtered, entries: out}
}

var namedSubject = lazyre.New(`\b(?:[A-Z][A-Za-z0-9_-]{2,}|[a-z][a-z0-9]*(?:_[a-z0-9]+)+)\b`)

func localMainFacts(ctx context.Context, e *kb.Engine, query string) []memoryapp.Entry {
	return collectMainFacts(ctx, e, query, e.SearchTieredHits)
}

func collectMainFacts(ctx context.Context, e *kb.Engine, query string, search func(context.Context, string, int, func(string) bool) []kb.Hit) []memoryapp.Entry {
	if ctx.Err() != nil || !memoryapp.HasFactSubject(query) {
		return nil
	}
	bound, _ := ctx.Value(memoryProjectKey{}).(string)
	skip := func(path string) bool {
		parts := strings.Split(path, "/")
		return len(parts) != 3 || bound != "" && (parts[0] != kb.KindProject || parts[1] != bound) || !(parts[0] == kb.KindProject && (parts[2] == "summary.md" || parts[2] == "log.md") || parts[0] == kb.KindChat && parts[2] == "summary.md")
	}
	const candidates = 36
	// Finish authorized work before the outer archive timer closes delivery.
	if deadline, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline.Add(-20*time.Millisecond))
		defer cancel()
	}
	decisions := localDecisions(ctx, e, query)
	rules := mainWorkingFacts(ctx, query)
	out := append(rules, decisions...)
	hits := readMainBranch(ctx, func() []kb.Hit {
		return search(ctx, query, candidates-len(out), skip)
	})
	for _, hit := range hits {
		if ctx.Err() != nil {
			break
		}
		if skip(hit.Path) {
			continue
		}
		kind, rest, _ := strings.Cut(hit.Path, "/")
		id, _, _ := strings.Cut(rest, "/")
		if e.ArchiveHidden(kind, id) {
			continue
		}
		if kind == kb.KindProject {
			if !searchEntityVisible(e, kind, id) {
				continue
			}
		} else if !searchChatSourceNotSensitive(e, id, "") {
			continue
		}
		text := strings.TrimSpace(hit.Line)
		if text == "" || len(text) > memoryapp.HandoffFactMax || kb.AutomatedStatus(text) {
			continue
		}
		key := fmt.Sprintf("archive-%x", sha256.Sum256([]byte(hit.Path+"\x00"+text)))
		entry, ok, _ := memoryapp.FromWire(wire.MemoryEntry{ID: key, Text: text, SourceRef: hit.Path, Layer: "fact", Status: "active"})
		if ok {
			out = append(out, entry.AtSource("archive", true, true))
		}
	}
	return out
}

// A title supplies scope only for a whole-project decision request.
// i18n-ignore: standalone decision intent after an exact project name.
var decisionOverview = lazyre.New(`(?i)^(?:(?:的|目前|最近|最新|当前|最终|现在|主要|关键)*(?:决定|决策|结论|怎么定的?|如何定的?|定了什么)|(?:(?:latest|recent|current|key) )?(?:decisions|conclusions))[?？。!！]*$`)

// Dispatch resolves retirements and superseded rows before selection.
func localDecisions(ctx context.Context, e *kb.Engine, query string) []memoryapp.Entry {
	var projects []*kb.Project
	lower := strings.ToLower(query)
	anchor := namedSubject.FindString(query)
	var rows []memoryapp.Entry
	const scanLimit = 32
	if bound, _ := ctx.Value(memoryProjectKey{}).(string); bound != "" {
		p, ok, err := e.Store.ProjectStrict(bound)
		if err != nil || !ok {
			return nil
		}
		projects = []*kb.Project{p}
	} else {
		var err error
		projects, err = e.Store.ProjectsContext(ctx)
		if err != nil {
			return nil
		}
	}
	if len(projects) > scanLimit {
		// Keep scoped projects inside the fallback scan without reordering their peers.
		var named, rest []*kb.Project
		for _, p := range projects {
			if p.Name != "" && strings.Contains(lower, strings.ToLower(p.Name)) {
				named = append(named, p)
			} else {
				rest = append(rest, p)
			}
		}
		projects = append(named, rest...)[:scanLimit]
	}
	for _, p := range projects {
		if ctx.Err() != nil {
			break
		}
		if p.Mode == "reference-only" || !searchEntityVisible(e, kb.KindProject, p.Slug) || e.ArchiveHidden(kb.KindProject, p.Slug) {
			continue
		}
		suffix, prefix := strings.CutPrefix(lower, strings.ToLower(p.Name))
		overview := prefix && memoryapp.HasFactSubject(p.Name) && decisionOverview.MatchString(strings.TrimSpace(suffix))
		records, _ := e.ProjectMemoryForDispatch(p.Slug, 0, 32, 0)
		for _, r := range records.Decisions {
			if r.Verification != kb.ProjectMemoryAccepted || r.ID == "" || strings.TrimSpace(r.Decision) == "" {
				continue
			}
			text := strings.TrimSpace(r.Question + " " + r.Decision + " " + r.Reason)
			if overview {
				text = p.Name + " — " + text
			}
			if anchor != "" && !strings.Contains(strings.ToLower(text), strings.ToLower(anchor)) {
				continue
			}
			if len(text) > memoryapp.HandoffFactMax || !memoryapp.DecisionRelevant(text, query) {
				continue
			}
			if ctx.Err() != nil {
				break
			}
			if kb.AutomatedStatus(text) {
				continue
			}
			path := kb.KindProject + "/" + p.Slug + "/memory.jsonl"
			key := fmt.Sprintf("decision-%x", sha256.Sum256([]byte(path+"\x00"+r.ID)))
			row, ok, _ := memoryapp.FromWire(wire.MemoryEntry{ID: key, Text: text, UpdatedAt: r.RecordedAt, SourceRef: path, Layer: "fact", Status: "active"})
			if ok {
				rows = append(rows, row.AtSource("archive", true, true))
			}
		}
	}
	return rows[:min(len(rows), memoryapp.FactCandidates)]
}

type ownerMainKey struct{}

// WithOwnerMain binds the authenticated main conversation and its lazy working rule reader.
func WithOwnerMain(ctx context.Context, read func(context.Context) string) context.Context {
	return context.WithValue(ctx, ownerMainKey{}, read)
}

func mainWorkingFacts(ctx context.Context, query string) []memoryapp.Entry {
	read, _ := ctx.Value(ownerMainKey{}).(func(context.Context) string)
	if read == nil || ctx.Err() != nil {
		return nil
	}
	var rules []memoryapp.Entry
	for _, line := range strings.Split(read(ctx), "\n") {
		text := strings.TrimSpace(line)
		if ctx.Err() != nil {
			break
		}
		if text == "" || len(text) > memoryapp.HandoffFactMax || kb.AutomatedStatus(text) {
			continue
		}
		row, ok, _ := memoryapp.FromWire(wire.MemoryEntry{ID: fmt.Sprintf("rule-%x", sha256.Sum256([]byte(text))), Text: text, SourceRef: "owner:working-rules", Layer: "fact", Status: "active"})
		if ok && memoryapp.EntryRelevant(row.Assistant(""), query) {
			rules = append(rules, row.AtSource("archive", true, true))
		}
	}
	return rules[:min(2, len(rules))]
}
