package integration_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

var errStaticLedgerUnreadable = errors.New("simulated todo ledger failure")

// staticLedgerFailStore keeps the in-memory settings store and adds the todoStore method set. Every ledger read fails,
// modeling a cold start whose todo inventory cannot be loaded; the gate must refuse instead of treating the unread
// ledger as "no task binding" (#41737). Only ListTodos is reached on the failing load; the remaining methods exist so
// the store satisfies the same structural interface as the production database store.
type staticLedgerFailStore struct {
	*platformtest.MemStore
}

func (s *staticLedgerFailStore) ListTodos(context.Context) ([]db.TodoRow, error) {
	return nil, errStaticLedgerUnreadable
}

func (s *staticLedgerFailStore) ListAllTodoSpaces(context.Context) ([]db.TodoSpaceRow, error) {
	return nil, errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	return nil, errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) CreateTodo(context.Context, db.TodoRow) error {
	return errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) UpdateTodo(context.Context, string, *string, *string, *bool, time.Time) (*db.TodoRow, error) {
	return nil, errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) EditTodo(context.Context, string, db.TodoEdit, time.Time) (*db.TodoRow, error) {
	return nil, errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) SeeTodo(context.Context, string, *time.Time) (*db.TodoRow, error) {
	return nil, errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) AutoSeeTodo(context.Context, string, time.Time, *time.Time, time.Time) (*db.TodoRow, bool, error) {
	return nil, false, errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) RestoreTodo(context.Context, string, time.Time) (*db.TodoRow, error) {
	return nil, errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) SetTodoSomeday(context.Context, string, *time.Time) (*db.TodoRow, error) {
	return nil, errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) ClaimTodoReminder(context.Context, string, time.Time, time.Time) (bool, error) {
	return false, errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) RetitleTodo(context.Context, string, string, string, time.Time) (*db.TodoRow, bool, error) {
	return nil, false, errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) FailTodo(context.Context, string, string, time.Time, ...*db.TodoRun) (*db.TodoRow, error) {
	return nil, errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) AutoDoneTodo(context.Context, string, string, time.Time, time.Time, func() error, ...*db.TodoRun) (*db.TodoRow, bool, error) {
	return nil, false, errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) RetryTodo(context.Context, string, time.Time, ...time.Time) (*db.TodoRow, *db.TodoRun, error) {
	return nil, nil, errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) DeleteTodo(context.Context, string) error {
	return errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) LinkTodoSpace(context.Context, string, string, string, time.Time, db.KeptLinks) (string, error) {
	return "", errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) UnlinkTodoSpace(context.Context, string, string, string, db.KeptLinks) error {
	return errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) RenameTodoSpace(context.Context, string, string, string, db.KeptLinks) (bool, error) {
	return false, errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) LinkTodoAgentWithSource(context.Context, string, string, string, string, string, string, string, string, string, time.Time, ...*db.TodoRun) ([]string, error) {
	return nil, errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) LinkTodoAgentOfDoneTask(context.Context, string, string, string, string, string, string, string, string, string, time.Time, ...*db.TodoRun) ([]string, error) {
	return nil, errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) AutoLinkUnlinkedTodoAgent(context.Context, string, string, string, string, string, string, string, string, string, time.Time, *db.TodoRun) (bool, []string, error) {
	return false, nil, errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) UnlinkTodoAgent(context.Context, string, string, string) error {
	return errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) UpdateTodoAgentSnapshot(context.Context, string, string, string, string) error {
	return errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error) {
	return nil, errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) InsertTodoDecision(context.Context, db.TodoDecisionRow) (bool, error) {
	return false, errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) CommitTodoAnswer(context.Context, string, []db.TodoDecisionRow, map[string]any, time.Time) (*db.TodoRow, []db.TodoDecisionRow, error) {
	return nil, nil, errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) SetTodoDecisionSupersedes(context.Context, string, string, string, time.Time) (*db.TodoDecisionRow, time.Time, error) {
	return nil, time.Time{}, errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) ReportConcern(context.Context, db.TodoDecisionRow, string) (*db.TodoRow, bool, error) {
	return nil, false, errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) ListTodoThreads(context.Context) (map[string]db.TodoThread, error) {
	return nil, errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) SetTodoThread(context.Context, string, db.TodoThread, time.Time) error {
	return errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) ClearTodoThread(context.Context, string, time.Time) (bool, error) {
	return false, errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) SetTodoExternalRun(context.Context, string, assistantwire.TodoExternalRun, time.Time) (*db.TodoRow, error) {
	return nil, errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) CompareAndSetTodoExternalRun(context.Context, string, db.TodoExternalRunReview, time.Time, *db.TodoExternalRunFollowUp) (*db.TodoRow, error) {
	return nil, errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) GetTodo(context.Context, string) (*db.TodoRow, error) {
	return nil, errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) ClearTodoExternalRun(context.Context, string, time.Time) (*db.TodoRow, error) {
	return nil, errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) ListTodoSources(context.Context) (map[string]db.TodoSource, error) {
	return nil, errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) SetTodoSource(context.Context, string, db.TodoSource) error {
	return errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) StopTodoSourceReport(context.Context, string, time.Time) (bool, error) {
	return false, errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) PlanTodoSourceReport(context.Context, string, string, time.Time, bool, *time.Time) (bool, error) {
	return false, errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) ClaimTodoSourceReport(context.Context, string, time.Time, int) (int, string, bool, bool, error) {
	return 0, "", false, false, errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) ReleaseTodoSourceReport(context.Context, string) error {
	return errStaticLedgerUnreadable
}
func (s *staticLedgerFailStore) ClearTodoSourcePlan(context.Context, string) (bool, error) {
	return false, errStaticLedgerUnreadable
}

// TestStaticSupervisionLedgerFailureFailsClosed drives a never-loaded ledger whose first read fails. Both the direct
// tool name and the folded persona_tool_call route must be refused before any target lookup can fall back to an
// empty in-memory book (#41737).
func TestStaticSupervisionLedgerFailureFailsClosed(t *testing.T) {
	s := staticLifecycleServiceWithStore(t, &staticLedgerFailStore{MemStore: &platformtest.MemStore{}})
	for _, via := range []assistantwire.MCPCallVia{"", assistantwire.MCPCallViaFold} {
		res := staticCall(t, s, "side", "agent_read",
			map[string]any{"machine": "box", "session_id": "sidew001"}, via)
		text := staticResultText(res)
		if !res.IsError || !strings.Contains(text, "ledger is temporarily unavailable") {
			t.Fatalf("ledger outage via %q must fail closed: %s", via, text)
		}
	}
}
