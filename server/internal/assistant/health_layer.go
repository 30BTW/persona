package assistant

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/nwverse/persona/server/internal/assistant/featurechannel"
	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/healthhost"
	healthhistory "github.com/nwverse/persona/server/internal/healthhost/history"
)

// healthRoutes registers Core's permanent read-only Health history and export routes.
// Live Health business logic runs in the standalone extensions/health package.
func (s *Service) healthRoutes() {
	healthhistory.Routes(s.handle, func() any { return s.store() })
}

// serveHealthCompat intercepts only the closed set of old Health entry points. LEGACY returns false and the original
// router runs unchanged; history never matches and therefore always stays with R.
func (s *Service) serveHealthCompat(w http.ResponseWriter, r *http.Request) bool {
	transport, _ := s.ext.(healthhost.CompatTransport)
	water := healthhost.NewWaterExtensions(s.hub)
	if water == nil {
		water = healthhost.NewWaterExtensions(s.ext)
	}
	return healthhost.CompatWithWater(w, r, func() healthhost.Projection {
		return s.healthProjection(r.Context(), false)
	}, transport, water)
}

var errHealthDisabled = spacework.ErrHealthDisabled

func (s *Service) healthProjection(ctx context.Context, force bool) healthhost.Projection {
	return s.moduleChanges.HealthProjection(ctx, s.ext, s.currentStore(), force)
}
func (s *Service) healthClaimed(ctx context.Context) bool {
	return healthhost.Claimed(s.healthProjection(ctx, false))
}

// healthOn controls feature visibility derived from the verified claimed Health provider.
func (s *Service) healthOn() bool { return s.healthProjection(context.Background(), false).Feature }

func (s *Service) healthWriteDisabled(ctx context.Context, machine, sid string) bool {
	return spacework.HealthWriteDisabled(ctx, s.healthOn(), machine, sid, s.session, s.selfSpace, s.readNotedSpaces)
}

func (s *Service) healthWorkoutReceived(context.Context, assistantwire.StrengthWorkout) error {
	return nil
}

func (s *Service) healthStrengthAtlasView(v Settings) *bool {
	if !s.healthOn() {
		return nil
	}
	on := v.Features.On(featurechannel.FeatureHealthStrengthAtlas())
	return &on
}

func (s *Service) healthCardShown(ctx context.Context, c assistantwire.StrengthCard) {
	row := db.AssistantViewRow{ID: c.ID, Conversation: c.Conversation, MachineID: c.MachineID, View: c.View, Version: c.Version, CreatedAt: c.At, UpdatedAt: c.At}
	out, err := views.StoredView(row)
	if err != nil {
		s.logf("Health card: %v", err)
		return
	}
	body, err := json.Marshal(map[string]any{"view": out})
	if err != nil {
		s.logf("Health card: %v", err)
		return
	}
	s.broadcastFeedItem(ctx, c.Conversation, views.FillStoredCausal(ctx, s.store(), assistantwire.FeedItem{ID: c.FeedID, Conversation: c.Conversation, At: c.At, Kind: assistantwire.FeedView, Ref: c.ID, Body: body, TurnID: c.TurnID, AfterItemID: c.AfterItemID, CausalSeq: c.CausalSeq, CausalEpoch: c.CausalEpoch}))
}
