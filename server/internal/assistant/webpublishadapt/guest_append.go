package webpublishadapt

import (
	"cmp"
	"context"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The guest-append storage scope from the assistant's side (#27556; docs/server/web-publishing.md "Guest entries"):
// state_list, state_get and state_delete read and remove visitors' entries, state_set never writes one, and the
// guest_append action turns the scope on (only after the owner confirms a card) or off (at once).

var (
	errStateScope     = errors.New("web_publish: scope must be mine, public-read or guest-append")
	errGuestAppendSet = errors.New("web_publish: guest-append entries are added by the page's visitors; read them with state_list or state_get and remove one with state_delete")
)

func (p *Port) executeGuestAppend(ctx context.Context, hub HubClient, resolved resolvedCaller, req modapi.WebPublishRequest) (modapi.WebPublishResult, error) {
	if !resolved.Interactive {
		return modapi.WebPublishResult{}, errors.New("web_publish: scheduled routines and background supervision cannot change who may write to a page")
	}
	if strings.TrimSpace(string(req.TargetArtifactID)) == "" {
		return modapi.WebPublishResult{}, errors.New("web_publish: target_artifact_id is required for action=guest_append")
	}
	if req.GuestAppend != modapi.WebPublishSwitchOn && req.GuestAppend != modapi.WebPublishSwitchOff {
		return modapi.WebPublishResult{}, errors.New("web_publish: enabled (true or false) is required for action=guest_append")
	}
	res, err := hub.ArtifactsGuestAppendSet(ctx, assistantwire.ArtifactGuestAppendSetParams{
		ArtifactStateCaller: stateCallerOf(resolved),
		ArtifactID:          req.TargetArtifactID,
		Enabled:             req.GuestAppend == modapi.WebPublishSwitchOn,
	})
	if err != nil {
		return modapi.WebPublishResult{}, p.formatHubError(ctx, err)
	}
	limits := res.Limits
	out := modapi.WebPublishResult{
		ArtifactID:  res.ArtifactID,
		Scope:       assistantwire.ArtifactStateScopeGuestAppend,
		GuestLimits: &limits,
	}
	if res.Status == assistantwire.ArtifactStateStatusApplied {
		out.Status, out.Message = modapi.WebPublishOutcomeGuestAppendOff, "Visitors can no longer add entries; existing entries stay readable until deleted."
		if res.Enabled {
			out.Status, out.Message = modapi.WebPublishOutcomeGuestAppendOn, "Visitors can already add entries to this page."
		}
		return out, nil
	}
	if res.PendingID == "" {
		return modapi.WebPublishResult{}, errors.New("web_publish: missing pending confirmation identifier for turning on guest entries")
	}
	card := buildGuestAppendConfirmCard(p.host.Lang(ctx), p.now(), resolved, res.PendingID, res.ArtifactID, res.ArtifactTitle, res.Limits)
	settled, hasSettled, err := p.awaitStateConfirmation(ctx, hub, res.PendingID, card)
	if err != nil {
		return modapi.WebPublishResult{}, err
	}
	switch {
	case !hasSettled:
		out.Status, out.Message = modapi.WebPublishOutcomeCancelled, "Confirmation ended; visitors still cannot add entries."
	case settled.Status == assistantwire.ArtifactStateSettledApplied:
		out.Status, out.Message = modapi.WebPublishOutcomeGuestAppendOn, "The owner confirmed: anyone with the link can now add entries (persona.storage.append)."
	case settled.Status == assistantwire.ArtifactStateSettledDeclined:
		out.Status, out.Message = modapi.WebPublishOutcomeDeclined, "The owner chose not to let visitors add entries."
	case settled.Status == assistantwire.ArtifactStateSettledFailed:
		code := cmp.Or(settled.ErrorCode, "unavailable")
		msg := cmp.Or(settled.ErrorMessage, "could not turn on guest entries")
		return modapi.WebPublishResult{}, p.formatHubError(ctx, &rpc.Error{Code: code, Message: msg})
	default:
		out.Status, out.Message = modapi.WebPublishOutcomeCancelled, "Confirmation ended; visitors still cannot add entries."
	}
	return out, nil
}
