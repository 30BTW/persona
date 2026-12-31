//go:build !windows

package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/node/workspace/gitops"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/testhome"
)

const (
	gitPRAdapterOrigin = "git@code.example.com:team/app.git"
	gitPRAdapterURL    = "https://code.example.com/team/app/reviews/12"
	gitPRAdapterBranch = "fix/check-app"
	gitPRAdapterDetail = `{"ok":true,"data":{"number":"12","canonical_url":"` + gitPRAdapterURL + `",
		"title":"Check the app","state":"open","draft":true,"base_ref":"main","head_ref":"` + gitPRAdapterBranch + `",
		"head_sha":"0123456789abcdef0123456789abcdef01234567","mergeable":"conflicting","review_state":"required",
		"ci_state":"failure","ci_checks":[{"name":"lint","status":"success"},{"name":"unit-test","status":"failure","url":"https://ci.example.com/run/1"},
			{"name":"build","status":"pending"},{"name":"deploy","status":"skipped"}]}}`
)

// Pure PR adapter parsing, error mapping, GitHub fallback and write-host protection live in
// server/internal/node/workspace/gitops/gitpr_adapter_test.go. This test verifies the live *Node
// trusted repository adapter subprocess wiring through handleMethod(git.pr / git.pr_create / git.pr_merge).
func TestGitPRLocalAdapterNodeRegistryIntegration(t *testing.T) {
	f := newPullFixture(t)
	runPullGit(t, f.local, "switch", "-q", "-c", gitPRAdapterBranch)
	runPullGit(t, f.local, "push", "-q", "-u", "origin", gitPRAdapterBranch)
	runPullGit(t, f.local, "remote", "set-url", "origin", gitPRAdapterOrigin)
	runPullGit(t, f.local, "remote", "add", "github", "https://github.com/team/app")
	old := ghLookPath
	ghLookPath = func() (string, error) { return "", os.ErrNotExist }
	t.Cleanup(func() { ghLookPath = old })

	calls := gitPRAdapterFixture(t, f.node, []repositorywire.AdapterCapability{
		repositorywire.AdapterCapabilityPRStatus,
		repositorywire.AdapterCapabilityPRRead,
	}, gitPRAdapterDetail)

	params, err := json.Marshal(gitCwdParams{Cwd: f.local})
	if err != nil {
		t.Fatal(err)
	}
	answer, err := f.node.handleMethod(t.Context(), methodGitPR, params)
	if err != nil {
		t.Fatal(err)
	}
	p, ok := answer.(map[string]any)["pr"].(gitops.GitPR)
	if !ok || p.Number != 12 || p.URL != gitPRAdapterURL || p.ChecksState != "failing" || len(p.Threads) != 1 {
		t.Fatalf("git.pr returned %+v", answer)
	}
	if len(calls()) != 3 {
		t.Fatalf("adapter calls = %+v", calls())
	}

	mergeParams, _ := json.Marshal(map[string]any{"cwd": f.local, "number": 12, "method": "squash", "auto": true})
	if _, err := f.node.handleMethod(t.Context(), methodGitPRMerge, mergeParams); err == nil {
		t.Fatal("merged PR from a read-only adapter")
	} else if code, _ := gitCodeOf(t, err); code != gitops.GitCodeNotGitHub {
		t.Fatalf("merge PR from a read-only adapter = %v", err)
	}

	createParams, _ := json.Marshal(map[string]any{"cwd": f.local, "title": "Check the app"})
	if _, err := f.node.handleMethod(t.Context(), methodGitPRCreate, createParams); err == nil {
		t.Fatal("created PR on a read-only adapter")
	} else if code, _ := gitCodeOf(t, err); code != gitops.GitCodeNotGitHub {
		t.Fatalf("create PR on a read-only adapter = %v", err)
	}
}

func gitPRAdapterFixture(t *testing.T, n *Node, capabilities []repositorywire.AdapterCapability, detail string) func() []repositorywire.AdapterCommandRequest {
	t.Helper()
	home := resolved(t, testhome.ShortTempDir(t)) // only its owner can write to it, as a registration's path must be
	program := filepath.Join(home, "adapter")
	script := `#!/bin/sh
IFS= read -r request
printf '%s\n' "$request" >> calls
case "$request" in
  *'"op":"repo.get"'*) cat <<'JSON'
{"ok":true,"data":{"instance_url":"https://code.example.com","path":"team/app","canonical_url":"https://code.example.com/team/app"}}
JSON
    ;;
  *'"op":"pr.get"'*) cat <<'JSON'
` + detail + `
JSON
    ;;
  *'"op":"pr.comments"'*) cat <<'JSON'
{"ok":true,"data":{"items":[
  {"id":"1","kind":"review_inline","author":"alice","body":"Handle the empty input.","path":"src/app.go","line":7,
   "resolved":"unresolved","created_at":"2026-12-04T06:30:00Z","url":"` + gitPRAdapterURL + `#discussion-1"},
  {"id":"2","kind":"review_inline","body":"Fixed.","resolved":"resolved"}]}}
JSON
    ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	registration, err := json.Marshal(map[string]any{"version": 1, "adapters": []map[string]any{{
		"id": "acme-code", "name": "Acme Code", "hosts": []string{"code.example.com"}, "command": []string{program},
		"capabilities": capabilities, "link_kinds": []repositorywire.LinkLabel{{Kind: "pull_request", Label: "MR"}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(home, "repo-adapters.json")
	if err := os.WriteFile(config, registration, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_REPO_ADAPTER_CONFIG", config)
	n.repoAdapters, err = localext.LoadRepoAdapters(home)
	if err != nil {
		t.Fatal(err)
	}
	return func() []repositorywire.AdapterCommandRequest {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(home, "calls"))
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		var calls []repositorywire.AdapterCommandRequest
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			var call repositorywire.AdapterCommandRequest
			if err := json.Unmarshal([]byte(line), &call); err != nil {
				t.Fatal(err)
			}
			calls = append(calls, call)
		}
		return calls
	}
}
