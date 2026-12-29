package outboundhooks

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/outboundhookwire"
)

// processCaller is the subset of a running extension process the adapter needs.
// *host.Proc satisfies it; tests inject a scripted caller.
type processCaller interface {
	Call(ctx context.Context, method string, params, out any) error
}

// Providers returns one provider per enabled, healthy installation with an
// outbound contribution whose process is currently running. processOf resolves
// the live process by public id; the manager passes a closure over its runtime
// map. The source re-resolves the process on every prepare snapshot, so a
// restarted or replaced installation never leaves a cross-installation handle
// or mapping cached.
func Providers(
	snapshots []*extension.Extension,
	processOf func(id string) (caller interface {
		Call(ctx context.Context, method string, params, out any) error
	}, ok bool),
) []outboundhookwire.Provider {
	if processOf == nil {
		return nil
	}
	providers := make([]outboundhookwire.Provider, 0, len(snapshots))
	for _, ext := range snapshots {
		if ext == nil || ext.Manifest == nil {
			continue
		}
		items := ext.OutboundItems()
		if len(items) == 0 {
			continue
		}
		caller, ok := processOf(ext.Record.ID)
		if !ok || caller == nil {
			continue
		}
		providers = append(providers, &outboundProvider{
			id:     ext.Record.ID,
			caller: caller,
			items:  items,
		})
	}
	return providers
}

// outboundProvider adapts one running extension that declares an active
// contributes.outbound item to the Core-neutral Provider. It is a thin
// translation layer: the extension speaks the generated extension wire while
// the dispatcher speaks outboundhookwire. A failed or out-of-contract call is
// returned as an error and the bounded dispatcher fails open. Result and
// request text are never logged here.
//
// items is the effective outbound declaration snapshot of the installation
// backing the live process for this provider instance.
type outboundProvider struct {
	id     string
	caller processCaller
	items  []wire.OutboundItem
}

func (p *outboundProvider) ID() string { return p.id }

func (p *outboundProvider) Prepare(ctx context.Context, req outboundhookwire.PrepareRequest) (outboundhookwire.PrepareResult, error) {
	params := toWireOutboundPrepare(req)
	var raw json.RawMessage
	if err := p.caller.Call(ctx, "outbound.prepare", params, &raw); err != nil {
		return outboundhookwire.PrepareResult{}, err
	}
	// The schema owns the bounds (text length, annotation/guard counts and
	// severities); reject anything that violates them so an over-large or
	// malformed candidate never reaches adoption.
	if err := wire.ValidateJSON("OutboundPrepareResult", raw); err != nil {
		return outboundhookwire.PrepareResult{}, err
	}
	var res wire.OutboundPrepareResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return outboundhookwire.PrepareResult{}, err
	}
	return fromWireOutboundPrepare(res, req.Surface, p.items), nil
}

func (p *outboundProvider) Observe(ctx context.Context, ev outboundhookwire.ObserveEvent) error {
	params := wire.OutboundObserveParams{
		Surface:     string(ev.Surface),
		Kind:        string(ev.Kind),
		Channel:     string(ev.Channel),
		AccountHash: ev.AccountHash,
		DocRef:      ev.DocRef,
		Timestamp:   ev.Timestamp,
	}
	var raw json.RawMessage
	return p.caller.Call(ctx, "outbound.observe", params, &raw)
}

func toWireOutboundPrepare(req outboundhookwire.PrepareRequest) wire.OutboundPrepareParams {
	p := wire.OutboundPrepareParams{
		Surface:        string(req.Surface),
		Purpose:        string(req.Purpose),
		Channel:        string(req.Channel),
		Origin:         string(req.Origin),
		Audience:       string(req.Audience),
		PrivacyScope:   string(req.PrivacyScope),
		Text:           req.Text,
		Ask:            req.Ask,
		Lang:           req.Lang,
		RecipientCount: req.RecipientCount,
		IsGroup:        req.IsGroup,
		Slots:          make([]wire.OutboundSlot, 0, len(req.Slots)),
		AnnotationsIn:  make([]wire.OutboundAnnotation, 0, len(req.AnnotationsIn)),
	}
	for _, slot := range req.Slots {
		p.Slots = append(p.Slots, wire.OutboundSlot{
			ID:    string(slot.ID),
			Kind:  string(slot.Kind),
			Label: slot.Label,
		})
	}
	for _, a := range req.AnnotationsIn {
		p.AnnotationsIn = append(p.AnnotationsIn, wire.OutboundAnnotation{
			Code:     a.Code,
			Severity: string(a.Severity),
			Message:  a.Message,
		})
	}
	return p
}

// fromWireOutboundPrepare projects a validated provider result onto the
// Core-neutral result and binds each returned code to the neutral hint the
// installation's effective manifest declares for this request surface. The
// hint is resolved locally from the manifest snapshot: the result itself is
// never trusted to carry a hint or a provider identity. A code the manifest
// does not declare for this surface keeps the empty hint and the card shows no
// suggestion.
func fromWireOutboundPrepare(
	res wire.OutboundPrepareResult,
	surface outboundhookwire.Surface,
	items []wire.OutboundItem,
) outboundhookwire.PrepareResult {
	out := outboundhookwire.PrepareResult{
		Text:       res.Text,
		GuardCodes: append([]string(nil), res.GuardCodes...),
		Model:      res.Model,
	}
	if len(res.Annotations) > 0 {
		out.Annotations = make([]outboundhookwire.Annotation, 0, len(res.Annotations))
		for _, a := range res.Annotations {
			out.Annotations = append(out.Annotations, outboundhookwire.Annotation{
				Code:     a.Code,
				Severity: outboundhookwire.Severity(a.Severity),
				Message:  a.Message,
				Hint:     outboundHintFor(items, surface, a.Code),
			})
		}
	}
	return out
}

// outboundHintFor looks up code in the outbound items that declare surface and
// whose hint category belongs to that surface. Validation rejects duplicate
// codes for the same provider and surface, so the first match is unique.
func outboundHintFor(items []wire.OutboundItem, surface outboundhookwire.Surface, code string) outboundhookwire.AnnotationHint {
	for _, item := range items {
		if !slices.Contains(item.Surfaces, string(surface)) {
			continue
		}
		for _, declared := range item.AnnotationHints {
			if declared.Code != code {
				continue
			}
			hint := outboundhookwire.AnnotationHint(declared.Hint)
			if hintSurface(hint) != surface {
				continue
			}
			switch hint {
			case outboundhookwire.AnnotationHintMissingDecisionAsk,
				outboundhookwire.AnnotationHintDialectResidual,
				outboundhookwire.AnnotationHintReferencedDocStale:
				return hint
			}
		}
	}
	return ""
}

// hintSurface reports the only surface a neutral hint category can be bound
// to. Unknown hints map to the empty surface and never bind.
func hintSurface(hint outboundhookwire.AnnotationHint) outboundhookwire.Surface {
	switch hint {
	case outboundhookwire.AnnotationHintMissingDecisionAsk,
		outboundhookwire.AnnotationHintDialectResidual:
		return outboundhookwire.SurfaceMessage
	case outboundhookwire.AnnotationHintReferencedDocStale:
		return outboundhookwire.SurfaceDocument
	default:
		return ""
	}
}
