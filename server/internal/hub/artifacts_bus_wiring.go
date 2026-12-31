package hub

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	artifactowner "github.com/nwverse/persona/server/internal/hub/artifacts"
)

type artifactBusConn struct{ c *busConn }

func (a artifactBusConn) IsManager() bool {
	return a.c != nil && a.c.ident.Role == bus.RoleManager
}

func (a artifactBusConn) ManagerID() string { return a.c.managerID() }

func init() {
	handleTypedBus(assistantwire.MethodArtifactsConfig, "artifacts config: ", func(h *Hub, ctx context.Context, c *busConn, p buswire.None) (assistantwire.ArtifactBusConfig, error) {
		return h.artifactOwner().BusArtifactsConfig(ctx, artifactBusConn{c}, p)
	})
	handleTypedBus(assistantwire.MethodArtifactsBlobsHas, "artifacts blobs has: ", func(h *Hub, ctx context.Context, c *busConn, p assistantwire.ArtifactBlobsHasParams) (assistantwire.ArtifactBlobsHasResult, error) {
		return h.artifactOwner().BusArtifactsBlobsHas(ctx, artifactBusConn{c}, p)
	})
	handleTypedBus(assistantwire.MethodArtifactsBlobPut, "artifacts blob put: ", func(h *Hub, ctx context.Context, c *busConn, p assistantwire.ArtifactBlobPutParams) (assistantwire.ArtifactBlobPutResult, error) {
		return h.artifactOwner().BusArtifactsBlobPut(ctx, artifactBusConn{c}, p)
	})
	handleTypedBus(assistantwire.MethodArtifactsDraftSubmit, "artifacts draft submit: ", func(h *Hub, ctx context.Context, c *busConn, p assistantwire.ArtifactDraftSubmitParams) (assistantwire.ArtifactDraftSubmitResult, error) {
		return h.artifactOwner().BusArtifactsDraftSubmit(ctx, artifactBusConn{c}, p)
	})
	handleTypedBus(assistantwire.MethodArtifactsDraftBindCard, "artifacts draft bind card: ", func(h *Hub, ctx context.Context, c *busConn, p assistantwire.ArtifactDraftBindCardParams) (buswire.None, error) {
		return h.artifactOwner().BusArtifactsDraftBindCard(ctx, artifactBusConn{c}, p)
	})
	handleTypedBus(assistantwire.MethodArtifactsDraftWithdraw, "artifacts draft withdraw: ", func(h *Hub, ctx context.Context, c *busConn, p assistantwire.ArtifactDraftWithdrawParams) (assistantwire.ArtifactDraftWithdrawResult, error) {
		return h.artifactOwner().BusArtifactsDraftWithdraw(ctx, artifactBusConn{c}, p)
	})
	handleTypedBus(assistantwire.MethodArtifactsUnpublish, "artifacts unpublish: ", func(h *Hub, ctx context.Context, c *busConn, p assistantwire.ArtifactUnpublishParams) (assistantwire.ArtifactUnpublishResult, error) {
		return h.artifactOwner().BusArtifactsUnpublish(ctx, artifactBusConn{c}, p)
	})
	handleTypedBus(assistantwire.MethodArtifactsConversationList, "artifacts conversation list: ", func(h *Hub, ctx context.Context, c *busConn, p assistantwire.ArtifactConversationListParams) (assistantwire.ArtifactConversationListResult, error) {
		return h.artifactOwner().BusArtifactsConversationList(ctx, artifactBusConn{c}, p)
	})
	handleTypedBus(assistantwire.MethodArtifactsStateList, "artifacts state list: ", func(h *Hub, ctx context.Context, c *busConn, p assistantwire.ArtifactStateListParams) (assistantwire.ArtifactStateListResult, error) {
		return h.artifactOwner().BusArtifactsStateList(ctx, artifactBusConn{c}, p)
	})
	handleTypedBus(assistantwire.MethodArtifactsStateGet, "artifacts state get: ", func(h *Hub, ctx context.Context, c *busConn, p assistantwire.ArtifactStateGetParams) (assistantwire.ArtifactStateGetResult, error) {
		return h.artifactOwner().BusArtifactsStateGet(ctx, artifactBusConn{c}, p)
	})
	handleTypedBus(assistantwire.MethodArtifactsStateSet, "artifacts state set: ", func(h *Hub, ctx context.Context, c *busConn, p assistantwire.ArtifactStateSetParams) (assistantwire.ArtifactStateSetResult, error) {
		return h.artifactOwner().BusArtifactsStateSet(ctx, artifactBusConn{c}, p)
	})
	handleTypedBus(assistantwire.MethodArtifactsStateDelete, "artifacts state delete: ", func(h *Hub, ctx context.Context, c *busConn, p assistantwire.ArtifactStateDeleteParams) (assistantwire.ArtifactStateDeleteResult, error) {
		return h.artifactOwner().BusArtifactsStateDelete(ctx, artifactBusConn{c}, p)
	})
	handleTypedBus(assistantwire.MethodArtifactsStateBindCard, "artifacts state bind card: ", func(h *Hub, ctx context.Context, c *busConn, p assistantwire.ArtifactStateBindCardParams) (buswire.None, error) {
		return h.artifactOwner().BusArtifactsStateBindCard(ctx, artifactBusConn{c}, p)
	})
	handleTypedBus(assistantwire.MethodArtifactsStateCancel, "artifacts state cancel: ", func(h *Hub, ctx context.Context, c *busConn, p assistantwire.ArtifactStateCancelParams) (buswire.None, error) {
		return h.artifactOwner().BusArtifactsStateCancel(ctx, artifactBusConn{c}, p)
	})
	handleTypedBus(assistantwire.MethodArtifactsGuestAppendSet, "artifacts guest append set: ", func(h *Hub, ctx context.Context, c *busConn, p assistantwire.ArtifactGuestAppendSetParams) (assistantwire.ArtifactGuestAppendSetResult, error) {
		return h.artifactOwner().BusArtifactsGuestAppendSet(ctx, artifactBusConn{c}, p)
	})
}

var _ artifactowner.BusConnection = artifactBusConn{}

func (c *busConn) IsManager() bool {
	return c != nil && c.ident.Role == bus.RoleManager
}

func (c *busConn) ManagerID() string { return c.managerID() }
