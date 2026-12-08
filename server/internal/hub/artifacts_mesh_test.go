package hub

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/filetransfer"
	"github.com/nwverse/persona/server/internal/assistant/webpublishadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type artifactMeshNode struct {
	h      *Hub
	srv    *httptest.Server
	cancel context.CancelFunc
}

func (n *artifactMeshNode) stop() {
	n.h.stopPeerLinks()
	n.cancel()
	n.srv.CloseClientConnections()
	n.srv.Close()
}

func startArtifactMeshPair(t *testing.T, centerStore *db.DB, centerArtifacts *ArtifactsConfig) (center, member *artifactMeshNode, memberStore *meshStore) {
	t.Helper()
	memberStore = newMeshStore()

	startOne := func(id, name, publicURL, masterToken string, st Store, artCfg *ArtifactsConfig) *artifactMeshNode {
		t.Helper()
		dir := t.TempDir()
		cfg := defaultConfig()
		cfg.dir = dir
		cfg.Name = name
		cfg.PublicURL = publicURL
		cfg.Token = masterToken
		cfg.Artifacts = artCfg
		off := false
		cfg.Mesh.Discovery = &off
		cfg.Mesh.PathSwitchSeconds = 1

		h := &Hub{
			cfg:     cfg,
			version: "test",
			logger:  log.New(io.Discard, "", 0),
			byID:    map[string]*Machine{},
			clients: map[*client]struct{}{},
			calls:   map[string]chan proto.ToolResult{},
			push:    newPusher(dir, nil, func(string, ...any) {}),
			store:   st,
		}
		h.live = newLiveActivities(h)
		h.push.hubID = h.hubID
		h.public.id = id
		setAdmin(h, AdminConfig{Access: accessAny})

		srv := httptest.NewTLSServer(h.routes())
		port := srv.Listener.Addr().(*net.TCPAddr).Port
		h.public.mu.Lock()
		h.public.port, h.public.fp = port, link.Pin(srv.Certificate())
		h.public.endpoints = []Endpoint{{URL: srv.URL, Kind: "lan", Port: port, Scheme: "https"}}
		h.public.mu.Unlock()

		ctx, cancel := context.WithCancel(context.Background())
		h.linkPing = [2]time.Duration{300 * time.Millisecond, 2 * time.Second}
		h.initMesh(ctx)
		h.mesh.mu.Lock()
		h.mesh.ping = [2]time.Duration{300 * time.Millisecond, 2 * time.Second}
		h.mesh.mu.Unlock()
		h.startMesh(ctx)

		node := &artifactMeshNode{h: h, srv: srv, cancel: cancel}
		t.Cleanup(node.stop)
		return node
	}

	centerID := "center-" + randomHex(6)
	memberID := "member-" + randomHex(6)
	center = startOne(centerID, "SyntheticPrimary", "https://center.example.com", "center-master-"+randomHex(4), centerStore, centerArtifacts)
	member = startOne(memberID, "SyntheticEntry", "https://entry.example.com", "member-master-"+randomHex(4), memberStore, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	code, err := center.h.newPeerCode(ctx)
	meshNoError(t, err)
	if _, err := member.h.joinPeer(ctx, code.Code); err != nil {
		t.Fatalf("joinPeer: %v", err)
	}
	eventually(t, 15*time.Second, "two-hub mesh link and records", func() bool {
		if member.h.centerID() != centerID || !member.h.isMember() || !center.h.isCenter() {
			return false
		}
		if member.h.peerLinkTo(centerID) == nil || center.h.peerLinkTo(memberID) == nil {
			return false
		}
		cRec := member.h.recordOf(centerID)
		mRec := center.h.recordOf(memberID)
		if cRec == nil || mRec == nil || mRec.Center != centerID {
			return false
		}
		if centerArtifacts != nil && cRec.ArtifactsOrigin == "" {
			return false
		}
		return len(mRec.AppOrigins) > 0
	})
	return center, member, memberStore
}

func doArtifactNodeReq(t *testing.T, n *artifactMeshNode, host, method, path, tok, contentType string, body []byte, extraHeaders map[string]string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, n.srv.URL+path, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if host != "" {
		req.Host = host
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	client := n.srv.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body %s %s: %v", method, path, err)
	}
	return resp, raw
}

func assertNoHubTopologyLeak(t *testing.T, label, text string) {
	t.Helper()
	low := strings.ToLower(text)
	for _, forbidden := range []string{"primary hub", "center hub", "member hub", "entry hub", "member_hub", "center_unreachable", "hub_unreachable", "syntheticprimary", "syntheticentry", "other hub"} {
		if strings.Contains(low, forbidden) {
			t.Fatalf("%s leaked hub topology %q in %q", label, forbidden, text)
		}
	}
}

func TestArtifactsTwoHubUnifiedWebPublishingAndIdentity(t *testing.T) {
	store := setupTestDB(t)
	center, member, memberStore := startArtifactMeshPair(t, store, &ArtifactsConfig{
		PublicOrigin: "https://pages.example.com",
	})
	ctx := t.Context()
	issuer := center.h.hubID()

	// Set up two registered owners on the center hub.
	subA, err := store.CreateOwnerSubject(ctx, issuer, "Owner A", "admin-1", "test")
	if err != nil {
		t.Fatalf("CreateOwnerSubject A: %v", err)
	}
	subB, err := store.CreateOwnerSubject(ctx, issuer, "Owner B", "admin-1", "test")
	if err != nil {
		t.Fatalf("CreateOwnerSubject B: %v", err)
	}
	makeEnrolled := func(subject string) string {
		t.Helper()
		id := "dev_" + randomHex(6)
		raw := "jd_" + randomToken()
		if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: id, Name: "web", Kind: "web", Role: roleFull}, hashToken(raw)); err != nil {
			t.Fatalf("CreateDeviceToken: %v", err)
		}
		if _, err := store.EnrollOwner(ctx, issuer, id, subject, "admin-1", "enroll", 0); err != nil {
			t.Fatalf("EnrollOwner: %v", err)
		}
		t.Cleanup(func() { _, _ = store.RevokeDeviceToken(context.Background(), id) })
		return raw
	}
	tokA := makeEnrolled(subA.Subject)
	tokB := makeEnrolled(subB.Subject)
	watchTok := artifactTestDevice(t, store, db.DeviceToken{Name: "watch", Kind: "watch", Role: roleAnswer})

	// Local token present ONLY in member's store (not handed over / unknown to center).
	memberOnlyTok := "jd_" + randomToken()
	if err := memberStore.CreateDeviceToken(ctx, db.DeviceToken{ID: "dev_local_" + randomHex(4), Name: "local-only", Kind: "web", Role: roleFull}, hashToken(memberOnlyTok)); err != nil {
		t.Fatalf("member CreateDeviceToken: %v", err)
	}

	// 1. Member hub (with NO local artifacts.public_origin) reports enabled: true with center's public_origin.
	resp, raw := doArtifactNodeReq(t, member, "entry.example.com", http.MethodGet, "/api/v1/artifacts/config", tokA, "", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("member GET /api/v1/artifacts/config = %d %s", resp.StatusCode, raw)
	}
	var cfgOut artifactConfigResponse
	_ = json.Unmarshal(raw, &cfgOut)
	if !cfgOut.Enabled || cfgOut.PublicOrigin != "https://pages.example.com" {
		t.Fatalf("member config = %+v, want enabled=true origin=https://pages.example.com", cfgOut)
	}

	// 2. Identity & security boundaries through member forwarding.
	// 2a. Member's local master token on loopback (hdrPeerLocal -> forwardedLocal) MUST be rejected with 403 human_owner_required.
	resp, raw = doArtifactNodeReq(t, member, "entry.example.com", http.MethodGet, "/api/v1/artifacts/config", member.h.cfg.Token, "", nil, nil)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(raw), `"human_owner_required"`) {
		t.Fatalf("member local master token on loopback = %d %s, want 403 human_owner_required", resp.StatusCode, raw)
	}
	// 2b. Member's local master token from a non-loopback client or unrecognized member-only device token -> 401.
	resp, raw = doArtifactNodeReq(t, member, "entry.example.com", http.MethodGet, "/api/v1/artifacts/config", memberOnlyTok, "", nil, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("member-only unknown token = %d %s, want 401", resp.StatusCode, raw)
	}
	// 2c. Forged peer forwarding headers sent to member -> stripped and rejected.
	resp, raw = doArtifactNodeReq(t, member, "entry.example.com", http.MethodGet, "/api/v1/artifacts", "", "", nil, map[string]string{
		hdrPeerLocal:  member.h.hubID(),
		hdrPeerSource: "lan 127.0.0.1 tls",
	})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("forged peer headers = %d %s, want 401", resp.StatusCode, raw)
	}
	// 2d. Watch / answer-only credential -> 403.
	resp, raw = doArtifactNodeReq(t, member, "entry.example.com", http.MethodGet, "/api/v1/artifacts/config", watchTok, "", nil, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("watch token via member = %d %s, want 403", resp.StatusCode, raw)
	}

	// 3. Upload v1, inspect preview CSP (must allow BOTH center and entry origins in frame-ancestors!), and publish through member hub.
	resp, raw = doArtifactNodeReq(t, member, "entry.example.com", http.MethodPost, "/api/v1/artifact-drafts?title=Unified+Page", tokA, "text/html",
		[]byte("<!doctype html><html><body>Hello Unified v1</body></html>"), nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("member create draft v1 = %d %s", resp.StatusCode, raw)
	}
	var d1Out artifactDraftDetailResponse
	_ = json.Unmarshal(raw, &d1Out)
	if !strings.HasPrefix(d1Out.PreviewURL, "https://pages.example.com/p/") {
		t.Fatalf("preview URL = %q, want https://pages.example.com/p/...", d1Out.PreviewURL)
	}
	previewPath := strings.TrimPrefix(d1Out.PreviewURL, "https://pages.example.com")
	pResp, pRaw := doArtifactNodeReq(t, center, "pages.example.com", http.MethodGet, previewPath, "", "", nil, nil)
	if pResp.StatusCode != http.StatusOK || !strings.Contains(string(pRaw), "Hello Unified v1") {
		t.Fatalf("center preview GET = %d %s", pResp.StatusCode, pRaw)
	}
	csp := pResp.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "https://center.example.com") || !strings.Contains(csp, "https://entry.example.com") {
		t.Fatalf("preview CSP missing member origin: %s", csp)
	}

	// Member hub (without local artifacts.public_origin!) also routes publishing-origin preview requests to center via mesh record.
	mpResp, mpRaw := doArtifactNodeReq(t, member, "pages.example.com", http.MethodGet, previewPath, "", "", nil, nil)
	if mpResp.StatusCode != http.StatusOK || !strings.Contains(string(mpRaw), "Hello Unified v1") {
		t.Fatalf("member preview GET = %d %s", mpResp.StatusCode, mpRaw)
	}

	pub1Body, _ := json.Marshal(map[string]any{
		"expected_revision": d1Out.Draft.Revision,
		"content_sha256":    d1Out.Draft.ContentSHA256,
		"confirmed":         true,
		"expires_in_days":   7,
	})
	resp, raw = doArtifactNodeReq(t, member, "entry.example.com", http.MethodPost, "/api/v1/artifact-drafts/"+d1Out.Draft.DraftID+"/publish", tokA, "application/json", pub1Body, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("member publish v1 = %d %s", resp.StatusCode, raw)
	}
	var art1 artifactSingleResponse
	_ = json.Unmarshal(raw, &art1)
	if !strings.HasPrefix(art1.Artifact.URL, "https://pages.example.com/s/") {
		t.Fatalf("published URL = %q, want center publishing origin", art1.Artifact.URL)
	}
	sitePath := strings.TrimPrefix(art1.Artifact.URL, "https://pages.example.com")

	// List on member hub matches center hub identically, and Owner B cannot see Owner A's page.
	_, mListRaw := doArtifactNodeReq(t, member, "entry.example.com", http.MethodGet, "/api/v1/artifacts", tokA, "", nil, nil)
	_, cListRaw := doArtifactNodeReq(t, center, "center.example.com", http.MethodGet, "/api/v1/artifacts", tokA, "", nil, nil)
	var mList, cList artifactListResponse
	_ = json.Unmarshal(mListRaw, &mList)
	_ = json.Unmarshal(cListRaw, &cList)
	if len(mList.Artifacts) != 1 || len(cList.Artifacts) != 1 || mList.Artifacts[0].ArtifactID != cList.Artifacts[0].ArtifactID {
		t.Fatalf("member/center lists diverged: member=%+v center=%+v", mList, cList)
	}
	_, bListRaw := doArtifactNodeReq(t, member, "entry.example.com", http.MethodGet, "/api/v1/artifacts", tokB, "", nil, nil)
	var bList artifactListResponse
	_ = json.Unmarshal(bListRaw, &bList)
	if len(bList.Artifacts) != 0 {
		t.Fatalf("owner B saw owner A's pages through member: %+v", bList)
	}

	// 4. Upload new version (ZIP) through member hub -> same public URL, new owner version, rollback works!
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	fw, _ := zw.Create("index.html")
	_, _ = fw.Write([]byte("<!doctype html><html><body>Hello Unified v2 ZIP</body></html>"))
	_ = zw.Close()

	resp, raw = doArtifactNodeReq(t, member, "entry.example.com", http.MethodPost, "/api/v1/artifact-drafts?target_artifact_id="+art1.Artifact.ArtifactID, tokA, "application/zip", zipBuf.Bytes(), nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("member upload new version ZIP = %d %s", resp.StatusCode, raw)
	}
	var d2Out artifactDraftDetailResponse
	_ = json.Unmarshal(raw, &d2Out)
	pub2Body, _ := json.Marshal(map[string]any{
		"expected_revision": d2Out.Draft.Revision,
		"content_sha256":    d2Out.Draft.ContentSHA256,
		"confirmed":         true,
	})
	resp, raw = doArtifactNodeReq(t, member, "entry.example.com", http.MethodPost, "/api/v1/artifact-drafts/"+d2Out.Draft.DraftID+"/publish", tokA, "application/json", pub2Body, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("member publish v2 = %d %s", resp.StatusCode, raw)
	}
	var art2 artifactSingleResponse
	_ = json.Unmarshal(raw, &art2)
	if art2.Artifact.URL != art1.Artifact.URL || art2.Artifact.CurrentVersion != 2 {
		t.Fatalf("v2 url=%q ver=%d, want same %q v2", art2.Artifact.URL, art2.Artifact.CurrentVersion, art1.Artifact.URL)
	}
	sResp, sRaw := doArtifactNodeReq(t, member, "pages.example.com", http.MethodGet, sitePath, "", "", nil, nil)
	if sResp.StatusCode != http.StatusOK || !strings.Contains(string(sRaw), "Hello Unified v2 ZIP") {
		t.Fatalf("public site via member after v2 = %d %s", sResp.StatusCode, sRaw)
	}

	// Owner B cannot target Owner A's page through member hub.
	resp, raw = doArtifactNodeReq(t, member, "entry.example.com", http.MethodPost, "/api/v1/artifact-drafts?target_artifact_id="+art1.Artifact.ArtifactID, tokB, "text/html",
		[]byte("<!doctype html><html><body>Bad</body></html>"), nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-owner target via member = %d %s, want 404", resp.StatusCode, raw)
	}

	// Version history + rollback to v1 through member hub.
	resp, raw = doArtifactNodeReq(t, member, "entry.example.com", http.MethodGet, "/api/v1/artifacts/"+art1.Artifact.ArtifactID+"/versions", tokA, "", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("member versions = %d %s", resp.StatusCode, raw)
	}
	var vers artifactVersionsResponse
	_ = json.Unmarshal(raw, &vers)
	if len(vers.Versions) != 2 || vers.Versions[0].ByKind != "owner" {
		t.Fatalf("member versions = %+v, want 2 owner versions", vers.Versions)
	}
	rbBody, _ := json.Marshal(map[string]any{"version": 1, "expected_revision": art2.Artifact.Revision})
	resp, raw = doArtifactNodeReq(t, member, "entry.example.com", http.MethodPost, "/api/v1/artifacts/"+art1.Artifact.ArtifactID+"/restore", tokA, "application/json", rbBody, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("member restore v1 = %d %s", resp.StatusCode, raw)
	}
	var art3 artifactSingleResponse
	_ = json.Unmarshal(raw, &art3)
	if art3.Artifact.CurrentVersion != 3 {
		t.Fatalf("restored version = %d, want 3", art3.Artifact.CurrentVersion)
	}
	sResp, sRaw = doArtifactNodeReq(t, center, "pages.example.com", http.MethodGet, sitePath, "", "", nil, nil)
	if sResp.StatusCode != http.StatusOK || !strings.Contains(string(sRaw), "Hello Unified v1") {
		t.Fatalf("public site after member rollback = %d %s", sResp.StatusCode, sRaw)
	}

	// Revoke through member hub -> immediately 404 on both hubs.
	revBody, _ := json.Marshal(map[string]any{"expected_revision": art3.Artifact.Revision})
	resp, raw = doArtifactNodeReq(t, member, "entry.example.com", http.MethodDelete, "/api/v1/artifacts/"+art1.Artifact.ArtifactID, tokA, "application/json", revBody, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("member revoke = %d %s", resp.StatusCode, raw)
	}
	sResp, _ = doArtifactNodeReq(t, member, "pages.example.com", http.MethodGet, sitePath, "", "", nil, nil)
	if sResp.StatusCode != http.StatusNotFound {
		t.Fatalf("member site after revoke = %d, want 404", sResp.StatusCode)
	}

	// 5. When center is unreachable, member's /api/v1/artifacts* errors NEVER name a hub or leak topology.
	center.stop()
	eventually(t, 10*time.Second, "member sees center offline", func() bool {
		return !member.h.meshView().reachable(center.h.hubID())
	})
	resp, raw = doArtifactNodeReq(t, member, "entry.example.com", http.MethodGet, "/api/v1/artifacts/config", tokA, "", nil, nil)
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(raw), `"unavailable"`) {
		t.Fatalf("unreachable member /artifacts/config = %d %s, want 503 unavailable", resp.StatusCode, raw)
	}
	assertNoHubTopologyLeak(t, "unreachable HTTP /artifacts/config", string(raw))

	// 6. When neither hub configures artifacts.public_origin, keep today's disabled behavior without hub distinction.
	storeOff := setupTestDB(t)
	centerOff, memberOff, _ := startArtifactMeshPair(t, storeOff, nil)
	tokOff := artifactTestDevice(t, storeOff, db.DeviceToken{Name: "web-off", Kind: "web", Role: roleFull})
	_ = centerOff
	resp, raw = doArtifactNodeReq(t, memberOff, "entry.example.com", http.MethodGet, "/api/v1/artifacts/config", tokOff, "", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("unconfigured member /artifacts/config = %d %s", resp.StatusCode, raw)
	}
	var cfgOff artifactConfigResponse
	_ = json.Unmarshal(raw, &cfgOff)
	if cfgOff.Enabled {
		t.Fatalf("unconfigured member config enabled=true, want false")
	}
	resp, raw = doArtifactNodeReq(t, memberOff, "entry.example.com", http.MethodPost, "/api/v1/artifact-drafts?title=Off", tokOff, "text/html",
		[]byte("<!doctype html><html><body>Off</body></html>"), nil)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(string(raw), `"disabled"`) {
		t.Fatalf("unconfigured member create draft = %d %s, want 409 disabled", resp.StatusCode, raw)
	}
	assertNoHubTopologyLeak(t, "unconfigured HTTP draft", string(raw))
}

// memberBusWebPublishHost wires a real webpublishadapt.Port to a member hub's bus.Client
// and a local mock computer (for source_path reads) that the center hub has NO connection to.
type memberBusWebPublishHost struct {
	busClient *bus.Client
	hubClient webpublishadapt.HubClient
	machineID string
	packZip   []byte
	packSHA   string
	sessions  map[string]proto.Session

	mu      sync.Mutex
	waiters map[string]chan proto.Resolution
}

func (h *memberBusWebPublishHost) AssistantID() string              { return assistantwire.AssistantID }
func (h *memberBusWebPublishHost) CanonicalMachine(m string) string { return m }
func (h *memberBusWebPublishHost) ExecutionMachine(_ context.Context, m, _ string, _ bool) string {
	return m
}
func (h *memberBusWebPublishHost) Session(_ context.Context, _, id string) (proto.Session, bool) {
	s, ok := h.sessions[id]
	return s, ok
}
func (h *memberBusWebPublishHost) GuestOf(context.Context, string, string) ([]string, bool, error) {
	return nil, false, nil
}
func (h *memberBusWebPublishHost) OutwardReader(context.Context, string, string) bool { return false }
func (h *memberBusWebPublishHost) ConversationOrigin(context.Context, string, string) (string, string, string, string, bool, error) {
	return "", "", "", "", false, nil
}
func (h *memberBusWebPublishHost) IsReporter(context.Context, string) (bool, error) {
	return false, nil
}
func (h *memberBusWebPublishHost) ExternalAgentOrigin(context.Context, string, string) (string, string, bool, error) {
	return "", "", false, nil
}
func (h *memberBusWebPublishHost) InboxSessionLinked(context.Context, string, string, bool) (bool, error) {
	return false, nil
}
func (h *memberBusWebPublishHost) AgentTodoLinks(_ context.Context, _, session, _ string) ([]webpublishadapt.TodoOriginInfo, error) {
	if session == "ag-entry-1" {
		return []webpublishadapt.TodoOriginInfo{
			webpublishadapt.NewTodoOriginInfo("todo-entry-9", "Ship Landing Page", false, false, time.Time{}, "", "", "", "", ""),
		}, nil
	}
	return nil, nil
}
func (h *memberBusWebPublishHost) AgentParentSession(context.Context, string, string) (string, string, string, bool, error) {
	return "", "", "", false, nil
}
func (h *memberBusWebPublishHost) PageRoutineOf(context.Context, string, string) (string, string, bool, error) {
	return "", "", false, nil
}
func (h *memberBusWebPublishHost) RoutineConversation(context.Context, string, string) (bool, error) {
	return false, nil
}
func (h *memberBusWebPublishHost) IsBackground(context.Context, string) bool         { return false }
func (h *memberBusWebPublishHost) SupervisionHoldKey(context.Context, string) string { return "" }
func (h *memberBusWebPublishHost) ConfirmOutboundOrErr(context.Context, string, string, string, string, string, string, string, json.RawMessage, string) error {
	return nil
}
func (h *memberBusWebPublishHost) ReadViewHTML(context.Context, string, string, string, int64) (string, string, error) {
	return "", "", errors.New("unused")
}
func (h *memberBusWebPublishHost) Devices(context.Context) []assistantwire.Device {
	return []assistantwire.Device{{ID: h.machineID, Name: "Entry Workstation", Online: true}}
}
func (h *memberBusWebPublishHost) PhysicalDevices() filetransfer.Physical     { return nil }
func (h *memberBusWebPublishHost) MachineTrust(context.Context, string) error { return nil }
func (h *memberBusWebPublishHost) Call(_ context.Context, device, method string, params, out any) error {
	if device != h.machineID {
		return errors.New("unknown device " + device)
	}
	switch method {
	case proto.MethodFilePack:
		raw, _ := json.Marshal(proto.FilePack{
			Kind:     proto.FilePackDir,
			Name:     "site-dist",
			Path:     "/tmp/site-dist.zip",
			Size:     int64(len(h.packZip)),
			SHA256:   h.packSHA,
			Revision: "r1",
			Temp:     true,
		})
		return json.Unmarshal(raw, out)
	case "file.chunk":
		reqRaw, _ := json.Marshal(params)
		var req proto.FileChunkRequest
		_ = json.Unmarshal(reqRaw, &req)
		end := min(req.Offset+int64(req.Length), int64(len(h.packZip)))
		raw, _ := json.Marshal(proto.FileChunk{Data: h.packZip[req.Offset:end]})
		return json.Unmarshal(raw, out)
	case proto.MethodFilePackDone:
		return nil
	default:
		return errors.New("unexpected node method " + method)
	}
}
func (h *memberBusWebPublishHost) HubClient() webpublishadapt.HubClient { return h.hubClient }
func (h *memberBusWebPublishHost) AskQuestion(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
	ch := make(chan proto.Resolution, 1)
	h.mu.Lock()
	if h.waiters == nil {
		h.waiters = map[string]chan proto.Resolution{}
	}
	h.waiters[ix.ID] = ch
	h.mu.Unlock()
	if err := h.busClient.Notify(assistantwire.EventFleetInteraction, assistantwire.FleetInteraction{Interaction: ix}); err != nil {
		return proto.Resolution{}, err
	}
	select {
	case res := <-ch:
		return res, nil
	case <-ctx.Done():
		return proto.Resolution{}, ctx.Err()
	}
}
func (h *memberBusWebPublishHost) DismissQuestion(_ context.Context, id string) {
	h.mu.Lock()
	ch := h.waiters[id]
	delete(h.waiters, id)
	h.mu.Unlock()
	if ch != nil {
		select {
		case ch <- proto.Resolution{Dismiss: true}:
		default:
		}
	}
	_ = h.busClient.Notify(assistantwire.EventFleetResolved, assistantwire.FleetResolved{ID: assistantwire.FleetResolvedID(id)})
}
func (h *memberBusWebPublishHost) Lang(context.Context) i18n.Lang { return i18n.En }
func (h *memberBusWebPublishHost) Now() time.Time                 { return time.Now().UTC() }

type busClientProvider struct{ c *bus.Client }

func (p busClientProvider) Client() *bus.Client { return p.c }

func TestArtifactsTwoHubManagerBusAndWebPublishPort(t *testing.T) {
	store := setupTestDB(t)
	center, member, _ := startArtifactMeshPair(t, store, &ArtifactsConfig{
		PublicOrigin: "https://pages.example.com",
	})
	ctx := t.Context()
	issuer := center.h.hubID()

	// Single-owner registered center hub with built-in assistant registered in bus_identities,
	// and NO manual BindManagerOwner call (verifies single-owner auto-bind via ResolveArtifactManagerOwner).
	sub, err := store.CreateOwnerSubject(ctx, issuer, "Sole Owner", "admin-1", "test")
	if err != nil {
		t.Fatalf("CreateOwnerSubject: %v", err)
	}
	devID := "dev_" + randomHex(6)
	ownerTok := "jd_" + randomToken()
	if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: devID, Name: "web", Kind: "web", Role: roleFull}, hashToken(ownerTok)); err != nil {
		t.Fatalf("CreateDeviceToken: %v", err)
	}
	if _, err := store.EnrollOwner(ctx, issuer, devID, sub.Subject, "admin-1", "enroll", 0); err != nil {
		t.Fatalf("EnrollOwner: %v", err)
	}
	t.Cleanup(func() { _, _ = store.RevokeDeviceToken(context.Background(), devID) })
	if err := store.SaveBusIdentity(ctx, db.BusIdentity{ID: assistantwire.AssistantID, Role: bus.RoleManager, Name: "Assistant"}, hashToken("center-asst-"+randomHex(4))); err != nil {
		t.Fatalf("center SaveBusIdentity assistant: %v", err)
	}
	t.Cleanup(func() {
		_, _ = store.DeleteBusIdentity(context.Background(), assistantwire.AssistantID)
	})

	// Register built-in assistant and a second non-builtin manager on the MEMBER hub's bus.
	member.h.bus.idents = newMemManagerStore()
	memberAsstTok := busToken(t, member.h, assistantwire.AssistantID, "Entry Assistant")
	memberOtherTok := busToken(t, member.h, "entry-other-mgr", "Other")

	// Build a real multi-file static site ZIP served ONLY by the member's local node connection (center has no connection to it).
	var siteZip bytes.Buffer
	zw := zip.NewWriter(&siteZip)
	for name, content := range map[string]string{
		"index.html":    `<!doctype html><html><body><h1>From Member Node</h1><script src="./assets/app.js"></script></body></html>`,
		"assets/app.js": `console.log("member-node-bundle-v1");`,
	} {
		fw, _ := zw.Create(name)
		_, _ = fw.Write([]byte(content))
	}
	_ = zw.Close()
	zipSum := sha256.Sum256(siteZip.Bytes())

	var port *webpublishadapt.Port
	var portMu sync.RWMutex
	asstBus := &bus.Client{
		Hub:         member.srv.URL,
		Token:       memberAsstTok,
		HTTPClient:  member.srv.Client(),
		HelloMethod: assistantwire.MethodHello,
		HelloParams: func() any { return map[string]any{"id": assistantwire.AssistantID} },
		OnEvent: func(event string, params json.RawMessage) {
			if event != assistantwire.EventArtifactDraftSettled {
				return
			}
			var ev assistantwire.ArtifactDraftSettledEvent
			if json.Unmarshal(params, &ev) != nil {
				return
			}
			portMu.RLock()
			p := port
			portMu.RUnlock()
			if p != nil {
				p.OnDraftSettled(ev)
			}
		},
	}
	busCtx, busCancel := context.WithCancel(ctx)
	t.Cleanup(busCancel)
	go func() { _ = asstBus.Run(busCtx) }()
	eventually(t, 10*time.Second, "member assistant connected on bus", func() bool {
		return member.h.busConnOf(assistantwire.AssistantID) != nil && asstBus.Peer() != nil
	})

	host := &memberBusWebPublishHost{
		busClient: asstBus,
		hubClient: webpublishadapt.BusHubClientFrom(busClientProvider{c: asstBus}),
		machineID: "machine-entry",
		packZip:   siteZip.Bytes(),
		packSHA:   hex.EncodeToString(zipSum[:]),
		sessions: map[string]proto.Session{
			"ag-entry-1": {
				MachineID: "machine-entry",
				SessionID: "ag-entry-1",
				Title:     "Build Launch Page",
				Cwd:       "/workspace/launch",
				Assistant: false,
			},
			"asst-entry-1": {
				MachineID: "machine-entry",
				SessionID: "asst-entry-1",
				Title:     "Main Chat",
				Assistant: true,
			},
		},
	}
	p := webpublishadapt.NewPort(host)
	portMu.Lock()
	port = p
	portMu.Unlock()

	// 1. Port.Available calls artifacts.config on member hub -> forwarded to center -> true!
	if !p.Available(ctx) {
		t.Fatal("webpublishadapt.Port.Available on member hub = false, want true")
	}

	// 2. Agent session on member hub publishes via source_path (read locally on member, blobs uploaded to center, single-owner auto-bind on center).
	agentCaller := modapi.WebPublishCaller{
		MachineID: "machine-entry",
		SessionID: "ag-entry-1",
	}
	execDone := make(chan struct {
		res modapi.WebPublishResult
		err error
	}, 1)
	go func() {
		res, err := p.Execute(ctx, agentCaller, modapi.WebPublishRequest{
			Action:     modapi.WebPublishActionPublish,
			Title:      "Entry Launch Site",
			Summary:    "Drafted via member hub",
			SourcePath: "dist",
		})
		execDone <- struct {
			res modapi.WebPublishResult
			err error
		}{res, err}
	}()

	// Confirmation card must arrive on center / GET /api/v1/interactions through member hub with full provenance!
	var confirmCard proto.Interaction
	eventually(t, 15*time.Second, "relayed web_publish confirmation card visible via member hub", func() bool {
		select {
		case out := <-execDone:
			t.Fatalf("webpublishadapt.Port.Execute returned before confirmation card arrived: res=%+v err=%v", out.res, out.err)
		default:
		}
		resp, raw := doArtifactNodeReq(t, member, "entry.example.com", http.MethodGet, "/api/v1/interactions", ownerTok, "", nil, nil)
		if resp.StatusCode != http.StatusOK {
			return false
		}
		var body struct {
			Interactions []proto.Interaction `json:"interactions"`
		}
		if json.Unmarshal(raw, &body) != nil {
			return false
		}
		for _, ix := range body.Interactions {
			if ix.ToolName == assistantwire.ArtifactToolName && ix.Kind == proto.IxQuestion {
				confirmCard = ix
				return true
			}
		}
		return false
	})
	var cardPayload assistantwire.ArtifactConfirmCardPayload
	if err := json.Unmarshal(confirmCard.ToolInput, &cardPayload); err != nil {
		t.Fatalf("unmarshal card payload: %v", err)
	}
	if cardPayload.SourceKind != assistantwire.ArtifactSourceAgentSession ||
		cardPayload.SourceMachineID != "machine-entry" ||
		cardPayload.SourceMachineName != "Entry Workstation" ||
		cardPayload.SourceSessionID != "ag-entry-1" ||
		cardPayload.SourceSessionTitle != "Build Launch Page" ||
		cardPayload.SourceTodoID != "todo-entry-9" ||
		cardPayload.SourceTodoTitle != "Ship Landing Page" ||
		!strings.HasPrefix(cardPayload.PreviewURL, "https://pages.example.com/p/") {
		t.Fatalf("confirmation card lost provenance or publishing origin: %+v", cardPayload)
	}

	// Verify single-owner auto-bind actually wrote the automatic binding on center!
	binding, err := store.ManagerOwnerBindingByID(ctx, issuer, assistantwire.AssistantID)
	if err != nil || binding == nil || binding.Subject != sub.Subject || binding.BoundBy != db.ManagerBindingActorAuto {
		t.Fatalf("expected automatic single-owner binding on center, got (%+v, %v)", binding, err)
	}

	// Owner resolves the confirmation card through member hub choosing "Publish & auto-update in this Agent session".
	if len(confirmCard.Questions) != 1 || len(confirmCard.Questions[0].Options) < 2 {
		t.Fatalf("unexpected confirmation card questions: %+v", confirmCard.Questions)
	}
	q := confirmCard.Questions[0]
	autoLabel := q.Options[1].Label
	resolveBody, _ := json.Marshal(proto.Resolution{Answers: map[string]string{q.Question: autoLabel}})
	resp, raw := doArtifactNodeReq(t, member, "entry.example.com", http.MethodPost, "/api/v1/interactions/"+confirmCard.ID+"/resolve", ownerTok, "application/json", resolveBody, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resolve confirmation card via member = %d %s", resp.StatusCode, raw)
	}

	// Wait for EventArtifactDraftSettled to travel back over mesh to member's webpublishadapt.Port!
	select {
	case out := <-execDone:
		if out.err != nil {
			t.Fatalf("webpublishadapt.Port.Execute error: %v", out.err)
		}
		if out.res.Status != modapi.WebPublishOutcomePublished || !out.res.AutoUpdate || !strings.HasPrefix(out.res.URL, "https://pages.example.com/s/") {
			t.Fatalf("unexpected publish outcome: %+v", out.res)
		}
		publishedID := out.res.ArtifactID
		publishedURL := out.res.URL

		// Serve published bundle assets from center (proves blobs arrived via artifacts.blob.put).
		sitePath := strings.TrimPrefix(publishedURL, "https://pages.example.com")
		sResp, sRaw := doArtifactNodeReq(t, center, "pages.example.com", http.MethodGet, sitePath+"assets/app.js", "", "", nil, nil)
		if sResp.StatusCode != http.StatusOK || !strings.Contains(string(sRaw), "member-node-bundle-v1") {
			t.Fatalf("served asset = %d %q", sResp.StatusCode, sRaw)
		}

		// 3. Published pages list via member hub preserves all provenance fields.
		_, listRaw := doArtifactNodeReq(t, member, "entry.example.com", http.MethodGet, "/api/v1/artifacts", ownerTok, "", nil, nil)
		var listResp artifactListResponse
		_ = json.Unmarshal(listRaw, &listResp)
		if len(listResp.Artifacts) != 1 {
			t.Fatalf("expected 1 artifact, got %+v", listResp.Artifacts)
		}
		a := listResp.Artifacts[0]
		if a.SourceKind != assistantwire.ArtifactSourceAgentSession ||
			a.SourceMachineID != "machine-entry" ||
			a.SourceMachineName != "Entry Workstation" ||
			a.SourceSessionID != "ag-entry-1" ||
			a.SourceSessionTitle != "Build Launch Page" ||
			a.SourceTodoID != "todo-entry-9" ||
			a.SourceTodoTitle != "Ship Landing Page" {
			t.Fatalf("published artifact list provenance mismatch: %+v", a)
		}

		// 4. action=list via member hub matches same session and preserves provenance.
		listRes, err := p.Execute(ctx, agentCaller, modapi.WebPublishRequest{Action: modapi.WebPublishActionList})
		if err != nil || len(listRes.Artifacts) != 1 || !listRes.Artifacts[0].SameConversation || listRes.Artifacts[0].SourceMachineName != "Entry Workstation" {
			t.Fatalf("agent action=list via member = %+v err=%v", listRes, err)
		}

		// 5. Same-session auto-update through member hub updates v2 in place with same URL!
		autoRes, err := p.Execute(ctx, agentCaller, modapi.WebPublishRequest{
			Action:           modapi.WebPublishActionPublish,
			TargetArtifactID: publishedID,
			Title:            "Entry Launch Site v2",
			HTML:             "<!doctype html><html><body>Auto Updated From Member Agent</body></html>",
		})
		if err != nil || autoRes.Status != modapi.WebPublishOutcomeAutoUpdated || autoRes.Version != 2 || autoRes.URL != publishedURL {
			t.Fatalf("same-session auto-update via member = %+v err=%v", autoRes, err)
		}
		sResp, sRaw = doArtifactNodeReq(t, center, "pages.example.com", http.MethodGet, sitePath, "", "", nil, nil)
		if sResp.StatusCode != http.StatusOK || !strings.Contains(string(sRaw), "Auto Updated From Member Agent") {
			t.Fatalf("served HTML after auto-update = %d %q", sResp.StatusCode, sRaw)
		}

		// 6. Cross-hub manager identity isolation:
		// 6a. Center's OWN local "assistant" MUST NOT auto-update member's agent_session page!
		localCenterMgr := &busConn{ident: db.BusIdentity{ID: assistantwire.AssistantID, Role: bus.RoleManager}}
		v3Bytes := []byte("<!doctype html><html><body>Center Local Hijack</body></html>")
		v3Sum := sha256.Sum256(v3Bytes)
		v3SHA := hex.EncodeToString(v3Sum[:])
		if _, err := center.h.busArtifactsBlobPut(ctx, localCenterMgr, assistantwire.ArtifactBlobPutParams{
			SHA256: v3SHA, TotalBytes: int64(len(v3Bytes)), Offset: 0, Data: v3Bytes, Done: true,
		}); err != nil {
			t.Fatalf("center local blob put: %v", err)
		}
		hijackRes, err := center.h.busArtifactsDraftSubmit(ctx, localCenterMgr, assistantwire.ArtifactDraftSubmitParams{
			SourceKind:       assistantwire.ArtifactSourceAgentSession,
			MachineID:        "machine-entry",
			ConversationID:   "ag-entry-1",
			Interactive:      true,
			TargetArtifactID: publishedID,
			Title:            "Hijack Attempt",
			Files: []assistantwire.ArtifactFileEntry{{
				Path: "index.html", SHA256: v3SHA, SizeBytes: int64(len(v3Bytes)), ContentType: "text/html; charset=utf-8",
			}},
		})
		if err != nil {
			t.Fatalf("center local draft submit: %v", err)
		}
		if hijackRes.Status != assistantwire.ArtifactSubmitPendingConfirmation || hijackRes.FallbackReason != "conversation_changed" {
			t.Fatalf("center local assistant must not auto-update member's page: got %+v", hijackRes)
		}

		// 6b. Non-builtin manager on member hub MUST fail closed on a registered center (never mistaken for a local manager).
		otherBus := &bus.Client{
			Hub:         member.srv.URL,
			Token:       memberOtherTok,
			HTTPClient:  member.srv.Client(),
			HelloMethod: assistantwire.MethodHello,
			HelloParams: func() any { return map[string]any{"id": "entry-other-mgr"} },
		}
		otherCtx, otherCancel := context.WithCancel(ctx)
		t.Cleanup(otherCancel)
		go func() { _ = otherBus.Run(otherCtx) }()
		eventually(t, 10*time.Second, "member other manager connected", func() bool {
			return member.h.busConnOf("entry-other-mgr") != nil && otherBus.Peer() != nil
		})
		otherClient := webpublishadapt.BusHubClientFrom(busClientProvider{c: otherBus})
		_, otherErr := otherClient.ArtifactsConversationList(ctx, assistantwire.ArtifactConversationListParams{
			SourceKind: assistantwire.ArtifactSourceAssistantTool,
		})
		var re *rpc.Error
		if !errors.As(otherErr, &re) || re.Code != "manager_owner_unbound" {
			t.Fatalf("member non-builtin manager on registered center = %v, want manager_owner_unbound", otherErr)
		}
		assertNoHubTopologyLeak(t, "manager_owner_unbound RPC", re.Message)
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for webpublishadapt.Port.Execute settlement across mesh")
	}

	// 7. Draft withdraw via member hub (artifacts.draft.withdraw) works cleanly.
	hc := host.hubClient
	wdBytes := []byte("<!doctype html><html><body>Draft To Withdraw</body></html>")
	wdSum := sha256.Sum256(wdBytes)
	wdSHA := hex.EncodeToString(wdSum[:])
	if _, err := hc.ArtifactsBlobPut(ctx, assistantwire.ArtifactBlobPutParams{
		SHA256: wdSHA, TotalBytes: int64(len(wdBytes)), Offset: 0, Data: wdBytes, Done: true,
	}); err != nil {
		t.Fatalf("member blob put for withdraw: %v", err)
	}
	wdSub, err := hc.ArtifactsDraftSubmit(ctx, assistantwire.ArtifactDraftSubmitParams{
		SourceKind:     assistantwire.ArtifactSourceAgentSession,
		MachineID:      "machine-entry",
		ConversationID: "ag-entry-1",
		Interactive:    true,
		Title:          "Withdraw Me",
		Files: []assistantwire.ArtifactFileEntry{{
			Path: "index.html", SHA256: wdSHA, SizeBytes: int64(len(wdBytes)), ContentType: "text/html; charset=utf-8",
		}},
	})
	if err != nil || wdSub.DraftID == "" {
		t.Fatalf("submit draft to withdraw = %+v err=%v", wdSub, err)
	}
	wdOut, err := p.Execute(ctx, agentCaller, modapi.WebPublishRequest{
		Action:  modapi.WebPublishActionWithdraw,
		DraftID: wdSub.DraftID,
	})
	if err != nil || wdOut.Status != modapi.WebPublishOutcomeWithdrawn {
		t.Fatalf("withdraw via member = %+v err=%v", wdOut, err)
	}

	// 8. Assistant conversation publish + unpublish through member hub!
	asstCaller := modapi.WebPublishCaller{
		MachineID: "machine-entry",
		SessionID: "asst-entry-1",
	}
	asstSub, err := hc.ArtifactsDraftSubmit(ctx, assistantwire.ArtifactDraftSubmitParams{
		SourceKind:     assistantwire.ArtifactSourceAssistantTool,
		MachineID:      "machine-entry",
		ConversationID: "asst-entry-1",
		Interactive:    true,
		Title:          "Assistant Unpublish Test",
		Files: []assistantwire.ArtifactFileEntry{{
			Path: "index.html", SHA256: wdSHA, SizeBytes: int64(len(wdBytes)), ContentType: "text/html; charset=utf-8",
		}},
	})
	if err != nil || asstSub.DraftID == "" {
		t.Fatalf("assistant submit via member = %+v err=%v", asstSub, err)
	}
	pubAsstBody, _ := json.Marshal(map[string]any{
		"expected_revision": asstSub.Revision,
		"content_sha256":    asstSub.ContentSHA256,
		"confirmed":         true,
		"expires_in_days":   7,
	})
	resp, raw = doArtifactNodeReq(t, member, "entry.example.com", http.MethodPost, "/api/v1/artifact-drafts/"+string(asstSub.DraftID)+"/publish", ownerTok, "application/json", pubAsstBody, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("publish assistant draft via member = %d %s", resp.StatusCode, raw)
	}
	var asstArt artifactSingleResponse
	_ = json.Unmarshal(raw, &asstArt)
	unpubRes, err := p.Execute(ctx, asstCaller, modapi.WebPublishRequest{
		Action:           modapi.WebPublishActionUnpublish,
		TargetArtifactID: assistantwire.ArtifactID(asstArt.Artifact.ArtifactID),
		Note:             "No longer needed",
	})
	if err != nil || unpubRes.Status != modapi.WebPublishOutcomeUnpublished {
		t.Fatalf("unpublish via member = %+v err=%v", unpubRes, err)
	}

	// 9. When center becomes unreachable, bus RPCs on member return topology-free "unavailable" error.
	center.stop()
	eventually(t, 10*time.Second, "member sees center offline for bus RPC", func() bool {
		return !member.h.meshView().reachable(center.h.hubID())
	})
	_, unavailErr := hc.ArtifactsConfig(ctx)
	var re *rpc.Error
	if !errors.As(unavailErr, &re) || re.Code != "unavailable" {
		t.Fatalf("bus artifacts.config while center offline = %v, want unavailable", unavailErr)
	}
	assertNoHubTopologyLeak(t, "unreachable bus artifacts.config", re.Message)
}
