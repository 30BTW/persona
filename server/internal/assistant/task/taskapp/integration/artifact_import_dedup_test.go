package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type artifactRepoMemStore struct {
	*closeoutWorkStore
	repoMu       sync.Mutex
	repos        map[string]repository.TaskSet
	receipts     map[string][]string
	importCnt    atomic.Int32
	receiptReads atomic.Int32
}

func newArtifactRepoMemStore() *artifactRepoMemStore {
	return &artifactRepoMemStore{
		closeoutWorkStore: newCloseoutWorkStore(),
		repos:             map[string]repository.TaskSet{},
		receipts:          map[string][]string{},
	}
}

func (s *artifactRepoMemStore) TodoRepositories(_ context.Context, id string) (repository.TaskSet, error) {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()
	return s.repos[id], nil
}

func (s *artifactRepoMemStore) CreateTodoWithRepositories(ctx context.Context, row db.TodoRow, _ repository.CreateBindings) error {
	return s.CreateTodo(ctx, row)
}

func (s *artifactRepoMemStore) SetTodoRepositories(_ context.Context, id string, _ repository.SetInput) (repository.TaskSet, error) {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()
	return s.repos[id], nil
}

func (s *artifactRepoMemStore) SetTodoRepositoryLinks(_ context.Context, id, _ string, _ repository.LinksInput) (repository.TaskSet, error) {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()
	return s.repos[id], nil
}

func (s *artifactRepoMemStore) TodoRepositoryLinkReceipts(_ context.Context, id string) ([]string, error) {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()
	return slices.Clone(s.receipts[id]), nil
}

func (s *artifactRepoMemStore) ListTodoRepositoryLinkReceipts(_ context.Context, ids []string) (map[string][]string, error) {
	s.receiptReads.Add(1)
	s.repoMu.Lock()
	defer s.repoMu.Unlock()
	out := make(map[string][]string, len(ids))
	for _, id := range ids {
		if urls := s.receipts[id]; len(urls) > 0 {
			out[id] = slices.Clone(urls)
		}
	}
	return out, nil
}

func (s *artifactRepoMemStore) ImportTodoRepositoryLinks(_ context.Context, id string, urls []string, _ string) (repository.TaskSet, bool, error) {
	s.importCnt.Add(1)
	s.repoMu.Lock()
	defer s.repoMu.Unlock()
	cur := s.repos[id]
	existing := map[string]bool{}
	for _, r := range cur.Repositories {
		for _, l := range r.Links {
			existing[l.CanonicalURL] = true
		}
	}
	var added []repository.TaskLink
	for _, raw := range urls {
		_, link, err := repository.ParseTaskLink(raw)
		if err != nil {
			return cur, false, err
		}
		if !existing[link.CanonicalURL] {
			link.Role = repository.LinkRoleDelivery
			added = append(added, link)
			existing[link.CanonicalURL] = true
		}
		if !slices.Contains(s.receipts[id], link.CanonicalURL) {
			s.receipts[id] = append(s.receipts[id], link.CanonicalURL)
		}
	}
	if len(added) == 0 {
		return cur, false, nil
	}
	if len(cur.Repositories) == 0 {
		idn, _, _ := repository.ParseTaskLink(added[0].CanonicalURL)
		cur.Repositories = []repository.TaskRepository{{
			RepoID:         "repo_1",
			SourceSnapshot: repository.SourceSnapshot{Identity: idn},
			Links:          added,
		}}
	} else {
		cur.Repositories[0].Links = append(cur.Repositories[0].Links, added...)
	}
	cur.Revision++
	s.repos[id] = cur
	return cur, true, nil
}

func (s *artifactRepoMemStore) seedSavedLink(todoID, rawURL string) {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()
	idn, link, _ := repository.ParseTaskLink(rawURL)
	link.Role = repository.LinkRoleDelivery
	s.repos[todoID] = repository.TaskSet{
		Revision: 1,
		Repositories: []repository.TaskRepository{{
			RepoID:         "repo_1",
			SourceSnapshot: repository.SourceSnapshot{Identity: idn},
			Links:          []repository.TaskLink{link},
		}},
	}
	s.receipts[todoID] = []string{link.CanonicalURL}
}

func (s *artifactRepoMemStore) savedURLs(todoID string) []string {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()
	var out []string
	for _, r := range s.repos[todoID].Repositories {
		for _, l := range r.Links {
			out = append(out, l.CanonicalURL)
		}
	}
	return out
}

type artifactRPCHub struct {
	*closeoutSnapshotHub
	gitPRMu      sync.Mutex
	gitPRHandler func(machine string, params json.RawMessage) (any, error)
	gitPRCalls   atomic.Int32
	gitStatusCnt atomic.Int32
}

func (h *artifactRPCHub) AppCall(ctx context.Context, call w.AppCall) (json.RawMessage, error) {
	if call.Method == w.InboxConfigMethod {
		return json.RawMessage(`{"agent":{"enabled":false}}`), nil
	}
	return h.closeoutSnapshotHub.AppCall(ctx, call)
}

func (h *artifactRPCHub) DeviceCall(ctx context.Context, p w.DeviceCall) (json.RawMessage, error) {
	switch p.Method {
	case proto.MethodGitStatus:
		h.gitStatusCnt.Add(1)
		return json.Marshal(proto.RepositoryIdentity{Version: 1, IsRepo: true, HeadOID: "abc123", PathResolved: true, Cwd: "/code/app"})
	case "git.pr":
		h.gitPRCalls.Add(1)
		h.gitPRMu.Lock()
		fn := h.gitPRHandler
		h.gitPRMu.Unlock()
		if fn == nil {
			return json.RawMessage(`{}`), nil
		}
		res, err := fn(p.Device, p.Params)
		if err != nil {
			return nil, err
		}
		return json.Marshal(res)
	default:
		return h.closeoutSnapshotHub.DeviceCall(ctx, p)
	}
}

func newArtifactDedupEnv(t *testing.T, machine, todoID string, seededWork *db.SessionWork, preSavedPR string, gitPRHandler func(string, json.RawMessage) (any, error)) (*assistant.Service, *artifactRPCHub, *artifactRepoMemStore) {
	t.Helper()
	ctx := t.Context()
	base := newSettleIntegrationHub(t, `{"phase":"blocked","on":"external","line":"waiting"}`)
	base.hello.Locale = "en"
	base.hello.Agents.Triage.SettleSeconds = 1
	st := newArtifactRepoMemStore()
	hub := &artifactRPCHub{
		closeoutSnapshotHub: &closeoutSnapshotHub{settleIntegrationHub: base, workDone: st.workCh},
		gitPRHandler:        gitPRHandler,
	}
	if err := st.PutSetting(ctx, "assistant", map[string]any{"machine_id": "server", "main": "owner"}); err != nil {
		t.Fatal(err)
	}
	linkedAt := time.Now().UTC().Add(-2 * time.Minute)
	if err := st.CreateTodo(ctx, db.TodoRow{
		ID: todoID, Title: "Track PR artifacts", Origin: "owner", ItemType: db.ItemTypeTask,
		CreatedAt: linkedAt, UpdatedAt: linkedAt,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LinkTodoAgentWithSource(ctx, todoID, machine, "s1", "Worker", "/code/app", "claude", "", "manual", "", linkedAt); err != nil {
		t.Fatal(err)
	}
	if preSavedPR != "" {
		st.seedSavedLink(todoID, preSavedPR)
	}
	if seededWork != nil {
		if err := st.PutSessionWork(ctx, *seededWork); err != nil {
			t.Fatal(err)
		}
	}
	hub.setSessions(machine, proto.Session{
		SessionID: "s1", MachineID: machine, Agent: "claude", Cwd: "/code/app",
		Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: linkedAt.Add(time.Minute),
	})
	svc := newService(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: safeTestLogf(t)})
	t.Cleanup(svc.Close)
	// PUT /api/v1/agents/triage triggers publish -> commitSnapshotMode -> loadWorkReport -> loadWork.
	if code, body := resumeHTTPJSON(t, svc, "PUT", "/api/v1/agents/triage", map[string]any{"enabled": true}); code != 200 {
		t.Fatalf("put triage switches: %d %s", code, body)
	}
	return svc, hub, st
}

func triggerInboxPassAndWait(t *testing.T, svc *assistant.Service, st *artifactRepoMemStore, epoch string, seq uint64) {
	t.Helper()
	before := st.receiptReads.Load()
	now := time.Now().UTC()
	err := svc.InboxCollected(t.Context(), w.InboxRound{
		Epoch: epoch,
		Seq:   seq,
		Sources: []w.InboxSource{{
			ID:   "github",
			Name: "GitHub",
			Things: []connectorwire.InboxThing{{
				Thread:  "example/other#999",
				Kind:    "comment",
				Title:   "Inbox ping",
				Sender:  "bot",
				Preview: "ping",
				At:      now.Add(time.Duration(seq) * time.Millisecond),
				Last:    epoch + "-" + string(rune('0'+seq)),
				URL:     "https://github.com/example/other/issues/999",
			}},
		}},
	})
	if err != nil {
		t.Fatalf("InboxCollected(%s,%d): %v", epoch, seq, err)
	}
	// linkInboxTaskURLs reads ListTodoRepositoryLinkReceipts right after its artifact-import loop.
	waitUntil(t, "linkInboxTaskURLs pass completed", func() bool {
		return st.receiptReads.Load() > before
	})
}

func waitGitPRCalls(t *testing.T, hub *artifactRPCHub, want int32) {
	t.Helper()
	waitUntil(t, "git.pr RPC call", func() bool {
		return hub.gitPRCalls.Load() >= want
	})
}

// TestLinkInboxTaskURLsDeduplicatesGitPRRPCs verifies that repeated Inbox passes over an open task
// with PR artifacts issue at most 1 git.pr RPC for a new PR (and 0 RPCs when already saved),
// never relax ownership checks for unowned PRs, and do not spam unsigned gh machines.
func TestLinkInboxTaskURLsDeduplicatesGitPRRPCs(t *testing.T) {
	const (
		ownedPR   = "https://github.com/example/project/pull/101"
		unownedPR = "https://github.com/example/project/pull/102"
	)

	t.Run("already saved PR issues zero git.pr RPCs across repeated passes", func(t *testing.T) {
		turnAt := time.Now().UTC().Add(-time.Minute)
		work := db.SessionWork{
			MachineID: "box", SessionID: "s1", TurnAt: turnAt,
			Work: proto.WorkState{
				Phase:     proto.WorkBlocked,
				On:        proto.WaitExternal,
				Artifacts: []proto.WorkArtifact{{Kind: "pr", Ref: ownedPR}},
			},
		}
		svc, hub, st := newArtifactDedupEnv(t, "box", "todo_saved_pr", &work, ownedPR, nil)
		for seq := uint64(1); seq <= 5; seq++ {
			triggerInboxPassAndWait(t, svc, st, "ep-saved", seq)
		}
		if got := hub.gitPRCalls.Load(); got != 0 {
			t.Fatalf("already-saved PR triggered %d git.pr RPCs, want 0", got)
		}
	})

	t.Run("new owned PR verifies once across 5 passes and saves link", func(t *testing.T) {
		turnAt := time.Now().UTC().Add(-time.Minute)
		work := db.SessionWork{
			MachineID: "box", SessionID: "s1", TurnAt: turnAt,
			Work: proto.WorkState{
				Phase:     proto.WorkBlocked,
				On:        proto.WaitExternal,
				Artifacts: []proto.WorkArtifact{{Kind: "pr", Ref: ownedPR}},
			},
		}
		svc, hub, st := newArtifactDedupEnv(t, "box", "todo_owned_pr", &work, "", func(_ string, _ json.RawMessage) (any, error) {
			return map[string]any{
				"branch": "fix/dedup", "head_oid": "abc123", "viewer": "contributor",
				"pr": map[string]string{"url": ownedPR, "author": "contributor", "head": "fix/dedup", "head_oid": "abc123"},
			}, nil
		})
		for seq := uint64(1); seq <= 5; seq++ {
			triggerInboxPassAndWait(t, svc, st, "ep-owned", seq)
		}
		waitGitPRCalls(t, hub, 1)
		if got := hub.gitPRCalls.Load(); got != 1 {
			t.Fatalf("new owned PR triggered %d git.pr RPCs across 5 passes, want 1", got)
		}
		if saved := st.savedURLs("todo_owned_pr"); !slices.Equal(saved, []string{ownedPR}) {
			t.Fatalf("saved URLs = %v, want [%s]", saved, ownedPR)
		}
	})

	t.Run("unowned PR stays rejected and is not re-queried on the same turn", func(t *testing.T) {
		turnAt := time.Now().UTC().Add(-time.Minute)
		work := db.SessionWork{
			MachineID: "box", SessionID: "s1", TurnAt: turnAt,
			Work: proto.WorkState{
				Phase:     proto.WorkBlocked,
				On:        proto.WaitExternal,
				Artifacts: []proto.WorkArtifact{{Kind: "pr", Ref: unownedPR}},
			},
		}
		svc, hub, st := newArtifactDedupEnv(t, "box", "todo_unowned_pr", &work, "", func(_ string, _ json.RawMessage) (any, error) {
			return map[string]any{
				"branch": "fix/dedup", "head_oid": "abc123", "viewer": "contributor",
				"pr": map[string]string{"url": unownedPR, "author": "someone-else", "head": "other/branch", "head_oid": "def999"},
			}, nil
		})
		for seq := uint64(1); seq <= 5; seq++ {
			triggerInboxPassAndWait(t, svc, st, "ep-unowned", seq)
		}
		waitGitPRCalls(t, hub, 1)
		if got := hub.gitPRCalls.Load(); got != 1 {
			t.Fatalf("unowned PR triggered %d git.pr RPCs across 5 passes, want 1", got)
		}
		if saved := st.savedURLs("todo_unowned_pr"); len(saved) != 0 {
			t.Fatalf("unowned PR was saved despite ownership mismatch: %v", saved)
		}
	})

	t.Run("unsigned gh node cools down after first CodeNotSignedIn error", func(t *testing.T) {
		turnAt := time.Now().UTC().Add(-time.Minute)
		work := db.SessionWork{
			MachineID: "box", SessionID: "s1", TurnAt: turnAt,
			Work: proto.WorkState{
				Phase:     proto.WorkBlocked,
				On:        proto.WaitExternal,
				Artifacts: []proto.WorkArtifact{{Kind: "pr", Ref: ownedPR}},
			},
		}
		svc, hub, st := newArtifactDedupEnv(t, "box", "todo_unsigned_gh", &work, "", func(_ string, _ json.RawMessage) (any, error) {
			return nil, &rpc.Error{Code: proto.CodeNotSignedIn, Message: "gh is not signed in on this machine"}
		})
		for seq := uint64(1); seq <= 5; seq++ {
			triggerInboxPassAndWait(t, svc, st, "ep-unsigned", seq)
		}
		waitGitPRCalls(t, hub, 1)
		if got := hub.gitPRCalls.Load(); got != 1 {
			t.Fatalf("unsigned gh node triggered %d git.pr RPCs across 5 passes, want 1", got)
		}
		if saved := st.savedURLs("todo_unsigned_gh"); len(saved) != 0 {
			t.Fatalf("unsigned gh node saved unverified PR: %v", saved)
		}
	})

	t.Run("transient timeout backs off during cooldown on repeated passes", func(t *testing.T) {
		turnAt := time.Now().UTC().Add(-time.Minute)
		work := db.SessionWork{
			MachineID: "box", SessionID: "s1", TurnAt: turnAt,
			Work: proto.WorkState{
				Phase:     proto.WorkBlocked,
				On:        proto.WaitExternal,
				Artifacts: []proto.WorkArtifact{{Kind: "pr", Ref: ownedPR}},
			},
		}
		svc, hub, st := newArtifactDedupEnv(t, "box", "todo_timeout_pr", &work, "", func(_ string, _ json.RawMessage) (any, error) {
			return nil, errors.New("gh pr timed out after 15s")
		})
		for seq := uint64(1); seq <= 5; seq++ {
			triggerInboxPassAndWait(t, svc, st, "ep-timeout", seq)
		}
		waitGitPRCalls(t, hub, 1)
		if got := hub.gitPRCalls.Load(); got != 1 {
			t.Fatalf("timeout error triggered %d git.pr RPCs across 5 passes, want 1", got)
		}
	})

	t.Run("saveWork followed by repeated inbox passes issues only 1 git.pr RPC and re-evaluates on new turn", func(t *testing.T) {
		const secondPR = "https://github.com/example/project/pull/103"
		// Turn 1: closeout with ownedPR triggers triage -> saveWork -> importTaskRepositoryArtifacts.
		// Track ownership-only git.pr RPCs (ownership=true) separately from general PR status lookups.
		var ownershipRPCs atomic.Int32
		svc, hub, st := newArtifactDedupEnv(t, "box", "todo_savework_pr", nil, "", func(_ string, raw json.RawMessage) (any, error) {
			var in struct {
				URL       string `json:"pr_url"`
				Ownership bool   `json:"ownership"`
			}
			_ = json.Unmarshal(raw, &in)
			if in.Ownership {
				ownershipRPCs.Add(1)
			}
			return map[string]any{
				"branch": "fix/dedup", "head_oid": "abc123", "viewer": "contributor",
				"pr": map[string]string{"url": in.URL, "author": "contributor", "head": "fix/dedup", "head_oid": "abc123"},
			}, nil
		})
		turn1 := time.Now().UTC()
		hub.setSessions("box", proto.Session{
			SessionID: "s1", MachineID: "box", Agent: "claude", Cwd: "/code/app",
			Status: proto.StatusDone, State: proto.StateUnread, UpdatedAt: turn1,
		})
		hub.setItems("s1", proto.Item{
			ID: "a1", Role: "assistant", Kind: proto.KindText, TS: turn1,
			Text: "Opened PR.\n<closeout status=\"blocked\">\nartifact: pr " + ownedPR + "\nwaiting: Review\n</closeout>",
		})
		svc.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: "s1"})
		waitCloseoutTriage(t, hub.closeoutSnapshotHub)
		waitUntil(t, "turn 1 saves ownedPR", func() bool {
			return slices.Contains(st.savedURLs("todo_savework_pr"), ownedPR)
		})

		// Follow-up inbox passes on the same turn must issue 0 additional git.pr RPCs.
		beforePasses := hub.gitPRCalls.Load()
		beforeOwnership := ownershipRPCs.Load()
		for seq := uint64(1); seq <= 5; seq++ {
			triggerInboxPassAndWait(t, svc, st, "ep-savework", seq)
		}
		if got := hub.gitPRCalls.Load(); got != beforePasses {
			t.Fatalf("5 inbox passes after saveWork triggered %d extra git.pr RPCs (total %d vs %d), want 0", got-beforePasses, got, beforePasses)
		}
		if got := ownershipRPCs.Load(); got != beforeOwnership {
			t.Fatalf("5 inbox passes triggered %d extra ownership git.pr RPCs, want 0", got-beforeOwnership)
		}
		if saved := st.savedURLs("todo_savework_pr"); !slices.Equal(saved, []string{ownedPR}) {
			t.Fatalf("saved URLs after turn 1 = %v, want [%s]", saved, ownedPR)
		}

		// Turn 2: a newer turn with a second PR triggers ownership verification for the new PR only.
		turn2 := turn1.Add(3 * time.Second)
		hub.setSessions("box", proto.Session{
			SessionID: "s1", MachineID: "box", Agent: "claude", Cwd: "/code/app",
			Status: proto.StatusDone, State: proto.StateUnread, UpdatedAt: turn2,
		})
		hub.setItems("s1", proto.Item{
			ID: "a2", Role: "assistant", Kind: proto.KindText, TS: turn2,
			Text: "Opened second PR.\n<closeout status=\"blocked\">\nartifact: pr " + ownedPR + "\nartifact: pr " + secondPR + "\nwaiting: Review\n</closeout>",
		})
		svc.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: "s1"})
		waitCloseoutTriage(t, hub.closeoutSnapshotHub)
		waitUntil(t, "turn 2 saves secondPR", func() bool {
			return slices.Contains(st.savedURLs("todo_savework_pr"), secondPR)
		})
		beforePasses2 := hub.gitPRCalls.Load()
		for seq := uint64(6); seq <= 8; seq++ {
			triggerInboxPassAndWait(t, svc, st, "ep-savework", seq)
		}
		if got := hub.gitPRCalls.Load(); got != beforePasses2 {
			t.Fatalf("3 inbox passes after turn 2 triggered %d extra git.pr RPCs, want 0", got-beforePasses2)
		}
		saved := st.savedURLs("todo_savework_pr")
		slices.Sort(saved)
		if !slices.Equal(saved, []string{ownedPR, secondPR}) {
			t.Fatalf("saved URLs after turn 2 = %v, want [%s %s]", saved, ownedPR, secondPR)
		}
	})
}
