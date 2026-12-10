package models

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/webbundlereview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/secretkey"
)

type webBundleModelHost struct{ Host }

func (webBundleModelHost) Store() platform.Store              { return nil }
func (webBundleModelHost) Lang(context.Context) i18n.Lang     { return "en" }
func (webBundleModelHost) MainMachine(context.Context) string { return "fixture-computer" }
func (webBundleModelHost) AssistantID() string                { return "fixture-manager" }

func (webBundleModelHost) Settings(context.Context) SettingsView {
	return SettingsView{launcher: "claude"}
}

func (webBundleModelHost) Hello(context.Context) assistantwire.Hello {
	return assistantwire.Hello{WebBundleReviewSelection: true}
}

func (webBundleModelHost) DeviceList(context.Context) []assistantwire.Device {
	return []assistantwire.Device{{ID: "fixture-computer", ClaudeVersion: "2.1.0", Online: true}}
}

type webBundleModelFleet struct {
	webbundlereview.Fleet
	pending []string
}

func (webBundleModelFleet) Summary(id string) (devices.Summary, bool) {
	return devices.Summary{ID: id, Online: true}, id == "fixture-computer"
}

func (webBundleModelFleet) ConnectedNodeIDs() []string { return []string{"fixture-computer"} }

func (f webBundleModelFleet) PendingMachineIDs(context.Context) ([]string, error) {
	return f.pending, nil
}

func TestWebBundleReviewCatalogNamesTrustedLocalComputer(t *testing.T) {
	c := New(webBundleModelHost{})
	c.models.Zshrc = map[string][]proto.Launcher{"fixture-computer": {{Name: "claude", Source: "builtin"}}}
	ctx := WithManagedSnapshot(t.Context(), nil)
	options := c.WebBundleReviewCatalog(ctx, webBundleModelFleet{}).Options()
	if len(options) != 1 || options[0].Provider != "launcher.claude" || !options[0].Default || options[0].Agent != "claude" ||
		options[0].Direct || options[0].MachineID != "fixture-computer" {
		t.Fatalf("trusted local options: %+v", options)
	}
	if options := c.WebBundleReviewCatalog(ctx, webBundleModelFleet{pending: []string{"fixture-computer"}}).Options(); len(options) != 0 {
		t.Fatalf("pending computer supplied review options: %+v", options)
	}
}

func TestWebBundleReviewModelsUseRunnerCapabilities(t *testing.T) {
	local := ModelProvider{Models: []proto.ProviderModel{
		{ID: "gemini-orchestrator"}, {ID: "gemini-4-neon-high", Name: "Neon", DefaultEffort: "high"},
	}}
	if rows := local.webBundleReviewModels("agy", false, nil); len(rows) != 1 || rows[0].ID != "gemini-4-neon-high" ||
		rows[0].Name != "Neon" || rows[0].DefaultEffort != "high" {
		t.Fatalf("Antigravity review models: %+v", rows)
	}
	api := ModelProvider{API: "messages", Models: []proto.ProviderModel{
		{ID: "fixture-reasoning", AllEfforts: []string{"none", "low", "ultra"}, DefaultEffort: "ultra"},
		{ID: "fixture-fast", NoEffort: true},
		{ID: "opus", Efforts: []string{"max"}},
	}}
	launcher := StoredLauncher{ManagedLauncher: proto.ManagedLauncher{OpusModel: "fixture-reasoning"}}
	if rows := api.webBundleReviewModels("claude", true, &launcher); len(rows) != 3 || !slices.Equal(rows[0].Efforts, []string{"none", "low"}) ||
		rows[0].DefaultEffort != "" || !rows[1].NoEffort || len(rows[1].Efforts) > 0 ||
		rows[2].ID != "opus" || !slices.Equal(rows[2].Efforts, rows[0].Efforts) {
		t.Fatalf("Messages review models: %+v", rows)
	}
}

func TestWebBundleReviewDirectAPISelection(t *testing.T) {
	type payload struct {
		Model     string `json:"model"`
		Reasoning *struct {
			Effort string `json:"effort"`
		} `json:"reasoning"`
	}
	for _, tc := range []struct {
		name, configured, effort, want string
	}{
		{name: "low with no connection default", effort: "low", want: "low"},
		{name: "high with no connection default", effort: "high", want: "high"},
		{name: "off with no connection default", effort: "off", want: "none"},
		{name: "switching models clears the old effort", configured: "max"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var outbound payload
				if err := json.NewDecoder(r.Body).Decode(&outbound); err != nil || r.URL.Path != "/v1/responses" {
					t.Errorf("review request: %s, %v", r.URL.Path, err)
				}
				if outbound.Model != "gpt-alternate" || tc.want == "" && outbound.Reasoning != nil ||
					tc.want != "" && (outbound.Reasoning == nil || outbound.Reasoning.Effort != tc.want) {
					t.Errorf("review sent %+v; want model gpt-alternate and effort %q", outbound, tc.want)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":%q}\n\ndata: {\"type\":\"response.completed\",\"response\":{}}\n\n",
					`{"verdict":"PASS","summary":"Reviewed.","findings":[]}`)
			}))
			defer srv.Close()
			c := New(webBundleModelHost{})
			c.SetModelsSecret(secretkey.New(filepath.Join(t.TempDir(), "key")))
			sealed, err := c.SealKey("fixture-key")
			if err != nil {
				t.Fatal(err)
			}
			ctx := WithManagedSnapshot(t.Context(), []StoredLauncher{{ManagedLauncher: proto.ManagedLauncher{
				Name: "fixture-api", Kind: "api", API: "responses", BaseURL: srv.URL, Model: "gpt-default", Effort: tc.configured,
				Models: []proto.ProviderModel{{ID: "gpt-default", Efforts: []string{"max"}},
					{ID: "gpt-alternate", Name: "Alternate", AllEfforts: []string{"none", "low", "high"}, DefaultEffort: "low"}},
			}, KeySealed: sealed}})
			catalog := c.WebBundleReviewCatalog(ctx, nil)
			options := catalog.Options()
			if len(options) != 1 || options[0].Agent != "codex" || !options[0].Direct || options[0].MachineID != "" || !options[0].Default {
				t.Fatalf("direct options: %+v", options)
			}
			if models := options[0].Models; len(models) != 2 || models[0].ID != "gpt-default" || !models[0].Default ||
				models[1].ID != "gpt-alternate" || models[1].Name != "Alternate" || models[1].DefaultEffort != "low" || models[1].Default ||
				!slices.Equal(models[1].Efforts, []string{"none", "low", "high"}) {
				t.Fatalf("direct models: %+v", models)
			}
			machine, run, err := catalog.Select(&extwire.WebBundleReviewerSelection{
				Provider: "launcher.fixture-api", Model: "gpt-alternate", Effort: tc.effort,
			})
			if err != nil || machine != "" {
				t.Fatalf("direct reviewer = %q, %v", machine, err)
			}
			if result := run(ctx, webBundleAPIReviewRun()); result.Verdict != extwire.WebBundlePass {
				t.Fatalf("review result: %+v", result)
			}
		})
	}
}

func webBundleAPIReviewRun() extwire.WebBundleReviewRun {
	contents := []byte("<main>Sealed page.</main>")
	sha := sha256.Sum256(contents)
	snapshot := extwire.PageSnapshot{Identity: extwire.PageSnapshotIdentity{PageSnapshotRef: extwire.PageSnapshotRef{
		Owner: "fixture-owner", Manager: "fixture-manager", ExtensionID: "fixture-extension", PageID: "example",
	}, InstallID: "fixture-install"}, Digest: extwire.PageDigest(strings.Repeat("a", 64)),
		Tier: extwire.WebBundleStatic, Entry: "index.html", ActionContract: extwire.NewPageActionContract(nil),
		Files:    []extwire.PageSnapshotFile{{Path: "index.html", Bytes: len(contents), SHA256: extwire.PageDigest(hex.EncodeToString(sha[:]))}},
		Contents: map[string][]byte{"index.html": contents},
	}
	return extwire.WebBundleReviewRun{Snapshot: snapshot, Job: extwire.WebBundleReviewJob{ExpiresAt: time.Now().Add(time.Minute),
		Binding: extwire.WebBundleReviewBinding{Identity: snapshot.Identity, ActivationID: "active", Digest: snapshot.Digest,
			SessionID: extwire.WebBundleReviewSessionID([10]byte{2}), JobID: "job", RunID: "run"},
	}}
}
