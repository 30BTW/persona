package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/workspace/gitops"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

// Pure PR ownership, fork fallback and hostname checks live in
// server/internal/node/workspace/gitops/gitpr_ownership_test.go. These tests verify the node RPC
// dispatch and legacy map wire shapes through gitWrite / handleMethod(git.pr).
func TestGitPROwnershipRPCWireShape(t *testing.T) {
	f := newPullFixture(t)
	runPullGit(t, f.local, "switch", "-q", "-c", "fix/login")
	runPullGit(t, f.local, "remote", "add", "fork", "https://github.com/contributor/web.git")
	head := strings.TrimSpace(runPullGit(t, f.local, "rev-parse", "HEAD"))
	view := fmt.Sprintf(`{"url":"https://github.com/acme/web/pull/42","author":{"login":"contributor"},"headRefName":"fix/login","headRefOid":%q,"headRepository":{"name":"web"},"headRepositoryOwner":{"login":"contributor"}}`, head)
	script := `#!/bin/sh
case "$1 $2" in
"pr view") cat <<'EOF'
` + view + `
EOF
  ;;
"api user") echo contributor ;;
*) exit 1 ;;
esac
`
	gh := fakeexe.WriteMode(t, filepath.Join(t.TempDir(), "gh"), script, 0o700)
	old := ghLookPath
	ghLookPath = func() (string, error) { return gh, nil }
	t.Cleanup(func() { ghLookPath = old })

	args, _ := json.Marshal(map[string]any{"cwd": f.local, "ownership": true})
	raw, err := f.node.handleMethod(context.Background(), methodGitPR, args)
	if err != nil {
		t.Fatal(err)
	}
	out := raw.(map[string]any)
	pr, ok := out["pr"].(map[string]string)
	if !ok || out["viewer"] != "contributor" || out["branch"] != "fix/login" || out["head_oid"] != head ||
		pr["author"] != "contributor" || pr["head"] != "fix/login" || pr["head_oid"] != head ||
		pr["url"] != "https://github.com/acme/web/pull/42" {
		t.Fatalf("ownership wire map mismatch: %+v", out)
	}

	urlArgs, _ := json.Marshal(map[string]any{"cwd": f.node.home, "ownership": true, "url_only": true, "pr_url": "https://github.com/acme/web/pull/42"})
	got, err := f.node.handleMethod(t.Context(), methodGitPR, urlArgs)
	if err != nil {
		t.Fatal(err)
	}
	res := got.(map[string]any)
	if res["url_verified"] != true || res["viewer"] != "contributor" || res["branch"] != nil {
		t.Fatalf("url_only wire map mismatch: %+v", res)
	}

	for _, tc := range []struct {
		name, address, code string
		ownership, urlOnly  bool
	}{
		{"invalid checkout candidate", "https://github.com/acme/web/issues/42", "git_invalid_pr_url", true, false},
		{"invalid explicit delivery", "https://github.com/acme/web/issues/42", "git_invalid_pr_url", true, true},
		{"no repository for ownership", "https://github.com/acme/web/pull/42", gitops.GitCodeNotRepo, true, false},
		{"no repository for branch lookup", "", gitops.GitCodeNotRepo, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			params, _ := json.Marshal(map[string]any{"cwd": t.TempDir(), "ownership": tc.ownership, "url_only": tc.urlOnly, "pr_url": tc.address})
			_, err := f.node.handleMethod(t.Context(), methodGitPR, params)
			var rpcErr *rpc.Error
			if !errors.As(err, &rpcErr) || rpcErr.Code != tc.code {
				t.Fatalf("got %v, want %s", err, tc.code)
			}
		})
	}
}
