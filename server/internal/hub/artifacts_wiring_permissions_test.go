//go:build !hub_shard || hub_artifacts

package hub

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	artifactowner "github.com/nwverse/persona/server/internal/hub/artifacts"
	"github.com/nwverse/persona/server/internal/hub/artifacts/rules"
	"github.com/nwverse/persona/server/internal/hub/federation"
)

type wiringLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *wiringLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *wiringLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newArtifactWiringHub(t *testing.T) (*Hub, *httptest.Server, *db.DB, *wiringLogBuffer) {
	t.Helper()
	h, srv, store := newBusHub(t)
	h.cfg.dir = t.TempDir()
	h.cfg.Token = "fixture-master-token"
	h.cfg.PublicURL = "https://app.example.com"
	h.cfg.Artifacts = &artifactowner.ArtifactsConfig{PublicOrigin: "https://pages.example.com"}
	h.public.mu.Lock()
	h.public.id = randomToken()
	h.public.mu.Unlock()
	logs := &wiringLogBuffer{}
	h.logger = log.New(logs, "", 0)
	return h, srv, store, logs
}

func TestArtifactsOwnerEnrollmentRefusalsOnRealHub(t *testing.T) {
	h, srv, store, _ := newArtifactWiringHub(t)
	ctx := t.Context()
	issuer := h.hubID()

	owner, err := store.CreateOwnerSubject(ctx, issuer, "Owner", "admin-1", "seed")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: "phone_owner", Name: "phone", Kind: "phone", Role: roleFull}, hashToken("jd_phone_"+randomHex(6))); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnrollOwner(ctx, issuer, "phone_owner", owner.Subject, "admin-1", "enroll", 0); err != nil {
		t.Fatal(err)
	}

	device := func(tok db.DeviceToken) (raw, id string) {
		t.Helper()
		raw = "jd_" + randomToken()
		id = "dev_" + randomHex(6)
		tok.ID = id
		if tok.Name == "" {
			tok.Name = "test-" + tok.Kind
		}
		if err := store.CreateDeviceToken(ctx, tok, hashToken(raw)); err != nil {
			t.Fatalf("CreateDeviceToken: %v", err)
		}
		return raw, id
	}
	get := func(path, tok string) (int, string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "https://app.example.com"+path, nil)
		req.Host = "app.example.com"
		req.Header = http.Header{
			"Authorization":              {"Bearer " + tok},
			"X-Persona-Client-Protocol":  {"2"},
			"X-Persona-Min-Hub-Protocol": {"1"},
		}
		w := httptest.NewRecorder()
		srv.Config.Handler.ServeHTTP(w, req)
		var body struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		return w.Code, body.Code
	}

	expired := time.Now().UTC().Add(-time.Minute)
	readOnlyUntil := time.Now().UTC().Add(time.Hour)
	refused := map[string]struct {
		tok    db.DeviceToken
		status int
		code   string
	}{
		"full watch":          {db.DeviceToken{Kind: "watch", Role: roleFull}, http.StatusForbidden, "human_owner_required"},
		"full assistant":      {db.DeviceToken{Kind: "assistant", Role: roleFull}, http.StatusForbidden, "human_owner_required"},
		"full manager":        {db.DeviceToken{Kind: "manager", Role: roleFull}, http.StatusForbidden, "human_owner_required"},
		"full node":           {db.DeviceToken{Kind: "node", Role: roleFull}, http.StatusForbidden, "human_owner_required"},
		"full extension":      {db.DeviceToken{Kind: "extension", Role: roleFull}, http.StatusForbidden, "human_owner_required"},
		"full view link":      {db.DeviceToken{Kind: "view_link", Role: roleFull}, http.StatusForbidden, "human_owner_required"},
		"full Link, any case": {db.DeviceToken{Kind: "LINK", Role: roleFull}, http.StatusForbidden, "human_owner_required"},
		"full Link machine":   {db.DeviceToken{Kind: "link", Role: roleFull, MachineID: "box-1"}, http.StatusForbidden, "human_owner_required"},
		"machine web":         {db.DeviceToken{Kind: "web", Role: roleFull, MachineID: "box-1"}, http.StatusForbidden, "human_owner_required"},
		"Link":                {db.DeviceToken{Kind: "link", Role: roleLink, MachineID: "box-1"}, http.StatusForbidden, "forbidden"},
		"peer hub":            {db.DeviceToken{Kind: federation.RolePeer, Role: federation.RolePeer, MachineID: "hub-x"}, http.StatusForbidden, "forbidden"},
		"answer-only":         {db.DeviceToken{Kind: "web", Role: roleAnswer}, http.StatusForbidden, "forbidden"},
		"scoped":              {db.DeviceToken{Kind: "web", Role: roleScoped}, http.StatusForbidden, "permission_denied"},
		"read-only":           {db.DeviceToken{Kind: "readonly", Role: roleReadOnly, ExpiresAt: &readOnlyUntil}, http.StatusForbidden, "readonly_sessions_disabled"},
		"expired":             {db.DeviceToken{Kind: "web", Role: roleFull, ExpiresAt: &expired}, http.StatusUnauthorized, "invalid_token"},
	}

	var refusedIDs []string
	for name, tc := range refused {
		raw, id := device(tc.tok)
		refusedIDs = append(refusedIDs, id)
		if code, bodyCode := get("/api/v1/artifacts/config", raw); code != tc.status || bodyCode != tc.code {
			t.Errorf("%s = %d %s, want %d %s", name, code, bodyCode, tc.status, tc.code)
		}
		binding, err := store.OwnerBinding(ctx, issuer, id)
		if err != nil {
			t.Fatalf("OwnerBinding(%s): %v", id, err)
		}
		if binding.Subject != nil {
			t.Errorf("%s was bound to %q", name, *binding.Subject)
		}
	}

	pairCode := "jp_" + randomToken()
	if err := store.CreatePairToken(ctx, hashToken(pairCode), time.Now().Add(time.Hour), ""); err != nil {
		t.Fatal(err)
	}
	if code, bodyCode := get("/api/v1/artifacts/config", pairCode); code != http.StatusForbidden || bodyCode != "human_owner_required" {
		t.Errorf("pair code = %d %s, want 403 human_owner_required", code, bodyCode)
	}
	if code, bodyCode := get("/api/v1/artifacts/config", h.cfg.Token); code != http.StatusForbidden || bodyCode != "master_token_local_only" {
		t.Errorf("master token = %d %s, want 403 master_token_local_only", code, bodyCode)
	}

	audits, err := store.OwnerEnrollmentAudits(ctx, issuer)
	if err != nil {
		t.Fatal(err)
	}
	for _, audit := range audits {
		for _, id := range refusedIDs {
			if audit.CredentialID == id {
				t.Errorf("refused credential %s created enrollment audit: %+v", id, audit)
			}
		}
	}
}

func TestArtifactStateSecretsAreHiddenFromRealRequestLog(t *testing.T) {
	_, srv, store, logs := newArtifactWiringHub(t)
	ctx := t.Context()
	rawToken := "jd_" + randomToken()
	devID := "dev_" + randomHex(6)
	if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: devID, Name: "browser", Kind: "web", Role: roleFull}, hashToken(rawToken)); err != nil {
		t.Fatal(err)
	}

	do := func(method, target string, body []byte, headers map[string]string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, target, bytes.NewReader(body))
		req.Host = req.URL.Host
		req.RemoteAddr = "127.0.0.1:1234"
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		for _, cookie := range cookies {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		srv.Config.Handler.ServeHTTP(rec, req)
		return rec
	}
	appAPI := func(method, path string, body any) *httptest.ResponseRecorder {
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		return do(method, "https://app.example.com"+path, raw, map[string]string{
			"Authorization":              "Bearer " + rawToken,
			"Content-Type":               "application/json",
			"Origin":                     "https://app.example.com",
			"X-Persona-Client-Protocol":  "2",
			"X-Persona-Min-Hub-Protocol": "1",
		})
	}

	draft := appAPI(http.MethodPost, "/api/v1/artifact-drafts?title=Tracker&network=standard", map[string]any{
		"title":         "Tracker",
		"network_level": "standard",
		"files":         []map[string]string{{"path": "index.html", "content_text": "<html><body>tracker</body></html>"}},
	})
	if draft.Code != http.StatusCreated {
		t.Fatalf("draft = %d %s", draft.Code, draft.Body.String())
	}
	var draftOut struct {
		Draft struct {
			DraftID       string `json:"draft_id"`
			Revision      int64  `json:"revision"`
			ContentSHA256 string `json:"content_sha256"`
		} `json:"draft"`
	}
	_ = json.Unmarshal(draft.Body.Bytes(), &draftOut)
	pub := appAPI(http.MethodPost, "/api/v1/artifact-drafts/"+draftOut.Draft.DraftID+"/publish", map[string]any{
		"expected_revision": draftOut.Draft.Revision,
		"content_sha256":    draftOut.Draft.ContentSHA256,
		"confirmed":         true,
		"expires_in_days":   7,
	})
	if pub.Code != http.StatusOK {
		t.Fatalf("publish = %d %s", pub.Code, pub.Body.String())
	}
	var pageOut struct {
		Artifact struct {
			ArtifactID string `json:"artifact_id"`
			URL        string `json:"url"`
		} `json:"artifact"`
	}
	_ = json.Unmarshal(pub.Body.Bytes(), &pageOut)
	pageToken := strings.Trim(strings.TrimPrefix(pageOut.Artifact.URL, "https://pages.example.com/s/"), "/")

	mint := appAPI(http.MethodPost, "/api/v1/artifacts/owner-session", map[string]any{"artifact_id": pageOut.Artifact.ArtifactID})
	if mint.Code != http.StatusOK {
		t.Fatalf("owner-session = %d %s", mint.Code, mint.Body.String())
	}
	var session struct {
		ClaimURL string `json:"claim_url"`
	}
	_ = json.Unmarshal(mint.Body.Bytes(), &session)
	claim := do(http.MethodGet, session.ClaimURL, nil, map[string]string{"Sec-Fetch-Dest": "document"})
	var ownerCookie *http.Cookie
	for _, cookie := range claim.Result().Cookies() {
		if cookie.Name == artifactrules.OwnerCookie {
			ownerCookie = cookie
		}
	}
	if claim.Code != http.StatusSeeOther || ownerCookie == nil {
		t.Fatalf("claim = %d cookie=%v", claim.Code, ownerCookie)
	}

	stateURL := fmt.Sprintf("https://pages.example.com/s/%s/__state/mine/item?key=todos", pageToken)
	writeHeaders := map[string]string{
		"Content-Type":    "application/json",
		"Origin":          "https://pages.example.com",
		"X-Persona-State": "1",
	}
	write := do(http.MethodPut, stateURL, []byte(`{"value":["secret-egg"]}`), writeHeaders, ownerCookie)
	if write.Code != http.StatusOK {
		t.Fatalf("state write = %d %s", write.Code, write.Body.String())
	}

	conflictHeaders := make(map[string]string, len(writeHeaders)+1)
	for k, v := range writeHeaders {
		conflictHeaders[k] = v
	}
	conflictHeaders["If-Match"] = `"0"`
	conflict := do(http.MethodPut, stateURL, []byte(`{"value":["secret-egg"]}`), conflictHeaders, ownerCookie)
	if conflict.Code != http.StatusConflict {
		t.Fatalf("stale If-Match write = %d %s, want 409", conflict.Code, conflict.Body.String())
	}

	logText := logs.String()
	wantLog := "PUT /s/<capability> -> 409"
	if !strings.Contains(logText, wantLog) {
		t.Fatalf("request log does not contain %q: %s", wantLog, logText)
	}
	for _, secret := range []string{"todos", "secret-egg", ownerCookie.Value, pageToken} {
		if strings.Contains(logText, secret) {
			t.Fatalf("request log contains artifact secret %q: %s", secret, logText)
		}
	}
}
