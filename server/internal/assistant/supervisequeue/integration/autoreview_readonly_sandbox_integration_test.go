package integration_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const agyReviewModel = "gemini-4-neon-high"

func finishedClaudeWorker() proto.Session {
	return proto.Session{
		SessionID: arWorkerSess, MachineID: "box", Cwd: arWorktree, WorkspaceCwd: arWorktree,
		RepoRoot: arRepoRoot, Worktree: arWorktree, Launcher: "claude", Agent: "claude",
		Model: "claude-opus-5-5", Status: proto.StatusDone, LastText: "Done, tests pass.",
		UpdatedAt: time.Now().UTC(),
	}
}

func (h *autoReviewHub) listAgy(sandboxed bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.launchers = []proto.Launcher{
		{Name: "claude", Agent: "claude", Source: "builtin"},
		{Name: "agy", Agent: "agy", Source: proto.HostAgy, EnforceReadonly: sandboxed},
		{Name: "agy@work", Agent: "agy", ProfileID: "work", Source: proto.AgyProfileSource, QuotaScope: "agy-profile:work", EnforceReadonly: sandboxed},
	}
}

func (h *autoReviewHub) copies() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.snapshots
}

func TestAutoReviewAntigravityNeedsReadonlySandbox(t *testing.T) {
	for _, c := range []struct {
		name         string
		sandboxed    bool
		agyPrimary   bool
		wantLauncher string
		wantWarning  bool
	}{
		{name: "configured reviewer without a sandbox is refused before the copy", agyPrimary: true},
		{name: "configured reviewer with a sandbox starts read-only", agyPrimary: true, sandboxed: true, wantLauncher: "agy"},
		{name: "fallback without a sandbox is skipped", wantLauncher: "claude", wantWarning: true},
		{name: "fallback with a sandbox replaces the same-model reviewer", sandboxed: true, wantLauncher: "agy"},
	} {
		t.Run(c.name, func(t *testing.T) {
			svc, st, hub := newAutoReviewEnv(t, finishedClaudeWorker(), []models.TierCandidate{{Launcher: "agy", Model: agyReviewModel}}, nil)
			hub.listAgy(c.sandboxed)
			if c.agyPrimary {
				st.seedSetting(models.ModelRecordKey(models.PurposeReviewCode), models.ModelRecord{
					Binding: assistantwire.ModelBinding{Provider: "launcher.agy", Model: agyReviewModel},
				})
			}
			triggerDoneCheck(t, svc, arTodoID)
			var ar map[string]any
			waitAutoReview(t, hub, "the review to start or be refused", func() bool {
				ar, _ = st.persistedAutoReview(arTodoID)
				sid, _ := ar["session_id"].(string)
				return sid != "" || ar["state"] == "failed"
			})
			starts, copies := hub.snapshotStarts(), hub.copies()
			if c.wantLauncher == "" {
				why, _ := ar["error"].(string)
				if ar["state"] != "failed" || !strings.HasPrefix(why, codereview.WhyNoReviewerErr) || !strings.Contains(why, "agy") || copies != 0 || len(starts) != 0 {
					t.Fatalf("review %+v, copies %d, starts %v: want a refusal that names agy, with no copy and no start", ar, copies, starts)
				}
				if strings.Contains(why, "readonly false") {
					t.Fatalf("refusal suggests a writable reviewer: %s", why)
				}
				return
			}
			if len(starts) != 1 || copies != 1 {
				t.Fatalf("starts %v, copies %d: want one of each", starts, copies)
			}
			if starts[0]["launcher"] != c.wantLauncher || starts[0]["enforce_readonly"] != true || (ar["same_model_warning"] == true) != c.wantWarning {
				t.Fatalf("start %v, review %+v: want %s held read-only, same-model warning %v", starts[0], ar, c.wantLauncher, c.wantWarning)
			}
			if c.wantLauncher == "agy" && starts[0]["host"] != proto.HostAgy {
				t.Fatalf("start %v: want the Antigravity companion", starts[0])
			}
		})
	}
}

func TestSessionReviewAntigravityNeedsReadonlySandbox(t *testing.T) {
	for _, c := range []struct {
		launcher  string
		sandboxed bool
	}{{"agy", false}, {"agy", true}, {"agy@work", false}, {"agy@work", true}} {
		t.Run(fmt.Sprintf("%s sandboxed=%v", c.launcher, c.sandboxed), func(t *testing.T) {
			svc, _, hub := newAutoReviewEnv(t, finishedClaudeWorker(), nil, nil)
			hub.listAgy(c.sandboxed)
			path := "/api/v1/sessions/box/" + arWorkerSess + "/review"
			menu := httptest.NewRecorder()
			svc.ServeHTTP(menu, httptest.NewRequest(http.MethodGet, path, nil))
			var state assistantwire.SessionReviewStateResponse
			if err := json.Unmarshal(menu.Body.Bytes(), &state); err != nil || menu.Code != http.StatusOK {
				t.Fatalf("review state: %d %s (%v)", menu.Code, menu.Body, err)
			}
			offered := slices.ContainsFunc(state.Reviewers, func(o assistantwire.SessionReviewOption) bool { return o.Launcher == c.launcher })
			if offered != c.sandboxed {
				t.Fatalf("reviewers %+v: want %s offered %v", state.Reviewers, c.launcher, c.sandboxed)
			}
			w := httptest.NewRecorder()
			body := strings.NewReader(fmt.Sprintf(`{"launcher":%q,"model":%q}`, c.launcher, agyReviewModel))
			svc.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, body))
			starts, copies := hub.snapshotStarts(), hub.copies()
			if !c.sandboxed {
				if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "read_only_unsupported") || copies != 0 || len(starts) != 0 {
					t.Fatalf("answer %d %s, copies %d, starts %v: want read_only_unsupported, with no copy and no start", w.Code, w.Body, copies, starts)
				}
				return
			}
			if w.Code != http.StatusOK || copies != 1 || len(starts) != 1 {
				t.Fatalf("answer %d %s, copies %d, starts %v: want one of each", w.Code, w.Body, copies, starts)
			}
			if starts[0]["launcher"] != c.launcher || starts[0]["host"] != proto.HostAgy || starts[0]["enforce_readonly"] != true {
				t.Fatalf("start %v: want a read-only start on the Antigravity companion", starts[0])
			}
		})
	}
}
