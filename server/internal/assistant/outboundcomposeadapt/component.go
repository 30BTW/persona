package outboundcomposeadapt

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/larkfamily"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

const (
	defaultMaxConcurrentShadow = 4
	defaultMaxConcurrentAsync  = 16
)

// ShadowRequest is an immutable request to run the full outbound compose pipeline asynchronously
// in shadow mode (zero visible card/draft changes).
type ShadowRequest struct {
	envelope   visiblewrite.Envelope
	contextReq ContextRequest
	deadline   time.Duration
	verbatim   bool
	userEdited bool
}

// ShadowOption configures optional fields on ShadowRequest.
type ShadowOption func(*ShadowRequest)

func WithShadowDeadline(d time.Duration) ShadowOption {
	return func(r *ShadowRequest) {
		if d > 0 {
			r.deadline = d
		}
	}
}

func WithShadowVerbatim(v bool) ShadowOption {
	return func(r *ShadowRequest) { r.verbatim = v }
}

func WithShadowUserEdited(v bool) ShadowOption {
	return func(r *ShadowRequest) { r.userEdited = v }
}

// NewShadowRequest constructs an immutable ShadowRequest.
func NewShadowRequest(env visiblewrite.Envelope, ctxReq ContextRequest, opts ...ShadowOption) ShadowRequest {
	req := ShadowRequest{
		envelope:   env,
		contextReq: ctxReq,
		deadline:   outboundcompose.DefaultIMDeadline,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&req)
		}
	}
	return req
}

func (r ShadowRequest) Envelope() visiblewrite.Envelope { return r.envelope }
func (r ShadowRequest) ContextReq() ContextRequest      { return r.contextReq }
func (r ShadowRequest) Deadline() time.Duration         { return r.deadline }
func (r ShadowRequest) Verbatim() bool                  { return r.verbatim }
func (r ShadowRequest) UserEdited() bool                { return r.userEdited }

// AsyncPublishRequest is an immutable input for RunAsyncDetached: the decoupled async pipeline
// that returns a pendingActionID immediately, runs compose/fallback within deadline in the
// background, freezes the immutable payload hash, and publishes the card ONCE.
type AsyncPublishRequest struct {
	actionID   string
	envelope   visiblewrite.Envelope
	contextReq ContextRequest
	deadline   time.Duration
	verbatim   bool
	userEdited bool
	mode       outboundcompose.Mode
}

// AsyncPublishOption configures optional fields on AsyncPublishRequest.
type AsyncPublishOption func(*AsyncPublishRequest)

func WithAsyncDeadline(d time.Duration) AsyncPublishOption {
	return func(r *AsyncPublishRequest) {
		if d > 0 {
			r.deadline = d
		}
	}
}

func WithAsyncMode(mode outboundcompose.Mode) AsyncPublishOption {
	return func(r *AsyncPublishRequest) {
		if mode.Valid() {
			r.mode = mode
		}
	}
}

func WithAsyncVerbatim(v bool) AsyncPublishOption {
	return func(r *AsyncPublishRequest) { r.verbatim = v }
}

func WithAsyncUserEdited(v bool) AsyncPublishOption {
	return func(r *AsyncPublishRequest) { r.userEdited = v }
}

// NewAsyncPublishRequest constructs an immutable AsyncPublishRequest.
func NewAsyncPublishRequest(actionID string, env visiblewrite.Envelope, ctxReq ContextRequest, opts ...AsyncPublishOption) AsyncPublishRequest {
	id := strings.TrimSpace(actionID)
	if id == "" {
		id = env.ActionID()
	}
	if id == "" {
		id = newPendingActionID()
	}
	req := AsyncPublishRequest{
		actionID:   id,
		envelope:   env,
		contextReq: ctxReq,
		deadline:   outboundcompose.DefaultIMDeadline,
		mode:       outboundcompose.ModeEnforce,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&req)
		}
	}
	return req
}

func (r AsyncPublishRequest) ActionID() string                { return r.actionID }
func (r AsyncPublishRequest) Envelope() visiblewrite.Envelope { return r.envelope }
func (r AsyncPublishRequest) ContextReq() ContextRequest      { return r.contextReq }
func (r AsyncPublishRequest) Deadline() time.Duration         { return r.deadline }
func (r AsyncPublishRequest) Mode() outboundcompose.Mode      { return r.mode }

// FrozenPublishResult is the immutable, hash-bound payload handed once to the card publisher after
// background compose or baseline fallback completes (Invariant I1: never mutated after publication).
type FrozenPublishResult struct {
	pendingActionID      string
	finalText            string
	baselineText         string
	composed             bool
	usedBaseline         bool
	dialectResidual      bool
	rendererVersion      string
	canonicalPayloadHash string
	outcome              outboundcompose.ComposeOutcome
}

func (f FrozenPublishResult) PendingActionID() string                 { return f.pendingActionID }
func (f FrozenPublishResult) FinalText() string                       { return f.finalText }
func (f FrozenPublishResult) BaselineText() string                    { return f.baselineText }
func (f FrozenPublishResult) Composed() bool                          { return f.composed }
func (f FrozenPublishResult) UsedBaseline() bool                      { return f.usedBaseline }
func (f FrozenPublishResult) DialectResidual() bool                   { return f.dialectResidual }
func (f FrozenPublishResult) RendererVersion() string                 { return f.rendererVersion }
func (f FrozenPublishResult) CanonicalPayloadHash() string            { return f.canonicalPayloadHash }
func (f FrozenPublishResult) Outcome() outboundcompose.ComposeOutcome { return f.outcome }

// ComponentOption configures a Component instance.
type ComponentOption func(*Component)

func WithClock(now func() time.Time) ComponentOption {
	return func(c *Component) {
		if now != nil {
			c.now = now
		}
	}
}

func WithTelemetrySink(sink outboundcompose.TelemetrySink) ComponentOption {
	return func(c *Component) {
		if sink != nil {
			c.sink = sink
		}
	}
}

func WithMaxConcurrentShadow(n int) ComponentOption {
	return func(c *Component) {
		if n > 0 {
			c.shadowCap = n
		}
	}
}

// ShadowDraftInput is an immutable builder input for RunShadowDraft with zero exported fields.
type ShadowDraftInput struct {
	machine           string
	session           string
	todoID            string
	actionID          string
	revision          uint64
	toolName          string
	channel           string
	target            string
	accountScope      string
	chatTitle         string
	draft             string
	ask               string
	incomingCtx       string
	origin            visiblewrite.Origin
	deadline          time.Duration
	mentions          []connectorwire.OutboundMention
	replyTo           string
	replyInThread     bool
	sender            string
	internalWorkspace bool
}

// ShadowDraftOption configures optional fields on ShadowDraftInput.
type ShadowDraftOption func(*ShadowDraftInput)

func WithShadowDraftRevision(rev uint64) ShadowDraftOption {
	return func(in *ShadowDraftInput) {
		if rev > 0 {
			in.revision = rev
		}
	}
}

func WithShadowDraftTodoID(id string) ShadowDraftOption {
	return func(in *ShadowDraftInput) { in.todoID = strings.TrimSpace(id) }
}

func WithShadowDraftAccountScope(scope string) ShadowDraftOption {
	return func(in *ShadowDraftInput) { in.accountScope = strings.TrimSpace(scope) }
}

func WithShadowDraftChatTitle(title string) ShadowDraftOption {
	return func(in *ShadowDraftInput) { in.chatTitle = strings.TrimSpace(title) }
}

func WithShadowDraftAsk(ask string) ShadowDraftOption {
	return func(in *ShadowDraftInput) { in.ask = strings.TrimSpace(ask) }
}

func WithShadowDraftIncomingContext(ctx string) ShadowDraftOption {
	return func(in *ShadowDraftInput) { in.incomingCtx = strings.TrimSpace(ctx) }
}

func WithShadowDraftMentions(mentions []connectorwire.OutboundMention) ShadowDraftOption {
	return func(in *ShadowDraftInput) { in.mentions = slices.Clone(mentions) }
}

func WithShadowDraftReply(replyTo string, replyInThread bool) ShadowDraftOption {
	return func(in *ShadowDraftInput) {
		in.replyTo = strings.TrimSpace(replyTo)
		in.replyInThread = replyInThread
	}
}

func WithShadowDraftSender(sender string) ShadowDraftOption {
	return func(in *ShadowDraftInput) { in.sender = strings.TrimSpace(sender) }
}

func WithShadowDraftInternalWorkspace(internal bool) ShadowDraftOption {
	return func(in *ShadowDraftInput) { in.internalWorkspace = internal }
}

func WithShadowDraftDeadline(d time.Duration) ShadowDraftOption {
	return func(in *ShadowDraftInput) {
		if d > 0 {
			in.deadline = d
		}
	}
}

// NewShadowDraftInput constructs an immutable ShadowDraftInput.
func NewShadowDraftInput(
	machine, session, actionID, toolName, channel, target, draft string,
	origin visiblewrite.Origin,
	opts ...ShadowDraftOption,
) ShadowDraftInput {
	in := ShadowDraftInput{
		machine:  strings.TrimSpace(machine),
		session:  strings.TrimSpace(session),
		actionID: strings.TrimSpace(actionID),
		revision: 1,
		toolName: strings.TrimSpace(toolName),
		channel:  strings.TrimSpace(channel),
		target:   strings.TrimSpace(target),
		draft:    draft,
		origin:   origin,
		deadline: outboundcompose.DefaultIMDeadline,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&in)
		}
	}
	return in
}

// MessageSendShadowEligible enforces full shadow-vs-enforce privacy and identity parity for
// message_send drafts: skips owner privacy-review drafts, bot identity sends, and bot DMs.
// Because Lark supports cross-tenant/external groups and OutboundChatScopeGroup does not verify
// same-tenant membership, all targets fail closed with internalWorkspace=false
// (PrivacyExternalShared) until verified same-tenant metadata exists.
func MessageSendShadowEligible(
	identity string,
	protoOpts []proto.SenderOption,
	prepOptions []assistantwire.InboxOutboundOption,
	defaultSender proto.SenderKey,
	needsPrivacyReview bool,
) (eligible bool, internalWorkspace bool) {
	if needsPrivacyReview {
		return false, false
	}
	if !outboundvoice.ShouldApplyStyleAndAutoFix(identity, protoOpts, false) {
		return false, false
	}
	if outboundvoice.IsBotSenderKey(string(defaultSender)) {
		return false, false
	}
	var chosen *assistantwire.InboxOutboundOption
	for i := range prepOptions {
		opt := &prepOptions[i]
		if defaultSender != "" && opt.Key == defaultSender {
			chosen = opt
			break
		}
	}
	if chosen != nil {
		if chosen.ChatScope == connectorwire.OutboundChatScopeBotDM || chosen.Identity == connectorwire.OutboundIdentityBot {
			return false, false
		}
		// Fail closed: Lark groups can be cross-tenant/external and OutboundChatScopeGroup
		// does not attest same-tenant membership.
		return true, false
	}
	for _, opt := range prepOptions {
		if opt.Disabled {
			continue
		}
		if opt.ChatScope == connectorwire.OutboundChatScopeBotDM {
			return false, false
		}
	}
	return true, false
}

// ResolveInboxShadowTarget resolves a canonical chat/thread target and conservative workspace
// classification for an Inbox reply without falling back to raw item IDs.
// Because Lark groups can be cross-tenant/external and InboxLark.IsGroup does not attest
// same-tenant membership, all resolved Inbox targets fail closed with internalWorkspace=false
// (PrivacyExternalShared).
func ResolveInboxShadowTarget(source, larkFeedID string, larkIsGroup bool, connThread, mailThread, mailFrom string) (target string, internalWorkspace bool) {
	_ = larkIsGroup
	if feed := strings.TrimSpace(larkFeedID); feed != "" {
		return feed, false
	}
	if thread := strings.TrimSpace(connThread); thread != "" {
		if larkfamily.IsSource(source) {
			if chat := larkfamily.Chat(thread); chat != "" {
				return chat, false
			}
		}
		return thread, false
	}
	if mt := strings.TrimSpace(mailThread); mt != "" {
		return mt, false
	}
	return strings.TrimSpace(mailFrom), false
}

// Component owns Persona's runtime outbound compose orchestration: shared Composer (circuit breaker +
// scoped ActionID+Revision dedup), local zero-RPC Context Pack assembly, bounded background shadow
// execution, and the decoupled async card-publish primitive.
type Component struct {
	host      Host
	composer  *outboundcompose.Composer
	sink      outboundcompose.TelemetrySink
	now       func() time.Time
	shadowCap int
	asyncCap  int
	sem       chan struct{}
	asyncSem  chan struct{}
}

// New constructs a Component wired to Host's model_config.outbound.compose slot and anonymous
// log+file telemetry sink.
func New(host Host, opts ...ComponentOption) *Component {
	var completer outboundcompose.Completer
	if host != nil {
		completer = newAICompleter(host.ComposeModel)
	}
	return NewWithCompleter(host, completer, opts...)
}

// NewWithCompleter constructs a Component with an explicit Completer (useful for deterministic tests).
func NewWithCompleter(host Host, completer outboundcompose.Completer, opts ...ComponentOption) *Component {
	c := &Component{
		host:      host,
		now:       time.Now,
		shadowCap: defaultMaxConcurrentShadow,
		asyncCap:  defaultMaxConcurrentAsync,
	}
	if host != nil {
		_, dir := host.Knowledge()
		c.sink = NewLogAndFileSink(dir, host.Logf)
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	c.sem = make(chan struct{}, c.shadowCap)
	c.asyncSem = make(chan struct{}, c.asyncCap)
	c.composer = outboundcompose.NewComposer(
		completer,
		outboundcompose.WithTelemetrySink(c.sink),
		outboundcompose.WithClock(c.now),
	)
	return c
}

// Composer returns the underlying stateless outboundcompose.Composer.
func (c *Component) Composer() *outboundcompose.Composer { return c.composer }

// RunShadow executes the full Prepare + ContextPack + Dialect + Compose + Guard + Telemetry
// pipeline in a bounded background goroutine anchored to Host.RunCtx(), changing zero visible
// cards or drafts. Returns false without spawning a goroutine when mode is off or shadow capacity
// is saturated. Because RunShadow always discards composed output, telemetry is strictly recorded
// with ModeShadow so shadow discard runs are never misreported as enforce.
func (c *Component) RunShadow(ctx context.Context, req ShadowRequest) bool {
	if c == nil || c.host == nil {
		return false
	}
	return c.runShadowWithMode(c.host.ComposeMode(ctx), req)
}

func (c *Component) runShadowWithMode(mode outboundcompose.Mode, req ShadowRequest) bool {
	if c == nil || c.host == nil {
		return false
	}
	if !mode.Valid() || mode == outboundcompose.ModeOff {
		return false
	}
	select {
	case c.sem <- struct{}{}:
	default:
		return false
	}
	baseCtx := c.baseRunCtx()
	deadline := boundDeadline(req.envelope.Channel(), req.envelope.Origin(), req.deadline)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				c.logPanic("shadow", r)
			}
			<-c.sem
		}()
		runCtx, cancel := context.WithTimeout(baseCtx, deadline)
		defer cancel()
		pack := c.AssembleContextPack(runCtx, req.contextReq)
		_ = c.composer.Compose(
			runCtx,
			req.envelope,
			pack,
			outboundcompose.WithComposeMode(outboundcompose.ModeShadow),
			outboundcompose.WithVerbatimRequest(req.verbatim),
			outboundcompose.WithUserEdited(req.userEdited),
		)
	}()
	return true
}

// RunShadowDraft builds the canonical Envelope and ContextRequest for a draft with fail-closed
// PrivacyScope classification and dispatches RunShadow asynchronously without blocking or touching
// visible cards.
func (c *Component) RunShadowDraft(ctx context.Context, mode outboundcompose.Mode, in ShadowDraftInput) bool {
	if c == nil || c.host == nil || strings.TrimSpace(in.draft) == "" {
		return false
	}
	if !mode.Valid() {
		mode = c.host.ComposeMode(ctx)
	}
	if !mode.Valid() || mode == outboundcompose.ModeOff {
		return false
	}
	ch, scope := resolveShadowChannelAndScope(in.channel, in.internalWorkspace)
	targetOpts := []visiblewrite.PayloadTargetOption{
		visiblewrite.WithTargetAccountScope(in.accountScope),
	}
	if in.replyTo != "" {
		targetOpts = append(targetOpts, visiblewrite.WithTargetReplyTo(in.replyTo))
	}
	if in.replyInThread {
		targetOpts = append(targetOpts, visiblewrite.WithTargetReplyInThread(true))
	}
	if in.sender != "" {
		targetOpts = append(targetOpts, visiblewrite.WithTargetSender(in.sender))
	}
	policy, ok := visiblewrite.LookupBuiltin(in.toolName)
	if !ok {
		policy = visiblewrite.NewToolPolicy(in.toolName, visiblewrite.AudienceHumanExternal)
	}
	envOpts := []visiblewrite.EnvelopeOption{
		visiblewrite.WithActionID(in.actionID),
		visiblewrite.WithRevision(in.revision),
		visiblewrite.WithChannel(ch),
		visiblewrite.WithOrigin(in.origin),
		visiblewrite.WithPrivacyScope(scope),
		visiblewrite.WithAsk(in.ask),
		visiblewrite.WithTarget(visiblewrite.NewPayloadTarget(ch, in.target, targetOpts...)),
	}
	if len(in.mentions) > 0 {
		refs := make([]visiblewrite.MentionRef, 0, len(in.mentions))
		for _, m := range in.mentions {
			refs = append(refs, visiblewrite.NewMentionRef(m.Ref, m.Name, ""))
		}
		envOpts = append(envOpts, visiblewrite.WithMentions(refs))
	}
	env := visiblewrite.NewEnvelope(policy, in.draft, envOpts...)
	ctxReq := NewContextRequest(
		in.machine, in.session, in.channel, in.target, scope, in.draft,
		WithTodoID(in.todoID),
		WithAccountScope(in.accountScope),
		WithChatTitle(in.chatTitle),
		WithAskText(in.ask),
		WithIncomingContext(in.incomingCtx),
	)
	return c.runShadowWithMode(mode, NewShadowRequest(env, ctxReq, WithShadowDeadline(in.deadline)))
}

// RunShadowMessageSend checks full shadow-vs-enforce privacy/identity parity for a message_send
// draft and dispatches RunShadowDraft asynchronously when eligible.
func (c *Component) RunShadowMessageSend(
	ctx context.Context, mode outboundcompose.Mode,
	machine, session, actionID, channel, target, accountScope, chatTitle, draft, ask string,
	identity string, protoOpts []proto.SenderOption, prepOptions []assistantwire.InboxOutboundOption,
	defaultSender proto.SenderKey, needsPrivacyReview bool,
	mentions []connectorwire.OutboundMention, replyTo string, replyInThread bool,
) bool {
	if mode == outboundcompose.ModeOff || strings.TrimSpace(draft) == "" {
		return false
	}
	ok, internalWS := MessageSendShadowEligible(identity, protoOpts, prepOptions, defaultSender, needsPrivacyReview)
	if !ok {
		return false
	}
	return c.RunShadowDraft(ctx, mode, NewShadowDraftInput(
		machine, session, actionID, "message_send", channel, target, draft, visiblewrite.OriginMain,
		WithShadowDraftAccountScope(accountScope),
		WithShadowDraftChatTitle(chatTitle),
		WithShadowDraftAsk(ask),
		WithShadowDraftMentions(mentions),
		WithShadowDraftReply(replyTo, replyInThread),
		WithShadowDraftSender(string(defaultSender)),
		WithShadowDraftInternalWorkspace(internalWS),
		WithShadowDraftDeadline(outboundcompose.DefaultIMDeadline),
	))
}

// InboxShadowSnapshot is a strictly scalar, immutable value snapshot of an InboxItem captured
// while the caller holds its inbox mutex so background shadow dispatch never reads mutable
// InboxItem pointer fields after unlock (eliminating data races). All fields are unexported.
type InboxShadowSnapshot struct {
	itemID      string
	source      string
	account     string
	title       string
	incomingCtx string
	machine     string
	session     string
	todoID      string
	larkFeedID  string
	larkIsGroup bool
	connThread  string
	mailThread  string
	mailFrom    string
	fromMachine string
	fromSession string
	version     int
	draft       string
	ask         string
	valid       bool
}

// NewInboxShadowSnapshot constructs an immutable InboxShadowSnapshot from scalar values read
// under the inbox lock.
func NewInboxShadowSnapshot(
	itemID, source, account, title, incomingCtx string,
	machine, session, todoID string,
	larkFeedID string, larkIsGroup bool,
	connThread, mailThread, mailFrom string,
	fromMachine, fromSession string,
	version int, draft, ask string,
) InboxShadowSnapshot {
	if strings.TrimSpace(itemID) == "" || strings.TrimSpace(draft) == "" {
		return InboxShadowSnapshot{}
	}
	return InboxShadowSnapshot{
		itemID:      itemID,
		source:      source,
		account:     account,
		title:       title,
		incomingCtx: incomingCtx,
		machine:     machine,
		session:     session,
		todoID:      todoID,
		larkFeedID:  larkFeedID,
		larkIsGroup: larkIsGroup,
		connThread:  connThread,
		mailThread:  mailThread,
		mailFrom:    mailFrom,
		fromMachine: fromMachine,
		fromSession: fromSession,
		version:     version,
		draft:       draft,
		ask:         ask,
		valid:       true,
	}
}

func (s InboxShadowSnapshot) Valid() bool         { return s.valid }
func (s InboxShadowSnapshot) Machine() string     { return s.machine }
func (s InboxShadowSnapshot) Session() string     { return s.session }
func (s InboxShadowSnapshot) FromMachine() string { return s.fromMachine }
func (s InboxShadowSnapshot) FromSession() string { return s.fromSession }
func (s InboxShadowSnapshot) Draft() string       { return s.draft }

// RunShadowInboxReply resolves the canonical Inbox target from an immutable InboxShadowSnapshot
// and dispatches RunShadowDraft for an accepted Inbox reply suggestion without blocking or
// modifying the visible card.
func (c *Component) RunShadowInboxReply(ctx context.Context, mode outboundcompose.Mode, snap InboxShadowSnapshot) bool {
	if !snap.valid || mode == outboundcompose.ModeOff || strings.TrimSpace(snap.draft) == "" {
		return false
	}
	target, internalWS := ResolveInboxShadowTarget(snap.source, snap.larkFeedID, snap.larkIsGroup, snap.connThread, snap.mailThread, snap.mailFrom)
	if target == "" {
		return false
	}
	return c.RunShadowDraft(ctx, mode, NewShadowDraftInput(
		snap.machine, snap.session, "inbox:"+snap.itemID, "inbox_suggest", snap.source, target, snap.draft, visiblewrite.OriginInboxAgent,
		WithShadowDraftRevision(uint64(max(1, snap.version))),
		WithShadowDraftTodoID(snap.todoID),
		WithShadowDraftAccountScope(snap.account),
		WithShadowDraftChatTitle(snap.title),
		WithShadowDraftAsk(snap.ask),
		WithShadowDraftIncomingContext(snap.incomingCtx),
		WithShadowDraftInternalWorkspace(internalWS),
		WithShadowDraftDeadline(outboundcompose.DefaultInboxDeadline),
	))
}

func resolveShadowChannelAndScope(channel string, internalWorkspace bool) (visiblewrite.Channel, visiblewrite.PrivacyScope) {
	switch strings.ToLower(strings.TrimSpace(channel)) {
	case "github", "web", "web_publish", "blog", "public":
		return visiblewrite.ChannelWebPublish, visiblewrite.PrivacyPublic
	case "mail", "email":
		return visiblewrite.ChannelEmail, visiblewrite.PrivacyExternalShared
	case "doc", "docs", "feishu_doc", "lark_doc":
		if internalWorkspace {
			return visiblewrite.ChannelDoc, visiblewrite.PrivacyInternalWorkspace
		}
		return visiblewrite.ChannelDoc, visiblewrite.PrivacyExternalShared
	default:
		if internalWorkspace {
			return visiblewrite.ChannelIM, visiblewrite.PrivacyInternalWorkspace
		}
		// Fail-closed default for external, DM, or unknown connectors.
		return visiblewrite.ChannelIM, visiblewrite.PrivacyExternalShared
	}
}

// RunAsyncDetached immediately returns pendingActionID without blocking the caller, runs
// Prepare + ContextPack + Dialect + Compose + Guard in a bounded background goroutine within the
// deadline (IM 8s / cap 10s; Inbox 30s), freezes the immutable payload with its canonical SHA-256
// hash, and invokes publishFn strictly ONCE.
// Mode semantics:
//   - ModeOff (or invalid): bypasses KB & LLM and publishes deterministic baseline directly.
//   - ModeShadow: runs compose for telemetry, but ALWAYS freezes and publishes baseline text.
//   - ModeEnforce: freezes and publishes composed output (or deterministic baseline on fallback).
func (c *Component) RunAsyncDetached(req AsyncPublishRequest, publishFn func(context.Context, FrozenPublishResult)) string {
	pendingID := req.actionID
	if pendingID == "" {
		pendingID = newPendingActionID()
	}
	if c == nil || publishFn == nil {
		return pendingID
	}
	baseCtx := c.baseRunCtx()
	env := req.envelope
	if env.ActionID() != pendingID {
		env = cloneEnvelopeWithActionID(env, pendingID)
	}
	deadline := boundDeadline(env.Channel(), env.Origin(), req.deadline)
	publishBaseline := func() {
		publishFn(baseCtx, freezeDirectBaseline(pendingID, env))
	}
	safePublishBaseline := func() {
		defer func() {
			if r := recover(); r != nil {
				c.logPanic("baseline publish", r)
			}
		}()
		publishBaseline()
	}

	// ModeOff bypasses KB, LLM, and background concurrency queue completely.
	if !req.mode.Valid() || req.mode == outboundcompose.ModeOff {
		go safePublishBaseline()
		return pendingID
	}

	// Bound concurrent async compose goroutines; if saturated, fail open immediately to baseline.
	select {
	case c.asyncSem <- struct{}{}:
	default:
		go safePublishBaseline()
		return pendingID
	}

	go func() {
		published := false
		defer func() {
			<-c.asyncSem
			if r := recover(); r != nil {
				c.logPanic("async", r)
				if !published {
					published = true
					safePublishBaseline()
				}
			}
		}()
		runCtx, cancel := context.WithTimeout(baseCtx, deadline)
		defer cancel()
		pack := c.AssembleContextPack(runCtx, req.contextReq)
		res := c.composer.Compose(
			runCtx,
			env,
			pack,
			outboundcompose.WithComposeMode(req.mode),
			outboundcompose.WithVerbatimRequest(req.verbatim),
			outboundcompose.WithUserEdited(req.userEdited),
		)
		var frozen FrozenPublishResult
		if req.mode == outboundcompose.ModeShadow {
			// Shadow mode NEVER exposes composed text to the publisher; freeze baseline while preserving telemetry.
			frozen = freezeShadowBaselineResult(pendingID, env, res)
		} else {
			frozen = freezePublishResult(pendingID, env, res)
		}
		published = true
		publishFn(baseCtx, frozen)
	}()
	return pendingID
}

func (c *Component) logPanic(scope string, r any) {
	if c != nil && c.host != nil {
		c.host.Logf("outbound compose %s panic: %v\n%s", scope, r, debug.Stack())
	}
}

func (c *Component) baseRunCtx() context.Context {
	if c.host != nil {
		if ctx := c.host.RunCtx(); ctx != nil {
			return ctx
		}
	}
	return context.Background()
}

func boundDeadline(ch visiblewrite.Channel, origin visiblewrite.Origin, requested time.Duration) time.Duration {
	if origin == visiblewrite.OriginInboxAgent || ch == visiblewrite.ChannelEmail || ch == visiblewrite.ChannelDoc {
		if requested <= 0 || requested > outboundcompose.DefaultInboxDeadline {
			return outboundcompose.DefaultInboxDeadline
		}
		return requested
	}
	// Interactive IM & default channels: 8s default, hard cap 10s (Invariant I5).
	if requested <= 0 {
		return outboundcompose.DefaultIMDeadline
	}
	if requested > outboundcompose.MaxIMDeadline {
		return outboundcompose.MaxIMDeadline
	}
	return requested
}

func freezeDirectBaseline(pendingID string, env visiblewrite.Envelope) FrozenPublishResult {
	prep := visiblewrite.PrepareEnvelope(env)
	rendererVer := env.RendererVersion()
	if rendererVer == "" {
		rendererVer = visiblewrite.RendererVersionV1
	}
	baseline := prep.BaselineBody()
	frozenEnv := cloneEnvelope(env, pendingID, baseline)
	return FrozenPublishResult{
		pendingActionID:      pendingID,
		finalText:            baseline,
		baselineText:         baseline,
		composed:             false,
		usedBaseline:         true,
		dialectResidual:      false,
		rendererVersion:      rendererVer,
		canonicalPayloadHash: visiblewrite.CanonicalPayloadHash(frozenEnv),
	}
}

func freezeShadowBaselineResult(pendingID string, env visiblewrite.Envelope, res outboundcompose.ComposeResult) FrozenPublishResult {
	rendererVer := env.RendererVersion()
	if rendererVer == "" {
		rendererVer = visiblewrite.RendererVersionV1
	}
	baseline := res.BaselineBody()
	frozenEnv := cloneEnvelope(env, pendingID, baseline)
	return FrozenPublishResult{
		pendingActionID:      pendingID,
		finalText:            baseline,
		baselineText:         baseline,
		composed:             false,
		usedBaseline:         true,
		dialectResidual:      res.DialectResidual(),
		rendererVersion:      rendererVer,
		canonicalPayloadHash: visiblewrite.CanonicalPayloadHash(frozenEnv),
		outcome:              res.Outcome(),
	}
}

func freezePublishResult(pendingID string, env visiblewrite.Envelope, res outboundcompose.ComposeResult) FrozenPublishResult {
	rendererVer := env.RendererVersion()
	if rendererVer == "" {
		rendererVer = visiblewrite.RendererVersionV1
	}
	frozenEnv := cloneEnvelope(env, pendingID, res.FinalText())
	hash := visiblewrite.CanonicalPayloadHash(frozenEnv)
	return FrozenPublishResult{
		pendingActionID:      pendingID,
		finalText:            res.FinalText(),
		baselineText:         res.BaselineBody(),
		composed:             res.Composed(),
		usedBaseline:         res.UsedBaseline(),
		dialectResidual:      res.DialectResidual(),
		rendererVersion:      rendererVer,
		canonicalPayloadHash: hash,
		outcome:              res.Outcome(),
	}
}

func cloneEnvelopeWithActionID(env visiblewrite.Envelope, actionID string) visiblewrite.Envelope {
	return cloneEnvelope(env, actionID, env.Draft())
}

func cloneEnvelope(env visiblewrite.Envelope, actionID, draft string) visiblewrite.Envelope {
	opts := []visiblewrite.EnvelopeOption{
		visiblewrite.WithActionID(actionID),
		visiblewrite.WithRevision(env.Revision()),
		visiblewrite.WithRendererVersion(env.RendererVersion()),
		visiblewrite.WithChannel(env.Channel()),
		visiblewrite.WithOrigin(env.Origin()),
		visiblewrite.WithPrivacyScope(env.Scope()),
		visiblewrite.WithAudienceRegister(env.AudienceRegister()),
		visiblewrite.WithTarget(env.Target()),
		visiblewrite.WithAsk(env.Ask()),
		visiblewrite.WithContextRefs(env.ContextRefs()),
		visiblewrite.WithAllowedContextSnippets(env.AllowedContextSnippets()),
		visiblewrite.WithEnvelopeEntityRefs(env.Refs()),
		visiblewrite.WithMentions(env.Mentions()),
		visiblewrite.WithLinks(env.Links()),
		visiblewrite.WithAttachments(env.Attachments()),
		visiblewrite.WithChanges(env.Changes()),
		visiblewrite.WithEnvelopeHandlePrefixes(env.HandlePrefixes()),
		visiblewrite.WithEnvelopeAutolinks(env.Autolinks()),
		visiblewrite.WithEnvelopeHumanRefs(env.HumanRefs()),
	}
	if intent, ok := env.Intent(); ok {
		opts = append(opts, visiblewrite.WithIntent(intent))
	}
	if handoff, ok := env.Handoff(); ok {
		opts = append(opts, visiblewrite.WithEnvelopeHandoff(handoff))
	}
	if facts := env.Facts(); len(facts) > 0 {
		opts = append(opts, visiblewrite.WithFacts(slices.Clone(facts)))
	}
	return visiblewrite.NewEnvelope(env.Policy(), draft, opts...)
}

func newPendingActionID() string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "act_pending"
	}
	return "act_" + hex.EncodeToString(buf[:])
}
