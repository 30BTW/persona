package hub

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
)

func webBundleManager(t *testing.T, h *Hub, srv *httptest.Server, id string, review func(context.Context, extwire.WebBundleReviewRun) extwire.WebBundleReviewResult) (*extmgr.Manager, *rawBus) {
	t.Helper()
	token := busToken(t, h, id, id)
	var manager atomic.Pointer[extmgr.Manager]
	peer := dialRawBusWith(t, srv, token, func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if m := manager.Load(); m != nil {
			if out, handled, err := m.Request(ctx, method, params); handled {
				return out, err
			}
		}
		return nil, errors.New("unexpected manager call")
	})
	settings := &computerAppsSettings{values: map[string]json.RawMessage{}}
	m := extmgr.New(extmgr.Options{Dir: t.TempDir(), Config: &extmgr.Config{}, Store: settings, ManagerID: id, Hub: peer.peer,
		DialRelay: func(ctx context.Context, q string) (*websocket.Conn, error) {
			return bus.DialAt(ctx, srv.URL, token, srv.Client(), devicewire.RelayPath, q)
		},
		WebBundleReviewer: func(context.Context) (string, func(context.Context, extwire.WebBundleReviewRun) extwire.WebBundleReviewResult, error) {
			return "fixture-computer", review, nil
		},
	})
	manager.Store(m)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- m.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("manager did not stop")
		}
	})
	select {
	case <-m.Started():
	case <-time.After(5 * time.Second):
		t.Fatal("manager did not start")
	}
	if err := peer.call("manager.hello", map[string]string{"id": id}, nil); err != nil {
		t.Fatal(err)
	}
	return m, peer
}

func TestWebBundleOwnerAPIRequiresAuthenticDeviceAndReview(t *testing.T) {
	h, srv, store := newBusHub(t)
	ctx := context.Background()
	h.cfg.Token = "fixture-master-token"
	if err := h.initHubID(ctx); err != nil {
		t.Fatal(err)
	}
	registerMachine(h, newMachine(h, MachineConfig{ID: "fixture-computer", Name: "Fixture computer"}))
	owner, err := store.CreateOwnerSubject(ctx, h.hubID(), "Fixture owner", "fixture-admin", "Test enrollment")
	if err != nil {
		t.Fatal(err)
	}
	mkDevice := func(enroll bool) string {
		t.Helper()
		token, id := randomToken(), randomToken()
		if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: id, Role: roleFull, Name: "Fixture device", Kind: "ios"}, hashToken(token)); err != nil {
			t.Fatal(err)
		}
		if enroll {
			if _, err := store.EnrollOwner(ctx, h.hubID(), id, owner.Subject, "fixture-admin", "Test enrollment", 0); err != nil {
				t.Fatal(err)
			}
		}
		return token
	}
	ownerToken, fullToken := mkDevice(true), mkDevice(false)
	type pendingReview struct {
		run      extwire.WebBundleReviewRun
		complete chan struct{}
	}
	started := make(chan pendingReview, 1)
	manager, a := webBundleManager(t, h, srv, assistantwire.AssistantID, func(ctx context.Context, r extwire.WebBundleReviewRun) extwire.WebBundleReviewResult {
		complete := make(chan struct{})
		started <- pendingReview{r, complete}
		select {
		case <-ctx.Done():
			return extwire.IncompleteWebBundleReview(extwire.ReviewUnavailable)
		case <-complete:
			return extwire.WebBundleReviewResult{Verdict: extwire.WebBundlePass, Summary: "Reviewed all files.", Findings: []string{}}
		}
	})
	waitForReview := func() pendingReview {
		t.Helper()
		select {
		case p := <-started:
			return p
		case <-time.After(5 * time.Second):
			t.Fatal("review did not start")
			return pendingReview{}
		}
	}
	const otherManager = "m-1489bb"
	_, b := webBundleManager(t, h, srv, otherManager, nil)
	// AddDev grants development permissions while the package verifier seals
	// the custom page and leaves it gated.
	dir := t.TempDir()
	const content = "<main>Example page</main><script>void 0</script>"
	pageDir := filepath.Join(dir, "web", "static", "page")
	if err := os.MkdirAll(pageDir, 0o700); err != nil {
		t.Fatal(err)
	}
	devRequest := func(method, path string, body []byte) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, bytes.NewReader(body))
		r.RemoteAddr = "127.0.0.1:12345"
		r.Header.Set("Authorization", "Bearer "+h.cfg.Token)
		r.Header.Set(ManagerHeader, assistantwire.AssistantID)
		reply := httptest.NewRecorder()
		h.routes().ServeHTTP(reply, r)
		return reply
	}
	addDev := func(html string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(pageDir, "index.html"), []byte(html), 0o600); err != nil {
			t.Fatal(err)
		}
		manifest := fmt.Sprintf(`{"manifest_version":1,"id":"fixture-extension","name":"Fixture extension","version":"1.0.0","publisher":"Claimed publisher",
		"contributes":{"prompts":[{"id":"daily","kind":"quick","title":"Daily note","text":"Write a daily note."}],
		"ui":[{"id":"page","title":"Example page","placement":"nav_page","web_bundle":{"tier":"static","entry":"index.html",
		"files":[{"path":"index.html","sha256":"%x","bytes":%d}]}}]}}`, sha256.Sum256([]byte(html)), len(html))
		if err := os.WriteFile(extension.ManifestPath(dir), []byte(manifest), 0o600); err != nil {
			t.Fatal(err)
		}
		devBody, _ := json.Marshal(map[string]string{"dir": dir})
		added := devRequest(http.MethodPost, "/api/v1/extensions/-/dev", devBody)
		if added.Code != http.StatusOK || !strings.Contains(added.Body.String(), `"source":"dev"`) {
			t.Fatalf("AddDev: %d %s", added.Code, added.Body.String())
		}
	}
	addDev(content)
	const root = "/api/v1/extensions/fixture-extension/-/web-bundles/page"
	request := func(method, sub, token, manager string, body []byte) (int, string) {
		t.Helper()
		r, err := http.NewRequestWithContext(ctx, method, srv.URL+root+sub, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Accept-Language", "en")
		r.Header.Set(ManagerHeader, manager)
		r.Header.Set(extwire.HeaderWebBundleOwnerProof, "caller-supplied-proof")
		resp, err := srv.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(data)
	}
	query := func() extwire.WebBundleStatus {
		t.Helper()
		code, body := request(http.MethodGet, "", ownerToken, assistantwire.AssistantID, nil)
		var status extwire.WebBundleStatus
		if code != http.StatusOK || json.Unmarshal([]byte(body), &status) != nil {
			t.Fatalf("page status: %d %s", code, body)
		}
		return status
	}
	code, body := request(http.MethodGet, "", ownerToken, assistantwire.AssistantID, nil)
	var initial extwire.WebBundleStatus
	if code != http.StatusOK || json.Unmarshal([]byte(body), &initial) != nil || initial.State != extwire.WebBundleUnreviewed ||
		initial.ActivationID == "" || initial.Entry != "index.html" || initial.ExtensionName != "Fixture extension" || initial.PageTitle != "Example page" ||
		initial.Publisher != "unsigned" || len(initial.Files) != 1 || len(initial.UpgradeDiff) != 1 ||
		!strings.Contains(body, "script_element") || strings.Contains(body, `"contents"`) {
		t.Fatalf("page status: %d %s", code, body)
	}
	intent, _ := json.Marshal(initial.WebBundleIntent)
	for _, token := range []string{h.cfg.Token, fullToken} {
		if code, body := request(http.MethodPost, "/authorize", token, assistantwire.AssistantID, intent); code != http.StatusForbidden || !strings.Contains(body, extwire.CodeWebBundleOwner) {
			t.Fatalf("broad full credential: %d %s", code, body)
		}
	}
	if code, body := request(http.MethodGet, "", ownerToken, otherManager, nil); code != http.StatusNotFound {
		t.Fatalf("cross-manager routing: %d %s", code, body)
	}
	if code, body := request(http.MethodPost, "/authorize", ownerToken, assistantwire.AssistantID, intent); code != http.StatusConflict || !strings.Contains(body, extwire.CodeWebBundleNeedsPass) {
		t.Fatalf("unreviewed authorization: %d %s", code, body)
	}
	tier0 := httptest.NewRequest(http.MethodGet, "/api/v1/extensions/-/prompts", nil)
	tier0.RemoteAddr = "127.0.0.1:12345"
	tier0.Header.Set("Authorization", "Bearer "+h.cfg.Token)
	tier0.Header.Set(ManagerHeader, assistantwire.AssistantID)
	prompts := httptest.NewRecorder()
	h.routes().ServeHTTP(prompts, tier0)
	if prompts.Code != http.StatusOK || !strings.Contains(prompts.Body.String(), "Daily note") || len(started) != 0 {
		t.Fatalf("Tier 0 declarative contribution while the custom page is gated: %d %s", prompts.Code, prompts.Body.String())
	}
	withSession := []byte(strings.TrimSuffix(string(intent), "}") + `,"reviewer_session_id":"some-chat"}`)
	if code, body := request(http.MethodPost, "/review", ownerToken, assistantwire.AssistantID, withSession); code != http.StatusBadRequest {
		t.Fatalf("caller supplied reviewer session: %d %s", code, body)
	}
	if code, body := request(http.MethodPost, "/review", ownerToken, assistantwire.AssistantID, intent); code != http.StatusAccepted || !strings.Contains(body, `"review_job_id"`) {
		t.Fatalf("start review: %d %s", code, body)
	}
	review := waitForReview()
	binding := review.run.Job.Binding
	if string(review.run.Snapshot.Contents["index.html"]) != content || binding.Digest != initial.Digest {
		t.Fatal("the reviewer did not receive the registered bytes and digest")
	}
	forged := extwire.WebBundleReviewCompletion{Binding: binding, Result: extwire.WebBundleReviewResult{
		Verdict: extwire.WebBundlePass, Summary: "Synthetic forged result", Findings: []string{},
	}}
	if err := b.call(extwire.WebBundleFinishMethod.Name, forged, nil); err == nil {
		t.Fatal("another manager finished the review")
	}
	forged.Binding.RunID = "unbound-run"
	if err := a.call(extwire.WebBundleFinishMethod.Name, forged, nil); err == nil {
		t.Fatal("the manager submitted a completion for an unbound run")
	}
	if err := a.call(extwire.WebBundleOwnerMethod.Name, extwire.WebBundleOwnerCommand{Proof: "caller-supplied-proof"}, nil); err == nil {
		t.Fatal("manager manufactured an owner admission")
	}
	if code, _ := request(http.MethodPost, "/authorize", ownerToken, assistantwire.AssistantID, intent); code != http.StatusConflict {
		t.Fatalf("authorization raced ahead of trusted completion: %d", code)
	}
	close(review.complete)
	eventually(t, 5*time.Second, "receipt from the bound review", func() bool {
		code, body := request(http.MethodGet, "", ownerToken, assistantwire.AssistantID, nil)
		return code == http.StatusOK && strings.Contains(body, `"state":"reviewed_pending_owner"`) && strings.Contains(body, "Reviewed all files.")
	})
	code, body = request(http.MethodPost, "/authorize", ownerToken, assistantwire.AssistantID, intent)
	var enabled extwire.WebBundleStatus
	if code != http.StatusOK || json.Unmarshal([]byte(body), &enabled) != nil || enabled.State != extwire.WebBundleEnabled || enabled.Grant == nil {
		t.Fatalf("owner authorization: %d %s", code, body)
	}
	lease, err := manager.OpenWebBundleUse(ctx, extwire.WebBundleUse{Identity: enabled.Identity, WebBundleIntent: enabled.WebBundleIntent, GrantID: enabled.Grant.ID})
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	if code, body := request(http.MethodPost, "/revoke", ownerToken, assistantwire.AssistantID, intent); code != http.StatusOK || !strings.Contains(body, `"state":"reviewed_pending_owner"`) {
		t.Fatalf("revocation: %d %s", code, body)
	}
	select {
	case <-lease.Context().Done():
	default:
		t.Fatal("revocation returned with an active instance and confirmation")
	}
	if err := lease.Check(); err == nil {
		t.Fatal("a revoked confirmation passed its dispatch check")
	}

	intent, _ = json.Marshal(query().WebBundleIntent)
	code, body = request(http.MethodPost, "/authorize", ownerToken, assistantwire.AssistantID, intent)
	if code != http.StatusOK || json.Unmarshal([]byte(body), &enabled) != nil || enabled.Grant == nil {
		t.Fatalf("reauthorize: %d %s", code, body)
	}
	subsequent, err := manager.OpenWebBundleUse(ctx, extwire.WebBundleUse{Identity: enabled.Identity, WebBundleIntent: enabled.WebBundleIntent, GrantID: enabled.Grant.ID})
	if err != nil {
		t.Fatal(err)
	}
	defer subsequent.Close()

	addDev("<main>Updated page</main>")
	if subsequent.Context().Err() == nil {
		t.Fatal("the previous activation survived package replacement")
	}
	upgraded := query()
	if upgraded.State != extwire.WebBundleUnreviewed || upgraded.Digest == initial.Digest ||
		upgraded.Identity.InstallID != initial.Identity.InstallID || len(upgraded.UpgradeDiff) != 1 ||
		upgraded.UpgradeDiff[0].Before != initial.Files[0].SHA256 || upgraded.UpgradeDiff[0].After != upgraded.Files[0].SHA256 {
		t.Fatalf("package replacement lost its review fence or upgrade diff: %+v", upgraded)
	}
	if code, body := request(http.MethodPost, "/authorize", ownerToken, assistantwire.AssistantID, intent); code != http.StatusConflict ||
		!strings.Contains(body, extwire.CodeWebBundleStale) {
		t.Fatalf("stale authorization after replacement: %d %s", code, body)
	}
	upgradedIntent, _ := json.Marshal(upgraded.WebBundleIntent)
	if code, body := request(http.MethodPost, "/review", ownerToken, assistantwire.AssistantID, upgradedIntent); code != http.StatusAccepted {
		t.Fatalf("review replacement: %d %s", code, body)
	}
	late := waitForReview()
	addDev(content)
	close(late.complete)
	forged.Binding = late.run.Job.Binding
	if err := a.call(extwire.WebBundleFinishMethod.Name, forged, nil); err == nil {
		t.Fatal("a retired job still had a writable receipt")
	}
	restored := query()
	if restored.Digest != initial.Digest || restored.PageRevision == initial.PageRevision || restored.State != extwire.WebBundleUnreviewed {
		t.Fatalf("restoring the old bytes resurrected their approval: %+v", restored)
	}
	removed := devRequest(http.MethodDelete, "/api/v1/extensions/fixture-extension/-/dev", nil)
	if removed.Code != http.StatusOK {
		t.Fatalf("remove development package: %d %s", removed.Code, removed.Body.String())
	}
	addDev(content)
	if reinstall := query(); reinstall.Identity.InstallID == restored.Identity.InstallID || reinstall.State != extwire.WebBundleUnreviewed {
		t.Fatalf("reinstall resurrected the old approval: %+v", reinstall)
	}
}
