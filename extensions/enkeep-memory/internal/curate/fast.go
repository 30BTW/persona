package curate

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/relay"
	srcs "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/sources"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
)

// The correction & decision fast path (0.2.0-beta.52, expanded in v0.5, lock-free LiveDelta in v0.7):
// a correction or direct user decision made in today's assistant conversations (S1) or direct-human agent
// sessions (S3 SessionDirectHuman, plus direct non-relayed user corrections in active coding-agent S3 sessions)
// is digested within minutes and appended to live-delta.jsonl WITHOUT acquiring c.runMu or blocking on c.St.Lock(),
// so it reaches Band 0 and local recall immediately even while Daily/Weekly runs. The source cursors are not moved
// and the day is not marked read: the night's pass reads the whole day as always, draining LiveDelta in strict
// order (Drain -> Write Primary -> Publish -> Truncate) with zero double-counting.

// fastCue is the legacy correction wording used by the daily observation authority; it is not a fast admission gate.
var fastCue = regexp.MustCompile(`不是说|说过|说了.{0,6}(遍|次)|又(来|犯|是|这样)|别再|不要再|为什么还|怎么还|怎么又|第[二三四五六]遍|以后(都|一律|别|不要)|一律|直接(做|干|往下)|别(问|来问)我|不用问|搞错|错了|你他妈|脱裤子|(?i)\b(stop|don't|do not) (ask(ing)?|do that)\b|i (already )?told you|again\?`)

// fastDecisionCue detects explicit direct user decisions and durable directives in SessionDirectHuman turns
// (e.g., "就按这个定", "切换到", "设为", "记住以后").
var fastDecisionCue = regexp.MustCompile(`就按(这个|这样|此)定|就这么定|定下来|切换到|切到|改成|改为|设为|设定为|记住(以后|下次)|从(今天|现在)起|以后都按|统一用|默认用|(?i)\b(let's go with|switch to|set it to|remember (this|from now on)|from now on)\b`)

// fastExpandedCue holds the bounded calm-correction cue set governed by the
// 7-day rolling precision circuit breaker: automatically disabled whenever trailing 7-day
// obs_kept / fast_cue_hits < 30% (store.FastCueMinPrecision).
var fastExpandedCue = regexp.MustCompile(`不要这样|下次直接|请改成|注意不要|(?i)\b(please )?(always|never) [a-z]+( [a-z]+){0,5} instead\b|\bplease don't\b|\bnext time,? (always|never|directly)\b`)

// fastFactCue detects fact-class corrections and direct core-slot updates.
// It is used by settle_v2 correction derivation; RunFast itself admits every
// new verified-owner statement and does not use it as a keyword gate.
var fastFactCue = regexp.MustCompile(`(?i)` +
	// explicit contrast correction: "不是 A，现在是 B" / "并非 A，而是 B"
	`(不是|并非|再也不是|已经不是)[^。！？!?\n]{0,24}(而是|现在|目前|如今|其实是|是)` +
	// core slot noun + change verb
	`|(职级|级别|职称|岗位|职位|职务|角色|雇主|就职公司|所在公司|任职公司|团队|部门|所在城市|居住城市|现居|城市|老家|家乡|籍贯|出生年份?|出生年月|最高学历|学历|学位|母语|主要语言|婚姻状态|婚姻状况|伴侣状态|子女|孩子|主要项目|核心项目|主项目|联系渠道|联系方式|常用联系方式|姓名|别名|昵称)` +
	`[^。！？!?\n]{0,12}(改成|改为|换成|换了|变更为|调整为|现在是|目前是|如今是|已经是|升到|升为|调到|调去|搬到|搬去|入职|离职|加入)` +
	// direct current self statement that can conflict with a core slot current
	`|(我|本人)[^。！？!?\n]{0,16}(现在|目前|如今|最近)[^。！？!?\n]{0,12}(在|住在|工作于|任职于|担任|入职|加入|搬到|调到|是)` +
	// English equivalents
	`|(level|title|role|employer|company|team|department|city|hometown|birth year|education|degree|native language|primary language|marital status|partner status|dependents|children|primary project|contact channel|phone|email|name|alias|nickname)[^.\n]{0,16}(is now|now (at|in|a)|changed to|switched to|moved to|joined|left|not )`)

// MatchesFastFactCue reports whether a self line carries a fact-class correction
// or a direct current core-slot statement.
func MatchesFastFactCue(body string) bool {
	return fastFactCue.MatchString(body)
}

func matchesFastCue(body string, includeDecisions bool) bool {
	matched, _ := MatchesFastCue(body, includeDecisions, true)
	return matched
}

// MatchesFastCue reports whether body triggers the legacy correction wording.
// It is retained only for the daily observation authority tests and callers;
// RunFast no longer uses wording as an admission gate.
func MatchesFastCue(body string, includeDecisions, expandedEnabled bool) (matched bool, expandedOnly bool) {
	if fastCue.MatchString(body) {
		return true, false
	}
	if includeDecisions && fastDecisionCue.MatchString(body) {
		return true, false
	}
	if expandedEnabled && fastExpandedCue.MatchString(body) {
		return true, true
	}
	return false, false
}

// ArmFastNextRun makes the next fast run advance every current unit's cursor
// without calling the model. It is used only for the 0 -> enabled transition.
func (c *Curator) ArmFastNextRun() {
	if c != nil {
		c.fastArmRequired.Store(true)
	}
}

// FastPendingUnits reports how many owner-speaking units remain for later runs.
func (c *Curator) FastPendingUnits() int {
	if c == nil {
		return 0
	}
	return int(c.fastPending.Load())
}

// FastArmPending reports whether the next run still has to establish the enable watermark.
func (c *Curator) FastArmPending() bool {
	return c != nil && c.fastArmRequired.Load()
}

// fastModelJudgedRequirement distinguishes an actionable requirement from a
// profile/world/person observation. Interaction and tool observations already
// describe assistant behavior; workflow/judgement observations additionally
// need an explicit assistant-action impact unless the model typed/durably
// marked them as a rule/correction.
func fastModelJudgedRequirement(e *entry.Entry) bool {
	if e == nil {
		return false
	}
	switch entry.Facet(e.Facet) {
	case entry.Interaction, entry.Tools:
		return true
	case entry.Workflow, entry.Judgement:
	default:
		return false
	}
	typ := strings.ToLower(strings.TrimSpace(e.Type))
	if typ == "rule" || typ == "correction" || entry.IsDurableEntry(e) {
		return true
	}
	return strings.TrimSpace(e.Impact.Moment) != "" && strings.TrimSpace(e.Impact.Action) != ""
}

// fastEntryIsVerifiedRequirement reports whether the model extracted a requirement
// from a verified owner line in this unit/day. It deliberately does not require
// correction wording or the Band 0 secondary signal.
func fastEntryIsVerifiedRequirement(st *store.State, ref, day string, e *entry.Entry) bool {
	if st == nil || !fastModelJudgedRequirement(e) {
		return false
	}
	for _, ev := range st.EntryEvidence(e) {
		if ev.Day != day {
			continue
		}
		if ev.Ref != "" && ref != "" && ev.Ref != ref {
			continue
		}
		q := st.QuoteOf(ev)
		if q == "" {
			continue
		}
		if entry.IsVerifiedOwnerEvidenceResolved(ev, st.QuoteHint(ev.Ref), q, true) {
			return true
		}
	}
	return false
}

const (
	// FastEvery is how often the fast path looks, when nothing else runs.
	FastEvery = 10 * time.Minute
)

// snapshotForFast returns an immutable base State overlaid with LiveDelta without acquiring c.runMu
// or blocking on c.St.Lock() when a published Live snapshot exists.
func (c *Curator) snapshotForFast() *store.State {
	var base *store.State
	if snap := c.Live.Snapshot(); snap != nil && snap.State != nil {
		base = snap.State
	} else if c.St != nil {
		c.St.Lock()
		base = cloneFastBaseStateLocked(c.St, c.now())
		c.St.Unlock()
	}
	if base == nil {
		base = &store.State{Version: store.Version}
	}
	eff, _, _ := c.EffectiveState(base)
	return eff
}

func cloneFastBaseStateLocked(st *store.Store, now time.Time) *store.State {
	if st == nil || st.S == nil {
		return &store.State{Version: store.Version}
	}
	proj := st.ReadProjectionNoPublish(now)
	// When Live is nil (publishedGen==0), Contacts is not CoW-protected against later in-place mutations;
	// shallow-clone the contact entries so staging readers stay 100% race-free.
	if len(st.S.Contacts) > 0 {
		cts := make(map[string]*entry.Contact, len(st.S.Contacts))
		for k, ct := range st.S.Contacts {
			if ct != nil {
				cp := *ct
				cp.Aliases = slices.Clone(ct.Aliases)
				cp.Ties = maps.Clone(ct.Ties)
				cts[k] = &cp
			}
		}
		proj.Contacts = cts
	}
	return proj
}

// buildFastStagingStore creates a fresh ephemeral in-memory *store.Store for isolated Fast-Path digestion.
// Dir is empty and NoEvents is true so Fast-Path never writes state.json, events.jsonl, done, or ledger-state.json
// directly while Daily/Weekly owns primary storage.
func buildFastStagingStore(base *store.State, now time.Time) *store.Store {
	st := &store.State{
		Version:      store.Version,
		Installed:    now.UTC().Format(time.RFC3339),
		Done:         map[string]*store.Done{},
		Items:        map[string]*store.Item{},
		Digests:      map[string]*store.Digest{},
		Triage:       map[string]*store.TriageTag{},
		Funnel:       map[string]store.Funnel{},
		Samples:      map[string][]string{},
		Graph:        &store.Graph{Nodes: map[string]*store.Node{}, Assertions: map[string]*store.Assertion{}},
		Entries:      map[string]*entry.Entry{},
		Types:        map[entry.Facet][]entry.TypeDef{},
		Contacts:     map[string]*entry.Contact{},
		Sources:      map[string]*entry.SourceStatus{},
		Switches:     map[string]entry.SwitchSetting{},
		Cursors:      map[string]string{},
		SeenSessions: map[string]*store.SeenSession{},
		Exits:        &entry.Exits{Files: map[string]*entry.ExitFile{}},
	}
	if base != nil {
		st.Installed = base.Installed
		st.Switches = maps.Clone(base.Switches)
		if st.Switches == nil {
			st.Switches = map[string]entry.SwitchSetting{}
		}
		st.Tombstones = slices.Clone(base.Tombstones)
		if base.Onboarding != nil {
			ob := *base.Onboarding
			ob.Musts = slices.Clone(ob.Musts)
			ob.Focus = slices.Clone(ob.Focus)
			st.Onboarding = &ob
		}
		for f, defs := range base.Types {
			st.Types[f] = slices.Clone(defs)
		}
		for k, ct := range base.Contacts {
			if ct != nil {
				cp := *ct
				st.Contacts[k] = &cp
			}
		}
		for k, ss := range base.SeenSessions {
			if ss != nil {
				cp := *ss
				st.SeenSessions[k] = &cp
			}
		}
		st.ShareQuoteHintsFrom(base)
		for k, src := range base.Sources {
			if src != nil {
				cp := *src
				st.Sources[k] = &cp
			}
		}
		st.Cursors = maps.Clone(base.Cursors)
		if st.Cursors == nil {
			st.Cursors = map[string]string{}
		}
	}
	return &store.Store{
		Dir:      "",
		S:        st,
		Now:      func() time.Time { return now },
		NoEvents: true,
	}
}

// fastLineVisible is the single admission predicate for raw lines read by the
// fast path. Privacy keywords and blocked senders are excluded before cue
// matching and before Shown is built, using the same matchers as regular triage.
// The fast path applies them per line and is intentionally stricter: regular
// triage can still include blocked-sender lines after the owner has spoken,
// while the fast path never sends a blocked sender's line to the model.
func fastLineVisible(body, speaker string, cfg Config) bool {
	if triage.PrivateLine(body, cfg.PrivateKeywords) {
		return false
	}
	return !triage.BlockedSender(speaker, cfg.BlockSenders)
}

type fastUnitScan struct {
	top      int
	hasOwner bool
}

// scanFastUnitCues advances the unit cursor and reports whether any new visible
// line is attributed to the owner. Wording is deliberately not a gate: the model
// decides whether the statement is a requirement, and the entry-level source
// check decides whether it may enter pending disposition.
func scanFastUnitCues(u *Unit, last int, chatBlocked bool, cfg Config) fastUnitScan {
	scan := fastUnitScan{top: last}
	for _, l := range u.Lines {
		if l.N <= last {
			continue
		}
		scan.top = max(scan.top, l.N)
		// Blocked conversations, private lines and blocked senders may advance
		// the cursor, but they must neither trigger digestion nor become visible
		// to the extraction model.
		if chatBlocked || !fastLineVisible(l.Body, l.Speaker, cfg) {
			continue
		}
		if u.Who[l.N] != entry.WhoSelf || strings.HasPrefix(l.Body, relay.RelayedMark) {
			continue
		}
		scan.hasOwner = true
	}
	return scan
}

// RunFast looks at new owner statements in today's conversations and finishes
// unseen previous-day units, past where it last stopped. Wording is not an
// admission gate; the model decides whether a statement is a requirement.
//
// Concurrency: RunFast NEVER acquires c.runMu and NEVER blocks on c.St.Lock().
// All extracted observations, pending-disposition markers, FastSeen cursors,
// and run counts are durably appended to live-delta.jsonl so they are visible
// even while Daily/Weekly holds runMu. When idle, RunFast drains LiveDelta
// opportunistically into primary state.
const fastActivePrefix = "@fast-active@"

// fastDayActive reports whether the fast lane actually ran on day. The marker
// lets after-midnight runs finish only days this lane was responsible for;
// days handled solely by the daily pass are not reread through the fast lane.
func (c *Curator) fastDayActive(day string) bool {
	key := fastActivePrefix + day
	if c.St != nil {
		if seen, _ := c.St.FastSeenOverlay(); seen[key] > 0 {
			return true
		}
	}
	return c.snapshotForFast().FastSeen[key] > 0
}

func (c *Curator) RunFast(ctx context.Context) (int, error) {
	if c.Model == nil {
		return 0, nil
	}
	c.fastOuterMu.Lock()
	defer c.fastOuterMu.Unlock()

	now := c.now()
	today := now.In(c.loc()).Format("2006-01-02")
	yesterday := now.In(c.loc()).AddDate(0, 0, -1).Format("2006-01-02")
	arming := c.fastArmRequired.Load()
	totalN := 0
	previousPending := 0

	// A unit belongs to one day. Finish yesterday's unseen owner units once per
	// new day before reading today; failed/timed-out work stays pending and is
	// retried on the next tick. Enabling the switch never backfills yesterday.
	if !arming && c.fastSweptDay != yesterday && c.fastDayActive(yesterday) {
		n, err := c.runFastDay(ctx, now, yesterday, today, false)
		totalN += n
		previousPending = c.FastPendingUnits()
		if err != nil {
			return totalN, err
		}
		if previousPending == 0 {
			c.fastSweptDay = yesterday
		}
	} else if arming {
		c.fastSweptDay = yesterday
	}

	n, err := c.runFastDay(ctx, now, today, today, arming)
	totalN += n
	c.fastPending.Store(int64(previousPending + c.FastPendingUnits()))
	return totalN, err
}

// runFastDay digests one day's units while fastMu is held by RunFast.
func (c *Curator) runFastDay(ctx context.Context, now time.Time, day, today string, arming bool) (int, error) {
	if c.Model == nil {
		return 0, nil
	}
	c.fastMu.Lock()
	locked := true
	defer func() {
		if locked {
			c.fastMu.Unlock()
		}
	}()
	nowRFC := now.UTC().Format(time.RFC3339)

	base := c.snapshotForFast()
	baseForgetEpoch := base.ForgetEpoch
	effectiveSeen := maps.Clone(base.FastSeen)
	if effectiveSeen == nil {
		effectiveSeen = map[string]int{}
	}
	fsSeen, fsResets, _ := c.St.FastSeenSnapshot(base.FastSeenSaveSeq())
	for k, v := range fsSeen {
		if v > effectiveSeen[k] || fsResets[k] {
			effectiveSeen[k] = v
		}
	}
	staleFastSeen := false
	for k := range effectiveSeen {
		if !store.FastSeenKeyRetained(k, today) {
			delete(effectiveSeen, k)
			staleFastSeen = true
		}
	}
	// Build an isolated staging store + curator so RunFast NEVER contends on c.St.S or RunDaily's sources.Source.
	stageSt := buildFastStagingStore(base, now)
	stageSrc := c.Src
	var stageCollect Collector
	var fastSrc *srcs.Source
	if src := c.agentSource(); src != nil {
		cloned := src.CloneForFast()
		fastSrc = cloned
		stageSrc = cloned
		stageCollect = cloned
	}
	stageC := c.CloneForIsolatedRun(stageSt, stageSrc)
	stageC.Collect = stageCollect
	stageC.collectBegin(day)

	kinds := []string{"chats"}
	if c.Config().FastAgentsOn() {
		kinds = append(kinds, srcs.KindAgents)
	}
	units, refusedSkipped, err := stageC.unitsWhereForKindsWithStats(ctx, day, kinds, func(kind, id string) bool {
		return (kind == "chats" && strings.HasPrefix(id, "persona-")) || kind == srcs.KindAgents
	})
	if err != nil {
		return 0, err
	}
	c.Live.SetReadRefused("fast", day, refusedSkipped)

	owner := stageC.ownerNames(ctx)
	known := stageC.knownEntities(ctx)
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	b := stageC.builder(day, owner)
	usage := &bufferedUsage{}
	metered := &model.Metered{Model: c.Model, Usage: usage, Day: day}
	run := &store.Run{
		ID:      fmt.Sprintf("fast-%s-%d", day, now.Unix()),
		Kind:    "fast",
		Period:  day,
		Started: nowRFC,
		Counts:  map[string]int{},
	}
	var (
		n            int
		seenUpdates  = map[string]int{}
		seenResets   = map[string]bool{}
		handledUnits = map[string]bool{}
		deltaBatch   []store.LiveDeltaEvent
	)

	// Fact-class correction derivation and corrections.jsonl writing are active
	// only under settle_v2 shadow/on. This is independent of fast-unit admission.
	cfg := c.Config()
	factCueEnabled := cfg.SettleV2Active()
	digestIncomplete := false

	prepareUnit := func(u *Unit) (last int, rewritten bool, scan fastUnitScan, ok bool) {
		code := unitCode(u)
		if code != entry.SrcAssistant && code != entry.SrcAgent {
			return 0, false, scan, false
		}
		sessionCls := UnitSessionClass(u, stageSt.S)
		if sessionCls == entry.SessionScheduled {
			return 0, false, scan, false
		}
		if code == entry.SrcAgent && sessionCls == entry.SessionDispatchedTask {
			return 0, false, scan, false
		}
		setSessionClassTag(u, sessionCls)
		last = effectiveSeen[u.Ref+"@"+day]
		rewritten = fastSrc != nil && fastSrc.UnitRewritten(u.Ref)
		if !rewritten && code == entry.SrcAgent && last > 0 && fastSrc != nil && !fastSrc.UnitTruncated(u.Ref) {
			maxN := 0
			for _, l := range u.Lines {
				maxN = max(maxN, l.N)
			}
			if maxN < last {
				rewritten = true
			}
		}
		scanLast := last
		if rewritten {
			scanLast = 0
		}
		chatBlocked := triage.BlockedChat(cfg.BlockChats, u.Meta.ID, u.Meta.Name)
		return last, rewritten, scanFastUnitCues(u, scanLast, chatBlocked, cfg), true
	}

	candidateTotal := 0
	if !arming {
		for i := range units {
			if _, _, scan, ok := prepareUnit(&units[i]); ok && scan.hasOwner {
				candidateTotal++
			}
		}
	}
	pendingUnits := candidateTotal
	c.fastPending.Store(int64(pendingUnits))
	loopCompleted := true

	for i := range units {
		if ctx.Err() != nil {
			loopCompleted = false
			break
		}
		u := &units[i]
		last, rewritten, scan, ok := prepareUnit(u)
		if !ok {
			continue
		}
		key := u.Ref + "@" + day
		handledUnits[u.Ref] = true
		top := scan.top
		if arming || !scan.hasOwner {
			if ctx.Err() == nil && (rewritten || top != last) {
				effectiveSeen[key] = top
				seenUpdates[key] = top
				if rewritten {
					seenResets[key] = true
				}
			}
			continue
		}
		d := triage.Decision{
			Chat: u.Ref, Name: u.Meta.Name, Kind: u.Meta.Kind, Rule: "fast",
			Action: triage.Include, Tier: triage.TierOwn, Shown: map[int]bool{},
		}
		for _, l := range u.Lines {
			if !fastLineVisible(l.Body, l.Speaker, cfg) {
				continue
			}
			d.Shown[l.N] = true
		}
		if len(d.Shown) == 0 {
			// Defensive fail-closed check: never digest an empty or fully private unit.
			continue
		}
		prevUpdated := make(map[string]string, len(stageSt.S.Entries))
		for id, e := range stageSt.S.Entries {
			prevUpdated[id] = e.Updated
		}
		stageC.fastObsSink = map[string][]entry.ClaimObs{}
		for _, p := range dailyParts(u, d) {
			if ctx.Err() != nil {
				break
			}
			if err := stageC.batch("daily", u, p.d, p.part, 0, run, func(d triage.Decision, part string) error {
				return stageC.digest(ctx, metered, b, u, d, part, owner, known, run)
			}); err != nil {
				c.logf("fast path: %s: %v", u.Meta.Name, err)
				digestIncomplete = true
				break
			}
		}
		if digestIncomplete || ctx.Err() != nil {
			// The digest did not finish: do not advance this unit's cursor or count it as completed.
			loopCompleted = false
			break
		}
		if rewritten || top != last {
			effectiveSeen[key] = top
			seenUpdates[key] = top
			if rewritten {
				seenResets[key] = true
			}
		}
		// Pending disposition and Band 0 admission are separate decisions. A verified owner
		// statement judged to be a requirement gets fast_hot so the supervisor can route it,
		// even when it lacks correction wording or the old Band 0 secondary signal. Band 0
		// itself still applies entry.PassesBand0SecondaryGate when selecting hot slots.
		touchedIDs := make([]string, 0, len(stageSt.S.Entries))
		for id, e := range stageSt.S.Entries {
			if e == nil || prevUpdated[id] == e.Updated || !e.Live() {
				continue
			}
			touchedIDs = append(touchedIDs, id)
		}
		slices.Sort(touchedIDs)
		for _, id := range touchedIDs {
			e := stageSt.S.Entries[id].Clone()
			isPending := fastEntryIsVerifiedRequirement(stageSt.S, u.Ref, day, e)
			if isPending {
				entry.SetFastHot(e, day)
				run.Counts["fast_pending_marked"]++
			}
			deltaBatch = append(deltaBatch, store.LiveDeltaEvent{
				Kind:            store.LiveDeltaFastObserve,
				At:              nowRFC,
				Day:             day,
				RunID:           run.ID,
				Entry:           e,
				FastHot:         isPending,
				BaseForgetEpoch: baseForgetEpoch,
				ClaimObs:        stageC.fastObsSink[id],
			})
		}
		n++
		if pendingUnits > 0 {
			pendingUnits--
		}
	}
	if arming {
		pendingUnits = 0
	}
	c.fastPending.Store(int64(pendingUnits))

	// Fact-class correction derivation and mode gate (see
	// recordFastFactCorrections): only "on" persists to corrections.jsonl;
	// shadow records the derived count as telemetry and never writes the
	// authoritative log. The explicit mark-wrong/page verdict tombstones in
	// marks.go are independent and persist in every mode.
	if factCueEnabled {
		staged := stageSt.S
		if digestIncomplete {
			// The failed unit may have staged some valid parts. Corrections follow only the completed units' deltas.
			staged = &store.State{Entries: map[string]*entry.Entry{}}
			for _, ev := range deltaBatch {
				staged.Entries[ev.Entry.ID] = ev.Entry
			}
		}
		c.recordFastFactCorrections(base, staged, run, nowRFC)
	}

	if refusedSkipped > 0 {
		run.Counts["read_refused_skipped"] = refusedSkipped
	}
	if n > 0 {
		run.Counts["fast_units"] = n
		if pendingUnits > 0 {
			run.Counts["fast_pending_units"] = pendingUnits
		}
		run.Counts["model_calls"] = metered.CallsCount()
		run.Finished = c.now().UTC().Format(time.RFC3339)
		if refusedSkipped > 0 {
			c.logf("fast path %s: read %d new conversation unit(s), %d call(s), %d pending, skipped %d refused", day, n, metered.CallsCount(), pendingUnits, refusedSkipped)
		} else {
			c.logf("fast path %s: read %d new conversation unit(s), %d call(s), %d pending", day, n, metered.CallsCount(), pendingUnits)
		}
	} else if refusedSkipped > 0 {
		c.logf("fast path %s: 0 new conversation units, skipped %d refused conversation(s)", day, refusedSkipped)
	}
	if digestIncomplete || pendingUnits > 0 {
		c.logf("fast path %s: attempts=%d completed=%d pending_units=%d", day, metered.AttemptsCount(), n, pendingUnits)
	}
	if !digestIncomplete && ctx.Err() == nil && fastSrc != nil {
		for _, ref := range fastSrc.RewrittenAgentRefs() {
			if handledUnits[ref] {
				continue
			}
			key := ref + "@" + day
			if effectiveSeen[key] > 0 {
				effectiveSeen[key] = 0
				seenUpdates[key] = 0
				seenResets[key] = true
			}
		}
		for _, ref := range fastSrc.EmptyAgentRefs() {
			if handledUnits[ref] {
				continue
			}
			key := ref + "@" + day
			if effectiveSeen[key] > 0 {
				effectiveSeen[key] = 0
				seenUpdates[key] = 0
				seenResets[key] = true
			}
		}
	}
	var resetKeys []string
	if len(seenResets) > 0 {
		resetKeys = make([]string, 0, len(seenResets))
		for k := range seenResets {
			resetKeys = append(resetKeys, k)
		}
		sort.Strings(resetKeys)
	}
	seenUpdates[fastActivePrefix+day] = 1
	if len(seenUpdates) > 0 {
		deltaBatch = append(deltaBatch, store.LiveDeltaEvent{
			Kind:          store.LiveDeltaFastSeen,
			At:            nowRFC,
			Day:           day,
			RunID:         run.ID,
			FastSeen:      seenUpdates,
			FastSeenReset: resetKeys,
		})
	}
	hasObserve := false
	for _, ev := range deltaBatch {
		if ev.Kind == store.LiveDeltaFastObserve {
			hasObserve = true
			break
		}
	}

	// Pure cursor updates (0 substantive LiveDeltaFastObserve entries) NEVER touch
	// live-delta.jsonl, liveDeltaChangeHook() (invalidateMemoryCaches), state.json, Publish, or Reclaim,
	// EXCEPT when a downward cursor reset occurs while live-delta.jsonl already has pending events:
	// appending only the reset event after older pending LiveDeltaFastSeen records ensures a subsequent
	// non-draining Save()+Publish() (which clears fs.reset) cannot let old un-drained LiveDeltaFastSeen
	// replay pull the cursor back up. Cursors are still persisted to fast-seen.json and never trigger
	// tryDrainFastRun on this path.
	stopped := ctx.Err() != nil
	commitFastRewrites := func() {
		if fastSrc == nil {
			return
		}
		if !stopped && !digestIncomplete {
			fastSrc.CommitRewrites(nil)
			return
		}
		if len(seenResets) == 0 {
			return
		}
		suffix := "@" + day
		committedRefs := make(map[string]bool, len(seenResets))
		for k := range seenResets {
			if ref, ok := strings.CutSuffix(k, suffix); ok {
				committedRefs[ref] = true
			}
		}
		if len(committedRefs) > 0 {
			fastSrc.CommitRewrites(committedRefs)
		}
	}
	if !hasObserve {
		if len(resetKeys) > 0 {
			if ld := c.St.LiveDelta(); ld != nil && ld.HasPending() {
				resetSeen := make(map[string]int, len(resetKeys))
				for _, k := range resetKeys {
					resetSeen[k] = seenUpdates[k]
				}
				ev := store.LiveDeltaEvent{
					Kind:          store.LiveDeltaFastSeen,
					At:            nowRFC,
					Day:           day,
					RunID:         run.ID,
					FastSeen:      resetSeen,
					FastSeenReset: resetKeys,
				}
				if _, inserted, err := ld.Append(ev); err != nil {
					return n, err
				} else if inserted {
					if fn := c.liveDeltaChangeHook(); fn != nil {
						fn()
					}
				}
			}
		}
		if len(seenUpdates) > 0 || len(resetKeys) > 0 || staleFastSeen {
			if err := c.St.RecordFastSeenWithReset(day, resetKeys, seenUpdates, nil); err != nil {
				return n, err
			}
		}
		if arming && loopCompleted && !stopped && !digestIncomplete {
			c.fastArmRequired.Store(false)
		}
		commitFastRewrites()
		if stopped {
			return n, ctx.Err()
		}
		return n, nil
	}

	// Step A: Durably append substantive observations (plus cursors/telemetry) to live-delta.jsonl
	// WITHOUT acquiring c.runMu or c.St.Lock().
	if _, _, err := c.St.LiveDelta().AppendBatch(deltaBatch); err != nil {
		return n, err
	}
	if len(seenUpdates) > 0 || len(resetKeys) > 0 || staleFastSeen {
		_ = c.St.RecordFastSeenWithReset(day, resetKeys, seenUpdates, nil)
	}
	commitFastRewrites()
	if fn := c.liveDeltaChangeHook(); fn != nil {
		fn()
	}
	// Phase 2 and other claim-epoch writers use TryLock(fastMu) to serialize
	// with fast commits. Release it before the opportunistic drain, as before.
	c.fastMu.Unlock()
	locked = false

	// Step B: Opportunistic non-blocking drain ONLY when idle (both runMu and St.Lock immediately free).
	// If Daily/Weekly holds runMu, return immediately; LiveDelta already serves all exits and will be
	// drained atomically on the next primary commit. A cancelled shutdown never starts a state save/publish.
	if stopped || ctx.Err() != nil {
		return n, ctx.Err()
	}
	if err := c.tryDrainFastRun(day, run, usage, n > 0, staleFastSeen); err != nil {
		return n, err
	}
	return n, nil
}

func mergeFastCueTelemetry(base, extra map[string]*store.FastCueDayStats) map[string]*store.FastCueDayStats {
	if len(extra) == 0 {
		return base
	}
	out := make(map[string]*store.FastCueDayStats, len(base)+len(extra))
	for d, st := range base {
		if st != nil {
			cp := *st
			out[d] = &cp
		}
	}
	for d, st := range extra {
		if st != nil {
			out = store.RecordFastCueDayStats(out, d, st.CueHits, st.ObsKept, st.ExpandedCueHits, st.ExpandedObsKept)
		}
	}
	return out
}

func (c *Curator) tryDrainFastRun(day string, run *store.Run, usage *bufferedUsage, recordRun, pruneStale bool) error {
	unlock, ok := c.TryLockPrimary()
	if !ok {
		return nil
	}
	defer unlock()
	c.St.BeginEventBatch()
	defer func() { _ = c.St.EndEventBatch() }()

	drainSeq, applied, err := c.drainLiveDeltaKeepEpochsLocked()
	if err != nil {
		return err
	}
	dirty := applied > 0
	if pruneStale && len(c.St.S.FastSeen) > 0 {
		for k := range c.St.S.FastSeen {
			if !store.FastSeenKeyRetained(k, day) {
				delete(c.St.S.FastSeen, k)
				dirty = true
			}
		}
	}
	if usage != nil {
		usage.Flush(c.St)
	}
	if recordRun && run != nil {
		c.St.S.Runs = append(c.St.S.Runs, run)
		dirty = true
	}
	var stage1 func() error
	if dirty || drainSeq > 0 {
		stage1 = c.St.Save
	}
	_, err = c.commitTwoPhaseLocked(stage1, drainSeq)
	return err
}
