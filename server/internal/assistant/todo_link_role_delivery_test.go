//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	ownDeliveryPR = "https://github.com/o/r/pull/21"
	foreignPR     = "https://github.com/o/r/pull/6206"
)

func TestAcceptanceRejectsRepositoryLinksChangedDuringVerification(t *testing.T) {
	for _, edit := range []string{"add delivery", "promote reference"} {
		t.Run(edit, func(t *testing.T) {
			s, todo, forge := linkRoleTask(t)
			st := s.store().(*repositorystore.Store)
			links := []repository.LinkInput{{URL: ownDeliveryPR, Role: repository.LinkRoleDelivery}}
			if edit == "promote reference" {
				links = append(links, repository.LinkInput{URL: foreignPR, Role: repository.LinkRoleReference})
			}
			if _, _, err := st.ImportTodoRepositoryLinkDetails(t.Context(), todo.ID, links, "explicit"); err != nil {
				t.Fatal(err)
			}
			forge.merged = true
			var changed bool
			s.deploy.forge = scopeChangeForge{forge, func() {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				var err error
				if edit == "add delivery" {
					_, _, err = st.ImportTodoRepositoryLinkDetails(ctx, todo.ID,
						[]repository.LinkInput{{URL: foreignPR, Role: repository.LinkRoleDelivery}}, "explicit")
				} else {
					_, err = st.SetTodoRepositoryLinkRole(ctx, todo.ID, foreignPR, repository.LinkRoleDelivery)
				}
				if err != nil {
					t.Fatal(err)
				}
				changed = true
			}}
			_, err := acceptReview(s, todo.ID, nil)
			if !changed || err == nil || !strings.Contains(err.Error(), "retry the review") {
				t.Fatalf("acceptance used stale proof: edited=%v, err=%v", changed, err)
			}
			row, err := st.GetTodo(t.Context(), todo.ID)
			if err != nil || row.DoneAt != nil || todoNow(s, todo.ID).Supervision.State == reviewAccepted {
				t.Fatalf("stale proof committed acceptance: row=%+v, err=%v", row, err)
			}

			s.deploy.forge = forge
			if _, err := acceptReview(s, todo.ID, nil); err != nil {
				t.Fatalf("acceptance with fresh verification: %v", err)
			}
		})
	}
}

func TestAcceptanceRejectsPersistedDeliveryChangesDuringVerification(t *testing.T) {
	for _, change := range []string{"legacy stage", "completion mode"} {
		t.Run(change, func(t *testing.T) {
			ctx := t.Context()
			s, todo, forge := linkRoleTask(t)
			st := s.store().(*repositorystore.Store)
			s.setTaskStage(ctx, todo.ID, "review", ownDeliveryPR)
			brief, ok := s.committedBriefOfTodo(todo.ID)
			if !ok {
				t.Fatal("the task has no saved brief")
			}
			forge.merged = true
			var changed bool
			s.deploy.forge = scopeChangeForge{forge, func() {
				var err error
				if change == "legacy stage" {
					err = st.PutSetting(ctx, reportStagesKey, map[string]todoStage{todo.ID: {PR: foreignPR, PRs: []string{ownDeliveryPR}}})
					changed = err == nil
				} else {
					at := time.Now().UTC()
					log := append(brief.Log, BriefEvent{Kind: briefEventScope, At: at, taskContract: taskContract{CompletionMode: assistantwire.CompletionModeVerified}})
					raw, _ := json.Marshal(briefState{Log: log})
					changed, err = st.PutTaskBriefState(ctx, brief.ID, raw, at)
				}
				if err != nil {
					t.Fatal(err)
				}
			}}
			if _, err := acceptReview(s, todo.ID, nil); !changed || !errors.Is(err, db.ErrTodoDeliveryChanged) {
				t.Fatalf("review used stale %s: changed=%t, error=%v", change, changed, err)
			}
			if row, err := st.GetTodo(ctx, todo.ID); err != nil || row.DoneAt != nil {
				t.Fatalf("stale verification closed the task: %+v, %v", row, err)
			}
		})
	}
}

func TestUserCheckPassRejectsChangedDeliveryLinks(t *testing.T) {
	ctx := t.Context()
	s, todo, forge := linkRoleTask(t)
	forge.merged = true
	st := s.store().(*repositorystore.Store)
	for _, link := range []repository.LinkInput{{URL: ownDeliveryPR, Role: repository.LinkRoleDelivery}, {URL: foreignPR, Role: repository.LinkRoleReference}} {
		if _, _, err := st.ImportTodoRepositoryLinkDetails(ctx, todo.ID, []repository.LinkInput{link}, "explicit"); err != nil {
			t.Fatal(err)
		}
	}
	verify := func() {
		t.Helper()
		if _, err := acceptReview(s, todo.ID, map[string]any{"user_check": true}); err != nil {
			t.Fatal(err)
		}
	}
	verify()
	setTestTodoLinkRole(t, s, todo.ID, foreignPR, repository.LinkRoleDelivery)
	if result, err := s.acceptTry(ctx, todo.ID, ""); result.taken || !errors.Is(err, db.ErrTodoRepositoryRevision) {
		t.Fatalf("owner Pass used stale delivery evidence: %+v, %v", result, err)
	}
	if row, err := st.GetTodo(ctx, todo.ID); err != nil || row.DoneAt != nil {
		t.Fatalf("stale evidence closed the task: %+v, %v", row, err)
	}
	verify()
	if result, err := s.acceptTry(ctx, todo.ID, ""); err != nil || !result.taken {
		t.Fatalf("owner Pass after a fresh review: %+v, %v", result, err)
	}
}

// A reference-role PR is display-only: an open, unmerged PR the task merely cites must not block acceptance.
// Removing the role filtering makes this test fail with the not-merged delivery error.
func TestReferenceRolePRDoesNotBlockAcceptance(t *testing.T) {
	s, todo, _ := linkRoleTask(t)
	ctx := context.Background()
	if _, err := s.importReportedLinksWithRoles(ctx, todo.ID, []string{foreignPR}, "pull_request", nil, map[string]string{foreignPR: repository.LinkRoleReference}, nil); err != nil {
		t.Fatal(err)
	}
	if got := linkRoles(t, s, todo.ID)[foreignPR]; got != repository.LinkRoleReference {
		t.Fatalf("foreign PR stored as %q, want reference", got)
	}
	if _, err := acceptReview(s, todo.ID, nil); err != nil {
		t.Fatalf("a reference PR blocked acceptance: %v", err)
	}
	if todoNow(s, todo.ID).DoneAt == nil {
		t.Fatal("task stayed open although its only linked PR was a reference")
	}
}

func TestReferenceReportPRDoesNotBlockThroughStage(t *testing.T) {
	s, todo, _ := linkRoleTask(t)
	reply := "Related work: " + foreignPR
	ctx := context.Background()
	s.advanceTaskReply(ctx, todo, "box", todo.Agents[0].SessionID, reply)
	if roles := linkRoles(t, s, todo.ID); len(roles) != 0 {
		t.Fatalf("related-work reference was automatically stored: %v", roles)
	}
	if got := todoNow(s, todo.ID).PRURL; got != "" {
		t.Fatalf("a reference PR became the delivery-stage PR: %q", got)
	}
	// Older tasks can still carry a reference in the legacy delivery-stage slot.
	if err := s.importTodoRepositoryLinkDetails(ctx, todo.ID, []repository.LinkInput{{URL: foreignPR, Role: repository.LinkRoleReference}}, "explicit"); err != nil {
		t.Fatal(err)
	}
	s.setTaskStage(ctx, todo.ID, "review", foreignPR)
	if got := todoNow(s, todo.ID).PRURL; got != foreignPR {
		t.Fatalf("legacy stage PR = %q, want %q", got, foreignPR)
	}
	if _, err := acceptReview(s, todo.ID, nil); err != nil {
		t.Fatalf("a reference PR tracked by the stage blocked acceptance: %v", err)
	}
	if todoNow(s, todo.ID).DoneAt == nil {
		t.Fatal("task stayed open although its only reported PR was a reference")
	}
}

// A delivery-role PR keeps the old gate: unmerged delivery still refuses acceptance.
func TestDeliveryRolePRStillBlocksAcceptance(t *testing.T) {
	s, todo, _ := linkRoleTask(t)
	ctx := context.Background()
	if _, err := s.importReportedLinksWithRoles(ctx, todo.ID, []string{ownDeliveryPR}, "pull_request", nil, map[string]string{ownDeliveryPR: repository.LinkRoleDelivery}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := acceptReview(s, todo.ID, nil); err == nil ||
		!strings.Contains(err.Error(), "not merged yet") {
		t.Fatalf("unmerged delivery PR was accepted: %v", err)
	}
	if todoNow(s, todo.ID).DoneAt != nil {
		t.Fatal("task closed with an unmerged delivery PR")
	}
}

func TestBoundDeliveryRoleSurvivesDifferentForgeAuthor(t *testing.T) {
	s, todo, forge := linkRoleTask(t)
	ctx := context.Background()
	if _, err := s.importReportedLinksWithRoles(ctx, todo.ID, []string{foreignPR}, "pull_request", nil,
		map[string]string{foreignPR: repository.LinkRoleDelivery}, nil); err != nil {
		t.Fatal(err)
	}
	s.setTaskStage(ctx, todo.ID, "review", foreignPR)
	if got := todoNow(s, todo.ID).PRURL; got != foreignPR {
		t.Fatalf("stage PR = %q, want foreign PR %q", got, foreignPR)
	}
	forge.ownedPRs = map[string]bool{"o/r#6206": false} // known, opened by another author
	if _, err := acceptReview(s, todo.ID, nil); err == nil || !strings.Contains(err.Error(), "not merged yet") {
		t.Fatalf("bound delivery PR should block acceptance before merge: %v", err)
	}
	if got := linkRoles(t, s, todo.ID)[foreignPR]; got != repository.LinkRoleDelivery {
		t.Fatalf("bound PR has role %q, want delivery", got)
	}
}

// A saved delivery binding stays authoritative when the stage happens to name the same PR (#17792).
func TestBoundDeliveryEqualToStagePR(t *testing.T) {
	for _, tc := range []struct {
		name, closeout, wantError string
		issueOnly                 bool
	}{
		{"unmerged", "<closeout status=\"not_done\" merged=\"no\" deployed=\"no\">\nartifact: pr " + ownDeliveryPR + "\n</closeout>", "not merged yet", false},
		{"no-PR closeout", researchNoPRCloseout, "not merged yet", false},
		{"forge confirms a non-PR", "", "HTTP 404", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, todo, forge := linkRoleTask(t)
			ctx := t.Context()
			if _, err := s.importReportedLinksWithRoles(ctx, todo.ID, []string{ownDeliveryPR}, "pull_request", nil,
				map[string]string{ownDeliveryPR: repository.LinkRoleDelivery}, nil); err != nil {
				t.Fatal(err)
			}
			s.setTaskStage(ctx, todo.ID, "review", ownDeliveryPR)
			if tc.issueOnly {
				forge.mu.Lock()
				forge.err = errors.New("HTTP 404")
				forge.issueOnly = true
				forge.mu.Unlock()
			} else {
				s.hub.(*fakeHub).setItems(proto.Item{Role: "assistant", Kind: proto.KindText, Text: tc.closeout})
			}
			if _, err := acceptReview(s, todo.ID, nil); err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("the bound PR did not block acceptance with %q: %v", tc.wantError, err)
			}
			if got := todoNow(s, todo.ID); got.DoneAt != nil || got.PRURL != ownDeliveryPR {
				t.Fatalf("acceptance changed the task's delivery: done=%v PR=%q", got.DoneAt, got.PRURL)
			}
			if got := linkRoles(t, s, todo.ID)[ownDeliveryPR]; got != repository.LinkRoleDelivery {
				t.Fatalf("bound PR has role %q, want delivery", got)
			}
		})
	}
}

// stageMirrorLink saves the default-role link a stage PR carried before #18206: setTaskStage no longer writes it,
// but rows saved earlier and a verified report of the same PR still do.
func stageMirrorLink(t *testing.T, s *Service, todoID, pr string) {
	t.Helper()
	if err := s.importTodoRepositoryLinks(t.Context(), todoID, []string{pr}, repositorystore.VerifiedReportSource); err != nil {
		t.Fatal(err)
	}
}

func TestDeliveryBindingAfterStageMirror(t *testing.T) {
	s, todo, _ := linkRoleTask(t)
	ctx := t.Context()
	s.setTaskStage(ctx, todo.ID, "review", ownDeliveryPR)
	stageMirrorLink(t, s, todo.ID, ownDeliveryPR)
	args := fmt.Appendf(nil, `{"id":%q,"urls":[%q]}`, todo.ID, ownDeliveryPR)
	if _, err := s.toolTodoRepositoryLinksAdd(ctx, "", "", "todo_repository_links_add", args); err != nil {
		t.Fatal(err)
	}
	s.setTaskStage(ctx, todo.ID, "merge", ownDeliveryPR)
	s.hub.(*fakeHub).setItems(proto.Item{Role: "assistant", Kind: proto.KindText, Text: researchNoPRCloseout})
	if _, err := acceptReview(s, todo.ID, nil); err == nil || !strings.Contains(err.Error(), "not merged yet") {
		t.Fatalf("binding a mirrored PR did not hold acceptance: %v", err)
	}
	if got := linkRoles(t, s, todo.ID)[ownDeliveryPR]; got != repository.LinkRoleDelivery {
		t.Fatalf("later stage report lost the bound PR: role=%q", got)
	}
}

func TestStageMirrorDeliveryFallback(t *testing.T) {
	const relatedIssue = "https://github.com/o/r/issues/4"
	for _, name := range []string{"recorded mirror", "historical link"} {
		t.Run(name, func(t *testing.T) {
			s, todo, _ := linkRoleTask(t)
			ctx := t.Context()
			s.setTaskStage(ctx, todo.ID, "review", ownDeliveryPR)
			stageMirrorLink(t, s, todo.ID, ownDeliveryPR)
			st := s.store().(*repositorystore.Store)
			if name == "historical link" {
				var revision int64
				if err := st.QueryRow(ctx, `UPDATE todo_repository_sets
					SET repositories = repositories #- '{0,links,0,provenance}'
					WHERE todo_id = $1 RETURNING revision`, todo.ID).Scan(&revision); err != nil {
					t.Fatal(err)
				}
			}
			if _, _, err := st.ImportTodoRepositoryLinkDetails(ctx, todo.ID, []repository.LinkInput{
				{URL: relatedIssue, Role: repository.LinkRoleReference},
			}, "explicit"); err != nil {
				t.Fatal(err)
			}
			s.hub.(*fakeHub).setItems(proto.Item{Role: "assistant", Kind: proto.KindText, Text: researchNoPRCloseout})
			if _, err := acceptReview(s, todo.ID, nil); err != nil {
				t.Fatalf("a stage mirror blocked non-PR closeout: %v", err)
			}
			if got := todoNow(s, todo.ID); got.DoneAt == nil || got.PRURL != "" {
				t.Fatalf("non-PR closeout left stage delivery: done=%v PR=%q", got.DoneAt, got.PRURL)
			}
			if roles := linkRoles(t, s, todo.ID); len(roles) != 1 || roles[relatedIssue] != repository.LinkRoleReference {
				t.Fatalf("non-PR closeout should leave only the reference issue: %v", roles)
			}
		})
	}
}

func TestForgetReportedPRLinksKeepsBindingInStageHistory(t *testing.T) {
	st := newMemRepoStore()
	const id = "delivery-history"
	st.sets[id] = repository.TaskSet{TodoID: id, Revision: 1, Repositories: []repository.TaskRepository{{
		RepoID: "repo_o_r",
		Links: []repository.TaskLink{
			{CanonicalURL: foreignPR, Kind: "pull_request", Number: "6206", Provenance: repository.LinkProvenanceUnbound},
			{CanonicalURL: ownDeliveryPR, Kind: "pull_request", Number: "21", Provenance: repository.LinkProvenanceExplicit},
		},
	}}}
	s, _ := newQuietServiceOn(t, st)
	// A binding can be saved after acceptance started checking a stage mirror.
	if err := s.forgetReportedPRLinks(t.Context(), id, todoStage{PR: foreignPR, PRs: []string{ownDeliveryPR}}); err == nil {
		t.Fatal("non-PR cleanup deleted a delivery binding in stage history")
	}
	if roles := linkRoles(t, s, id); len(roles) != 2 || roles[ownDeliveryPR] != repository.LinkRoleDelivery {
		t.Fatalf("non-PR cleanup changed the saved links: %v", roles)
	}
}

type multiRepoDeliveryForge struct{ *fakeForge }

func (f multiRepoDeliveryForge) PRMerge(ctx context.Context, repo string, number int) (bool, string, error) {
	if repo == "o/r" && number == 21 {
		return true, mergeSHA, nil
	}
	return f.fakeForge.PRMerge(ctx, repo, number)
}

func TestBoundMultiRepoDeliveryPrecedesSinglePRRecovery(t *testing.T) {
	s, todo, forge := linkRoleTask(t)
	ctx := t.Context()
	const secondPR = "https://github.com/o/client/pull/32"
	links := []string{ownDeliveryPR, secondPR, foreignPR}
	roles := map[string]string{
		ownDeliveryPR: repository.LinkRoleDelivery, secondPR: repository.LinkRoleDelivery, foreignPR: repository.LinkRoleReference,
	}
	if _, err := s.importReportedLinksWithRoles(ctx, todo.ID, links, "pull_request", nil, roles, nil); err != nil {
		t.Fatal(err)
	}
	// The legacy stage still tracks a reference and the report describes two different deliveries.
	s.setTaskStage(ctx, todo.ID, "review", foreignPR)
	s.hub.(*fakeHub).setItems(proto.Item{Role: "assistant", Kind: proto.KindText, Text: "<closeout status=\"done\" merged=\"yes\" deployed=\"n/a\">\n" +
		"artifact: pr " + ownDeliveryPR + "\nartifact: pr " + secondPR + "\n</closeout>"})
	s.deploy.forge = multiRepoDeliveryForge{forge}
	forge.ownedPRs = map[string]bool{"o/r#21": false, "o/client#32": false}
	if _, err := acceptReview(s, todo.ID, nil); err == nil || !strings.Contains(err.Error(), secondPR) {
		t.Fatalf("unmerged PR in the second repository should block acceptance: %v", err)
	}
	forge.mu.Lock()
	forge.merged = true
	forge.mu.Unlock()
	if _, err := acceptReview(s, todo.ID, nil); err != nil {
		t.Fatalf("both bound delivery PRs merged: %v", err)
	}
	if todoNow(s, todo.ID).DoneAt == nil {
		t.Fatal("task stayed open after both delivery PRs merged")
	}
	for u, role := range roles {
		if got := linkRoles(t, s, todo.ID)[u]; got != role {
			t.Errorf("role for %s = %q, want %q", u, got, role)
		}
	}
}

// A previously verified delivery remains required when the forge cannot confirm its owner again.
func TestUnknownOwnershipKeepsDeliveryGate(t *testing.T) {
	s, todo, forge := linkRoleTask(t)
	ctx := context.Background()
	if err := s.importTodoRepositoryLinks(ctx, todo.ID, []string{foreignPR}, repositorystore.VerifiedReportSource); err != nil {
		t.Fatal(err)
	}
	forge.ownedPRs = map[string]bool{} // no key: unknown ownership
	if _, err := acceptReview(s, todo.ID, nil); err == nil ||
		!strings.Contains(err.Error(), "not merged yet") {
		t.Fatalf("unknown-ownership PR lost the delivery gate: %v", err)
	}
	if got := linkRoles(t, s, todo.ID)[foreignPR]; got != repository.LinkRoleDelivery {
		t.Fatalf("unknown-ownership PR role changed to %q", got)
	}
}

// The role is editable through the stored set: flipping reference back to delivery makes the gate hold again.
func TestLinkRoleEditRoundTrip(t *testing.T) {
	s, todo, _ := linkRoleTask(t)
	ctx := context.Background()
	if _, err := s.importReportedLinksWithRoles(ctx, todo.ID, []string{foreignPR}, "pull_request", nil, map[string]string{foreignPR: repository.LinkRoleReference}, nil); err != nil {
		t.Fatal(err)
	}
	setTestTodoLinkRole(t, s, todo.ID, foreignPR, repository.LinkRoleDelivery)
	if got := linkRoles(t, s, todo.ID)[foreignPR]; got != repository.LinkRoleDelivery {
		t.Fatalf("role edit did not persist: %q", got)
	}
}

// The real report path retains the verified delivery PR in text that also describes related work.
func TestAdvanceTaskReplyClassifiesReferenceProse(t *testing.T) {
	st := repositorystore.New(todoTestDB(t))
	s, f := newQuietServiceOn(t, st)
	todo := agentTask(t, s, f)
	artifactNodeProof(f, ownDeliveryPR, "contributor", "contributor", "fix/parser", "fix/parser", "abc", "abc")
	reply := "Done.\nOur delivery PR is " + ownDeliveryPR + ".\n" +
		"Related work: " + foreignPR + " tracks the upstream dependency.\n"
	s.advanceTaskReply(context.Background(), todo, "box", todo.Agents[0].SessionID, reply)
	got := linkRoles(t, s, todo.ID)
	if _, saved := got[foreignPR]; saved {
		t.Fatalf("related-work PR was automatically stored: %v", got)
	}
	if got[ownDeliveryPR] != repository.LinkRoleDelivery {
		t.Fatalf("delivery PR role = %q, want delivery", got[ownDeliveryPR])
	}
	if got := todoNow(s, todo.ID).PRURL; got != ownDeliveryPR {
		t.Fatalf("legacy delivery PR = %q, want %q", got, ownDeliveryPR)
	}
}
