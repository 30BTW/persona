package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/proto"
)

// What a send says of itself on its context, besides the held message it is (HeldID).

type (
	newIDKey        struct{}
	orchestratorKey struct{}
	interjectKey    struct{}
	supervisionKey  struct{}
	sourceKindKey   struct{}
)

// WithNewID asks ctx's assistant.send for a new conversation to start it under id (new_session_id).
func WithNewID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, newIDKey{}, id)
}

// NewIDFrom is the id a new conversation is asked for under, "" for none.
func NewIDFrom(ctx context.Context) string {
	id, _ := ctx.Value(newIDKey{}).(string)
	return id
}

// WithOrchestrator gives a runtime's turn the owner's orchestrator settings, when there are any.
func WithOrchestrator(ctx context.Context, orch *proto.OrchestratorConfig) context.Context {
	n := orch.Normalized()
	if n == nil {
		return ctx
	}
	return context.WithValue(ctx, orchestratorKey{}, n)
}

// OrchestratorFrom is what WithOrchestrator gave, or nil.
func OrchestratorFrom(ctx context.Context) *proto.OrchestratorConfig {
	orch, _ := ctx.Value(orchestratorKey{}).(*proto.OrchestratorConfig)
	return orch
}

// WithInterject says whether the message joins the running turn or waits for its end.
func WithInterject(ctx context.Context, interject bool) context.Context {
	return context.WithValue(ctx, interjectKey{}, interject)
}

// Interjects says the message asked to join the running turn.
func Interjects(ctx context.Context) bool {
	interject, _ := ctx.Value(interjectKey{}).(bool)
	return interject
}

// QueuesExplicitly says the message asked to wait, which forbids the legacy Codex steer fallback; one that said
// neither does not. The hub also sets it when a pending card is visible there before it reaches the node.
func QueuesExplicitly(ctx context.Context) bool {
	return ctx.Value(interjectKey{}) == false
}

// WithSource says who wrote the message. A source other than the manager's supervision is known by its kind only, for
// recall: it gains none of supervision's privileges.
func WithSource(ctx context.Context, src *proto.MessageSource) context.Context {
	if src == nil {
		return ctx
	}
	if src.Kind == proto.SourceSupervision {
		return WithSupervision(ctx)
	}
	return context.WithValue(ctx, sourceKindKey{}, src.Kind)
}

// SourceKind is the kind of source WithSource named, "" for none and for supervision.
func SourceKind(ctx context.Context) string {
	kind, _ := ctx.Value(sourceKindKey{}).(string)
	return kind
}

// WithSupervision marks the manager's own supervision message (message_source "supervision").
func WithSupervision(ctx context.Context) context.Context {
	return context.WithValue(ctx, supervisionKey{}, true)
}

func IsSupervision(ctx context.Context) bool { return ctx.Value(supervisionKey{}) == true }
