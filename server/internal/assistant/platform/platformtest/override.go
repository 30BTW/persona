package platformtest

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/conversationlog"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// A test that needs the store to fail, wait or count one call replaces one or two of the database's methods. A fake
// that embeds *db.DB for that gets a compiler-written wrapper for each of the database's ~950 methods, twice (for the
// type and its pointer), and its test package compiles every one: about 0.16 s and 50 MB of the assistant root
// package's test compile per fake (#24085). So a fake holds the database in a field and declares only the methods it
// replaces, and OverrideDB (OverrideRepos for a *repositorystore.Store) makes it a store. DBOverride embeds the database
// once, here, and sends each method it declares below to the fake when the fake has that method. Its method set is the
// database's, as the fake's was, so the code's type assertions on the store see what they saw. A fake method it would
// not send panics in OverrideDB, naming the method to add below.

// DBOverride is a database whose methods declared below go to the fake when the fake has them.
type DBOverride struct {
	*db.DB
	over any
}

// OverrideDB is base with the methods of over, a test's fake, in place of base's.
func OverrideDB(base *db.DB, over any) DBOverride {
	o := DBOverride{DB: base, over: over}
	mustForward(o, over)
	return o
}

// RepoOverride is DBOverride for a fake of the repository store.
type RepoOverride struct {
	*repositorystore.Store
	over any
}

// OverrideRepos is base with the methods of over, a test's fake, in place of base's.
func OverrideRepos(base *repositorystore.Store, over any) RepoOverride {
	o := RepoOverride{Store: base, over: over}
	mustForward(o, over)
	return o
}

func (o DBOverride) AddWorkEvent(ctx context.Context, e db.WorkEvent) error {
	if f, ok := o.over.(interface {
		AddWorkEvent(context.Context, db.WorkEvent) error
	}); ok {
		return f.AddWorkEvent(ctx, e)
	}
	return o.DB.AddWorkEvent(ctx, e)
}

func (o DBOverride) AssistantConversationTopics(ctx context.Context, key db.AssistantConversationTopicKey) (*db.AssistantConversationTopicSnapshot, error) {
	if f, ok := o.over.(interface {
		AssistantConversationTopics(context.Context, db.AssistantConversationTopicKey) (*db.AssistantConversationTopicSnapshot, error)
	}); ok {
		return f.AssistantConversationTopics(ctx, key)
	}
	return o.DB.AssistantConversationTopics(ctx, key)
}

func (o DBOverride) CompareSettingRevision(ctx context.Context, key string, expectedRev int64, value any) (int64, bool, error) {
	if f, ok := o.over.(interface {
		CompareSettingRevision(context.Context, string, int64, any) (int64, bool, error)
	}); ok {
		return f.CompareSettingRevision(ctx, key, expectedRev, value)
	}
	return o.DB.CompareSettingRevision(ctx, key, expectedRev, value)
}

func (o DBOverride) CompareSettingsRevisions(ctx context.Context, expected map[string]int64, values map[string]any) (map[string]int64, bool, error) {
	if f, ok := o.over.(interface {
		CompareSettingsRevisions(context.Context, map[string]int64, map[string]any) (map[string]int64, bool, error)
	}); ok {
		return f.CompareSettingsRevisions(ctx, expected, values)
	}
	return o.DB.CompareSettingsRevisions(ctx, expected, values)
}

func (o DBOverride) ConversationDeletion(ctx context.Context, machine string, session string) (json.RawMessage, bool, error) {
	if f, ok := o.over.(interface {
		ConversationDeletion(context.Context, string, string) (json.RawMessage, bool, error)
	}); ok {
		return f.ConversationDeletion(ctx, machine, session)
	}
	return o.DB.ConversationDeletion(ctx, machine, session)
}

func (o DBOverride) ConversationHistory(ctx context.Context, machine string, session string) (*db.ConversationHistory, error) {
	if f, ok := o.over.(interface {
		ConversationHistory(context.Context, string, string) (*db.ConversationHistory, error)
	}); ok {
		return f.ConversationHistory(ctx, machine, session)
	}
	return o.DB.ConversationHistory(ctx, machine, session)
}

func (o DBOverride) ConversationItems(ctx context.Context, machine string, session string, history string, after int, through int, limit int, newest bool) ([]conversationlog.Item, error) {
	if f, ok := o.over.(interface {
		ConversationItems(context.Context, string, string, string, int, int, int, bool) ([]conversationlog.Item, error)
	}); ok {
		return f.ConversationItems(ctx, machine, session, history, after, through, limit, newest)
	}
	return o.DB.ConversationItems(ctx, machine, session, history, after, through, limit, newest)
}

func (o DBOverride) EditTodo(ctx context.Context, id string, e db.TodoEdit, updatedAt time.Time) (*db.TodoRow, error) {
	if f, ok := o.over.(interface {
		EditTodo(context.Context, string, db.TodoEdit, time.Time) (*db.TodoRow, error)
	}); ok {
		return f.EditTodo(ctx, id, e, updatedAt)
	}
	return o.DB.EditTodo(ctx, id, e, updatedAt)
}

func (o DBOverride) InteractionOutcome(ctx context.Context, id string) (string, *proto.Resolution, error) {
	if f, ok := o.over.(interface {
		InteractionOutcome(context.Context, string) (string, *proto.Resolution, error)
	}); ok {
		return f.InteractionOutcome(ctx, id)
	}
	return o.DB.InteractionOutcome(ctx, id)
}

func (o DBOverride) InteractionRecord(ctx context.Context, id string) (*db.InteractionRecord, error) {
	if f, ok := o.over.(interface {
		InteractionRecord(context.Context, string) (*db.InteractionRecord, error)
	}); ok {
		return f.InteractionRecord(ctx, id)
	}
	return o.DB.InteractionRecord(ctx, id)
}

func (o DBOverride) ListAllTodoAgents(ctx context.Context) ([]db.TodoAgentRow, error) {
	if f, ok := o.over.(interface {
		ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error)
	}); ok {
		return f.ListAllTodoAgents(ctx)
	}
	return o.DB.ListAllTodoAgents(ctx)
}

func (o DBOverride) ListAllTodoSpaces(ctx context.Context) ([]db.TodoSpaceRow, error) {
	if f, ok := o.over.(interface {
		ListAllTodoSpaces(context.Context) ([]db.TodoSpaceRow, error)
	}); ok {
		return f.ListAllTodoSpaces(ctx)
	}
	return o.DB.ListAllTodoSpaces(ctx)
}

func (o DBOverride) ListTodoDecisions(ctx context.Context, todoID string, all bool) ([]db.TodoDecisionRow, error) {
	if f, ok := o.over.(interface {
		ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error)
	}); ok {
		return f.ListTodoDecisions(ctx, todoID, all)
	}
	return o.DB.ListTodoDecisions(ctx, todoID, all)
}

func (o DBOverride) ListTodos(ctx context.Context) ([]db.TodoRow, error) {
	if f, ok := o.over.(interface {
		ListTodos(context.Context) ([]db.TodoRow, error)
	}); ok {
		return f.ListTodos(ctx)
	}
	return o.DB.ListTodos(ctx)
}

func (o DBOverride) NoteConversationInputBlocked(ctx context.Context, machine string, session string, epoch int64, input db.ConversationInput, reason string) error {
	if f, ok := o.over.(interface {
		NoteConversationInputBlocked(context.Context, string, string, int64, db.ConversationInput, string) error
	}); ok {
		return f.NoteConversationInputBlocked(ctx, machine, session, epoch, input, reason)
	}
	return o.DB.NoteConversationInputBlocked(ctx, machine, session, epoch, input, reason)
}

func (o DBOverride) PutConversationInboxItems(ctx context.Context, machine string, session string, rows []db.InboxRow) error {
	if f, ok := o.over.(interface {
		PutConversationInboxItems(context.Context, string, string, []db.InboxRow) error
	}); ok {
		return f.PutConversationInboxItems(ctx, machine, session, rows)
	}
	return o.DB.PutConversationInboxItems(ctx, machine, session, rows)
}

func (o DBOverride) PutSetting(ctx context.Context, key string, v any) error {
	if f, ok := o.over.(interface {
		PutSetting(context.Context, string, any) error
	}); ok {
		return f.PutSetting(ctx, key, v)
	}
	return o.DB.PutSetting(ctx, key, v)
}

func (o DBOverride) PutTodoSupervision(ctx context.Context, r db.TodoSupervisionRow) error {
	if f, ok := o.over.(interface {
		PutTodoSupervision(context.Context, db.TodoSupervisionRow) error
	}); ok {
		return f.PutTodoSupervision(ctx, r)
	}
	return o.DB.PutTodoSupervision(ctx, r)
}

func (o DBOverride) ResolveClaimedConversationDelivery(ctx context.Context, machine string, session string, epoch int64, input db.ConversationInput, operation string, outcome string) error {
	if f, ok := o.over.(interface {
		ResolveClaimedConversationDelivery(context.Context, string, string, int64, db.ConversationInput, string, string) error
	}); ok {
		return f.ResolveClaimedConversationDelivery(ctx, machine, session, epoch, input, operation, outcome)
	}
	return o.DB.ResolveClaimedConversationDelivery(ctx, machine, session, epoch, input, operation, outcome)
}

func (o DBOverride) ResolveHistoricalConversationDelivery(ctx context.Context, machine string, session string, epoch int64, input db.ConversationInput, outcome string) error {
	if f, ok := o.over.(interface {
		ResolveHistoricalConversationDelivery(context.Context, string, string, int64, db.ConversationInput, string) error
	}); ok {
		return f.ResolveHistoricalConversationDelivery(ctx, machine, session, epoch, input, outcome)
	}
	return o.DB.ResolveHistoricalConversationDelivery(ctx, machine, session, epoch, input, outcome)
}

func (o DBOverride) SaveTodoThreadFollowups(ctx context.Context, id string, before json.RawMessage, next json.RawMessage) (json.RawMessage, bool, error) {
	if f, ok := o.over.(interface {
		SaveTodoThreadFollowups(context.Context, string, json.RawMessage, json.RawMessage) (json.RawMessage, bool, error)
	}); ok {
		return f.SaveTodoThreadFollowups(ctx, id, before, next)
	}
	return o.DB.SaveTodoThreadFollowups(ctx, id, before, next)
}

func (o DBOverride) Setting(ctx context.Context, key string, out any) (bool, error) {
	if f, ok := o.over.(interface {
		Setting(context.Context, string, any) (bool, error)
	}); ok {
		return f.Setting(ctx, key, out)
	}
	return o.DB.Setting(ctx, key, out)
}

func (o DBOverride) TaskPlan(ctx context.Context, id string) (*db.TaskPlanRow, error) {
	if f, ok := o.over.(interface {
		TaskPlan(context.Context, string) (*db.TaskPlanRow, error)
	}); ok {
		return f.TaskPlan(ctx, id)
	}
	return o.DB.TaskPlan(ctx, id)
}

func (o DBOverride) TaskPlansByID(ctx context.Context, ids []string) ([]db.TaskPlanRow, error) {
	if f, ok := o.over.(interface {
		TaskPlansByID(context.Context, []string) ([]db.TaskPlanRow, error)
	}); ok {
		return f.TaskPlansByID(ctx, ids)
	}
	return o.DB.TaskPlansByID(ctx, ids)
}

func (o DBOverride) TodoThreadState(ctx context.Context, id string) (json.RawMessage, error) {
	if f, ok := o.over.(interface {
		TodoThreadState(context.Context, string) (json.RawMessage, error)
	}); ok {
		return f.TodoThreadState(ctx, id)
	}
	return o.DB.TodoThreadState(ctx, id)
}

func (o DBOverride) UseTodoState(machine db.TodoStateMachine) {
	if f, ok := o.over.(interface {
		UseTodoState(db.TodoStateMachine)
	}); ok {
		f.UseTodoState(machine)
		return
	}
	o.DB.UseTodoState(machine)
}

func (o RepoOverride) FeedConversations(ctx context.Context, refs []string, kinds []string) (map[string][]string, error) {
	if f, ok := o.over.(interface {
		FeedConversations(context.Context, []string, []string) (map[string][]string, error)
	}); ok {
		return f.FeedConversations(ctx, refs, kinds)
	}
	return o.Store.FeedConversations(ctx, refs, kinds)
}

func (o RepoOverride) NoteConversationSpaces(ctx context.Context, rows []db.ConversationSpace) error {
	if f, ok := o.over.(interface {
		NoteConversationSpaces(context.Context, []db.ConversationSpace) error
	}); ok {
		return f.NoteConversationSpaces(ctx, rows)
	}
	return o.Store.NoteConversationSpaces(ctx, rows)
}

func (o RepoOverride) PersonalTodoTaskIDs(ctx context.Context, ids []string) (map[string][]string, error) {
	if f, ok := o.over.(interface {
		PersonalTodoTaskIDs(context.Context, []string) (map[string][]string, error)
	}); ok {
		return f.PersonalTodoTaskIDs(ctx, ids)
	}
	return o.Store.PersonalTodoTaskIDs(ctx, ids)
}

func (o RepoOverride) RecordPersonalTodoHandoff(ctx context.Context, id string, op string, at time.Time, limit int) (bool, error) {
	if f, ok := o.over.(interface {
		RecordPersonalTodoHandoff(context.Context, string, string, time.Time, int) (bool, error)
	}); ok {
		return f.RecordPersonalTodoHandoff(ctx, id, op, at, limit)
	}
	return o.Store.RecordPersonalTodoHandoff(ctx, id, op, at, limit)
}
