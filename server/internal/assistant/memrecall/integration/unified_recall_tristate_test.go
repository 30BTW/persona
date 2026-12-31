package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type todoRecallStore struct {
	*activeQueryTestStore
	todoRows map[string]db.TodoStateRow
	todoErr  error
}

func (s *todoRecallStore) ReadTodoState(_ context.Context, id string) (db.TodoStateRow, error) {
	if s.todoErr != nil {
		return db.TodoStateRow{}, s.todoErr
	}
	row, ok := s.todoRows[id]
	if !ok {
		return db.TodoStateRow{}, db.ErrTodoNotFound
	}
	return row, nil
}

type providerRecallExtensions struct {
	*recallTestExtensions
	extID string
}

func (e *providerRecallExtensions) MemoryRecallWithProvider(ctx context.Context, provider string, p wire.MemoryRecallParams) (wire.MemoryRecallResult, string, error) {
	res, err := e.recallTestExtensions.MemoryRecall(ctx, provider, p)
	if err != nil {
		return wire.MemoryRecallResult{}, "", err
	}
	return res, e.extID, nil
}

func todoRecallFixtureEntries() ([]wire.MemoryEntry, []wire.MemoryRecallItem) {
	entries := []wire.MemoryEntry{
		{
			ID: "mem-open", Text: "qa-open-todo-memory", Domain: "work", Status: "active",
			When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-open"}},
		},
		{
			ID: "mem-closed", Text: "qa-closed-todo-memory", Domain: "work", Status: "active",
			When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-closed"}},
		},
		{
			ID: "mem-missing", Text: "qa-missing-todo-memory", Domain: "work", Status: "active",
			When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-absent"}},
		},
		{
			ID: "mem-malformed", Text: "qa-malformed-todo-memory", Domain: "work", Status: "active",
			When: &wire.MemoryWhen{Mode: "forever", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-open"}},
		},
		{
			ID: "mem-plain", Text: "qa-plain-memory", Domain: "work", Status: "active",
		},
	}
	items := []wire.MemoryRecallItem{
		{ID: "mem-open", Text: "qa-open-todo-memory", Domain: wire.MemoryBriefDomainWork, Status: wire.MemoryRecallItemStatusActive, Kind: wire.MemoryRecallKindWorkflowCard},
		{ID: "mem-closed", Text: "qa-closed-todo-memory", Domain: wire.MemoryBriefDomainWork, Status: wire.MemoryRecallItemStatusActive, Kind: wire.MemoryRecallKindWorkflowCard},
		{ID: "mem-missing", Text: "qa-missing-todo-memory", Domain: wire.MemoryBriefDomainWork, Status: wire.MemoryRecallItemStatusActive, Kind: wire.MemoryRecallKindWorkflowCard},
		{ID: "mem-malformed", Text: "qa-malformed-todo-memory", Domain: wire.MemoryBriefDomainWork, Status: wire.MemoryRecallItemStatusActive, Kind: wire.MemoryRecallKindWorkflowCard},
		{ID: "mem-plain", Text: "qa-plain-memory", Domain: wire.MemoryBriefDomainWork, Status: wire.MemoryRecallItemStatusActive, Kind: wire.MemoryRecallKindWorkflowCard},
	}
	return entries, items
}

func TestUnifiedRecallTodoBoundFailClosedIntegration(t *testing.T) {
	ctx := t.Context()
	t.Setenv(memrecall.EnvMemoryRecall, "1")
	entries, items := todoRecallFixtureEntries()

	t.Run("memory_applicability off preserves one-step rollback without extra todo filtering", func(t *testing.T) {
		t.Setenv(memrecall.EnvMemoryActiveRecall, "1")
		for _, tc := range []struct {
			name     string
			profile  map[string]any
			readErr  error
			wantText string
		}{
			{
				name:     "default unset",
				profile:  map[string]any{"main": "qa-main"},
				wantText: "qa-closed-todo-memory",
			},
			{
				name:     "explicit false even when trusted read fails",
				profile:  map[string]any{"main": "qa-main", "memory_applicability": false},
				readErr:  errors.New("entries unavailable"),
				wantText: "qa-closed-todo-memory",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				st := &todoRecallStore{
					activeQueryTestStore: &activeQueryTestStore{
						recallTestStore: &recallTestStore{
							MemStore: &platformtest.MemStore{},
							spaces:   map[string]string{"qa-main": ""},
						},
					},
					todoRows: map[string]db.TodoStateRow{
						"todo-open":   {State: db.TodoStateRecord{Lifecycle: "open", ExecutionState: "idle"}},
						"todo-closed": {State: db.TodoStateRecord{Lifecycle: "closed", CloseReason: "user_done", ExecutionState: "idle"}},
					},
				}
				if err := st.PutSetting(ctx, settings.ProfileKey, tc.profile); err != nil {
					t.Fatal(err)
				}
				reads := []extmgr.MemorySourceRead{{
					Extension: "qa-memory",
					Pages:     []wire.MemoryEntriesResult{{Tagged: true, Entries: entries}},
					Err:       tc.readErr,
				}}
				newSvc := func() (*assistant.Service, *providerRecallExtensions) {
					ext := &providerRecallExtensions{
						extID: "qa-memory",
						recallTestExtensions: &recallTestExtensions{
							reads: reads,
							res:   wire.MemoryRecallResult{Items: items, TotalBytes: 512},
						},
					}
					svc := assistant.New(assistant.Options{
						ID:      "assistant",
						Hub:     &recallTestHub{},
						Devices: recallTestDevices{FakeDevices: &platformtest.FakeDevices{}},
						Store:   func() assistant.Store { return st },
						Modules: []modapi.Module{},
						Logf:    func(string, ...any) {},
					})
					t.Cleanup(svc.Close)
					svc.SetExtensions(ext)
					return svc, ext
				}

				unifiedSvc, _ := newSvc()
				got := unifiedSvc.Context(ctx, assistant.ContextParams{
					MachineID: "qa-machine",
					SessionID: "qa-main",
					Query:     "Check rollout notes",
				}).Text
				if !strings.Contains(got, tc.wantText) {
					t.Fatalf("unified recall filtered closed to-do memory while memory_applicability is off:\n%s", got)
				}

				activeSvc, _ := newSvc()
				res := activeSvc.Tool(ctx, assistant.ToolCall{
					Name:      "decisions_query",
					Arguments: json.RawMessage(`{"query":"rollout notes"}`),
					MachineID: "qa-machine",
					SessionID: "qa-main",
				})
				ids, _ := decodeDecisionsQueryResult(t, res)
				if !slices.Contains(ids, "mem-closed") {
					t.Fatalf("active recall filtered closed to-do memory while memory_applicability is off: %q", ids)
				}

				errSvc, errExt := newSvc()
				errExt.mu.Lock()
				errExt.res = wire.MemoryRecallResult{
					Items: []wire.MemoryRecallItem{
						{ID: "mem-closed", DoInstead: "rollback step", Domain: wire.MemoryBriefDomainWork, Status: wire.MemoryRecallItemStatusActive},
					},
					TotalBytes: 256,
				}
				errExt.mu.Unlock()
				raw, err := json.Marshal(assistantwire.ToolErrorRecallQuery{SessionID: "qa-main", ToolScope: "go_test", ErrorSig: "exit_1"})
				if err != nil {
					t.Fatal(err)
				}
				out, handled, err := errSvc.NodeRequest(ctx, "qa-machine", assistantwire.NodeToolErrorRecall, raw)
				if err != nil || !handled {
					t.Fatalf("NodeToolErrorRecall handled=%v err=%v", handled, err)
				}
				reply, ok := out.(assistantwire.ToolErrorRecallReply)
				if !ok || reply.ItemID != "mem-closed" {
					t.Fatalf("tool_error recall filtered while memory_applicability is off: %+v", out)
				}
			})
		}
	})

	t.Run("dual extension same local id collision enforces provider todo state fail-closed", func(t *testing.T) {
		t.Setenv(memrecall.EnvMemoryActiveRecall, "1")
		for _, tc := range []struct {
			name       string
			firstEntry wire.MemoryEntry
			secondRef  string
		}{
			{
				name:       "plain first then closed todo-bound second",
				firstEntry: wire.MemoryEntry{ID: "shared-id", Text: "ext-a plain note", Domain: "work", Status: "active"},
				secondRef:  "todo-closed",
			},
			{
				name:       "plain first then unknown todo-bound second",
				firstEntry: wire.MemoryEntry{ID: "shared-id", Text: "ext-a plain note", Domain: "work", Status: "active"},
				secondRef:  "todo-missing",
			},
			{
				name: "open todo-bound first then closed todo-bound second",
				firstEntry: wire.MemoryEntry{
					ID: "shared-id", Text: "ext-a open todo note", Domain: "work", Status: "active",
					When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-open"}},
				},
				secondRef: "todo-closed",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				st := &todoRecallStore{
					activeQueryTestStore: &activeQueryTestStore{
						recallTestStore: &recallTestStore{
							MemStore: &platformtest.MemStore{},
							spaces:   map[string]string{"qa-main": ""},
						},
					},
					todoRows: map[string]db.TodoStateRow{
						"todo-open":   {State: db.TodoStateRecord{Lifecycle: "open", ExecutionState: "idle"}},
						"todo-closed": {State: db.TodoStateRecord{Lifecycle: "closed", CloseReason: "user_done", ExecutionState: "idle"}},
					},
				}
				if err := st.PutSetting(ctx, settings.ProfileKey, map[string]any{
					"main":                 "qa-main",
					"memory_applicability": true,
				}); err != nil {
					t.Fatal(err)
				}
				secondEntry := wire.MemoryEntry{
					ID: "shared-id", Text: "ext-b blocked todo note", Domain: "work", Status: "active",
					When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: tc.secondRef}},
				}
				ext := &providerRecallExtensions{
					extID: "ext-b",
					recallTestExtensions: &recallTestExtensions{
						reads: []extmgr.MemorySourceRead{
							{Extension: "ext-a", Pages: []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{tc.firstEntry}}}},
							{Extension: "ext-b", Pages: []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{secondEntry}}}},
						},
						res: wire.MemoryRecallResult{
							Items: []wire.MemoryRecallItem{
								{ID: "shared-id", Text: "ext-b blocked todo note", DoInstead: "blocked step", Domain: wire.MemoryBriefDomainWork, Status: wire.MemoryRecallItemStatusActive, Kind: wire.MemoryRecallKindWorkflowCard},
							},
							TotalBytes: 256,
						},
					},
				}
				svc := assistant.New(assistant.Options{
					ID:      "assistant",
					Hub:     &recallTestHub{},
					Devices: recallTestDevices{FakeDevices: &platformtest.FakeDevices{}},
					Store:   func() assistant.Store { return st },
					Modules: []modapi.Module{},
					Logf:    func(string, ...any) {},
				})
				t.Cleanup(svc.Close)
				svc.SetExtensions(ext)

				got := svc.Context(ctx, assistant.ContextParams{
					MachineID: "qa-machine",
					SessionID: "qa-main",
					Query:     "Check rollout notes",
				}).Text
				if strings.Contains(got, "ext-b blocked todo note") {
					t.Fatalf("colliding ext-b todo-bound memory leaked past ext-a dedup:\n%s", got)
				}

				res := svc.Tool(ctx, assistant.ToolCall{
					Name:      "decisions_query",
					Arguments: json.RawMessage(`{"query":"rollout notes"}`),
					MachineID: "qa-machine",
					SessionID: "qa-main",
				})
				ids, _ := decodeDecisionsQueryResult(t, res)
				if slices.Contains(ids, "shared-id") {
					t.Fatalf("colliding ext-b todo-bound memory leaked in active recall: %q", ids)
				}

				raw, err := json.Marshal(assistantwire.ToolErrorRecallQuery{SessionID: "qa-main", ToolScope: "go_test", ErrorSig: "exit_1"})
				if err != nil {
					t.Fatal(err)
				}
				out, handled, err := svc.NodeRequest(ctx, "qa-machine", assistantwire.NodeToolErrorRecall, raw)
				if err != nil || !handled {
					t.Fatalf("NodeToolErrorRecall handled=%v err=%v", handled, err)
				}
				if reply, ok := out.(assistantwire.ToolErrorRecallReply); !ok || reply.ItemID != "" {
					t.Fatalf("colliding ext-b todo-bound memory leaked in tool_error recall: %+v", out)
				}
			})
		}
	})

	t.Run("tri-state allows open and plain while hiding closed, missing, and malformed before accounting", func(t *testing.T) {
		st := &todoRecallStore{
			activeQueryTestStore: &activeQueryTestStore{
				recallTestStore: &recallTestStore{
					MemStore: &platformtest.MemStore{},
					spaces:   map[string]string{"qa-main": ""},
				},
			},
			todoRows: map[string]db.TodoStateRow{
				"todo-open":   {State: db.TodoStateRecord{Lifecycle: "open", ExecutionState: "idle"}},
				"todo-closed": {State: db.TodoStateRecord{Lifecycle: "closed", CloseReason: "user_done", ExecutionState: "idle"}},
			},
		}
		if err := st.PutSetting(ctx, settings.ProfileKey, map[string]any{"main": "qa-main", "memory_applicability": true}); err != nil {
			t.Fatal(err)
		}
		ext := &providerRecallExtensions{
			extID: "qa-memory",
			recallTestExtensions: &recallTestExtensions{
				reads: []extmgr.MemorySourceRead{{
					Extension: "qa-memory",
					Pages:     []wire.MemoryEntriesResult{{Tagged: true, Entries: entries}},
				}},
				res: wire.MemoryRecallResult{Items: items, TotalBytes: 512},
			},
		}
		svc := assistant.New(assistant.Options{
			ID:      "assistant",
			Hub:     &recallTestHub{},
			Store:   func() assistant.Store { return st },
			Modules: []modapi.Module{},
			Logf:    func(string, ...any) {},
		})
		t.Cleanup(svc.Close)
		svc.SetExtensions(ext)

		got := svc.Context(ctx, assistant.ContextParams{
			MachineID: "qa-machine",
			SessionID: "qa-main",
			Query:     "Check rollout notes",
		}).Text

		for _, want := range []string{"qa-open-todo-memory", "qa-plain-memory"} {
			if !strings.Contains(got, want) {
				t.Fatalf("missing allowed memory %q:\n%s", want, got)
			}
		}
		for _, blocked := range []string{"qa-closed-todo-memory", "qa-missing-todo-memory", "qa-malformed-todo-memory"} {
			if strings.Contains(got, blocked) {
				t.Fatalf("blocked to-do memory %q leaked into unified recall:\n%s", blocked, got)
			}
		}

		// Second turn triggers phase_shift; ExcludeIds must contain only accepted items, never rejected ones.
		_ = svc.Context(ctx, assistant.ContextParams{
			MachineID: "qa-machine",
			SessionID: "qa-main",
			Query:     "Follow up on rollout checklist",
		})
		calls := ext.snapshotCalls()
		if len(calls) != 2 {
			t.Fatalf("recall calls = %d, want 2", len(calls))
		}
		wantExclude := []wire.MemoryRecallItemID{"mem-open", "mem-plain"}
		if !slices.Equal(calls[1].ExcludeIds, wantExclude) {
			t.Fatalf("phase_shift ExcludeIds = %q, want %q", calls[1].ExcludeIds, wantExclude)
		}
	})

	t.Run("store error and missing todo store fail closed on todo-bound while keeping plain", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			store func() assistant.Store
		}{
			{
				name: "todo store read error",
				store: func() assistant.Store {
					st := &todoRecallStore{
						activeQueryTestStore: &activeQueryTestStore{
							recallTestStore: &recallTestStore{
								MemStore: &platformtest.MemStore{},
								spaces:   map[string]string{"qa-main": ""},
							},
						},
						todoErr: errors.New("store unavailable"),
					}
					_ = st.PutSetting(ctx, settings.ProfileKey, map[string]any{"main": "qa-main", "memory_applicability": true})
					return st
				},
			},
			{
				name: "store without ReadTodoState",
				store: func() assistant.Store {
					st := &recallTestStore{
						MemStore: &platformtest.MemStore{},
						spaces:   map[string]string{"qa-main": ""},
					}
					_ = st.PutSetting(ctx, settings.ProfileKey, map[string]any{"main": "qa-main", "memory_applicability": true})
					return st
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				st := tc.store()
				ext := &providerRecallExtensions{
					extID: "qa-memory",
					recallTestExtensions: &recallTestExtensions{
						reads: []extmgr.MemorySourceRead{{
							Extension: "qa-memory",
							Pages:     []wire.MemoryEntriesResult{{Tagged: true, Entries: entries}},
						}},
						res: wire.MemoryRecallResult{Items: items, TotalBytes: 512},
					},
				}
				svc := assistant.New(assistant.Options{
					ID:      "assistant",
					Hub:     &recallTestHub{},
					Store:   func() assistant.Store { return st },
					Modules: []modapi.Module{},
					Logf:    func(string, ...any) {},
				})
				t.Cleanup(svc.Close)
				svc.SetExtensions(ext)

				got := svc.Context(ctx, assistant.ContextParams{
					MachineID: "qa-machine",
					SessionID: "qa-main",
					Query:     "Check rollout notes",
				}).Text
				if !strings.Contains(got, "qa-plain-memory") {
					t.Fatalf("non-todo memory missing:\n%s", got)
				}
				for _, blocked := range []string{"qa-open-todo-memory", "qa-closed-todo-memory", "qa-missing-todo-memory", "qa-malformed-todo-memory"} {
					if strings.Contains(got, blocked) {
						t.Fatalf("todo-bound memory %q leaked under %s:\n%s", blocked, tc.name, got)
					}
				}
			})
		}
	})

	t.Run("failed trusted metadata load fails closed on all recalled items", func(t *testing.T) {
		st := &todoRecallStore{
			activeQueryTestStore: &activeQueryTestStore{
				recallTestStore: &recallTestStore{
					MemStore: &platformtest.MemStore{},
					spaces:   map[string]string{"qa-main": ""},
				},
			},
			todoRows: map[string]db.TodoStateRow{
				"todo-open": {State: db.TodoStateRecord{Lifecycle: "open", ExecutionState: "idle"}},
			},
		}
		if err := st.PutSetting(ctx, settings.ProfileKey, map[string]any{"main": "qa-main", "memory_applicability": true}); err != nil {
			t.Fatal(err)
		}
		ext := &providerRecallExtensions{
			extID: "qa-memory",
			recallTestExtensions: &recallTestExtensions{
				reads: []extmgr.MemorySourceRead{{
					Extension: "qa-memory",
					Err:       errors.New("entries unavailable"),
				}},
				res: wire.MemoryRecallResult{Items: items, TotalBytes: 512},
			},
		}
		svc := assistant.New(assistant.Options{
			ID:      "assistant",
			Hub:     &recallTestHub{},
			Store:   func() assistant.Store { return st },
			Modules: []modapi.Module{},
			Logf:    func(string, ...any) {},
		})
		t.Cleanup(svc.Close)
		svc.SetExtensions(ext)

		got := svc.Context(ctx, assistant.ContextParams{
			MachineID: "qa-machine",
			SessionID: "qa-main",
			Query:     "Check rollout notes",
		}).Text
		for _, blocked := range []string{"qa-open-todo-memory", "qa-closed-todo-memory", "qa-missing-todo-memory", "qa-plain-memory"} {
			if strings.Contains(got, blocked) {
				t.Fatalf("recalled memory %q leaked while trusted metadata read failed:\n%s", blocked, got)
			}
		}
	})
}

type sceneConfiguredRecallExtensions struct {
	*providerRecallExtensions
	sceneErr error
}

func (*sceneConfiguredRecallExtensions) MemorySceneConfigured() bool { return true }

func (*sceneConfiguredRecallExtensions) PrimaryMemoryConfigured() bool { return true }

func (e *sceneConfiguredRecallExtensions) PrimaryMemorySceneReads(ctx context.Context, b extmgr.MemoryReadBounds, p wire.MemoryEntriesParams, personal bool) []extmgr.MemorySourceRead {
	if !personal || p.CallerScene != wire.MemoryCallerSceneOwnerMain || len(p.Layers) != 0 {
		return nil
	}
	return e.MemorySceneReads(ctx, b, p)
}

func (e *sceneConfiguredRecallExtensions) MemorySceneReads(ctx context.Context, b extmgr.MemoryReadBounds, p wire.MemoryEntriesParams) []extmgr.MemorySourceRead {
	if e.sceneErr != nil {
		return []extmgr.MemorySourceRead{{Extension: e.extID, Err: e.sceneErr}}
	}
	return e.providerRecallExtensions.MemorySceneReads(ctx, b, p)
}

func TestUnifiedRecallSceneConfiguredTodoTriStateIntegration(t *testing.T) {
	ctx := t.Context()
	t.Setenv(memrecall.EnvMemoryRecall, "1")
	entries, items := todoRecallFixtureEntries()
	entries = append(entries,
		wire.MemoryEntry{ID: "workflow", Text: "Review the release checklist", Domain: "work", Status: "active", Layer: "domain_principle", SourceRef: "external:workflow.md"},
		wire.MemoryEntry{ID: "closed-fact", Text: "Closed rollout detail", Domain: "work", Status: "active", Layer: "fact", SourceRef: "external:workflow.md", When: entries[1].When},
	)

	newSceneSvc := func(t *testing.T, sceneErr error) (*assistant.Service, *sceneConfiguredRecallExtensions) {
		t.Helper()
		st := &todoRecallStore{
			activeQueryTestStore: &activeQueryTestStore{
				recallTestStore: &recallTestStore{
					MemStore: &platformtest.MemStore{},
					spaces:   map[string]string{"qa-main": ""},
				},
			},
			todoRows: map[string]db.TodoStateRow{
				"todo-open":   {State: db.TodoStateRecord{Lifecycle: "open", ExecutionState: "idle"}},
				"todo-closed": {State: db.TodoStateRecord{Lifecycle: "closed", CloseReason: "user_done", ExecutionState: "idle"}},
			},
		}
		if err := st.PutSetting(ctx, settings.ProfileKey, map[string]any{"main": "qa-main", "memory_applicability": true}); err != nil {
			t.Fatal(err)
		}
		ext := &sceneConfiguredRecallExtensions{
			sceneErr: sceneErr,
			providerRecallExtensions: &providerRecallExtensions{
				extID: "qa-scene-memory",
				recallTestExtensions: &recallTestExtensions{
					sceneReads: []extmgr.MemorySourceRead{{
						Extension:    "qa-scene-memory",
						SceneMatched: true,
						Pages:        []wire.MemoryEntriesResult{{Tagged: true, Entries: entries}},
					}},
					res: wire.MemoryRecallResult{Items: items, TotalBytes: 512},
				},
			},
		}
		svc := assistant.New(assistant.Options{
			ID:      "assistant",
			Hub:     &recallTestHub{kb: &assistantwire.KBSettings{}},
			KB:      &knowledge.Options{Dir: t.TempDir()},
			Devices: recallTestDevices{FakeDevices: &platformtest.FakeDevices{}},
			Store:   func() assistant.Store { return st },
			Modules: []modapi.Module{},
			Logf:    func(string, ...any) {},
		})
		t.Cleanup(svc.Close)
		svc.SetExtensions(ext)
		return svc, ext
	}

	t.Run("scene configured cold and repeat turns allow open and plain while hiding closed and missing", func(t *testing.T) {
		svc, ext := newSceneSvc(t, nil)
		for turn, q := range []string{"Check rollout notes", "Verify rollout status again"} {
			got := svc.Context(ctx, assistant.ContextParams{
				MachineID: "qa-machine",
				SessionID: "qa-main",
				Query:     q,
			}).Text
			if ext.snapshotSceneCalls() != turn+1 || len(ext.snapshotCalls()) != 0 {
				t.Fatalf("turn %d: scene reads = %d, separate recalls = %d", turn, ext.snapshotSceneCalls(), len(ext.snapshotCalls()))
			}
			if turn == 0 {
				for _, want := range []string{"qa-open-todo-memory", "qa-plain-memory", "Review the release checklist"} {
					if !strings.Contains(got, want) {
						t.Fatalf("turn %d scene-configured recall dropped allowed memory %q:\n%s", turn, want, got)
					}
				}
			}
			for _, blocked := range []string{"qa-closed-todo-memory", "qa-missing-todo-memory", "qa-malformed-todo-memory", "Closed rollout detail"} {
				if strings.Contains(got, blocked) {
					t.Fatalf("turn %d scene-configured recall leaked blocked memory %q:\n%s", turn, blocked, got)
				}
			}
		}
	})

	t.Run("scene configured active and tool_error recall enforce tri-state", func(t *testing.T) {
		t.Setenv(memrecall.EnvMemoryActiveRecall, "1")
		svc, ext := newSceneSvc(t, nil)
		res := svc.Tool(ctx, assistant.ToolCall{
			Name:      "decisions_query",
			Arguments: json.RawMessage(`{"query":"rollout notes"}`),
			MachineID: "qa-machine",
			SessionID: "qa-main",
		})
		ids, omitted := decodeDecisionsQueryResult(t, res)
		if omitted != "" || !slices.Equal(ids, []string{"mem-open", "mem-plain"}) {
			t.Fatalf("scene-configured active recall = (%q, %q), want ([mem-open mem-plain], \"\")", ids, omitted)
		}

		ext.mu.Lock()
		ext.res = wire.MemoryRecallResult{
			Items: []wire.MemoryRecallItem{
				{ID: "mem-closed", DoInstead: "blocked scene step", Domain: wire.MemoryBriefDomainWork, Status: wire.MemoryRecallItemStatusActive},
				{ID: "mem-open", DoInstead: "allowed scene step", Domain: wire.MemoryBriefDomainWork, Status: wire.MemoryRecallItemStatusActive},
			},
			TotalBytes: 256,
		}
		ext.mu.Unlock()
		raw, err := json.Marshal(assistantwire.ToolErrorRecallQuery{SessionID: "qa-main", ToolScope: "go_test", ErrorSig: "exit_1"})
		if err != nil {
			t.Fatal(err)
		}
		out, handled, err := svc.NodeRequest(ctx, "qa-machine", assistantwire.NodeToolErrorRecall, raw)
		if err != nil || !handled {
			t.Fatalf("scene-configured NodeToolErrorRecall handled=%v err=%v", handled, err)
		}
		reply, ok := out.(assistantwire.ToolErrorRecallReply)
		if !ok || reply.ItemID != "mem-open" || reply.Antidote != "allowed scene step" {
			t.Fatalf("scene-configured tool_error reply = %+v", out)
		}
	})

	t.Run("scene configured dual extension same local id collision fails closed", func(t *testing.T) {
		st := &todoRecallStore{
			activeQueryTestStore: &activeQueryTestStore{
				recallTestStore: &recallTestStore{
					MemStore: &platformtest.MemStore{},
					spaces:   map[string]string{"qa-main": ""},
				},
			},
			todoRows: map[string]db.TodoStateRow{
				"todo-open":   {State: db.TodoStateRecord{Lifecycle: "open", ExecutionState: "idle"}},
				"todo-closed": {State: db.TodoStateRecord{Lifecycle: "closed", CloseReason: "user_done", ExecutionState: "idle"}},
			},
		}
		if err := st.PutSetting(ctx, settings.ProfileKey, map[string]any{"main": "qa-main", "memory_applicability": true}); err != nil {
			t.Fatal(err)
		}
		ext := &sceneConfiguredRecallExtensions{
			providerRecallExtensions: &providerRecallExtensions{
				extID: "ext-b",
				recallTestExtensions: &recallTestExtensions{
					sceneReads: []extmgr.MemorySourceRead{
						{
							Extension:    "ext-a",
							SceneMatched: true,
							Pages: []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{
								{ID: "shared-id", Text: "ext-a open", Domain: "work", Status: "active", When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-open"}}},
							}}},
						},
						{
							Extension:    "ext-b",
							SceneMatched: true,
							Pages: []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{
								{ID: "shared-id", Text: "ext-b closed scene note", Domain: "work", Status: "active", When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-closed"}}},
							}}},
						},
					},
					res: wire.MemoryRecallResult{
						Items: []wire.MemoryRecallItem{
							{ID: "shared-id", Text: "ext-b closed scene note", Domain: wire.MemoryBriefDomainWork, Status: wire.MemoryRecallItemStatusActive, Kind: wire.MemoryRecallKindWorkflowCard},
						},
						TotalBytes: 256,
					},
				},
			},
		}
		svc := assistant.New(assistant.Options{
			ID:      "assistant",
			Hub:     &recallTestHub{kb: &assistantwire.KBSettings{}},
			KB:      &knowledge.Options{Dir: t.TempDir()},
			Devices: recallTestDevices{FakeDevices: &platformtest.FakeDevices{}},
			Store:   func() assistant.Store { return st },
			Modules: []modapi.Module{},
			Logf:    func(string, ...any) {},
		})
		t.Cleanup(svc.Close)
		svc.SetExtensions(ext)

		got := svc.Context(ctx, assistant.ContextParams{
			MachineID: "qa-machine",
			SessionID: "qa-main",
			Query:     "Check rollout notes",
		}).Text
		if strings.Contains(got, "ext-b closed scene note") {
			t.Fatalf("scene-configured colliding ext-b memory leaked:\n%s", got)
		}
	})

	t.Run("scene configured read error fails closed on all items", func(t *testing.T) {
		svc, _ := newSceneSvc(t, errors.New("scene provider error"))
		got := svc.Context(ctx, assistant.ContextParams{
			MachineID: "qa-machine",
			SessionID: "qa-main",
			Query:     "Check rollout notes",
		}).Text
		for _, blocked := range []string{"qa-open-todo-memory", "qa-closed-todo-memory", "qa-missing-todo-memory", "qa-plain-memory"} {
			if strings.Contains(got, blocked) {
				t.Fatalf("scene-configured error leaked memory %q:\n%s", blocked, got)
			}
		}
	})
}

func TestActiveAndToolErrorRecallTodoTriStateIntegration(t *testing.T) {
	ctx := t.Context()
	t.Setenv(memrecall.EnvMemoryRecall, "1")
	t.Setenv(memrecall.EnvMemoryActiveRecall, "1")
	entries, items := todoRecallFixtureEntries()

	st := &todoRecallStore{
		activeQueryTestStore: &activeQueryTestStore{
			recallTestStore: &recallTestStore{
				MemStore: &platformtest.MemStore{},
				spaces:   map[string]string{"qa-main": ""},
			},
		},
		todoRows: map[string]db.TodoStateRow{
			"todo-open":   {State: db.TodoStateRecord{Lifecycle: "open", ExecutionState: "idle"}},
			"todo-closed": {State: db.TodoStateRecord{Lifecycle: "closed", CloseReason: "user_done", ExecutionState: "idle"}},
		},
	}
	if err := st.PutSetting(ctx, settings.ProfileKey, map[string]any{"main": "qa-main", "memory_applicability": true}); err != nil {
		t.Fatal(err)
	}
	ext := &providerRecallExtensions{
		extID: "qa-memory",
		recallTestExtensions: &recallTestExtensions{
			reads: []extmgr.MemorySourceRead{{
				Extension: "qa-memory",
				Pages:     []wire.MemoryEntriesResult{{Tagged: true, Entries: entries}},
			}},
			res: wire.MemoryRecallResult{Items: items, TotalBytes: 512},
		},
	}
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     &recallTestHub{},
		Devices: recallTestDevices{FakeDevices: &platformtest.FakeDevices{}},
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {},
	})
	t.Cleanup(svc.Close)
	svc.SetExtensions(ext)

	t.Run("decisions_query active recall filters closed, missing, and malformed todo-bound items", func(t *testing.T) {
		res := svc.Tool(ctx, assistant.ToolCall{
			Name:      "decisions_query",
			Arguments: json.RawMessage(`{"query":"rollout notes"}`),
			MachineID: "qa-machine",
			SessionID: "qa-main",
		})
		ids, omitted := decodeDecisionsQueryResult(t, res)
		if omitted != "" {
			t.Fatalf("omitted = %q, want empty", omitted)
		}
		want := []string{"mem-open", "mem-plain"}
		if !slices.Equal(ids, want) {
			t.Fatalf("active recall ids = %q, want %q", ids, want)
		}
	})

	t.Run("tool_error recall skips closed/missing todo-bound items and returns allowed fallback", func(t *testing.T) {
		ext.mu.Lock()
		ext.res = wire.MemoryRecallResult{
			Items: []wire.MemoryRecallItem{
				{ID: "mem-closed", Text: "qa-closed-todo-memory", DoInstead: "do not run closed step", Domain: wire.MemoryBriefDomainWork, Status: wire.MemoryRecallItemStatusActive},
				{ID: "mem-missing", Text: "qa-missing-todo-memory", DoInstead: "do not run missing step", Domain: wire.MemoryBriefDomainWork, Status: wire.MemoryRecallItemStatusActive},
				{ID: "mem-plain", Text: "qa-plain-memory", DoInstead: "run safe plain step", Domain: wire.MemoryBriefDomainWork, Status: wire.MemoryRecallItemStatusActive},
			},
			TotalBytes: 256,
		}
		ext.mu.Unlock()
		raw, err := json.Marshal(assistantwire.ToolErrorRecallQuery{
			SessionID: "qa-main",
			ToolScope: "go_test",
			ErrorSig:  "exit_1",
		})
		if err != nil {
			t.Fatal(err)
		}
		out, handled, err := svc.NodeRequest(ctx, "qa-machine", assistantwire.NodeToolErrorRecall, raw)
		if err != nil || !handled {
			t.Fatalf("NodeToolErrorRecall handled=%v err=%v", handled, err)
		}
		reply, ok := out.(assistantwire.ToolErrorRecallReply)
		if !ok {
			t.Fatalf("unexpected reply type %T", out)
		}
		if reply.ItemID != "mem-plain" || reply.Antidote != "run safe plain step" {
			t.Fatalf("tool_error reply = %+v, want mem-plain / run safe plain step", reply)
		}
	})
}

type primarySearchTestExtensions struct {
	*recallTestExtensions
	entries []wire.MemoryEntry
}

func (*primarySearchTestExtensions) PrimaryMemoryConfigured() bool { return true }

func (e *primarySearchTestExtensions) PrimaryMemorySceneReads(context.Context, extmgr.MemoryReadBounds, wire.MemoryEntriesParams, bool) []extmgr.MemorySourceRead {
	return []extmgr.MemorySourceRead{{
		Extension:    "qa-search",
		SceneMatched: true,
		Pages:        []wire.MemoryEntriesResult{{Tagged: true, Entries: e.entries}},
	}}
}

func TestKBSearchMemoryApplicabilityToggleIntegration(t *testing.T) {
	ctx := t.Context()

	entries := []wire.MemoryEntry{
		{
			ID: "kb-open", Text: "Warehouse open task rule", SourceRef: "project:warehouse", Status: "active",
			When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-open"}},
		},
		{
			ID: "kb-closed", Text: "Warehouse closed task rule", SourceRef: "project:warehouse", Status: "active",
			When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-closed"}},
		},
		{
			ID: "kb-plain", Text: "Warehouse evergreen rule", SourceRef: "project:warehouse", Status: "active",
		},
	}

	for _, tc := range []struct {
		name       string
		profile    map[string]any
		wantClosed bool
	}{
		{"default off preserves closed entry", map[string]any{"main": "qa-main"}, true},
		{"explicit false preserves closed entry", map[string]any{"main": "qa-main", "memory_applicability": false}, true},
		{"enabled enforces tri-state fail-closed", map[string]any{"main": "qa-main", "memory_applicability": true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kbDir := t.TempDir()
			kbStore, err := kb.NewStore(kbDir)
			if err != nil {
				t.Fatal(err)
			}
			eng := &kb.Engine{Store: kbStore}
			if _, err := eng.ApplyUser(kb.KindProject, "warehouse", kb.UserUpdate{}); err != nil {
				t.Fatal(err)
			}
			st := &todoRecallStore{
				activeQueryTestStore: &activeQueryTestStore{
					recallTestStore: &recallTestStore{
						MemStore: &platformtest.MemStore{},
						spaces:   map[string]string{"qa-main": ""},
					},
				},
				todoRows: map[string]db.TodoStateRow{
					"todo-open":   {State: db.TodoStateRecord{Lifecycle: "open", ExecutionState: "idle"}},
					"todo-closed": {State: db.TodoStateRecord{Lifecycle: "closed", CloseReason: "user_done", ExecutionState: "idle"}},
				},
			}
			if err := st.PutSetting(ctx, settings.ProfileKey, tc.profile); err != nil {
				t.Fatal(err)
			}
			svc := assistant.New(assistant.Options{
				ID: "assistant",
				Hub: &recallTestHub{
					kb: &assistantwire.KBSettings{},
					sessions: []proto.Session{{
						MachineID: "qa-machine",
						SessionID: "qa-main",
						Assistant: true,
					}},
				},
				Devices: recallTestDevices{FakeDevices: &platformtest.FakeDevices{}},
				Store:   func() assistant.Store { return st },
				KB:      &knowledge.Options{Dir: kbDir},
				Modules: []modapi.Module{},
				Logf:    func(string, ...any) {},
			})
			t.Cleanup(svc.Close)
			svc.SetExtensions(&primarySearchTestExtensions{
				recallTestExtensions: &recallTestExtensions{},
				entries:              entries,
			})

			res := svc.Tool(ctx, assistant.ToolCall{
				Name:      "kb_search",
				Arguments: json.RawMessage(`{"query":"warehouse"}`),
				MachineID: "qa-machine",
			})
			if res.IsError || len(res.Content) == 0 {
				t.Fatalf("kb_search failed: %+v", res)
			}
			text := res.Content[0].Text
			if !strings.Contains(text, "Warehouse open task rule") || !strings.Contains(text, "Warehouse evergreen rule") {
				t.Fatalf("kb_search missing allowed rules:\n%s", text)
			}
			if gotClosed := strings.Contains(text, "Warehouse closed task rule"); gotClosed != tc.wantClosed {
				t.Fatalf("kb_search contains closed task rule = %v, want %v:\n%s", gotClosed, tc.wantClosed, text)
			}
		})
	}
}
