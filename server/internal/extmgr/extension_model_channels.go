package extmgr

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// modelChannelChangedWait coalesces rapid model_channel.changed notifications per extension runtime.
// Tests may shorten this duration.
var modelChannelChangedWait = 2 * time.Second

// modelChannelDescribeTimeout bounds one model_channel.describe RPC call.
var modelChannelDescribeTimeout = extwire.ModelChannelDescribeTimeout

// modelChannelReadyWait bounds how long a lifecycle sync waits for a freshly started dynamic process before syncing.
var modelChannelReadyWait = 3 * time.Second

type modelChannelDebouncer struct {
	mu      sync.Mutex
	pending map[string]string // contribution -> latest reason
	timer   *time.Timer
	retired bool
	warned  bool
}

func (d *modelChannelDebouncer) retire() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.retired = true
	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}
	d.pending = nil
}

func extensionHasModelChannels(p *extension.Extension) bool {
	return p != nil && p.Manifest != nil && len(p.Manifest.ModelChannels()) > 0
}

func extensionHasAnyModelChannels(p *extension.Extension) bool {
	if p == nil {
		return false
	}
	if p.Manifest != nil && len(p.Manifest.ModelChannels()) > 0 {
		return true
	}
	return p.Full != nil && len(p.Full.ModelChannels()) > 0
}

// modelChannels returns declared model_channels contributions (optionally scoped by extension/contribution) and,
// when requested, describes each live channel via manifest (static) or model_channel.describe RPC (dynamic).
func (ps *extensions) modelChannels(ctx context.Context, params assistantwire.PluginsModelChannelsParams) assistantwire.PluginsModelChannelsResult {
	out := assistantwire.PluginsModelChannelsResult{Channels: []assistantwire.ExtensionModelChannelDescriptor{}}
	if ps == nil || ps.reg == nil {
		return out
	}
	filterExt := strings.TrimSpace(params.Extension.String())
	filterContrib := strings.TrimSpace(params.Contribution.String())

	var list []*extension.Extension
	if filterExt != "" {
		p := ps.reg.Get(filterExt)
		if p == nil {
			out.Channels = append(out.Channels, assistantwire.ExtensionModelChannelDescriptor{
				Extension:    wireids.ExtensionID(filterExt),
				Contribution: proto.ChannelContributionID(filterContrib),
				Availability: assistantwire.ExtensionChannelRemoved,
				Detail:       "extension is not installed",
			})
			return out
		}
		list = []*extension.Extension{p}
	} else {
		list = ps.reg.List()
	}

	for _, p := range list {
		items := p.Manifest.ModelChannels()
		if len(items) == 0 && filterExt != "" && p.Full != nil {
			// Contribution may have been disabled individually; report disabled so live channel enters cached_degraded.
			for _, fullItem := range p.Full.ModelChannels() {
				if filterContrib != "" && fullItem.ID.String() != filterContrib {
					continue
				}
				out.Channels = append(out.Channels, buildModelChannelDescriptor(p, fullItem, assistantwire.ExtensionChannelDisabled, "contribution disabled", nil))
			}
			continue
		}
		for _, it := range items {
			if filterContrib != "" && it.ID.String() != filterContrib {
				continue
			}
			desc := ps.describeOneModelChannel(ctx, p, it, params)
			out.Channels = append(out.Channels, desc)
		}
	}
	return out
}

func buildModelChannelDescriptor(
	p *extension.Extension,
	it extension.ModelChannelItem,
	avail assistantwire.ExtensionChannelAvailability,
	detail string,
	spec *assistantwire.ExtensionChannelSpec,
) assistantwire.ExtensionModelChannelDescriptor {
	protocols := make([]proto.WireProtocol, 0, len(it.Protocols))
	for _, pr := range it.Protocols {
		protocols = append(protocols, proto.WireProtocol(pr))
	}
	var cred *wire.ModelChannelCredential
	if it.Credential != nil {
		c := *it.Credential
		cred = &c
	}
	return assistantwire.ExtensionModelChannelDescriptor{
		Extension:          wireids.ExtensionID(p.Record.ID),
		Version:            p.Record.Version,
		Contribution:       proto.ChannelContributionID(it.ID.String()),
		Name:               it.Name,
		Description:        it.Description,
		DefaultChannelName: it.DefaultChannelName,
		Dynamic:            it.Dynamic,
		Protocols:          protocols,
		SupportsDirectAPI:  it.SupportsDirectAPI,
		Credential:         cred,
		ConfigKeys:         slices.Clone(it.ConfigKeys),
		AdoptLaunchers:     slices.Clone(it.AdoptLaunchers),
		Availability:       avail,
		Detail:             sanitizeChannelDetail(detail),
		Spec:               spec,
	}
}

func (ps *extensions) describeOneModelChannel(
	ctx context.Context,
	p *extension.Extension,
	it extension.ModelChannelItem,
	params assistantwire.PluginsModelChannelsParams,
) assistantwire.ExtensionModelChannelDescriptor {
	if !p.Record.Enabled {
		return buildModelChannelDescriptor(p, it, assistantwire.ExtensionChannelDisabled, "extension disabled", nil)
	}
	if p.Problem != "" {
		return buildModelChannelDescriptor(p, it, assistantwire.ExtensionChannelInvalidSpec, p.Problem, nil)
	}
	if missing := ps.reg.Missing(ctx, p); len(missing) > 0 {
		return buildModelChannelDescriptor(p, it, assistantwire.ExtensionChannelUnconfigured, "missing settings: "+strings.Join(missing, ", "), nil)
	}
	if !params.IncludeSpecs {
		return buildModelChannelDescriptor(p, it, assistantwire.ExtensionChannelAvailable, "", nil)
	}
	key := p.Record.ID + "/" + it.ID.String()
	knownETag := params.KnownETags[key]
	if !it.Dynamic {
		spec := staticModelChannelSpec(p, it)
		if knownETag != "" && spec.ETag == knownETag {
			return buildModelChannelDescriptor(p, it, assistantwire.ExtensionChannelUnchanged, "", nil)
		}
		return buildModelChannelDescriptor(p, it, assistantwire.ExtensionChannelAvailable, "", &spec)
	}
	hp := ps.get(p.Record.ID)
	if hp == nil {
		return buildModelChannelDescriptor(p, it, assistantwire.ExtensionChannelStopped, "extension runtime not started", nil)
	}
	if hp.proc == nil {
		switch hp.status {
		case extensionDisabled:
			return buildModelChannelDescriptor(p, it, assistantwire.ExtensionChannelDisabled, "extension disabled", nil)
		case extensionNeedsSetup:
			return buildModelChannelDescriptor(p, it, assistantwire.ExtensionChannelUnconfigured, errText(hp.err, ps.h.contextLang(ctx)), nil)
		case host.StateError:
			return buildModelChannelDescriptor(p, it, assistantwire.ExtensionChannelCrashed, errText(hp.err, ps.h.contextLang(ctx)), nil)
		default:
			return buildModelChannelDescriptor(p, it, assistantwire.ExtensionChannelStopped, errText(hp.err, ps.h.contextLang(ctx)), nil)
		}
	}
	state, why := hp.proc.Status()
	if state == host.StateError {
		return buildModelChannelDescriptor(p, it, assistantwire.ExtensionChannelCrashed, cmp.Or(why, "extension process exited"), nil)
	}
	if state == host.StateStopped && !hp.proc.Spec().OnCall {
		return buildModelChannelDescriptor(p, it, assistantwire.ExtensionChannelStopped, cmp.Or(why, "extension process stopped"), nil)
	}

	cctx, cancel := context.WithTimeout(ctx, modelChannelDescribeTimeout)
	defer cancel()
	req := wire.ModelChannelDescribeParams{
		Contribution: it.ID,
		Channel:      cmp.Or(params.Channel, it.DefaultChannelName, it.ID.String()),
		KnownEtag:    knownETag,
	}
	raw, err := buswire.Call(cctx, hp.proc, extwire.ModelChannelDescribeRawMethod, req)
	if err != nil {
		return buildModelChannelDescriptor(p, it, classifyDescribeError(cctx, err), err.Error(), nil)
	}
	if len(raw) > extwire.ModelChannelDescribeMaxBytes {
		return buildModelChannelDescriptor(p, it, assistantwire.ExtensionChannelInvalidSpec,
			fmt.Sprintf("model_channel.describe response exceeds %d bytes", extwire.ModelChannelDescribeMaxBytes), nil)
	}
	var spec wire.ModelChannelSpec
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&spec); err != nil {
		return buildModelChannelDescriptor(p, it, assistantwire.ExtensionChannelInvalidSpec, "invalid model_channel.describe payload: "+err.Error(), nil)
	}
	if !spec.State.Valid() {
		return buildModelChannelDescriptor(p, it, assistantwire.ExtensionChannelInvalidSpec, fmt.Sprintf("invalid model_channel.describe state %q", spec.State), nil)
	}
	switch spec.State {
	case wire.ModelChannelSpecStateUnconfigured:
		return buildModelChannelDescriptor(p, it, assistantwire.ExtensionChannelUnconfigured, "extension channel is not configured", nil)
	case wire.ModelChannelSpecStateUnchanged:
		return buildModelChannelDescriptor(p, it, assistantwire.ExtensionChannelUnchanged, "", nil)
	case wire.ModelChannelSpecStateReady:
		converted := convertWireModelChannelSpec(it, spec)
		return buildModelChannelDescriptor(p, it, assistantwire.ExtensionChannelAvailable, "", &converted)
	default:
		return buildModelChannelDescriptor(p, it, assistantwire.ExtensionChannelInvalidSpec, "unsupported spec state", nil)
	}
}

func classifyDescribeError(ctx context.Context, err error) assistantwire.ExtensionChannelAvailability {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return assistantwire.ExtensionChannelRPCTimeout
	}
	if errors.Is(err, host.ErrNotRunning) {
		return assistantwire.ExtensionChannelStopped
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		if re.Code == "timeout" {
			return assistantwire.ExtensionChannelRPCTimeout
		}
		if re.Code == extension.CodeUnknownMethod || re.Code == extension.CodeNoContribution || re.Code == extension.CodeUnsupported {
			return assistantwire.ExtensionChannelInvalidSpec
		}
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "timeout") || strings.Contains(lower, "deadline exceeded") {
		return assistantwire.ExtensionChannelRPCTimeout
	}
	if strings.Contains(lower, "not running") || strings.Contains(lower, "closed") || strings.Contains(lower, "eof") {
		return assistantwire.ExtensionChannelCrashed
	}
	return assistantwire.ExtensionChannelInvalidSpec
}

func staticModelChannelSpec(p *extension.Extension, it extension.ModelChannelItem) assistantwire.ExtensionChannelSpec {
	endpoints := make([]proto.ChannelEndpoint, 0, len(it.Protocols))
	if len(it.Endpoints) > 0 {
		for _, ep := range it.Endpoints {
			endpoints = append(endpoints, proto.ChannelEndpoint{
				Protocol: proto.WireProtocol(ep.Protocol),
				BaseURL:  strings.TrimSpace(ep.BaseURL),
				API:      ep.API,
			})
		}
	} else {
		for _, pr := range it.Protocols {
			ep := proto.ChannelEndpoint{Protocol: proto.WireProtocol(pr)}
			if it.SupportsDirectAPI && pr == wire.ModelChannelProtocolAnthropicMessages {
				ep.API = true
			}
			endpoints = append(endpoints, ep)
		}
	}
	models := make([]proto.ChannelModel, 0, len(it.Models))
	for _, m := range it.Models {
		models = append(models, proto.ChannelModel{Canonical: m.ID, Name: m.Name})
	}
	auth := ""
	if it.Credential != nil {
		auth = it.Credential.Auth
	}
	spec := assistantwire.ExtensionChannelSpec{
		DisplayName: it.Name,
		BaseURL:     strings.TrimSpace(it.BaseURL),
		Auth:        auth,
		Endpoints:   endpoints,
		Models:      models,
		ModelPolicy: &proto.ModelPolicy{Mode: proto.ModelPolicyPassthrough},
	}
	raw, _ := json.Marshal(struct {
		Version string                             `json:"v"`
		Spec    assistantwire.ExtensionChannelSpec `json:"s"`
	}{Version: p.Record.Version, Spec: spec})
	sum := sha256.Sum256(raw)
	spec.ETag = "sha256:" + hex.EncodeToString(sum[:16])
	return spec
}

func convertWireModelChannelSpec(it extension.ModelChannelItem, in wire.ModelChannelSpec) assistantwire.ExtensionChannelSpec {
	endpoints := make([]proto.ChannelEndpoint, 0, len(in.Endpoints))
	for _, ep := range in.Endpoints {
		endpoints = append(endpoints, proto.ChannelEndpoint{
			Protocol: proto.WireProtocol(ep.Protocol),
			BaseURL:  strings.TrimSpace(ep.BaseURL),
			API:      ep.API,
		})
	}
	var policy *proto.ModelPolicy
	if in.ModelPolicy != nil {
		p := proto.ModelPolicy{Mode: proto.ModelPolicyMode(in.ModelPolicy.Mode)}
		if in.ModelPolicy.Discover != nil {
			p.Discover = &proto.ModelDiscover{
				Path:     strings.TrimSpace(in.ModelPolicy.Discover.Path),
				Protocol: proto.WireProtocol(in.ModelPolicy.Discover.Protocol),
				Refresh:  strings.TrimSpace(in.ModelPolicy.Discover.Refresh),
			}
		}
		policy = &p
	}
	models := make([]proto.ChannelModel, 0, len(in.Models))
	for _, m := range in.Models {
		cm := proto.ChannelModel{
			Canonical:       strings.TrimSpace(m.Canonical),
			Name:            strings.TrimSpace(m.Name),
			Efforts:         slices.Clone(m.Efforts),
			DefaultEffort:   strings.TrimSpace(m.DefaultEffort),
			ContextWindow:   m.ContextWindow,
			MaxOutputTokens: m.MaxOutputTokens,
			Family:          strings.TrimSpace(m.Family),
			QuotaPool:       strings.TrimSpace(m.QuotaPool),
		}
		if m.Caps != nil {
			cm.Caps = &proto.ModelCaps{
				Tools:        m.Caps.Tools,
				Thinking:     m.Caps.Thinking,
				ThinkingText: m.Caps.ThinkingText,
				Images:       m.Caps.Images,
			}
		}
		if m.EffortWire != nil {
			ew := &proto.EffortWire{Via: proto.EffortVia(m.EffortWire.Via)}
			if len(m.EffortWire.Map) > 0 {
				ew.Map = make(map[string]string, len(m.EffortWire.Map))
				for k, v := range m.EffortWire.Map {
					ew.Map[k] = v
				}
			}
			cm.EffortWire = ew
		}
		if len(m.Edges) > 0 {
			cm.Edges = make([]proto.ChannelEdge, 0, len(m.Edges))
			for _, e := range m.Edges {
				cm.Edges = append(cm.Edges, proto.ChannelEdge{
					Protocol:  proto.WireProtocol(e.Protocol),
					Tier:      proto.EdgeTier(e.Tier),
					WireModel: strings.TrimSpace(e.WireModel),
					EffortVia: proto.EffortVia(e.EffortVia),
					Warnings:  slices.Clone(e.Warnings),
				})
			}
		}
		models = append(models, cm)
	}
	var quota *proto.ChannelQuota
	if in.Quota != nil {
		quota = &proto.ChannelQuota{
			Source:   strings.TrimSpace(in.Quota.Source),
			Provider: strings.TrimSpace(in.Quota.Provider),
		}
	}
	aliases := make([]assistantwire.ExtensionChannelDefaultAlias, 0, len(in.DefaultAliases))
	for _, a := range in.DefaultAliases {
		aliases = append(aliases, assistantwire.ExtensionChannelDefaultAlias{
			Runtime:       strings.TrimSpace(a.Runtime),
			API:           strings.TrimSpace(a.API),
			Name:          strings.TrimSpace(a.Name),
			Model:         strings.TrimSpace(a.Model),
			Effort:        strings.TrimSpace(a.Effort),
			SmallModel:    strings.TrimSpace(a.SmallModel),
			CompactWindow: a.CompactWindow,
			Args:          slices.Clone(a.Args),
		})
	}
	auth := strings.TrimSpace(in.Auth)
	if auth == "" && it.Credential != nil {
		auth = it.Credential.Auth
	}
	return assistantwire.ExtensionChannelSpec{
		ETag:           strings.TrimSpace(in.Etag),
		DisplayName:    cmp.Or(strings.TrimSpace(in.DisplayName), it.Name),
		BaseURL:        strings.TrimSpace(in.BaseURL),
		Auth:           auth,
		Endpoints:      endpoints,
		ModelPolicy:    policy,
		Models:         models,
		Quota:          quota,
		DefaultAliases: aliases,
	}
}

func sanitizeChannelDetail(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	for _, marker := range []string{"Bearer ", "bearer ", "x-api-key:", "X-Api-Key:", "sk-"} {
		if idx := strings.Index(s, marker); idx >= 0 {
			s = strings.TrimSpace(s[:idx]) + " [redacted]"
		}
	}
	runes := []rune(s)
	if len(runes) > 200 {
		return string(runes[:199]) + "…"
	}
	return s
}

// modelChannelChangedEvent handles an extension's model_channel.changed notification with debouncing.
func (ps *extensions) modelChannelChangedEvent(hp *hubExtension, p *extension.Extension, params json.RawMessage) {
	var ev wire.ModelChannelChangedEvent
	if len(params) > 0 && json.Unmarshal(params, &ev) != nil {
		return
	}
	contrib := strings.TrimSpace(ev.Contribution.String())
	if contrib != "" {
		matches := func(it extension.ModelChannelItem) bool { return it.ID.String() == contrib }
		if !slices.ContainsFunc(p.Manifest.ModelChannels(), matches) {
			d := &hp.modelChannel
			d.mu.Lock()
			if !d.warned && (p.Full == nil || !slices.ContainsFunc(p.Full.ModelChannels(), matches)) {
				d.warned = true
				ps.logf("extension %s: model_channel.changed for %q, which it does not have: dropped", p.Record.ID, contrib)
			}
			d.mu.Unlock()
			return
		}
	} else if !extensionHasModelChannels(p) {
		return
	}
	d := &hp.modelChannel
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.retired {
		return
	}
	if d.pending == nil {
		d.pending = map[string]string{}
	}
	d.pending[contrib] = strings.TrimSpace(ev.Reason)
	if d.timer != nil {
		d.timer.Reset(modelChannelChangedWait)
		return
	}
	d.timer = time.AfterFunc(modelChannelChangedWait, func() {
		ps.flushModelChannelChanged(hp, p)
	})
}

func (ps *extensions) flushModelChannelChanged(hp *hubExtension, p *extension.Extension) {
	id := p.Record.ID
	d := &hp.modelChannel
	d.mu.Lock()
	pending := d.pending
	d.pending, d.timer = nil, nil
	retired := d.retired
	d.mu.Unlock()
	if retired || ps.h == nil || len(pending) == 0 || ps.runtimeAt(id) != hp || !sameExtensionRevision(ps.reg.SnapshotExact(id), p) {
		return
	}
	ctx := ps.runtimeContext(nil)
	if reason, all := pending[""]; all {
		ps.h.notifyModelChannelsChanged(ctx, id, "", assistantwire.ExtensionChannelEventChanged, reason)
		return
	}
	for contrib, reason := range pending {
		ps.h.notifyModelChannelsChanged(ctx, id, contrib, assistantwire.ExtensionChannelEventChanged, reason)
	}
}

func mapExtensionChangeEvent(kind string) assistantwire.ExtensionChannelLifecycleEvent {
	switch kind {
	case "installed":
		return assistantwire.ExtensionChannelEventInstalled
	case "upgraded":
		return assistantwire.ExtensionChannelEventUpgraded
	case "rolled_back":
		return assistantwire.ExtensionChannelEventRolledBack
	case "enabled":
		return assistantwire.ExtensionChannelEventEnabled
	case "disabled":
		return assistantwire.ExtensionChannelEventDisabled
	case "removed":
		return assistantwire.ExtensionChannelEventRemoved
	case "config":
		return assistantwire.ExtensionChannelEventSettings
	default:
		return assistantwire.ExtensionChannelEventChanged
	}
}

// notifyModelChannelsLifecycle bridges extension install/upgrade/rollback/enable/disable/remove/settings changes to assistant.
func (ps *extensions) notifyModelChannelsLifecycle(ctx context.Context, c extension.Change, current *extension.Extension, hp *hubExtension) {
	if ps.h == nil || (!extensionHasAnyModelChannels(c.Old) && !extensionHasAnyModelChannels(current)) {
		return
	}
	ev := mapExtensionChangeEvent(c.Kind)
	id := c.ID
	if c.Old != nil && c.Old.Record.ID != id && extensionHasAnyModelChannels(c.Old) {
		oldID := c.Old.Record.ID
		go ps.h.notifyModelChannelsChanged(ctx, oldID, "", assistantwire.ExtensionChannelEventRemoved, "extension renamed")
	}
	go func() {
		if hp != nil && hp.proc != nil && ev != assistantwire.ExtensionChannelEventDisabled && ev != assistantwire.ExtensionChannelEventRemoved {
			wctx, cancel := context.WithTimeout(ctx, modelChannelReadyWait)
			_ = hp.proc.Wait(wctx)
			cancel()
		}
		ps.h.notifyModelChannelsChanged(ctx, id, "", ev, "")
	}()
}

// notifyModelChannelsProcessState bridges process recovery (StateRunning) and crashes/stops to assistant.
func (ps *extensions) notifyModelChannelsProcessState(id string, hp *hubExtension, p *extension.Extension, ev assistantwire.ExtensionChannelLifecycleEvent, detail string) {
	if ps.h == nil || !extensionHasAnyModelChannels(p) {
		return
	}
	if ps.runtimeAt(id) != hp || !sameExtensionRevision(ps.reg.SnapshotExact(id), p) {
		return
	}
	ctx := ps.runtimeContext(nil)
	go ps.h.notifyModelChannelsChanged(ctx, id, "", ev, sanitizeChannelDetail(detail))
}
