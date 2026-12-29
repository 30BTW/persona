package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/collabport"
	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type collabTransport struct {
	h   *Manager
	eng collabport.Engine
}

func (h *Manager) newCollabTransport() collabport.TurnTransport {
	return collabTransport{h: h, eng: h.collab.engine}
}

// checkTurn reads the current seat and permit, including after the owner has
// answered and again when a busy recipient becomes available. A group never
// acts with the authority of one of its members. A turn the owner stopped answers ErrOwnerTookOver.
func (t collabTransport) checkTurn(ctx context.Context, req collabwire.TurnDispatchRequest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if on, err := t.h.collabOn(ctx); err != nil || !on || t.h.collab.stopping.Load() {
		return errCollabOff
	}
	p := req.Permit
	g, err := t.eng.GetGroup(ctx, p.GroupID)
	if err != nil {
		return collabport.ErrStaleTurnPermit
	}
	run, err := t.eng.GetRun(ctx, p.RunID)
	if err != nil || run.GroupID != g.ID {
		return collabport.ErrStaleTurnPermit
	}
	tookOver := run.StopReason == collabwire.RunStopReasonOwnerTakeover && p.Epoch < run.Epoch
	if !tookOver && (g.ActiveRunID != p.RunID || g.Epoch != p.Epoch) {
		return collabport.ErrStaleTurnPermit
	}
	members, err := t.eng.ListMembers(ctx, p.GroupID)
	if err != nil {
		return err
	}
	for _, m := range members {
		if m.ParticipantID != p.SpeakerID || m.Role == collabwire.GroupMemberRoleObserver ||
			m.Kind == collabwire.ParticipantKindHuman || !reflect.DeepEqual(m, req.Member) {
			continue
		}
		if tookOver {
			return collabwire.ErrOwnerTookOver
		}
		if run.Epoch != p.Epoch || run.Status != collabwire.GroupRunStatusRunning ||
			run.ActiveTurn == nil || !collabwire.PermitMatches(*run.ActiveTurn, p) {
			break
		}
		if expires := run.ActiveTurn.ExpiresAt; !expires.IsZero() && !time.Now().Before(expires) {
			return context.DeadlineExceeded
		}
		return ctx.Err()
	}
	return collabport.ErrStaleTurnPermit
}

// DispatchTurn asks the owner and, once approved, sends: nothing leaves without the approval.
func (t collabTransport) DispatchTurn(ctx context.Context, req collabwire.TurnDispatchRequest) (collabwire.TurnDispatchOutput, error) {
	dispatch, err := t.ApproveTurn(ctx, req)
	if err != nil {
		return collabwire.TurnDispatchOutput{}, err
	}
	return dispatch(ctx)
}

// ApproveTurn waits for the owner's answer to this one send. The executor calls it on its own, so the owner's time
// does not count against the turn (collab.TurnApprover); what it returns sends req and nothing else.
func (t collabTransport) ApproveTurn(ctx context.Context, req collabwire.TurnDispatchRequest) (func(context.Context) (collabwire.TurnDispatchOutput, error), error) {
	if err := t.checkTurn(ctx, req); err != nil {
		return nil, err
	}
	m := req.Member
	send := t.h.opts.DispatchCollabTurn
	target := string(m.Binding.ConversationID)
	switch m.Binding.EndpointKind {
	case collabwire.BindingEndpointKindPersonaConversation:
		if m.Kind != collabwire.ParticipantKindPersonaAgent && m.Kind != collabwire.ParticipantKindLeaderAgent {
			return nil, errCollabValue
		}
	case collabwire.BindingEndpointKindCodingA2a:
		a := m.Binding.AgentRef
		if m.Kind != collabwire.ParticipantKindCodingAgent || a == nil || a.Machine == "" || a.Session == "" {
			return nil, errCollabValue
		}
		target = string(a.Machine) + "/" + string(a.Session)
	default:
		return nil, collabport.ErrUnreachableMember
	}
	if send == nil || strings.TrimSpace(target) == "" || !collabwire.PermitMatches(req.Context.Permit, req.Permit) {
		return nil, collabport.ErrUnreachableMember
	}
	// The interaction is private: its preview contains the exact scoped prompt,
	// and must not be mirrored to a channel or auto-approved by an Agent.
	payload, err := json.Marshal(struct {
		Permit collabwire.TurnPermit         `json:"permit"`
		Target collabwire.ParticipantBinding `json:"target"`
		Text   string                        `json:"text"`
	}{req.Permit, m.Binding, req.Prompt})
	if err != nil {
		return nil, err
	}
	expires, ok := ctx.Deadline()
	if !ok || !time.Now().Before(expires) {
		return nil, context.DeadlineExceeded
	}
	summary := i18n.T(t.h.userLang(), "hub-collab.send", i18n.Args{
		"group": req.Context.GroupName, "member": m.DisplayName, "target": target,
	})
	ix := proto.Interaction{
		ID: "ix_" + randomHex(12), Kind: proto.IxPermission, ToolName: "collab_send",
		SessionTitle: req.Context.GroupName, Summary: summary, ToolInput: payload,
		MessagePreview: &proto.ApprovalMessagePreview{
			Channel:        "collab_send",
			Operation:      "collab",
			TargetName:     m.DisplayName,
			TargetID:       proto.ApprovalMessageTargetID(target),
			SenderIdentity: "user",
			BodyFormat:     "plain",
			Body:           req.Prompt,
			BodySHA256:     proto.DraftSHA256(req.Prompt),
			OriginalRunes:  utf8.RuneCountInString(req.Prompt),
		},
		Private: true, DecisionClass: proto.DecisionInPerson, OutwardWrite: true,
		CreatedAt: time.Now().UTC(), ExpiresAt: expires.UTC(),
	}
	ix.EnforceMessagePreviewReviewFloor()
	r, err := t.h.waitInteraction(ctx, ix)
	if err != nil {
		return nil, err
	}
	if r.UserDenied() && !r.Remembered {
		return nil, collabport.ErrDispatchDenied
	}
	if !r.UserAllowed() || r.Remembered || r.Always || r.AlwaysAllow != nil || r.Reason != "" || r.EditedText != "" {
		return nil, errCollabUnavailable
	}
	return func(ctx context.Context) (collabwire.TurnDispatchOutput, error) {
		live := func(check context.Context) error {
			if err := context.Cause(ctx); err != nil && !errors.Is(err, collabwire.ErrOwnerTookOver) {
				return err
			}
			return t.checkTurn(check, req)
		}
		if err := live(ctx); err != nil {
			return collabwire.TurnDispatchOutput{}, err
		}
		return send(ctx, req, live)
	}, nil
}
