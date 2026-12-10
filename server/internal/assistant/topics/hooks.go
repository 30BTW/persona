package topics

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The topics' test hooks (#7891): what the root package's integration tests of the topics still take of the
// component, because they still organize a board through the whole Service. Each goes when the last root test that
// uses it moves into this package (docs/server/architecture.md "The assistant root package"). The component's own
// code uses the unexported names these wrap. A hook carries a name of its own where production code selects the plain
// one for something else (Resolve, FromRequest, Schedule, BackoffActive, Materials): the guard that keeps
// production code off the hooks matches names.

// WorkersState is the organization's book of jobs, follow-ups and backoffs, whose clock and timer a test sets and
// whose entries it reads under its lock.
func (c *Component) WorkersState() *ConversationTopicWorkerBook { return &c.conversationTopicWorkers }

// SetJSONModel makes m the topics' model instead of the configured knowledge model.
func (c *Component) SetJSONModel(m JSONModel) { c.conversationTopicJSON = m }

// ResolveTopics resolves conversation id on machine to its board's key, logical conversation and store.
func (c *Component) ResolveTopics(ctx context.Context, machine, id string) (ConversationTopicResolved, error) {
	return c.resolveConversationTopics(ctx, machine, id)
}

// TopicsFromRequest is ResolveTopics on the machine the request's conversation runs on.
func (c *Component) TopicsFromRequest(ctx context.Context, id string) (ConversationTopicResolved, error) {
	return c.conversationTopicsFromRequest(ctx, id)
}

// Organize runs one organization pass over the resolved conversation now.
func (c *Component) Organize(ctx context.Context, resolved ConversationTopicResolved) error {
	return c.organizeConversationTopics(ctx, resolved)
}

// OrganizeWithOptions is Organize, forced past an active backoff when force is set; it reports whether another pass
// should follow.
func (c *Component) OrganizeWithOptions(ctx context.Context, resolved ConversationTopicResolved,
	force bool) (bool, error) {
	return c.organizeConversationTopicsWithOptions(ctx, resolved, force)
}

// ScheduleTopics queues an organization of the resolved conversation, as a settled turn does.
func (c *Component) ScheduleTopics(resolved ConversationTopicResolved) {
	c.scheduleConversationTopics(resolved)
}

// ReadHistory reads the history a pass over the resolved conversation reads, given the board's snapshot.
func (c *Component) ReadHistory(ctx context.Context, resolved ConversationTopicResolved,
	snapshot *db.AssistantConversationTopicSnapshot) (ConversationTopicHistory, error) {
	return c.readConversationTopicHistory(ctx, resolved, snapshot)
}

// ProofFromItems is the handoff proof items give topic, against the current board.
func (c *Component) ProofFromItems(ctx context.Context, resolved ConversationTopicResolved,
	current *db.AssistantConversationTopicSnapshot, topic db.AssistantConversationTopicRow, items []proto.Item) string {
	return c.conversationTopicProofFromItems(ctx, resolved, current, topic, items)
}

// TopicsBackoffActive reports whether the board's backoff holds off a pass now; force clears it instead.
func (c *Component) TopicsBackoffActive(key db.AssistantConversationTopicKey, signature string,
	snapshot *db.AssistantConversationTopicSnapshot, force bool) bool {
	return c.conversationTopicsBackoffActive(key, signature, snapshot, force)
}

// RecordError records a failed pass in the board's backoff and returns the delay before the next.
func (c *Component) RecordError(key db.AssistantConversationTopicKey, signature string, minDelay time.Duration,
	pinnedLimit bool) time.Duration {
	return c.conversationTopicsRecordError(key, signature, minDelay, pinnedLimit)
}

// ClearBackoff forgets the board's backoff.
func (c *Component) ClearBackoff(key db.AssistantConversationTopicKey) {
	c.conversationTopicsClearBackoff(key)
}

// AllUserOverridesAtLimit reports whether the owner's own topics are as many as a board may hold.
func AllUserOverridesAtLimit(topics []db.AssistantConversationTopicRow) bool {
	return conversationTopicsAllUserOverridesAtLimit(topics)
}

// TopicMaterials are items as the model's materials, whether any was cut, and the seq where the input budget ran
// out (0: it did not).
func TopicMaterials(items []proto.Item) ([]ConversationTopicMaterial, bool, int) {
	return conversationTopicMaterials(items)
}

// The organization's limits the root's tests assert.
const (
	InitialWindowSeqs  = conversationTopicInitialWindowSeqs
	ItemRunes          = conversationTopicItemRunes
	ErrorBackoffBase   = conversationTopicErrorBackoffBase
	ErrorBackoffMax    = conversationTopicErrorBackoffMax
	NotReadyMaxRetries = conversationTopicNotReadyMaxRetries
)
