package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/settings/standing"
	"github.com/nwverse/persona/server/internal/assistant/tonecards"
	"github.com/nwverse/persona/server/internal/assistant/tonecardstore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func (s *Service) outboundMessageRoutes() {
	s.handle("GET /api/v1/style/resolve", func(w http.ResponseWriter, r *http.Request) { // tone cards (tonecards)
		if !todoWriter(r) { // a full device, or an extension token the hub let through with style.read
			apierr.Write(w, http.StatusForbidden, cardbook.ErrOwnerOutbound)
			return
		}
		s.tonecards().ServeResolve(w, r)
	})
	s.handle("GET /api/v1/assistant/outbound-messages", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, cardbook.ErrOwnerOutbound)
			return
		}
		if id := r.URL.Query().Get("approval"); id != "" {
			s.outboundApprovalStatus(w, r, id)
			return
		}
		identity, err := standing.Identity(r.Context(), s)
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		enabled, err := standing.Enabled(r.Context(), s)
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		result := map[string]any{"identity": identity, "agent_communication": enabled}
		if privacy, err := s.OutboundPrivacyMode(r.Context()); err == nil {
			result["privacy"] = privacy
		}
		var latest proto.Interaction
		for _, ix := range fleetstate.UnclaimedRawCards(s.fleet.cards.Views()) {
			if approvaldurable.OwnerCard(ix) && strings.HasPrefix(ix.ID, approvaldurable.OutboundSettingsCardPrefix) &&
				time.Now().Before(ix.ExpiresAt) && ix.CreatedAt.After(latest.CreatedAt) {
				latest = ix
			}
		}
		if latest.ID != "" {
			result["approval_id"] = latest.ID
		}
		apierr.WriteJSON(w, result)
	})
	s.handle("POST /api/v1/assistant/outbound-messages", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, cardbook.ErrOwnerOutbound)
			return
		}
		// Before is captured by the manager; it is never supplied by the client.
		var in struct {
			AgentCommunication *bool                          `json:"agent_communication"`
			Identity           string                         `json:"identity"`
			Privacy            string                         `json:"privacy"`
			Revision           int64                          `json:"revision"`
			Scope              *standing.MessageAuthorization `json:"scope"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		ix, err := s.standing.CreateCard(r.Context(), s, s, outboundPrivacyKey, in.AgentCommunication, in.Identity, in.Privacy, in.Revision, in.Scope)
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, standing.ErrConflict) {
				status = http.StatusConflict
			}
			apierr.Write(w, status, err)
			return
		}
		if ix.ID == "" {
			apierr.WriteJSON(w, map[string]string{"status": "unchanged"})
			return
		}
		s.tellApps(ix)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]string{"approval_id": ix.ID, "status": "pending"})
	})
}

func (s *Service) SettingsCardsReady() bool {
	_, ok := s.store().(standing.SettingStore)
	return ok && s.fleetStore() != nil
}

// OwnerSettingsCard puts a persona_settings card only the owner answers (approvaldurable.OwnerCard) on the apps, kept for
// the owner-card TTL across restarts. An identical pending card is answered instead.
func (s *Service) OwnerSettingsCard(ctx context.Context, prefix, summary string, raw json.RawMessage, decisionClass proto.DecisionClass) (proto.Interaction, error) {
	st := s.fleetStore()
	if _, ok := s.store().(standing.SettingStore); !ok || st == nil {
		return proto.Interaction{}, errors.New("outward-message approvals need persistent settings")
	}
	return approvaldurable.RegisterOwnerCard(ctx, &s.fleet.cards, st, s, s.cardGraceEnding("expired").ToExpiry(),
		time.Now().UTC(), prefix, summary, raw, decisionClass)
}

func (s *Service) resolveOutboundSettingsCard(ctx context.Context, id string, r proto.Resolution) error {
	if !devicewire.IsOwnerAnswer(ctx) {
		return cardbook.ErrOwnerOutbound
	}
	if r.SelectedSender != "" {
		return cardanswer.ErrInvalidSenderSelection
	}
	if r.Always || r.EditedText != "" || !(r.UserAllowed() || r.UserDenied() || r.Dismiss && r.Allow == nil) {
		return cardanswer.ErrInvalidEditedAnswer
	}
	return s.standing.ResolveCard(ctx, s, s, &s.fleet.cards, s.tonecards, outboundPrivacyKey, historyTimeout, id, r)
}

func (s *Service) outboundApprovalStatus(w http.ResponseWriter, r *http.Request, id string) {
	st := s.fleetStore()
	if !strings.HasPrefix(id, approvaldurable.OutboundSettingsCardPrefix) || st == nil {
		apierr.Write(w, http.StatusNotFound, cardanswer.ErrNotPending)
		return
	}
	status, answer, err := st.InteractionOutcome(r.Context(), id)
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	switch status {
	case "resolved":
		status = "declined"
		if answer != nil && answer.UserAllowed() {
			status = "approved"
		}
	case "pending", "failed":
		// Both statuses are directly visible to the settings page.
	case "":
		apierr.Write(w, http.StatusNotFound, cardanswer.ErrNotPending)
		return
	default:
		status = "declined"
	}
	apierr.WriteJSON(w, map[string]string{"status": status})
}

// tonecardSets is where the tone card sets are kept (a tonecardstore.Store); nil before the assistant has a database,
// when every place resolves to no card and nothing can be saved.
func (s *Service) tonecardSets() tonecards.Sets {
	switch st := s.store().(type) {
	case tonecards.Sets:
		return st
	case *repositorystore.Store: // the manager's store (main.go)
		return tonecardstore.New(st.DB)
	case *db.DB:
		return tonecardstore.New(st)
	}
	return nil
}

// askToneOwner puts ask on the owner's phone: an outward decision when the change can reach what is written as the
// owner. An extension has at most toneProposalsEach cards waiting at once, and all extensions 8 (ownerSettingsCard):
// tone_busy.
func (s *Service) askToneOwner(ctx context.Context, ask tonecards.Ask) (id assistantwire.ToneApprovalID, err error) {
	class, ix := proto.DecisionOwnerKnows, proto.Interaction{}
	if ask.Outward() {
		class = proto.DecisionOutward
	}
	if n := s.pendingToneProposals(ask.By()); n >= toneProposalsEach {
		return "", &rpc.Error{Code: assistantwire.CodeToneBusy, Message: "tone card proposals from " + ask.By() + " already wait for the owner"}
	}
	title, known := s.toneConversationTitle(ctx, ask.Conversation())
	if ask, err = ask.WithConversationTitle(title, known); err != nil {
		return "", err
	}
	raw, err := json.Marshal(ask)
	if err == nil {
		if ix, err = s.OwnerSettingsCard(ctx, tonecards.ProposalCardPrefix, ask.Summary(s.lang(ctx)), raw, class); err == nil {
			s.tellApps(ix)
		} else if errors.Is(err, approvaldurable.ErrOwnerCardsBusy) {
			err = &rpc.Error{Code: assistantwire.CodeToneBusy, Message: "too many tone card proposals wait for the owner"}
		}
	}
	return assistantwire.ToneApprovalID(ix.ID), err
}

func (s *Service) toneConversationTitle(ctx context.Context, ref assistantwire.ToneConversation) (string, bool) {
	hasStoredSession := s.titleMachine(ctx, string(ref)) != ""
	stored, _ := s.cachedConversationTitle(string(ref))
	return tonecards.ResolveConversationTitle(ctx, ref, stored.Title(), hasStoredSession,
		func(ctx context.Context, channel, target string) string {
			return s.lookupOutboundChatTitle(ctx, channel, target)
		},
		i18n.T(s.lang(ctx), "assistant-ask_todo.followup_chat_unnamed"))
}

// toneProposalsEach is how many tone card proposals of one extension may wait for the owner at once.
const toneProposalsEach = 2

// pendingToneProposals counts the tone card proposals from by still waiting for the owner.
func (s *Service) pendingToneProposals(by string) int {
	return tonecards.PendingProposals(s.pendingInteractions(), time.Now(), by)
}

func (s *Service) toneProposal(ctx context.Context, id assistantwire.ToneApprovalID) (assistantwire.ToneProposalStatus, error) {
	var rec *db.InteractionRecord
	var ask tonecards.Ask
	if st, ok := s.store().(interactionRecorder); ok && strings.HasPrefix(string(id), tonecards.ProposalCardPrefix) {
		if rec, _ = st.InteractionRecord(ctx, string(id)); rec != nil && json.Unmarshal(rec.Interaction.ToolInput, &ask) != nil {
			rec = nil
		}
	}
	if rec == nil || ask.By() != assistantwire.ToneCaller(ctx) {
		return assistantwire.ToneProposalStatus{}, &rpc.Error{Code: proto.CodeNotFound, Message: "no such tone card proposal"}
	}
	return s.tonecards().ProposalStatus(ctx, id, rec.Status, rec.Interaction.ExpiresAt), nil
}
