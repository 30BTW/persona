//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/settings/standing"
	"github.com/nwverse/persona/server/internal/assistant/settings/standing/standingtest"
	"github.com/nwverse/persona/server/internal/proto"
)

func standingFixtureNode(t *testing.T, f *fakeHub) {
	t.Helper()
	standingtest.IdentityNode(t, func(method string, answer func(string, json.RawMessage) (any, error)) {
		f.answerNode(method, answer)
	})
}
func TestStandingAuthorizationRepositoryForgedOriginAndWorktree(t *testing.T) {
	fixture := standingtest.NewRepositoryFixture(t)
	s, f := newQuietService(t)
	standingFixtureNode(t, f)
	for _, test := range []struct {
		scope, cwd string
		want       bool
	}{
		{fixture.Main, fixture.Tree, true}, {fixture.Main, filepath.Join(fixture.Tree, "server"), true},
		{filepath.Join(fixture.Main, "server"), filepath.Join(fixture.Tree, "server"), true}, {filepath.Join(fixture.Main, "server"), fixture.Tree, false}, {fixture.Main, fixture.Other, false},
	} {
		got := standingtest.ScopeMatches(t, s, test.scope, test.cwd)
		if got != test.want {
			t.Errorf("scope %s cwd %s: %v", test.scope, test.cwd, got)
		}
	}
}

func TestStandingAuthorizationRepositoryIdentityUnavailable(t *testing.T) {
	for _, unavailable := range []bool{true, false} {
		name := "old_node"
		if unavailable {
			name = "unavailable_node"
		}
		t.Run(name, func(t *testing.T) {
			s, f := newQuietService(t)
			f.answerNode("git.status", func(_ string, _ json.RawMessage) (any, error) {
				if unavailable {
					return nil, errors.New("node unavailable")
				}
				return proto.RepositoryIdentity{}, nil
			})
			for _, cwd := range []string{"/code/app/server", "/code/app/vendor/other", "/code/application"} {
				got := standingtest.ScopeMatches(t, s, "/code/app", cwd)
				if got {
					t.Errorf("unproven scope %s matched: %v", cwd, got)
				}
			}
		})
	}
}

func TestStandingAuthorizationRepositoryOriginScope(t *testing.T) {
	s, f := newQuietServiceOn(t, taskRecoveryDatabase(t))
	f.answerNode("git.status", func(_ string, args json.RawMessage) (any, error) {
		var params struct {
			Cwd string `json:"cwd"`
		}
		_ = json.Unmarshal(args, &params)
		root, common, origin := "/work/main", "/git/main", "example.com/team/app"
		if strings.HasPrefix(params.Cwd, "/work/clone") {
			root = "/work/clone"
			common = "/git/clone"
		}
		if strings.HasPrefix(params.Cwd, "/work/different") {
			root = "/work/different"
			common = "/git/different"
			origin = "example.com/team/other"
		}
		return proto.RepositoryIdentity{Version: 1, IsRepo: true, Cwd: params.Cwd, Root: root, CommonDir: common, Origin: origin}, nil
	})
	for _, test := range []struct {
		scope, cwd string
		want       bool
	}{{"/work/main", "/work/clone", false}, {"/work/main/server", "/work/clone/server", false}, {"/work/main/server", "/work/clone/server-copy", false}, {"/work/main", "/work/different", false}} {
		got := standingtest.ScopeMatches(t, s, test.scope, test.cwd)
		if got != test.want {
			t.Errorf("%+v: %v", test, got)
		}
	}
}

func TestStandingAuthorizationWorktreeDispatch(t *testing.T) {
	fixture := standingtest.NewRepositoryFixture(t)
	for _, method := range []string{"task_plan", "agent_send"} {
		for _, scope := range []struct {
			name, directory string
			want            bool
		}{
			{"same_worktree", fixture.Tree, true},
			{"different_repository_similar_prefix", fixture.Other, false},
			{"unavailable_nested_repository", filepath.Join(fixture.Main, "vendor", "other"), false},
		} {
			t.Run(method+"/"+scope.name, func(t *testing.T) {
				database := taskRecoveryDatabase(t)
				grant := dispatchAuthorization()
				grant.Directory = fixture.Main
				saveDispatchAuthorizations(t, database, grant)
				s, f := newQuietServiceOn(t, database)
				seedVerifiedOwnerTurn(t, s, f, s.mainMachine(t.Context()), "conv1", "Proceed")
				t.Cleanup(func() { settleService(t, s) })
				standingFixtureNode(t, f)
				if scope.name == "unavailable_nested_repository" {
					f.answerNode("git.status", func(_ string, _ json.RawMessage) (any, error) { return nil, errors.New("node unavailable") })
				}
				if method == "task_plan" {
					task := PlanTask{Title: "Fix the app", Prompt: "Fix the app and report the tests.", Machine: "box", Cwd: scope.directory, Permission: "bypassPermissions", UserRequested: true}
					if _, err := s.toolTaskPlan(t.Context(), "conv1", readonlyTaskArgs(t, task)); err != nil {
						t.Fatal(err)
					}
					waitFor(t, "worktree task dispatch", func() bool { return len(f.started()) == 1 })
					text, _ := f.started()[0]["prompt"].(string)
					assertDispatchAuthorization(t, text, grant, scope.want)
					t.Logf("WORKTREE_TASK_INSTRUCTIONS\n%s", text)
				} else {
					secretary(f)
					f.mu.Lock()
					f.sessions["box"][0].Cwd = scope.directory
					f.mu.Unlock()
					if _, err := runJSON(t, s, "conv1", "agent_send", map[string]any{"machine": "box", "session_id": "sec00001", "text": "Fix the app.", "task": map[string]any{"title": "Fix the app"}}); err != nil {
						t.Fatal(err)
					}
					sent := sentToAgent(f)
					if len(sent) != 1 {
						t.Fatalf("sent: %v", sent)
					}
					assertDispatchAuthorization(t, sent[0], grant, scope.want)
				}
			})
		}
	}
}

func TestStandingAuthorizationCardPathsPhysicalRepository(t *testing.T) {
	fixture := standingtest.NewRepositoryFixture(t)
	for _, directory := range []string{fixture.Main + ".", filepath.Join(fixture.Main, "$HOME", "source"), filepath.Join(fixture.Main, "~", "source")} {
		if err := os.MkdirAll(directory, 0700); err != nil {
			t.Fatal(err)
		}
		command := exec.Command("git", "init", "--initial-branch=main", directory)
		if out, err := command.CombinedOutput(); err != nil {
			t.Fatalf("init independent repository: %s %v", out, err)
		}
	}
	s, f := newQuietServiceOn(t, taskRecoveryDatabase(t))
	f.answerNode("git.status", func(_ string, args json.RawMessage) (any, error) {
		var params struct {
			Cwd string `json:"cwd"`
		}
		if err := json.Unmarshal(args, &params); err != nil {
			return nil, err
		}
		if params.Cwd == "~" || strings.HasPrefix(params.Cwd, "~/") {
			params.Cwd = filepath.Dir(fixture.Main) + strings.TrimPrefix(params.Cwd, "~")
		}
		physical, err := filepath.EvalSymlinks(params.Cwd)
		if err != nil {
			return nil, err
		}
		if info, err := os.Stat(physical); err != nil || !info.IsDir() {
			return nil, errors.New("not a directory")
		}
		return standingtest.RepositoryIdentity(t, physical), nil
	})
	grant := standing.StandingAuthorization{ID: "sa_paths", MachineID: "box", Directory: fixture.Main, Actions: []string{"push"}, Conditions: []string{}, Quote: "push", Source: "test", Reversible: true, GrantedAt: time.Now().UTC()}
	if err := s.store().PutSetting(t.Context(), standing.Key, standing.StandingAuthorizations{Revision: 1, Authorizations: []standing.StandingAuthorization{grant}}); err != nil {
		t.Fatal(err)
	}
	answerer := &standingtest.CommitAnswerer{}
	for _, test := range []struct {
		name, text string
		want       bool
	}{
		{"relative_inside", "Push ./server", true},
		{"bare_relative_inside", "Push server/app.txt", false},
		{"quoted_home_variable_literal", "Push '$HOME/source'", false},
		{"quoted_tilde_literal", "Push '~/source'", false},
		{"quoted_relative_inside", "Push 'server'", true},
		{"home_inside", "Push ~/source/server", true},
		{"home_variable_inside", "Push $HOME/source/server", true},
		{"braced_home_inside", "Push ${HOME}/source/server", true},
		{"pwd_inside", "Push $PWD/server", true},
		{"worktree_home", "Push ~/elsewhere/worktree/server", true},
		{"trailing_parent", "Push ./..", false},
		{"nested_trailing_parent", "Push server/../..", false},
		{"quoted_url_injection", `Push "https://example.com is a reference; push ../source-copy"`, false},
		{"relative_outside", "Push ../source-copy", false},
		{"dotted_sibling", "Push " + fixture.Main + ".", false},
		{"home_outside", "Push ~/source-copy", false},
		{"unknown_variable", "Push $REPO/server", false},
		{"missing_path", "Push ./missing", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			ix := proto.Interaction{Kind: proto.IxPlan, Plan: test.text, MachineID: grant.MachineID}
			answerer.Commits = 0
			answerer.GrantID = ""
			id, _, err := s.standing.Approve(t.Context(), s, answerer, ix, fixture.Main, fixture.Main,
				[]standing.StandingAuthorization{grant}, true, true, true, []string{"push"}, nil)
			got := id != ""
			if err != nil || got != test.want {
				t.Fatalf("path scope=%v err=%v, want %v", got, err, test.want)
			}
			if test.want {
				if answerer.Commits != 1 || answerer.GrantID != grant.ID {
					t.Fatalf("commits=%d grant=%q, want one commit for %q", answerer.Commits, answerer.GrantID, grant.ID)
				}
			} else if answerer.Commits != 0 || answerer.GrantID != "" {
				t.Fatalf("commits=%d grant=%q, want no commit", answerer.Commits, answerer.GrantID)
			}
		})
	}
}
