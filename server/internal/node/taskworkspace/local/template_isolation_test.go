package local

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/node/taskworkspace/local/managedworkspace"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

// A self-hosted CI runner exports GIT_TEMPLATE_DIR pointing at a shared template whose
// objects/info/alternates ties every initialized store to external objects. Both production
// bare-store inits pass --template= so the host template cannot leak into a private source
// common dir or a repo mirror, and SelfContained still accepts the result.
func TestGitInitIgnoresHostTemplateAlternates(t *testing.T) {
	upstream := workspaceRemote(t, "trunk")

	template := filepath.Join(workspaceTemp(t), "git-template")
	if err := os.MkdirAll(filepath.Join(template, "objects", "info"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A real (empty) object directory, like a self-hosted runner's shared template: git accepts the alternate,
	// while SelfContained still rejects the non-empty alternates file.
	sharedObjects := filepath.Join(workspaceTemp(t), "shared-objects")
	if err := os.MkdirAll(sharedObjects, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(template, "objects", "info", "alternates"),
		[]byte(sharedObjects+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_TEMPLATE_DIR", template)

	t.Run("private source common dir", func(t *testing.T) {
		home := workspaceTemp(t)
		e := Executor{
			path:    filepath.Join(home, "receipt.json"),
			n:       testService(&Service{home: home, dir: filepath.Join(home, ".persona")}),
			journal: journal{Identities: map[string]string{}},
		}
		commonDir := e.privateCommonDir("web")
		created, code := e.initPrivateSource(t.Context(), &taskworkspace.Instance{CommonDir: commonDir}, upstream, "")
		if code != "" || !created {
			t.Fatalf("initPrivateSource created=%v code=%q, want created=true and no code", created, code)
		}
		if _, err := os.Stat(filepath.Join(commonDir, "objects", "info", "alternates")); !os.IsNotExist(err) {
			t.Fatalf("template alternates leaked into private store: stat err=%v", err)
		}
		if !managedworkspace.SelfContained(commonDir) {
			t.Fatalf("private store %s is not self-contained", commonDir)
		}
	})

	t.Run("repo mirror", func(t *testing.T) {
		home := workspaceTemp(t)
		n := testService(&Service{home: home, dir: filepath.Join(home, ".persona"), state: new(State)})
		req := repository.MirrorEnsureRequest{RepoID: "web", Identity: testRepoIdentity(t, "web"), CloneURL: upstream}
		info, err := n.ensureRepoMirror(context.Background(), req)
		if err != nil {
			t.Fatalf("ensureRepoMirror: %v", err)
		}
		if _, err := os.Stat(filepath.Join(info.Path, "objects", "info", "alternates")); !os.IsNotExist(err) {
			t.Fatalf("template alternates leaked into mirror %s: stat err=%v", info.Path, err)
		}
		if !managedworkspace.SelfContained(info.Path) {
			t.Fatalf("mirror %s is not self-contained", info.Path)
		}
	})
}
