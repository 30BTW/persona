package larkext

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/server/extensions/lark/inboxjob"
	"github.com/nwverse/persona/server/extensions/lark/syncread"
	"github.com/nwverse/persona/server/extensions/lark/syncstore"
)

// The candidate asks for the platform's addresses, a place for its access tokens, its sync and its Inbox, and the
// knowledge base's links without a body. It starts nothing by itself. The one ID of the Lark module it claims is the
// sync's: the Inbox has one of its own beside the built-in connector's. It claims none of larkx or feishu-sidebar.
func TestManifestAsksOnlyForSyncAndInbox(t *testing.T) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(Manifest, &m); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"activation_events", "replaces"} {
		if m[key] != nil {
			t.Errorf("the manifest declares %s: %s", key, m[key])
		}
	}
	var permissions map[string]any
	if err := json.Unmarshal(m["permissions"], &permissions); err != nil {
		t.Fatal(err)
	}
	if want := map[string]any{"network": []any{"open.feishu.cn", "open.larksuite.com", "config:domain"},
		"secrets": map[string]any{"keys": []any{userTokensKey}}, "hub": []any{"kb.read"},
		"storage": map[string]any{"records": each(append(slices.Clone(syncstore.Collections), inboxjob.Collection))}}; !reflect.DeepEqual(permissions, want) {
		t.Errorf("permissions %v, want %v", permissions, want)
	}
	var contributes map[string][]struct {
		ID           string   `json:"id"`
		Placement    string   `json:"placement"`
		Capabilities []string `json:"capabilities"`
	}
	if err := json.Unmarshal(m["contributes"], &contributes); err != nil {
		t.Fatal(err)
	}
	pages, tokens, connectors := contributes["ui"], contributes["lark_token_providers"], contributes["connectors"]
	if len(contributes) != 3 || len(connectors) != 2 || connectors[0].ID != syncread.ConnectorID || connectors[1].ID != inboxjob.ConnectorID ||
		!slices.Equal(connectors[1].Capabilities, []string{"status", "inbox"}) || len(pages) != 1 || pages[0].ID != statusPage || pages[0].Placement != "extension_page" ||
		len(tokens) != 1 || tokens[0].ID != tokensContribution {
		t.Fatalf("contributes %s, want the status page, the token provider, the sync and the Inbox", m["contributes"])
	}
}

func each(names []string) []any {
	out := make([]any, len(names))
	for i, n := range names {
		out[i] = n
	}
	return out
}

func TestProgramFollowsTheProtocol(t *testing.T) {
	exttest.Check(t, Manifest, exttest.Serve(t, Program()))
}

// Each connector call goes to the contribution it names. One that names none, or another, is refused.
func TestConnectorCallsGoToTheirContribution(t *testing.T) {
	handle := connectors(map[string]ext.Handler{
		"one": func(context.Context, string, json.RawMessage) (any, error) { return 1, nil },
		"two": func(context.Context, string, json.RawMessage) (any, error) { return 2, nil },
	})
	for params, want := range map[string]any{`{"contribution":"one"}`: 1, `{"contribution":"two"}`: 2, `{"contribution":"three"}`: nil, `{}`: nil} {
		if got, err := handle(t.Context(), "status", json.RawMessage(params)); got != want || (err == nil) != (want != nil) {
			t.Errorf("%s: %v, %v", params, got, err)
		}
	}
}

func TestStatusSpeaksTheReadersLanguage(t *testing.T) {
	said := map[string]bool{}
	for _, locale := range []string{"en-US", "zh-Hans-CN", "ja-JP"} {
		text := status(locale)
		if text == "" || said[text] {
			t.Errorf("%s: %q is empty or repeats another language", locale, text)
		}
		said[text] = true
	}
	if got := status("fr"); got != status("en") {
		t.Errorf("an unknown language got %q, want English", got)
	}
}

// The standalone program answers that it is not enabled, opens no socket and leaves no file behind.
func TestStandaloneProgramOnlyReports(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "lark")
	if out, err := exec.Command("go", "build", "-o", bin, "./cmd/lark").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	home := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin)
	cmd.Dir = home
	cmd.Env = []string{"HOME=" + home, "PERSONA_HOME=" + home, "TMPDIR=" + home}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	answers := bufio.NewScanner(stdout)
	ask := func(frame string) string {
		t.Helper()
		if _, err := fmt.Fprintln(stdin, frame); err != nil {
			t.Fatal(err)
		}
		if !answers.Scan() {
			t.Fatalf("no answer to %s: %v", frame, answers.Err())
		}
		return answers.Text()
	}
	if got := ask(`{"id":"1","method":"initialize","params":{"protocol":1}}`); strings.Contains(got, `"error"`) {
		t.Fatalf("initialize: %s", got)
	}
	got := ask(`{"id":"2","method":"ui.render","params":{"contribution":"status","placement":"extension_page","ui_version":1,"locale":"en"}}`)
	if !strings.Contains(got, status("en")) {
		t.Fatalf("the status page answered %s, want %q", got, status("en"))
	}
	if runtime.GOOS == "linux" {
		fds := fmt.Sprintf("/proc/%d/fd", cmd.Process.Pid)
		open, err := os.ReadDir(fds)
		if err != nil {
			t.Fatal(err)
		}
		for _, fd := range open {
			if to, _ := os.Readlink(filepath.Join(fds, fd.Name())); strings.HasPrefix(to, "socket:") {
				t.Errorf("fd %s is a socket", fd.Name())
			}
		}
	}
	_ = stdin.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("exit: %v", err)
	}
	if left, err := os.ReadDir(home); err != nil || len(left) != 0 {
		t.Fatalf("the program left %v (%v)", left, err)
	}
}

// The whole module, shared rules included, stays free of the server's packages and of other extensions.
func TestModuleImportsNoServerPackage(t *testing.T) {
	const repo, own, sdk = "github.com/nwverse/persona/", "github.com/nwverse/persona/server/extensions/lark", "github.com/nwverse/persona/sdk/go/"
	err := filepath.WalkDir(".", func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || filepath.Ext(path) != ".go" {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range file.Imports {
			name, _ := strconv.Unquote(imp.Path.Value)
			allowed := []bool{!strings.HasPrefix(name, repo), name == own, strings.HasPrefix(name, own+"/"), strings.HasPrefix(name, sdk)}
			if !slices.Contains(allowed, true) {
				t.Errorf("%s imports %s", path, name)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestStandaloneSiteSettingsSurviveCleanEnvironment(t *testing.T) {
	t.Setenv("PERSONA_LARKSYNC_SITES", "")
	t.Setenv("PERSONA_LARKSYNC_DENY_HOSTS", "")
	var init ext.Init
	init.InitializeParams.Config = json.RawMessage(`{"sync_sites":"{\"primary\":[\"personal.example.test\",\"sub.corp.example.test\"]}","sync_deny_hosts":"corp.example.test"}`)
	b := syncread.Binding{Key: "primary", AccountID: "owner", SiteConfig: siteConfig(&init)}
	sites := syncread.BindingSites(b)
	if !sites.Allows("https://personal.example.test/docx/control") || sites.Allows("https://sub.corp.example.test/docx/blocked") {
		t.Fatal("extension site settings were not applied")
	}
	init.InitializeParams.Config = json.RawMessage(`{"sync_sites":"{\"primary\":[\"personal.example.test\"]}","sync_deny_hosts":1}`)
	b.SiteConfig = siteConfig(&init)
	if syncread.BindingSites(b).Allows("https://personal.example.test/docx/control") {
		t.Fatal("partially decoded settings permitted a site")
	}
}
