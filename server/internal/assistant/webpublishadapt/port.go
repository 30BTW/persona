// Package webpublishadapt implements modapi.WebPublishPort for drafting,
// owner-confirmed publishing, auto-updating, listing, and withdrawing static sites.
//
//persona:layer application
package webpublishadapt

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/filetransfer"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	configCacheEnabledTTL  = 30 * time.Second
	configCacheDisabledTTL = 5 * time.Second
	settlementWaitGrace    = 3 * time.Second
)

// HubClient is the narrow set of web publishing bus RPCs exposed by BusHub.
// Human-only actions (publish, restore, republish, auto-update toggle, network widening,
// enabling downloads) deliberately have no methods here.
type HubClient interface {
	ArtifactsConfig(ctx context.Context) (assistantwire.ArtifactBusConfig, error)
	ArtifactsBlobsHas(ctx context.Context, p assistantwire.ArtifactBlobsHasParams) (assistantwire.ArtifactBlobsHasResult, error)
	ArtifactsBlobPut(ctx context.Context, p assistantwire.ArtifactBlobPutParams) (assistantwire.ArtifactBlobPutResult, error)
	ArtifactsDraftSubmit(ctx context.Context, p assistantwire.ArtifactDraftSubmitParams) (assistantwire.ArtifactDraftSubmitResult, error)
	ArtifactsDraftBindCard(ctx context.Context, p assistantwire.ArtifactDraftBindCardParams) error
	ArtifactsDraftWithdraw(ctx context.Context, p assistantwire.ArtifactDraftWithdrawParams) (assistantwire.ArtifactDraftWithdrawResult, error)
	ArtifactsUnpublish(ctx context.Context, p assistantwire.ArtifactUnpublishParams) (assistantwire.ArtifactUnpublishResult, error)
	ArtifactsConversationList(ctx context.Context, p assistantwire.ArtifactConversationListParams) (assistantwire.ArtifactConversationListResult, error)
	ArtifactsStateList(ctx context.Context, p assistantwire.ArtifactStateListParams) (assistantwire.ArtifactStateListResult, error)
	ArtifactsStateGet(ctx context.Context, p assistantwire.ArtifactStateGetParams) (assistantwire.ArtifactStateGetResult, error)
	ArtifactsStateSet(ctx context.Context, p assistantwire.ArtifactStateSetParams) (assistantwire.ArtifactStateSetResult, error)
	ArtifactsStateDelete(ctx context.Context, p assistantwire.ArtifactStateDeleteParams) (assistantwire.ArtifactStateDeleteResult, error)
	ArtifactsStateBindCard(ctx context.Context, p assistantwire.ArtifactStateBindCardParams) error
	ArtifactsStateCancel(ctx context.Context, p assistantwire.ArtifactStateCancelParams) error
	ArtifactsGuestAppendSet(ctx context.Context, p assistantwire.ArtifactGuestAppendSetParams) (assistantwire.ArtifactGuestAppendSetResult, error)
}

// Host provides the narrow core dependencies needed by webpublishadapt.
type Host interface {
	AssistantID() string
	CanonicalMachine(machine string) string
	ExecutionMachine(ctx context.Context, machine, session string, assistant bool) string
	Session(ctx context.Context, machine, id string) (proto.Session, bool)
	GuestOf(ctx context.Context, machine, session string) ([]string, bool, error)
	OutwardReader(ctx context.Context, machine, session string) bool
	ConversationOrigin(ctx context.Context, machine, session string) (originMachine, origin, ref, ext string, found bool, err error)
	IsReporter(ctx context.Context, session string) (bool, error)
	ExternalAgentOrigin(ctx context.Context, machine, session string) (role, ext string, external bool, err error)
	InboxSessionLinked(ctx context.Context, machine, session string, assistant bool) (bool, error)
	AgentTodoLinks(ctx context.Context, machine, session, cwd string) ([]TodoOriginInfo, error)
	AgentParentSession(ctx context.Context, machine, session string) (parentMachine, parentSession, origin string, found bool, err error)
	PageRoutineOf(ctx context.Context, machine, session string) (string, string, bool, error)
	RoutineConversation(ctx context.Context, machine, session string) (bool, error)
	IsBackground(ctx context.Context, id string) bool
	SupervisionHoldKey(ctx context.Context, self string) string
	ConfirmOutboundOrErr(ctx context.Context, machine, self, targetMachine, targetSession, tool, text, summary string, args json.RawMessage, nothing string) error
	ReadViewHTML(ctx context.Context, machine, session, viewID string, version int64) (string, string, error)
	DeviceList(ctx context.Context) []assistantwire.Device
	PhysicalDevices() filetransfer.Physical
	MachineTrust(ctx context.Context, id string) error
	Call(ctx context.Context, device, method string, params, out any) error
	HubClient() HubClient
	AskQuestion(ctx context.Context, ix proto.Interaction) (proto.Resolution, error)
	DismissQuestion(ctx context.Context, interactionID string)
	Lang(ctx context.Context) i18n.Lang
	Now() time.Time
}

type draftWaiter struct {
	draftID       assistantwire.ArtifactDraftID
	interactionID wireids.InteractionID
	once          sync.Once
	done          chan struct{}
	mu            sync.Mutex
	settled       bool
	event         assistantwire.ArtifactDraftSettledEvent
}

func (w *draftWaiter) resolve(ev assistantwire.ArtifactDraftSettledEvent) {
	w.once.Do(func() {
		w.mu.Lock()
		w.settled = true
		w.event = ev
		w.mu.Unlock()
		close(w.done)
	})
}

func (w *draftWaiter) get() (assistantwire.ArtifactDraftSettledEvent, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.event, w.settled
}

type stateWaiter struct {
	pendingID     assistantwire.ArtifactStatePendingID
	interactionID wireids.InteractionID
	once          sync.Once
	done          chan struct{}
	mu            sync.Mutex
	settled       bool
	event         assistantwire.ArtifactStateSettledEvent
}

func (w *stateWaiter) resolve(ev assistantwire.ArtifactStateSettledEvent) {
	w.once.Do(func() {
		w.mu.Lock()
		w.settled = true
		w.event = ev
		w.mu.Unlock()
		close(w.done)
	})
}

func (w *stateWaiter) get() (assistantwire.ArtifactStateSettledEvent, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.event, w.settled
}

// Port implements modapi.WebPublishPort.
type Port struct {
	host Host

	cfgMu       sync.Mutex
	cfgCached   assistantwire.ArtifactBusConfig
	cfgCachedAt time.Time
	cfgValid    bool

	mu                 sync.Mutex
	byDraft            map[assistantwire.ArtifactDraftID]*draftWaiter
	byInteraction      map[wireids.InteractionID]*draftWaiter
	settledEarly       map[assistantwire.ArtifactDraftID]assistantwire.ArtifactDraftSettledEvent
	stateByPending     map[assistantwire.ArtifactStatePendingID]*stateWaiter
	stateByInteraction map[wireids.InteractionID]*stateWaiter
	stateSettledEarly  map[assistantwire.ArtifactStatePendingID]assistantwire.ArtifactStateSettledEvent
}

// NewPort builds a WebPublishPort backed by host.
func NewPort(host Host) *Port {
	return &Port{
		host:               host,
		byDraft:            map[assistantwire.ArtifactDraftID]*draftWaiter{},
		byInteraction:      map[wireids.InteractionID]*draftWaiter{},
		settledEarly:       map[assistantwire.ArtifactDraftID]assistantwire.ArtifactDraftSettledEvent{},
		stateByPending:     map[assistantwire.ArtifactStatePendingID]*stateWaiter{},
		stateByInteraction: map[wireids.InteractionID]*stateWaiter{},
		stateSettledEarly:  map[assistantwire.ArtifactStatePendingID]assistantwire.ArtifactStateSettledEvent{},
	}
}

func (p *Port) now() time.Time {
	if p != nil && p.host != nil {
		if t := p.host.Now(); !t.IsZero() {
			return t.UTC()
		}
	}
	return time.Now().UTC()
}

func (p *Port) isBuiltinManager() bool {
	if p == nil || p.host == nil {
		return false
	}
	id := p.host.AssistantID()
	return id == "" || id == assistantwire.AssistantID
}

// Available reports whether web publishing is configured and enabled on the center Hub.
func (p *Port) Available(ctx context.Context) bool {
	if !p.isBuiltinManager() {
		return false
	}
	hub := p.host.HubClient()
	if hub == nil {
		return false
	}
	now := p.now()
	p.cfgMu.Lock()
	if p.cfgValid {
		ttl := configCacheDisabledTTL
		if p.cfgCached.Enabled {
			ttl = configCacheEnabledTTL
		}
		if now.Sub(p.cfgCachedAt) < ttl {
			enabled := p.cfgCached.Enabled
			p.cfgMu.Unlock()
			return enabled
		}
	}
	p.cfgMu.Unlock()

	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cfg, err := hub.ArtifactsConfig(cctx)
	if err != nil {
		return false
	}
	p.cfgMu.Lock()
	p.cfgCached = cfg
	p.cfgCachedAt = now
	p.cfgValid = true
	p.cfgMu.Unlock()
	return cfg.Enabled
}

// OnDraftSettled receives Hub push notifications whenever a draft is published or declined
// (from either iPhone question card or Web App) and unblocks any waiting tool invocation.
func (p *Port) OnDraftSettled(ev assistantwire.ArtifactDraftSettledEvent) {
	if p == nil || (ev.DraftID == "" && ev.InteractionID == "") {
		return
	}
	p.mu.Lock()
	w := p.byDraft[ev.DraftID]
	if w == nil && ev.InteractionID != "" {
		w = p.byInteraction[ev.InteractionID]
	}
	if w == nil && ev.DraftID != "" {
		if len(p.settledEarly) > 64 {
			clear(p.settledEarly)
		}
		p.settledEarly[ev.DraftID] = ev
		p.mu.Unlock()
		return
	}
	var dismissID string
	if w != nil {
		dismissID = string(cmp.Or(ev.InteractionID, w.interactionID))
	}
	p.mu.Unlock()

	if w != nil {
		w.resolve(ev)
	}
	if dismissID != "" && p.host != nil {
		go p.host.DismissQuestion(context.Background(), dismissID)
	}
}

func (p *Port) registerWaiter(draftID assistantwire.ArtifactDraftID, interactionID wireids.InteractionID) *draftWaiter {
	w := &draftWaiter{
		draftID:       draftID,
		interactionID: interactionID,
		done:          make(chan struct{}),
	}
	p.mu.Lock()
	if ev, ok := p.settledEarly[draftID]; ok {
		delete(p.settledEarly, draftID)
		w.resolve(ev)
	}
	p.byDraft[draftID] = w
	if interactionID != "" {
		p.byInteraction[interactionID] = w
	}
	p.mu.Unlock()
	return w
}

func (p *Port) unregisterWaiter(w *draftWaiter) {
	if w == nil {
		return
	}
	p.mu.Lock()
	if p.byDraft[w.draftID] == w {
		delete(p.byDraft, w.draftID)
	}
	if w.interactionID != "" && p.byInteraction[w.interactionID] == w {
		delete(p.byInteraction, w.interactionID)
	}
	p.mu.Unlock()
}

// OnHubEvent dispatches Hub web-publishing settlement notifications onto the port.
func (p *Port) OnHubEvent(event string, params []byte) bool {
	switch event {
	case assistantwire.EventArtifactDraftSettled:
		var ev assistantwire.ArtifactDraftSettledEvent
		if json.Unmarshal(params, &ev) == nil {
			p.OnDraftSettled(ev)
		}
		return true
	case assistantwire.EventArtifactStateSettled:
		var ev assistantwire.ArtifactStateSettledEvent
		if json.Unmarshal(params, &ev) == nil {
			p.OnStateSettled(ev)
		}
		return true
	default:
		return false
	}
}

// OnStateSettled receives Hub push notifications whenever a pending public-read state change
// is confirmed, declined, cancelled, or fails to apply, unblocking any waiting tool call.
func (p *Port) OnStateSettled(ev assistantwire.ArtifactStateSettledEvent) {
	if p == nil || (ev.PendingID == "" && ev.InteractionID == "") {
		return
	}
	p.mu.Lock()
	w := p.stateByPending[ev.PendingID]
	if w == nil && ev.InteractionID != "" {
		w = p.stateByInteraction[ev.InteractionID]
	}
	if w == nil && ev.PendingID != "" {
		if len(p.stateSettledEarly) > 64 {
			clear(p.stateSettledEarly)
		}
		p.stateSettledEarly[ev.PendingID] = ev
		p.mu.Unlock()
		return
	}
	var dismissID string
	if w != nil {
		dismissID = string(cmp.Or(ev.InteractionID, w.interactionID))
	}
	p.mu.Unlock()

	if w != nil {
		w.resolve(ev)
	}
	if dismissID != "" && p.host != nil {
		go p.host.DismissQuestion(context.Background(), dismissID)
	}
}

func (p *Port) registerStateWaiter(pendingID assistantwire.ArtifactStatePendingID, interactionID wireids.InteractionID) *stateWaiter {
	w := &stateWaiter{
		pendingID:     pendingID,
		interactionID: interactionID,
		done:          make(chan struct{}),
	}
	p.mu.Lock()
	if ev, ok := p.stateSettledEarly[pendingID]; ok {
		delete(p.stateSettledEarly, pendingID)
		w.resolve(ev)
	}
	p.stateByPending[pendingID] = w
	if interactionID != "" {
		p.stateByInteraction[interactionID] = w
	}
	p.mu.Unlock()
	return w
}

func (p *Port) unregisterStateWaiter(w *stateWaiter) {
	if w == nil {
		return
	}
	p.mu.Lock()
	if p.stateByPending[w.pendingID] == w {
		delete(p.stateByPending, w.pendingID)
	}
	if w.interactionID != "" && p.stateByInteraction[w.interactionID] == w {
		delete(p.stateByInteraction, w.interactionID)
	}
	p.mu.Unlock()
}

func (p *Port) resolveTargetMachine(ctx context.Context, callerMachine, query string) (string, error) {
	if query == "" {
		return p.host.CanonicalMachine(callerMachine), nil
	}
	phys := p.host.PhysicalDevices()
	if phys == nil {
		return "", fmt.Errorf("cannot resolve machine %q: physical devices unavailable", query)
	}
	raw := p.host.DeviceList(ctx)
	catalog := make([]devices.Summary, len(raw))
	for i, m := range raw {
		catalog[i] = devices.Summary{ID: m.ID, Name: m.Name, SSHHost: m.SSHHost, Home: m.Home, Online: m.Online}
	}
	id, name, ok := filetransfer.Target(phys, catalog, query)
	if !ok {
		return "", fmt.Errorf("no machine found matching %q", query)
	}
	if err := p.host.MachineTrust(ctx, id); err != nil {
		return "", fmt.Errorf("%s is not confirmed yet", name)
	}
	return id, nil
}

// Execute runs one web_publish tool call (publish, list, or withdraw).
func (p *Port) Execute(ctx context.Context, caller modapi.WebPublishCaller, req modapi.WebPublishRequest) (modapi.WebPublishResult, error) {
	resolved, err := p.checkCaller(ctx, caller)
	if err != nil {
		return modapi.WebPublishResult{}, err
	}
	if !req.Action.Valid() {
		return modapi.WebPublishResult{}, fmt.Errorf("web_publish: invalid action %q (use publish, list, withdraw, unpublish, state_list, state_get, state_set, state_delete, or guest_append)", req.Action)
	}
	if !req.NetworkLevel.Valid() {
		return modapi.WebPublishResult{}, fmt.Errorf("web_publish: invalid network_level %q (use offline, standard, or open)", req.NetworkLevel)
	}
	if !req.DownloadsPolicy.Valid() {
		return modapi.WebPublishResult{}, fmt.Errorf("web_publish: invalid downloads_policy %q (use allow or deny)", req.DownloadsPolicy)
	}

	hub := p.host.HubClient()
	if hub == nil {
		return modapi.WebPublishResult{}, errors.New("web_publish: hub connection does not support web publishing")
	}
	cfg, err := hub.ArtifactsConfig(ctx)
	if err != nil {
		return modapi.WebPublishResult{}, fmt.Errorf("web_publish: read hub configuration: %w", err)
	}
	if !cfg.Enabled {
		return modapi.WebPublishResult{}, errors.New("web_publish: web publishing is not configured on this hub")
	}

	action := req.Action
	if action == "" {
		action = modapi.WebPublishActionPublish
	}
	switch action {
	case modapi.WebPublishActionList:
		res, err := hub.ArtifactsConversationList(ctx, assistantwire.ArtifactConversationListParams{
			SourceKind:     resolved.SourceKind,
			MachineID:      wireids.MachineID(resolved.CanonMachine),
			ConversationID: wireids.ConversationID(resolved.SessionID),
		})
		if err != nil {
			return modapi.WebPublishResult{}, p.formatHubError(ctx, err)
		}
		return modapi.WebPublishResult{
			Status:    modapi.WebPublishOutcomeListed,
			Artifacts: res.Artifacts,
			Drafts:    res.Drafts,
		}, nil

	case modapi.WebPublishActionWithdraw:
		if strings.TrimSpace(string(req.DraftID)) == "" {
			return modapi.WebPublishResult{}, errors.New("web_publish: draft_id is required for action=withdraw")
		}
		res, err := hub.ArtifactsDraftWithdraw(ctx, assistantwire.ArtifactDraftWithdrawParams{
			DraftID:        req.DraftID,
			SourceKind:     resolved.SourceKind,
			MachineID:      wireids.MachineID(resolved.CanonMachine),
			ConversationID: wireids.ConversationID(resolved.SessionID),
		})
		if err != nil {
			return modapi.WebPublishResult{}, p.formatHubError(ctx, err)
		}
		p.mu.Lock()
		w := p.byDraft[req.DraftID]
		var dismissID string
		if w != nil {
			dismissID = string(w.interactionID)
		}
		p.mu.Unlock()
		if w != nil {
			w.resolve(assistantwire.ArtifactDraftSettledEvent{
				DraftID:       req.DraftID,
				InteractionID: w.interactionID,
				Status:        assistantwire.ArtifactDraftWithdrawn,
			})
		}
		if dismissID != "" {
			p.host.DismissQuestion(ctx, dismissID)
		}
		return modapi.WebPublishResult{
			Status:  modapi.WebPublishOutcomeWithdrawn,
			DraftID: res.DraftID,
		}, nil

	case modapi.WebPublishActionUnpublish:
		if resolved.SourceKind != assistantwire.ArtifactSourceAssistantTool || !resolved.Interactive {
			return modapi.WebPublishResult{}, errors.New("web_publish: only interactive owner assistant conversations may unpublish a live page")
		}
		if strings.TrimSpace(string(req.TargetArtifactID)) == "" {
			return modapi.WebPublishResult{}, errors.New("web_publish: target_artifact_id is required for action=unpublish")
		}
		res, err := hub.ArtifactsUnpublish(ctx, assistantwire.ArtifactUnpublishParams{
			ArtifactID:     req.TargetArtifactID,
			MachineID:      wireids.MachineID(resolved.CanonMachine),
			ConversationID: wireids.ConversationID(resolved.SessionID),
			Interactive:    resolved.Interactive,
			Reason:         strings.TrimSpace(req.Note),
		})
		if err != nil {
			return modapi.WebPublishResult{}, p.formatHubError(ctx, err)
		}
		msg := "Unpublished the page; its public link is now disabled."
		if !res.Unpublished {
			msg = "This page was already unpublished."
		}
		return modapi.WebPublishResult{
			Status:     modapi.WebPublishOutcomeUnpublished,
			ArtifactID: res.ArtifactID,
			Message:    msg,
		}, nil

	case modapi.WebPublishActionPublish:
		return p.executePublish(ctx, hub, cfg, caller, resolved, req)
	case modapi.WebPublishActionStateList:
		return p.executeStateList(ctx, hub, resolved, req)
	case modapi.WebPublishActionStateGet:
		return p.executeStateGet(ctx, hub, resolved, req)
	case modapi.WebPublishActionStateSet:
		return p.executeStateSet(ctx, hub, caller, resolved, req)
	case modapi.WebPublishActionStateDelete:
		return p.executeStateDelete(ctx, hub, resolved, req)
	case modapi.WebPublishActionGuestAppend:
		return p.executeGuestAppend(ctx, hub, resolved, req)
	default:
		return modapi.WebPublishResult{}, fmt.Errorf("web_publish: unsupported action %q", action)
	}
}

func (p *Port) executePublish(
	ctx context.Context,
	hub HubClient,
	cfg assistantwire.ArtifactBusConfig,
	caller modapi.WebPublishCaller,
	resolved resolvedCaller,
	req modapi.WebPublishRequest,
) (modapi.WebPublishResult, error) {
	sourceCount := 0
	if strings.TrimSpace(req.HTML) != "" {
		sourceCount++
	}
	if strings.TrimSpace(req.SourcePath) != "" {
		sourceCount++
	}
	if req.FromView != nil {
		sourceCount++
	}
	if sourceCount != 1 {
		return modapi.WebPublishResult{}, errors.New("web_publish: specify exactly one of html, source_path, or from_view")
	}
	if req.SuggestedExpiryDays != nil {
		switch *req.SuggestedExpiryDays {
		case 0, 1, 7, 30:
		default:
			return modapi.WebPublishResult{}, errors.New("web_publish: suggested_expiry_days must be 1, 7, 30, or 0 (long-term)")
		}
	}

	limits := limitsFromConfig(cfg)
	title := strings.TrimSpace(req.Title)
	summary := strings.TrimSpace(req.Summary)

	var rawFiles []bundleFile
	switch {
	case strings.TrimSpace(req.HTML) != "":
		rawFiles = []bundleFile{{
			path:  "index.html",
			bytes: wrapHTMLIfFragment(req.HTML, title),
		}}
	case req.FromView != nil:
		if resolved.SourceKind != assistantwire.ArtifactSourceAssistantTool {
			return modapi.WebPublishResult{}, errors.New("web_publish: from_view is only supported in assistant conversations")
		}
		if req.FromView.ID == "" || req.FromView.Version < 1 {
			return modapi.WebPublishResult{}, errors.New("web_publish: from_view requires id and positive version")
		}
		htmlBody, viewTitle, err := p.host.ReadViewHTML(ctx, string(caller.MachineID), resolved.SessionID, string(req.FromView.ID), req.FromView.Version)
		if err != nil {
			return modapi.WebPublishResult{}, err
		}
		if title == "" {
			title = strings.TrimSpace(viewTitle)
		}
		rawFiles = []bundleFile{{
			path:  "index.html",
			bytes: wrapHTMLIfFragment(htmlBody, title),
		}}
	default:
		isAssistant := resolved.SourceKind == assistantwire.ArtifactSourceAssistantTool
		execMachine := p.host.ExecutionMachine(ctx, string(caller.MachineID), resolved.SessionID, isAssistant)
		reqMachine := strings.TrimSpace(req.Machine)
		targetMachine, err := p.resolveTargetMachine(ctx, execMachine, reqMachine)
		if err != nil {
			return modapi.WebPublishResult{}, fmt.Errorf("web_publish: %w", err)
		}
		packCwd := ""
		if reqMachine == "" {
			packCwd = resolved.SessionCwd
		}
		files, fallbackName, err := p.readSourcePath(ctx, targetMachine, strings.TrimSpace(req.SourcePath), packCwd, limits)
		if err != nil {
			return modapi.WebPublishResult{}, fmt.Errorf("web_publish: %w", err)
		}
		if title == "" {
			title = strings.TrimSuffix(strings.TrimSuffix(fallbackName, ".zip"), ".html")
		}
		rawFiles = files
	}

	if title == "" && req.TargetArtifactID == "" {
		title = "Untitled page"
	}

	files, manifestEntries, err := prepareBundle(rawFiles, limits)
	if err != nil {
		return modapi.WebPublishResult{}, fmt.Errorf("web_publish: %w", err)
	}

	// Enforce outbound privacy confirmation for sensitive spaces before uploading any bytes to Hub.
	rawArgs, _ := json.Marshal(req)
	outboundTitle := cmp.Or(title, "Untitled page")
	if err := p.host.ConfirmOutboundOrErr(ctx, string(caller.MachineID), resolved.SessionID, "", "", assistantwire.ArtifactToolName, bundlePreviewText(outboundTitle, summary, files), "web_publish: "+outboundTitle, rawArgs, "nothing was published"); err != nil {
		return modapi.WebPublishResult{}, err
	}

	if err := uploadMissingBlobs(ctx, hub, files); err != nil {
		return modapi.WebPublishResult{}, fmt.Errorf("web_publish: %w", err)
	}

	submitRes, err := hub.ArtifactsDraftSubmit(ctx, assistantwire.ArtifactDraftSubmitParams{
		SourceKind:           resolved.SourceKind,
		MachineID:            wireids.MachineID(resolved.CanonMachine),
		SourceMachineName:    resolved.MachineName,
		ConversationID:       wireids.ConversationID(resolved.SessionID),
		SourceSessionTitle:   resolved.SessionTitle,
		SourceTodoID:         resolved.TodoID,
		SourceTodoTitle:      resolved.TodoTitle,
		Interactive:          resolved.Interactive,
		AllowAutoUpdateOptIn: resolved.Interactive,
		TargetArtifactID:     req.TargetArtifactID,
		Title:                title,
		Summary:              summary,
		NetworkLevel:         string(req.NetworkLevel),
		DownloadsPolicy:      req.DownloadsPolicy,
		SuggestedExpiryDays:  req.SuggestedExpiryDays,
		Note:                 strings.TrimSpace(req.Note),
		Files:                manifestEntries,
	})
	if err != nil {
		return modapi.WebPublishResult{}, p.formatHubError(ctx, err)
	}

	if submitRes.Status == assistantwire.ArtifactSubmitAutoUpdated {
		return modapi.WebPublishResult{
			Status:         modapi.WebPublishOutcomeAutoUpdated,
			ArtifactID:     submitRes.ArtifactID,
			Version:        submitRes.Version,
			URL:            submitRes.URL,
			AutoUpdate:     true,
			ExpiresAt:      submitRes.ExpiresAt,
			NetworkLevel:   submitRes.NetworkLevel,
			AllowDownloads: submitRes.AllowDownloads,
			Warnings:       submitRes.Warnings,
			Message:        "Updated the published page automatically.",
		}, nil
	}

	cardTitle := cmp.Or(strings.TrimSpace(submitRes.Title), title, "Untitled page")
	cardSummary := cmp.Or(strings.TrimSpace(submitRes.Summary), summary)
	card := buildConfirmCard(p.host.Lang(ctx), p.now(), resolved, cardTitle, cardSummary, req.TargetArtifactID, submitRes)
	ixID := wireids.InteractionID(card.interaction.ID)
	waiter := p.registerWaiter(submitRes.DraftID, ixID)
	defer p.unregisterWaiter(waiter)

	if err := hub.ArtifactsDraftBindCard(ctx, assistantwire.ArtifactDraftBindCardParams{
		DraftID:          submitRes.DraftID,
		ExpectedRevision: submitRes.Revision,
		InteractionID:    ixID,
		QuestionText:     card.questionText,
		PublishLabel:     card.publishLabel,
		PublishAutoLabel: card.publishAutoLabel,
		DeclineLabel:     card.declineLabel,
	}); err != nil {
		return modapi.WebPublishResult{}, fmt.Errorf("web_publish: bind confirmation card: %w", err)
	}

	resolution, askErr := p.host.AskQuestion(ctx, card.interaction)

	// Wait briefly for Hub's EventArtifactDraftSettled if AskQuestion finished with an answer
	// before the async bus notification arrived.
	settled, hasSettled := waiter.get()
	if !hasSettled && askErr == nil && !resolution.Cancel && !resolution.Dismiss {
		timer := time.NewTimer(settlementWaitGrace)
		select {
		case <-waiter.done:
			settled, hasSettled = waiter.get()
		case <-timer.C:
			settled, hasSettled = waiter.get()
		case <-ctx.Done():
		}
		timer.Stop()
	} else if !hasSettled {
		// Check once more non-blockingly in case settlement raced with cancel/dismiss.
		settled, hasSettled = waiter.get()
	}

	if hasSettled {
		switch settled.Status {
		case assistantwire.ArtifactDraftPublished:
			return modapi.WebPublishResult{
				Status:         modapi.WebPublishOutcomePublished,
				DraftID:        submitRes.DraftID,
				ArtifactID:     settled.ArtifactID,
				Version:        settled.Version,
				URL:            settled.URL,
				AutoUpdate:     settled.AutoUpdate,
				ExpiresAt:      settled.ExpiresAt,
				NetworkLevel:   submitRes.NetworkLevel,
				AllowDownloads: submitRes.AllowDownloads,
				FallbackReason: submitRes.FallbackReason,
				Warnings:       submitRes.Warnings,
				Message:        "Published after owner confirmation.",
			}, nil
		case assistantwire.ArtifactDraftWithdrawn:
			return modapi.WebPublishResult{
				Status:  modapi.WebPublishOutcomeWithdrawn,
				DraftID: submitRes.DraftID,
				Message: "Draft was withdrawn before publishing.",
			}, nil
		default:
			return modapi.WebPublishResult{
				Status:         modapi.WebPublishOutcomeDeclined,
				DraftID:        submitRes.DraftID,
				FallbackReason: submitRes.FallbackReason,
				Warnings:       submitRes.Warnings,
				Message:        "The owner chose not to publish this page.",
			}, nil
		}
	}

	// Never return a public URL when confirmation was cancelled, timed out, or not settled.
	return modapi.WebPublishResult{
		Status:         modapi.WebPublishOutcomeCancelled,
		DraftID:        submitRes.DraftID,
		FallbackReason: submitRes.FallbackReason,
		Warnings:       submitRes.Warnings,
		Message:        "Confirmation ended without publishing; no public page was created.",
	}, nil
}

func (p *Port) formatHubError(ctx context.Context, err error) error {
	var rpcErr *rpc.Error
	if errors.As(err, &rpcErr) && rpcErr.Code == "manager_owner_unbound" {
		return errors.New(i18n.T(p.host.Lang(ctx).Or(i18n.En), "artifacts.manager_owner_unbound"))
	}
	return fmt.Errorf("web_publish: %w", err)
}

func stateCallerOf(resolved resolvedCaller) assistantwire.ArtifactStateCaller {
	return assistantwire.ArtifactStateCaller{
		SourceKind:     resolved.SourceKind,
		MachineID:      wireids.MachineID(resolved.CanonMachine),
		ConversationID: wireids.ConversationID(resolved.SessionID),
		Interactive:    resolved.Interactive,
	}
}

func (p *Port) executeStateList(ctx context.Context, hub HubClient, resolved resolvedCaller, req modapi.WebPublishRequest) (modapi.WebPublishResult, error) {
	if strings.TrimSpace(string(req.TargetArtifactID)) == "" {
		return modapi.WebPublishResult{}, errors.New("web_publish: target_artifact_id is required for action=state_list")
	}
	if !req.Scope.Valid() {
		return modapi.WebPublishResult{}, errStateScope
	}
	if req.Limit < 0 {
		return modapi.WebPublishResult{}, errors.New("web_publish: limit must be non-negative")
	}
	res, err := hub.ArtifactsStateList(ctx, assistantwire.ArtifactStateListParams{
		ArtifactStateCaller: stateCallerOf(resolved),
		ArtifactID:          req.TargetArtifactID,
		Scope:               req.Scope,
		Prefix:              req.Prefix,
		Limit:               req.Limit,
		Cursor:              req.Cursor,
		IncludeValues:       req.IncludeValues,
	})
	if err != nil {
		return modapi.WebPublishResult{}, p.formatHubError(ctx, err)
	}
	return modapi.WebPublishResult{
		Status:     modapi.WebPublishOutcomeStateListed,
		DataTrust:  assistantwire.ArtifactStateDataTrust,
		ArtifactID: res.ArtifactID,
		Scope:      res.Scope,
		StateItems: res.Items,
		NextCursor: res.NextCursor,
	}, nil
}

func (p *Port) executeStateGet(ctx context.Context, hub HubClient, resolved resolvedCaller, req modapi.WebPublishRequest) (modapi.WebPublishResult, error) {
	if strings.TrimSpace(string(req.TargetArtifactID)) == "" {
		return modapi.WebPublishResult{}, errors.New("web_publish: target_artifact_id is required for action=state_get")
	}
	if !req.Scope.Valid() {
		return modapi.WebPublishResult{}, errStateScope
	}
	if strings.TrimSpace(req.Key) == "" {
		return modapi.WebPublishResult{}, errors.New("web_publish: key is required for action=state_get")
	}
	res, err := hub.ArtifactsStateGet(ctx, assistantwire.ArtifactStateGetParams{
		ArtifactStateCaller: stateCallerOf(resolved),
		ArtifactID:          req.TargetArtifactID,
		Scope:               req.Scope,
		Key:                 req.Key,
	})
	if err != nil {
		return modapi.WebPublishResult{}, p.formatHubError(ctx, err)
	}
	if !res.Found {
		return modapi.WebPublishResult{
			Status:     modapi.WebPublishOutcomeStateNotFound,
			DataTrust:  assistantwire.ArtifactStateDataTrust,
			ArtifactID: res.ArtifactID,
			Scope:      res.Scope,
		}, nil
	}
	return modapi.WebPublishResult{
		Status:     modapi.WebPublishOutcomeStateRead,
		DataTrust:  assistantwire.ArtifactStateDataTrust,
		ArtifactID: res.ArtifactID,
		Scope:      res.Scope,
		StateItem:  res.Item,
	}, nil
}

func (p *Port) executeStateSet(ctx context.Context, hub HubClient, caller modapi.WebPublishCaller, resolved resolvedCaller, req modapi.WebPublishRequest) (modapi.WebPublishResult, error) {
	if !resolved.Interactive {
		return modapi.WebPublishResult{}, errors.New("web_publish: scheduled routines and background supervision have read-only access to published page data")
	}
	if strings.TrimSpace(string(req.TargetArtifactID)) == "" {
		return modapi.WebPublishResult{}, errors.New("web_publish: target_artifact_id is required for action=state_set")
	}
	if !req.Scope.Valid() {
		return modapi.WebPublishResult{}, errStateScope
	}
	if req.Scope == assistantwire.ArtifactStateScopeGuestAppend {
		return modapi.WebPublishResult{}, errGuestAppendSet
	}
	if strings.TrimSpace(req.Key) == "" {
		return modapi.WebPublishResult{}, errors.New("web_publish: key is required for action=state_set")
	}
	if len(bytes.TrimSpace(req.Value)) == 0 {
		return modapi.WebPublishResult{}, errors.New("web_publish: value is required for action=state_set")
	}
	if req.IfMatch != nil && *req.IfMatch < 0 {
		return modapi.WebPublishResult{}, errors.New("web_publish: if_match must be non-negative")
	}
	if req.Scope == assistantwire.ArtifactStateScopePublicRead {
		rawArgs, _ := json.Marshal(req)
		if err := p.host.ConfirmOutboundOrErr(ctx, string(caller.MachineID), resolved.SessionID, "", "", assistantwire.ArtifactToolName, req.Key+"\n"+string(req.Value), "web_publish state_set: "+req.Key, rawArgs, "page public data was not changed"); err != nil {
			return modapi.WebPublishResult{}, err
		}
	}
	res, err := hub.ArtifactsStateSet(ctx, assistantwire.ArtifactStateSetParams{
		ArtifactStateCaller: stateCallerOf(resolved),
		ArtifactID:          req.TargetArtifactID,
		Scope:               req.Scope,
		Key:                 req.Key,
		Value:               req.Value,
		IfMatch:             req.IfMatch,
	})
	if err != nil {
		return modapi.WebPublishResult{}, p.formatHubError(ctx, err)
	}
	if res.Status == assistantwire.ArtifactStateStatusApplied {
		return modapi.WebPublishResult{
			Status:     modapi.WebPublishOutcomeStateWritten,
			DataTrust:  assistantwire.ArtifactStateDataTrust,
			ArtifactID: res.ArtifactID,
			Scope:      res.Scope,
			StateItem:  res.Item,
			Message:    "Updated the page's data.",
		}, nil
	}
	return p.confirmPublicStateWrite(ctx, hub, resolved, assistantwire.ArtifactStateOpSet, res.PendingID, res.ArtifactID, res.ArtifactTitle, res.Key, res.ValueBytes, res.ValuePreview)
}

func (p *Port) executeStateDelete(ctx context.Context, hub HubClient, resolved resolvedCaller, req modapi.WebPublishRequest) (modapi.WebPublishResult, error) {
	if !resolved.Interactive {
		return modapi.WebPublishResult{}, errors.New("web_publish: scheduled routines and background supervision have read-only access to published page data")
	}
	if strings.TrimSpace(string(req.TargetArtifactID)) == "" {
		return modapi.WebPublishResult{}, errors.New("web_publish: target_artifact_id is required for action=state_delete")
	}
	if !req.Scope.Valid() {
		return modapi.WebPublishResult{}, errStateScope
	}
	if strings.TrimSpace(req.Key) == "" {
		return modapi.WebPublishResult{}, errors.New("web_publish: key is required for action=state_delete")
	}
	if req.IfMatch != nil && *req.IfMatch < 0 {
		return modapi.WebPublishResult{}, errors.New("web_publish: if_match must be non-negative")
	}
	res, err := hub.ArtifactsStateDelete(ctx, assistantwire.ArtifactStateDeleteParams{
		ArtifactStateCaller: stateCallerOf(resolved),
		ArtifactID:          req.TargetArtifactID,
		Scope:               req.Scope,
		Key:                 req.Key,
		IfMatch:             req.IfMatch,
	})
	if err != nil {
		return modapi.WebPublishResult{}, p.formatHubError(ctx, err)
	}
	if res.Status == assistantwire.ArtifactStateStatusApplied {
		if !res.Deleted {
			return modapi.WebPublishResult{
				Status:     modapi.WebPublishOutcomeStateNotFound,
				DataTrust:  assistantwire.ArtifactStateDataTrust,
				ArtifactID: res.ArtifactID,
				Scope:      res.Scope,
				Message:    "The key was not present in the page's data.",
			}, nil
		}
		return modapi.WebPublishResult{
			Status:     modapi.WebPublishOutcomeStateDeleted,
			DataTrust:  assistantwire.ArtifactStateDataTrust,
			ArtifactID: res.ArtifactID,
			Scope:      res.Scope,
			Message:    "Deleted the key from the page's data.",
		}, nil
	}
	return p.confirmPublicStateWrite(ctx, hub, resolved, assistantwire.ArtifactStateOpDelete, res.PendingID, res.ArtifactID, res.ArtifactTitle, res.Key, 0, "")
}

func (p *Port) confirmPublicStateWrite(
	ctx context.Context,
	hub HubClient,
	resolved resolvedCaller,
	op assistantwire.ArtifactStateOp,
	pendingID assistantwire.ArtifactStatePendingID,
	artifactID assistantwire.ArtifactID,
	title, key string,
	valueBytes int,
	valuePreview string,
) (modapi.WebPublishResult, error) {
	if pendingID == "" {
		return modapi.WebPublishResult{}, errors.New("web_publish: missing pending confirmation identifier for public page data change")
	}
	card := buildStateConfirmCard(p.host.Lang(ctx), p.now(), resolved, op, pendingID, artifactID, title, key, valueBytes, valuePreview)
	settled, hasSettled, err := p.awaitStateConfirmation(ctx, hub, pendingID, card)
	if err != nil {
		return modapi.WebPublishResult{}, err
	}
	if hasSettled {
		switch settled.Status {
		case assistantwire.ArtifactStateSettledApplied:
			if op == assistantwire.ArtifactStateOpDelete {
				if !settled.Deleted {
					return modapi.WebPublishResult{
						Status:     modapi.WebPublishOutcomeStateNotFound,
						DataTrust:  assistantwire.ArtifactStateDataTrust,
						ArtifactID: artifactID,
						Scope:      assistantwire.ArtifactStateScopePublicRead,
						Message:    "The key was not present in the page's public data.",
					}, nil
				}
				return modapi.WebPublishResult{
					Status:     modapi.WebPublishOutcomeStateDeleted,
					DataTrust:  assistantwire.ArtifactStateDataTrust,
					ArtifactID: artifactID,
					Scope:      assistantwire.ArtifactStateScopePublicRead,
					Message:    "Deleted the key from the page's public data after owner confirmation.",
				}, nil
			}
			return modapi.WebPublishResult{
				Status:     modapi.WebPublishOutcomeStateWritten,
				DataTrust:  assistantwire.ArtifactStateDataTrust,
				ArtifactID: artifactID,
				Scope:      assistantwire.ArtifactStateScopePublicRead,
				StateItem:  settled.Item,
				Message:    "Updated the page's public data after owner confirmation.",
			}, nil
		case assistantwire.ArtifactStateSettledDeclined:
			return modapi.WebPublishResult{
				Status:     modapi.WebPublishOutcomeDeclined,
				ArtifactID: artifactID,
				Scope:      assistantwire.ArtifactStateScopePublicRead,
				Message:    "The owner chose not to change the page's public data.",
			}, nil
		case assistantwire.ArtifactStateSettledFailed:
			code := cmp.Or(settled.ErrorCode, "unavailable")
			msg := cmp.Or(settled.ErrorMessage, "could not apply public page data change")
			return modapi.WebPublishResult{}, p.formatHubError(ctx, &rpc.Error{Code: code, Message: msg})
		default:
			return modapi.WebPublishResult{
				Status:     modapi.WebPublishOutcomeCancelled,
				ArtifactID: artifactID,
				Scope:      assistantwire.ArtifactStateScopePublicRead,
				Message:    "Confirmation ended without changing the page's public data.",
			}, nil
		}
	}

	return modapi.WebPublishResult{
		Status:     modapi.WebPublishOutcomeCancelled,
		ArtifactID: artifactID,
		Scope:      assistantwire.ArtifactStateScopePublicRead,
		Message:    "Confirmation ended without changing the page's public data.",
	}, nil
}

// awaitStateConfirmation binds card to the hub's pending change, asks the owner, and returns the settled outcome.
// When nothing settled (cancelled, dismissed, timed out), it cancels the pending change on the hub, so a late answer
// can never apply it, and dismisses the card.
func (p *Port) awaitStateConfirmation(ctx context.Context, hub HubClient, pendingID assistantwire.ArtifactStatePendingID, card stateConfirmCardSpec) (assistantwire.ArtifactStateSettledEvent, bool, error) {
	ixID := wireids.InteractionID(card.interaction.ID)
	waiter := p.registerStateWaiter(pendingID, ixID)
	defer p.unregisterStateWaiter(waiter)
	cancelPending := func() {
		cancelCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = hub.ArtifactsStateCancel(cancelCtx, assistantwire.ArtifactStateCancelParams{PendingID: pendingID})
		cancel()
	}
	if err := hub.ArtifactsStateBindCard(ctx, assistantwire.ArtifactStateBindCardParams{
		PendingID:     pendingID,
		InteractionID: ixID,
		QuestionText:  card.questionText,
		ConfirmLabel:  card.confirmLabel,
		DeclineLabel:  card.declineLabel,
	}); err != nil {
		cancelPending()
		return assistantwire.ArtifactStateSettledEvent{}, false, fmt.Errorf("web_publish: bind confirmation card: %w", err)
	}

	resolution, askErr := p.host.AskQuestion(ctx, card.interaction)

	settled, hasSettled := waiter.get()
	if !hasSettled && askErr == nil && !resolution.Cancel && !resolution.Dismiss {
		timer := time.NewTimer(settlementWaitGrace)
		select {
		case <-waiter.done:
			settled, hasSettled = waiter.get()
		case <-timer.C:
			settled, hasSettled = waiter.get()
		case <-ctx.Done():
		}
		timer.Stop()
	} else if !hasSettled {
		settled, hasSettled = waiter.get()
	}
	if !hasSettled {
		cancelPending()
		p.host.DismissQuestion(context.Background(), string(ixID))
	}
	return settled, hasSettled, nil
}
