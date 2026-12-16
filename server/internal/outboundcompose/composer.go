package outboundcompose

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"math"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/visiblewrite"
)

const (
	// Async decoupled deadlines (Invariant I5: 0 online retries, realistic IM/Inbox budgets).
	DefaultIMDeadline    = 8 * time.Second
	MaxIMDeadline        = 10 * time.Second
	DefaultInboxDeadline = 30 * time.Second

	// Composer sampling and dynamic max_tokens bounds.
	DefaultTemperature = 0.3
	MinMaxTokens       = 256
	MaxMaxTokens       = 4096

	// PolicyVersionV1 identifies the clean-context prompt and validation policy version bound into
	// deduplication keys.
	PolicyVersionV1 = "v1"

	defaultDedupCacheCap = 512
)

// ErrModelUnconfigured is returned by a Completer when no outbound.compose model is configured.
// Composer maps it to OutcomeSkippedUnconfigured without tripping the circuit breaker.
var ErrModelUnconfigured = errors.New("outboundcompose: compose model unconfigured")

// CompletionRequest is the immutable, tool-free LLM request built by Composer.
type CompletionRequest struct {
	system          string
	user            string
	maxTokens       int
	temperature     float64
	disableThinking bool
}

func NewCompletionRequest(system, user string, maxTokens int, temperature float64, disableThinking bool) CompletionRequest {
	return CompletionRequest{
		system:          system,
		user:            user,
		maxTokens:       maxTokens,
		temperature:     temperature,
		disableThinking: disableThinking,
	}
}

func (r CompletionRequest) System() string        { return r.system }
func (r CompletionRequest) User() string          { return r.user }
func (r CompletionRequest) MaxTokens() int        { return r.maxTokens }
func (r CompletionRequest) Temperature() float64  { return r.temperature }
func (r CompletionRequest) DisableThinking() bool { return r.disableThinking }

// CompletionResponse is the immutable reply returned by a Completer.
type CompletionResponse struct {
	text         string
	modelID      string
	inputTokens  int
	outputTokens int
}

func NewCompletionResponse(text, modelID string, inputTokens, outputTokens int) CompletionResponse {
	return CompletionResponse{
		text:         text,
		modelID:      strings.TrimSpace(modelID),
		inputTokens:  inputTokens,
		outputTokens: outputTokens,
	}
}

func (r CompletionResponse) Text() string      { return r.text }
func (r CompletionResponse) ModelID() string   { return r.modelID }
func (r CompletionResponse) InputTokens() int  { return r.inputTokens }
func (r CompletionResponse) OutputTokens() int { return r.outputTokens }

// Completer executes a single stateless, tool-free model completion within ctx's deadline.
type Completer interface {
	Complete(ctx context.Context, req CompletionRequest) (CompletionResponse, error)
}

// ComposeOption configures per-call options on Composer.Compose.
type ComposeOption func(*composeCallConfig)

type composeCallConfig struct {
	mode          Mode
	verbatim      bool
	userEdited    bool
	policyVersion string
	modelVersion  string
}

func WithComposeMode(mode Mode) ComposeOption {
	return func(c *composeCallConfig) {
		if mode.Valid() {
			c.mode = mode
		}
	}
}

func WithVerbatimRequest(verbatim bool) ComposeOption {
	return func(c *composeCallConfig) { c.verbatim = verbatim }
}

func WithUserEdited(userEdited bool) ComposeOption {
	return func(c *composeCallConfig) { c.userEdited = userEdited }
}

func WithPolicyVersion(v string) ComposeOption {
	return func(c *composeCallConfig) {
		if s := strings.TrimSpace(v); s != "" {
			c.policyVersion = s
		}
	}
}

func WithModelVersion(v string) ComposeOption {
	return func(c *composeCallConfig) {
		if s := strings.TrimSpace(v); s != "" {
			c.modelVersion = s
		}
	}
}

// ComposeResult is the immutable result of a Composer.Compose call.
type ComposeResult struct {
	finalText          string
	composedBody       string
	baselineBody       string
	prepared           visiblewrite.PreparedWrite
	composed           bool
	usedBaseline       bool
	dialectResidual    bool
	outputDialectCount int
	outcome            ComposeOutcome
}

func (r ComposeResult) FinalText() string                    { return r.finalText }
func (r ComposeResult) ComposedBody() string                 { return r.composedBody }
func (r ComposeResult) BaselineBody() string                 { return r.baselineBody }
func (r ComposeResult) Prepared() visiblewrite.PreparedWrite { return r.prepared }
func (r ComposeResult) Composed() bool                       { return r.composed }
func (r ComposeResult) UsedBaseline() bool                   { return r.usedBaseline }
func (r ComposeResult) DialectResidual() bool                { return r.dialectResidual }
func (r ComposeResult) OutputDialectCount() int              { return r.outputDialectCount }
func (r ComposeResult) Outcome() ComposeOutcome              { return r.outcome }

// ComposerOption configures a Composer instance.
type ComposerOption func(*Composer)

func WithCircuitBreaker(cb *CircuitBreaker) ComposerOption {
	return func(c *Composer) {
		if cb != nil {
			c.breaker = cb
		}
	}
}

func WithTelemetrySink(sink TelemetrySink) ComposerOption {
	return func(c *Composer) { c.sink = sink }
}

func WithClock(now func() time.Time) ComposerOption {
	return func(c *Composer) {
		if now != nil {
			c.now = now
		}
	}
}

func WithDedupCapacity(cap int) ComposerOption {
	return func(c *Composer) {
		if cap > 0 {
			c.dedupCap = cap
		}
	}
}

func WithTemperature(temp float64) ComposerOption {
	return func(c *Composer) {
		if !math.IsNaN(temp) && !math.IsInf(temp, 0) && temp >= 0 && temp <= 2 {
			c.temperature = temp
		}
	}
}

type inFlightCall struct {
	done    chan struct{}
	result  ComposeResult
	aborted bool
	waiters int
}

// Composer is Persona's stateless Phase 1 v2 clean-context outbound message composer.
// It owns eligibility filtering, at-most-once ActionID+Revision deduplication scoped by
// (accountScope, targetScope), circuit breaking, deterministic integrity/length guarding,
// fail-open baseline fallback, and zero-PII telemetry emission.
type Composer struct {
	completer   Completer
	breaker     *CircuitBreaker
	sink        TelemetrySink
	now         func() time.Time
	temperature float64

	dedupMu    sync.Mutex
	dedupCap   int
	dedupMap   map[string]ComposeResult
	dedupOrder []string
	inFlight   map[string]*inFlightCall
}

// NewComposer constructs a stateless Composer. Passing a nil completer is valid and fails open to
// deterministic baseline with OutcomeSkippedUnconfigured.
func NewComposer(completer Completer, opts ...ComposerOption) *Composer {
	c := &Composer{
		completer:   completer,
		breaker:     NewCircuitBreaker(),
		now:         time.Now,
		temperature: DefaultTemperature,
		dedupCap:    defaultDedupCacheCap,
		dedupMap:    make(map[string]ComposeResult),
		inFlight:    make(map[string]*inFlightCall),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

// CircuitBreaker returns the composer's sliding-window circuit breaker.
func (c *Composer) CircuitBreaker() *CircuitBreaker { return c.breaker }

// EstimateTokens provides a conservative token estimate for mixed CJK/ASCII text.
func EstimateTokens(text string) int {
	if strings.TrimSpace(text) == "" {
		return 0
	}
	cjkOrMulti := 0
	asciiBytes := 0
	for _, r := range text {
		if r >= utf8.RuneSelf {
			cjkOrMulti++
		} else {
			asciiBytes++
		}
	}
	return cjkOrMulti + (asciiBytes+3)/4
}

// DynamicMaxTokens computes clamp(ceil(estInputTokens*1.5) + 120, 256, 4096) from draft.
func DynamicMaxTokens(draft string) int {
	est := EstimateTokens(draft)
	scaled := int(math.Ceil(float64(est)*1.5)) + 120
	if scaled < MinMaxTokens {
		return MinMaxTokens
	}
	if scaled > MaxMaxTokens {
		return MaxMaxTokens
	}
	return scaled
}

// DedupKey computes the scoped SHA-256 deduplication key binding accountScope, targetScope,
// actionID, revision, policyVersion, modelVersion, mode, format, audience register, and
// draftPayloadHash so no cross-account, cross-scope, cross-mode, or cross-draft cache reuse is
// possible (Invariants I3 and I6).
func DedupKey(
	accountScope string,
	targetScope visiblewrite.PrivacyScope,
	actionID string,
	revision uint64,
	policyVersion, modelVersion string,
	mode Mode,
	format visiblewrite.ContentFormat,
	register visiblewrite.AudienceRegister,
	draftPayloadHash string,
) string {
	payload := strings.ToLower(strings.TrimSpace(accountScope)) + "\x00" +
		targetScope.String() + "\x00" +
		strings.TrimSpace(actionID) + "\x00" +
		strconv.FormatUint(revision, 10) + "\x00" +
		strings.TrimSpace(policyVersion) + "\x00" +
		strings.TrimSpace(modelVersion) + "\x00" +
		mode.String() + "\x00" +
		format.String() + "\x00" +
		register.String() + "\x00" +
		strings.TrimSpace(draftPayloadHash)
	sum := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(sum[:])
}

// CheckEligibility reports whether env is eligible for stateless outbound composition.
// Default-eligible for AudienceHumanExternal; skips user-edited revisions (I2), explicit verbatim
// requests, trivial acknowledgements, and pure raw code/command/log blocks.
func CheckEligibility(env visiblewrite.Envelope, verbatim, userEdited bool) (eligible bool, reason string) {
	if !env.Audience().IsHumanExternal() {
		return false, "non_external_audience"
	}
	if userEdited {
		return false, "user_edited"
	}
	if verbatim {
		return false, "verbatim_requested"
	}
	draft := strings.TrimSpace(normalizeLF(env.Draft()))
	if draft == "" {
		return false, "empty_draft"
	}
	if isRawCodeOrLogBlock(draft) {
		return false, "raw_code_block"
	}
	if isTrivialAck(draft) {
		return false, "trivial_ack"
	}
	return true, ""
}

// BuildPrompt constructs the pure-English clean-context system prompt and tightly scoped user
// payload. The system prompt contains zero CJK runes, never instructs "be concise", and never
// exposes voicelint diagnostics (preventing Goodhart synonym evasion).
func BuildPrompt(prep visiblewrite.PreparedWrite, env visiblewrite.Envelope, pack ContextPack) (system, user string) {
	register := effectiveAudienceRegister(env, pack)
	var sys strings.Builder
	sys.WriteString("You rewrite internal engineering working notes into a clear, natural outbound message for a human recipient.\n")
	sys.WriteString("Write in the exact language of the draft.\n\n")
	if register == visiblewrite.RegisterExecutive {
		sys.WriteString("Audience register: executive / management.\n")
		sys.WriteString("- Focus on business impact: what happened, what currently works, what remains blocked, and what decision or action is needed.\n")
		sys.WriteString("- Drop internal code names, variable names, and implementation jargon where plain business wording is clearer, without inventing any new technical identifiers or symbols.\n")
	} else {
		sys.WriteString("Audience register: colleague engineer.\n")
		sys.WriteString("- Use direct, natural colleague-to-colleague engineering prose with clear actor, condition, and effect.\n")
		sys.WriteString("- Preserve every literal ASCII technical identifier, type signature, error code, version, ratio, and symbol from the draft verbatim without changing spelling or casing.\n")
	}
	sys.WriteString("\nOutput format and hard constraints:\n")
	sys.WriteString("- Output ONLY the final plain prose message. Do NOT wrap output in JSON, parts arrays, fact_ids, code fences, quotes, or commentary.\n")
	sys.WriteString("- Keep every authorized placeholder token (such as \u27e6r1\u27e7, \u27e6r2\u27e7) verbatim where that person, link, or entity belongs. Never invent new placeholders, never output raw <at> tags, and never add unauthorized URLs or @mentions.\n")
	sys.WriteString("- Keep literal ASCII technical symbols directly in the prose.\n")
	sys.WriteString("- When internal shorthand terms are listed below with source snippets, expand each shorthand term into plain, clear wording grounded in its snippet rather than coining a new shorthand.\n")
	sys.WriteString("- When cold_start is true, open with one brief sentence of factual context grounded in the provided snippets so a reader returning after 14+ days knows what this refers to.\n")
	sys.WriteString("- Avoid filler greetings, bureaucratic transitions, or padding. Stay close to the draft's length.\n")
	sys.WriteString("- Preserve every fact, number, date, owner, and polarity strictly; never invert a negation or fabricate commitments.\n")

	var usr strings.Builder
	usr.WriteString("AUDIENCE_REGISTER: " + register.String() + "\n")
	usr.WriteString(fmt.Sprintf("COLD_START: %t\n", pack.ColdStart()))
	if pack.IsGroup() {
		if pack.RecipientCount() > 0 {
			usr.WriteString(fmt.Sprintf("CONVERSATION: group (%d recipients)\n", pack.RecipientCount()))
		} else {
			usr.WriteString("CONVERSATION: group\n")
		}
	} else {
		usr.WriteString("CONVERSATION: direct\n")
	}
	if ask := strings.TrimSpace(env.Ask()); ask != "" {
		usr.WriteString("ASK: " + ask + "\n")
	}

	slots := prep.SlotTable().Slots()
	if len(slots) > 0 {
		usr.WriteString("\nAUTHORIZED_SLOTS (preserve exact \u27e6rN\u27e7 tokens):\n")
		for _, slot := range slots {
			usr.WriteString("- " + visiblewrite.FormatSlotPlaceholder(slot.ID()) + " | " + slot.Kind().String() + " | " + safeSlotLabel(slot) + "\n")
		}
	}

	snippets := pack.Snippets()
	if len(snippets) > 0 {
		usr.WriteString("\nCONTEXT_SNIPPETS (in-scope decoding reference only):\n")
		for i, sn := range snippets {
			usr.WriteString(fmt.Sprintf("%d. [%s] %s\n", i+1, sn.Source().String(), sn.Text()))
		}
	}

	hits := pack.DialectHits()
	if len(hits) > 0 {
		usr.WriteString("\nINTERNAL_SHORTHAND_TO_EXPAND (expand these internal shorthand terms into plain, clear wording using the provided context snippet rather than coining a new shorthand):\n")
		for i, h := range hits {
			usr.WriteString(fmt.Sprintf("%d. %s -> %s\n", i+1, h.Term(), h.Snippet()))
		}
	}

	usr.WriteString("\nDRAFT:\n")
	usr.WriteString(prep.NormalizedDraft())
	return sys.String(), usr.String()
}

// Compose runs the full Phase 1 v2 pipeline: deterministic visiblewrite.PrepareEnvelope,
// eligibility check, scoped ActionID+Revision deduplication, circuit breaker check, single
// tool-free completion within ctx's deadline (0 retries), deterministic integrity & length
// validation, single-pass slot rendering, fail-open residual dialect check, and anonymous
// telemetry emission. Any timeout, provider error, circuit-open, or guard violation fails open to
// deterministic prep.BaselineBody().
func (c *Composer) Compose(ctx context.Context, env visiblewrite.Envelope, pack ContextPack, opts ...ComposeOption) ComposeResult {
	start := c.now()
	cfg := composeCallConfig{
		mode:          ModeEnforce,
		policyVersion: PolicyVersionV1,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	prep := visiblewrite.PrepareEnvelope(env)
	// Enforce fail-closed compatibility between ContextPack and Envelope (Invariant I6).
	pack = pack.bindForTarget(env.Scope(), env.Target().AccountScope())
	register := effectiveAudienceRegister(env, pack)
	draftRunes := utf8.RuneCountInString(strings.TrimSpace(normalizeLF(prep.BaselineBody())))
	stratum := ClassifyLengthStratum(prep.BaselineBody())
	inputDialectCount := len(pack.DialectHits())
	baseOutcome := func(kind OutcomeKind, reason FallbackReason, outputText, modelID string, outDialect int, circuitOpen bool, guardDiags []visiblewrite.Diagnostic) ComposeOutcome {
		now := c.now()
		latency := now.Sub(start).Milliseconds()
		if latency < 0 {
			latency = 0
		}
		outRunes := utf8.RuneCountInString(strings.TrimSpace(normalizeLF(outputText)))
		return ComposeOutcome{
			mode:                 cfg.mode,
			channel:              env.Channel(),
			origin:               env.Origin(),
			audienceRegister:     register,
			kind:                 kind,
			fallbackReason:       reason,
			lengthStratum:        stratum,
			actionHash:           HashAnonymous16(env.ActionID()),
			accountScopeHash:     HashAnonymous16(env.Target().AccountScope()),
			targetScopeHash:      HashAnonymous16(env.Scope().String()),
			modelID:              SanitizeModelID(modelID),
			latencyMs:            latency,
			draftRunes:           draftRunes,
			outputRunes:          outRunes,
			lengthRatioBP:        computeLengthRatioBP(draftRunes, outRunes),
			snippetCount:         len(pack.Snippets()),
			filteredSnippetCount: pack.FilteredSnippetCount(),
			inputDialectCount:    inputDialectCount,
			outputDialectCount:   outDialect,
			coldStart:            pack.ColdStart(),
			dialectResidual:      outDialect > 0,
			circuitOpen:          circuitOpen,
			guardCodes:           closedGuardCodes(guardDiags),
			recordedAt:           formatRecordedAt(now),
		}
	}
	emit := func(res ComposeResult) ComposeResult {
		if c.sink != nil {
			c.sink.RecordComposeOutcome(res.outcome)
		}
		return res
	}
	baselineResult := func(kind OutcomeKind, reason FallbackReason, modelID string, circuitOpen bool, guardDiags []visiblewrite.Diagnostic) ComposeResult {
		out := baseOutcome(kind, reason, prep.BaselineBody(), modelID, inputDialectCount, circuitOpen, guardDiags)
		return ComposeResult{
			finalText:          prep.BaselineBody(),
			baselineBody:       prep.BaselineBody(),
			prepared:           prep,
			composed:           false,
			usedBaseline:       true,
			dialectResidual:    inputDialectCount > 0,
			outputDialectCount: inputDialectCount,
			outcome:            out,
		}
	}

	// 1. Eligibility check.
	if eligible, _ := CheckEligibility(env, cfg.verbatim, cfg.userEdited); !eligible {
		return emit(baselineResult(OutcomeSkippedIneligible, FallbackNone, cfg.modelVersion, false, nil))
	}

	// 2. Scoped ActionID + Revision deduplication (Invariants I3 & I6).
	dedupKey := ""
	if env.ActionID() != "" {
		dedupKey = DedupKey(
			env.Target().AccountScope(),
			env.Scope(),
			env.ActionID(),
			env.Revision(),
			cfg.policyVersion,
			cfg.modelVersion,
			cfg.mode,
			env.Policy().Format(),
			register,
			prep.DraftPayloadHash(),
		)
		cached, wait, leader := c.beginDedup(dedupKey)
		if cached != nil {
			dupRes := *cached
			dupRes.outcome.kind = OutcomeDeduplicated
			dupRes.outcome.mode = cfg.mode
			dupRes.outcome.latencyMs = 0
			dupRes.outcome.recordedAt = formatRecordedAt(c.now())
			return emit(dupRes)
		}
		if wait != nil {
			select {
			case <-wait.done:
				if wait.aborted {
					return emit(baselineResult(OutcomeFallbackError, FallbackProviderError, cfg.modelVersion, false, nil))
				}
				dupRes := wait.result
				dupRes.outcome.kind = OutcomeDeduplicated
				dupRes.outcome.mode = cfg.mode
				dupRes.outcome.recordedAt = formatRecordedAt(c.now())
				return emit(dupRes)
			case <-ctx.Done():
				return emit(baselineResult(OutcomeFallbackTimeout, FallbackTimeout, cfg.modelVersion, false, nil))
			}
		}
		if leader != nil {
			finished := false
			defer func() {
				if !finished {
					c.abortDedup(dedupKey, leader)
				}
			}()
			res := c.composeUncached(ctx, env, prep, pack, register, cfg, baseOutcome, baselineResult)
			c.finishDedup(dedupKey, leader, res)
			finished = true
			return emit(res)
		}
	}

	return emit(c.composeUncached(ctx, env, prep, pack, register, cfg, baseOutcome, baselineResult))
}

func (c *Composer) composeUncached(
	ctx context.Context,
	env visiblewrite.Envelope,
	prep visiblewrite.PreparedWrite,
	pack ContextPack,
	register visiblewrite.AudienceRegister,
	cfg composeCallConfig,
	baseOutcome func(OutcomeKind, FallbackReason, string, string, int, bool, []visiblewrite.Diagnostic) ComposeOutcome,
	baselineResult func(OutcomeKind, FallbackReason, string, bool, []visiblewrite.Diagnostic) ComposeResult,
) ComposeResult {
	if c.completer == nil {
		return baselineResult(OutcomeSkippedUnconfigured, FallbackModelUnconfigured, cfg.modelVersion, false, nil)
	}
	allowed, isProbe := c.breaker.Allow()
	if !allowed {
		return baselineResult(OutcomeFallbackCircuitOpen, FallbackCircuitOpen, cfg.modelVersion, true, nil)
	}
	recorded := false
	defer func() {
		if !recorded {
			c.breaker.RecordFallback(isProbe)
		}
	}()

	system, user := BuildPrompt(prep, env, pack)
	req := NewCompletionRequest(system, user, DynamicMaxTokens(prep.NormalizedDraft()), c.temperature, true)

	// Single attempt within caller's ctx deadline; zero online retries (Invariant I5).
	resp, err := c.completer.Complete(ctx, req)
	modelID := resp.ModelID()
	if modelID == "" {
		modelID = cfg.modelVersion
	}
	if err != nil {
		if errors.Is(err, ErrModelUnconfigured) {
			recorded = true
			if isProbe {
				// Release half-open probe cleanly without faking success or tripping the circuit.
				c.breaker.CancelProbe()
			}
			return baselineResult(OutcomeSkippedUnconfigured, FallbackModelUnconfigured, modelID, false, nil)
		}
		recorded = true
		c.breaker.RecordFallback(isProbe)
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return baselineResult(OutcomeFallbackTimeout, FallbackTimeout, modelID, false, nil)
		}
		return baselineResult(OutcomeFallbackError, FallbackProviderError, modelID, false, nil)
	}

	candidate := strings.TrimSpace(normalizeLF(resp.Text()))
	if candidate == "" {
		recorded = true
		c.breaker.RecordFallback(isProbe)
		return baselineResult(OutcomeFallbackError, FallbackEmptyOutput, modelID, false, nil)
	}

	// Reject newly wrapped fenced code blocks not present in draft.
	if !containsFencedCodeBlock(prep.NormalizedDraft()) && containsFencedCodeBlock(candidate) {
		recorded = true
		c.breaker.RecordFallback(isProbe)
		return baselineResult(OutcomeFallbackGuard, FallbackGuard, modelID, false, []visiblewrite.Diagnostic{
			visiblewrite.NewDiagnostic(visiblewrite.DiagRawNativeTag, "fence", "unexpected fenced code block in composed output"),
		})
	}

	// Reject newly introduced invisible BiDi/zero-width format runes or C0 control characters.
	if hasDisallowedInvisibleOrControl(prep.NormalizedDraft(), candidate) {
		recorded = true
		c.breaker.RecordFallback(isProbe)
		return baselineResult(OutcomeFallbackGuard, FallbackGuard, modelID, false, []visiblewrite.Diagnostic{
			visiblewrite.NewDiagnostic(visiblewrite.DiagInvisibleControlChars, "output", "disallowed invisible or control rune in composed output"),
		})
	}

	// Deterministic Integrity Guard (visiblewrite): slots, raw <at>, audience-aware ASCII runs, URLs/@mentions.
	val := visiblewrite.ValidateComposedOutput(
		prep.SlotTable(),
		prep.NormalizedDraft(),
		candidate,
		register,
		pack.AllowedSnippetTexts(),
		env.Policy().Format(),
	)
	if !val.Valid() {
		recorded = true
		c.breaker.RecordFallback(isProbe)
		return baselineResult(OutcomeFallbackGuard, FallbackGuard, modelID, false, val.Diagnostics())
	}

	// Single-pass slot expansion into target format before post-expansion retention and length checks.
	rendered, renderVal := visiblewrite.RenderSlots(prep.SlotTable(), env.Policy().Format(), candidate)
	if !renderVal.Valid() {
		recorded = true
		c.breaker.RecordFallback(isProbe)
		return baselineResult(OutcomeFallbackGuard, FallbackGuard, modelID, false, renderVal.Diagnostics())
	}

	// Prevent silent mention/link drops, abnormal slot repetition, or dropped authorized draft URLs.
	if retentionDiags := validateSlotAndLinkRetention(prep, env.Policy().Format(), candidate, rendered); len(retentionDiags) > 0 {
		recorded = true
		c.breaker.RecordFallback(isProbe)
		return baselineResult(OutcomeFallbackGuard, FallbackGuard, modelID, false, retentionDiags)
	}

	// Anti-bureaucratic post-expansion length inflation guardrail against BaselineBody().
	if visiblewrite.ExceedsLengthBudget(prep.BaselineBody(), rendered, pack.ColdStart()) {
		recorded = true
		c.breaker.RecordFallback(isProbe)
		return baselineResult(OutcomeFallbackLengthBudget, FallbackLengthBudget, modelID, false, nil)
	}

	// Fail-open post-compose dialect residual check (telemetry + optional non-blocking hint).
	residualHits := pack.DetectResidualDialect(candidate)
	outDialectCount := len(residualHits)

	recorded = true
	c.breaker.RecordSuccess(isProbe)
	outcome := baseOutcome(OutcomeComposed, FallbackNone, rendered, modelID, outDialectCount, false, nil)
	return ComposeResult{
		finalText:          rendered,
		composedBody:       candidate,
		baselineBody:       prep.BaselineBody(),
		prepared:           prep,
		composed:           true,
		usedBaseline:       false,
		dialectResidual:    outDialectCount > 0,
		outputDialectCount: outDialectCount,
		outcome:            outcome,
	}
}

func (c *Composer) beginDedup(key string) (cached *ComposeResult, wait *inFlightCall, leader *inFlightCall) {
	c.dedupMu.Lock()
	defer c.dedupMu.Unlock()
	if res, ok := c.dedupMap[key]; ok {
		cp := res
		return &cp, nil, nil
	}
	if existing, ok := c.inFlight[key]; ok {
		existing.waiters++
		return nil, existing, nil
	}
	call := &inFlightCall{done: make(chan struct{})}
	c.inFlight[key] = call
	return nil, nil, call
}

func (c *Composer) finishDedup(key string, leader *inFlightCall, res ComposeResult) {
	c.dedupMu.Lock()
	leader.result = res
	if c.inFlight[key] == leader {
		delete(c.inFlight, key)
	}
	// Do not persist transient unconfigured or circuit-open outcomes across later retries.
	if res.outcome.kind != OutcomeSkippedUnconfigured && res.outcome.kind != OutcomeFallbackCircuitOpen {
		if _, exists := c.dedupMap[key]; !exists {
			if len(c.dedupOrder) >= c.dedupCap {
				evict := c.dedupOrder[0]
				c.dedupOrder = c.dedupOrder[1:]
				delete(c.dedupMap, evict)
			}
			c.dedupOrder = append(c.dedupOrder, key)
		}
		c.dedupMap[key] = res
	}
	c.dedupMu.Unlock()
	close(leader.done)
}

func (c *Composer) abortDedup(key string, leader *inFlightCall) {
	c.dedupMu.Lock()
	leader.aborted = true
	if c.inFlight[key] == leader {
		delete(c.inFlight, key)
	}
	c.dedupMu.Unlock()
	close(leader.done)
}

func containsFencedCodeBlock(s string) bool {
	for _, line := range strings.Split(normalizeLF(s), "\n") {
		trimmed := strings.TrimLeft(line, " \t")
		if len(trimmed) < 3 {
			continue
		}
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			return true
		}
	}
	return false
}

func hasDisallowedInvisibleOrControl(draft, candidate string) bool {
	isDisallowed := func(r rune) bool {
		if unicode.Is(unicode.Cf, r) {
			return true
		}
		if (r < 0x20 && r != '\n' && r != '\t') || r == 0x7f {
			return true
		}
		return false
	}
	var allowed map[rune]struct{}
	for _, r := range draft {
		if isDisallowed(r) {
			if allowed == nil {
				allowed = make(map[rune]struct{}, 4)
			}
			allowed[r] = struct{}{}
		}
	}
	for _, r := range candidate {
		if isDisallowed(r) {
			if _, ok := allowed[r]; !ok {
				return true
			}
		}
	}
	return false
}

func validateSlotAndLinkRetention(prep visiblewrite.PreparedWrite, format visiblewrite.ContentFormat, candidate, rendered string) []visiblewrite.Diagnostic {
	draft := prep.NormalizedDraft()
	containsURL := func(rawURL string) bool {
		if strings.Contains(rendered, rawURL) {
			return true
		}
		if format == visiblewrite.FormatHTML || format == visiblewrite.FormatXMLFragment {
			return strings.Contains(rendered, html.EscapeString(rawURL))
		}
		return false
	}
	var diags []visiblewrite.Diagnostic
	for _, slot := range prep.SlotTable().Slots() {
		tok := visiblewrite.FormatSlotPlaceholder(slot.ID())
		draftCount := strings.Count(draft, tok)
		candCount := strings.Count(candidate, tok)
		if draftCount > 0 && candCount == 0 {
			// If a SlotLink placeholder was expanded verbatim to its authorized URL in rendered, accept it;
			// otherwise silent mention/entity/link deletion fails the integrity guard.
			if slot.Kind() == visiblewrite.SlotLink && slot.Literal() != "" && containsURL(slot.Literal()) {
				continue
			}
			diags = append(diags, visiblewrite.NewDiagnostic(visiblewrite.DiagUnresolvedReference, slot.ID(), "authorized slot dropped from composed output"))
			continue
		}
		if slot.Kind() == visiblewrite.SlotMention && draftCount == 0 && candCount == 0 {
			rawMention := strings.TrimSpace(slot.MentionRef().RawToken())
			atDisplay := ""
			if name := strings.TrimSpace(slot.MentionRef().DisplayName()); name != "" {
				atDisplay = "@" + name
			}
			inDraft := (rawMention != "" && strings.Contains(draft, rawMention)) ||
				(atDisplay != "" && strings.Contains(draft, atDisplay))
			if inDraft {
				inRendered := (rawMention != "" && strings.Contains(rendered, rawMention)) ||
					(atDisplay != "" && strings.Contains(rendered, atDisplay))
				if !inRendered {
					diags = append(diags, visiblewrite.NewDiagnostic(visiblewrite.DiagUnresolvedReference, slot.ID(), "authorized mention dropped from composed output"))
					continue
				}
			}
		}
		maxAllowed := max(2, draftCount+1)
		if candCount > maxAllowed {
			diags = append(diags, visiblewrite.NewDiagnostic(visiblewrite.DiagUnauthorizedSlot, slot.ID(), "authorized slot repeated abnormally in composed output"))
		}
	}
	for _, rawURL := range extractDraftHTTPURLs(draft) {
		if !containsURL(rawURL) {
			diags = append(diags, visiblewrite.NewDiagnostic(visiblewrite.DiagUnresolvedReference, "link", "authorized draft URL dropped from composed output"))
		}
	}
	return diags
}

func extractDraftHTTPURLs(s string) []string {
	var urls []string
	seen := make(map[string]struct{})
	n := len(s)
	for i := 0; i < n; {
		if (i == 0 || !isASCIILetter(s[i-1])) &&
			((n-i >= 8 && strings.EqualFold(s[i:i+8], "https://")) ||
				(n-i >= 7 && strings.EqualFold(s[i:i+7], "http://"))) {
			start := i
			for i < n {
				r, size := utf8.DecodeRuneInString(s[i:])
				if isURLTerminatorRune(r) {
					break
				}
				i += size
			}
			u := strings.TrimRight(s[start:i], ".,;:!?)")
			if u != "" {
				if _, dup := seen[u]; !dup {
					seen[u] = struct{}{}
					urls = append(urls, u)
				}
			}
			continue
		}
		i++
	}
	return urls
}

func effectiveAudienceRegister(env visiblewrite.Envelope, pack ContextPack) visiblewrite.AudienceRegister {
	if pack.AudienceRegister().Valid() && pack.AudienceRegister() == visiblewrite.RegisterExecutive {
		return visiblewrite.RegisterExecutive
	}
	if env.AudienceRegister().Valid() {
		return env.AudienceRegister()
	}
	return visiblewrite.RegisterEngineer
}

func safeSlotLabel(slot visiblewrite.Slot) string {
	switch slot.Kind() {
	case visiblewrite.SlotEntityRef:
		ref := slot.EntityRef()
		if name := strings.TrimSpace(ref.DisplayName()); name != "" {
			return SanitizeSnippetText(name, 64)
		}
		return "entity"
	case visiblewrite.SlotMention:
		if name := strings.TrimSpace(slot.MentionRef().DisplayName()); name != "" {
			return SanitizeSnippetText(name, 64)
		}
		return "person"
	case visiblewrite.SlotLink:
		return safeLinkLabel(slot.Literal())
	default:
		return "reference"
	}
}

func safeLinkLabel(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return "authorized_link"
	}
	host := strings.ToLower(u.Host)
	segs := strings.FieldsFunc(u.Path, func(r rune) bool { return r == '/' })
	if len(segs) == 0 {
		return SanitizeSnippetText(host, 64)
	}
	tail := SanitizeSnippetText(segs[len(segs)-1], 32)
	if tail == "" {
		return SanitizeSnippetText(host, 64)
	}
	if len(segs) > 1 {
		return SanitizeSnippetText(host+"/…/"+tail, 64)
	}
	return SanitizeSnippetText(host+"/"+tail, 64)
}

var trivialAcks = map[string]struct{}{
	"ok": {}, "okay": {}, "k": {}, "kk": {}, "got it": {}, "roger": {}, "ack": {},
	"thanks": {}, "thank you": {}, "thx": {}, "ty": {}, "lgtm": {}, "+1": {},
	"sgtm": {}, "sounds good": {}, "will do": {}, "done": {}, "noted": {},
	"sure": {}, "yes": {}, "yep": {}, "no": {}, "nope": {}, "np": {},
	"收到": {}, "好的": {}, "好": {}, "行": {}, "嗯": {}, "嗯嗯": {}, "明白": {},
	"知道了": {}, "了解了": {}, "没问题": {}, "谢谢": {}, "感谢": {}, "辛苦了": {},
	"已收到": {}, "好嘞": {}, "可以": {}, "好的谢谢": {}, "收到谢谢": {},
}

func isTrivialAck(draft string) bool {
	if utf8.RuneCountInString(draft) > 24 {
		return false
	}
	if strings.ContainsAny(draft, "?？\n") || strings.Contains(draft, visiblewrite.SlotOpenDelim) ||
		strings.Contains(draft, "http://") || strings.Contains(draft, "https://") {
		return false
	}
	norm := strings.ToLower(strings.TrimSpace(draft))
	norm = strings.TrimRight(norm, ".!~。！～,， ")
	_, ok := trivialAcks[norm]
	return ok
}

func isRawCodeOrLogBlock(draft string) bool {
	lines := strings.Split(draft, "\n")
	if len(lines) >= 2 {
		first := strings.TrimSpace(lines[0])
		last := strings.TrimSpace(lines[len(lines)-1])
		if (strings.HasPrefix(first, "```") && last == "```") ||
			(strings.HasPrefix(first, "~~~") && last == "~~~") {
			// Verify there is no prose outside a single fenced block.
			fence := first[:3]
			closes := 0
			for i := 1; i < len(lines); i++ {
				if strings.TrimSpace(lines[i]) == fence {
					closes++
				}
			}
			if closes == 1 {
				return true
			}
		}
	}
	nonEmpty := 0
	logOrCmd := 0
	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		nonEmpty++
		if looksLikeCommandOrLogLine(line) {
			logOrCmd++
		}
	}
	return nonEmpty >= 3 && logOrCmd*5 >= nonEmpty*4
}

func looksLikeCommandOrLogLine(line string) bool {
	for _, prefix := range []string{
		"$ ", ">>> ", "panic:", "fatal error:", "goroutine ", "Traceback ", "File \"",
		"at ", "Caused by:", "ERROR ", "WARN ", "INFO ", "DEBUG ", "FATAL ",
		"[ERROR]", "[WARN]", "[INFO]", "[DEBUG]", "exit status ",
	} {
		if strings.HasPrefix(line, prefix) {
			return true
		}
	}
	// Timestamp-prefixed log lines (YYYY-MM-DD HH:MM or YYYY-MM-DDTHH:MM).
	if len(line) >= 16 &&
		line[4] == '-' && line[7] == '-' && (line[10] == ' ' || line[10] == 'T') &&
		line[13] == ':' &&
		line[0] >= '0' && line[0] <= '9' && line[1] >= '0' && line[1] <= '9' {
		return true
	}
	return false
}
