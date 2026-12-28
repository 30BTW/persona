package recordinghost

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionapp"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

type recordingKBDocStoreFake struct {
	mu    sync.Mutex
	calls []string
	err   error
}

func (f *recordingKBDocStoreFake) record(name string) {
	f.mu.Lock()
	f.calls = append(f.calls, name)
	f.mu.Unlock()
}

func (f *recordingKBDocStoreFake) Commit(_ context.Context, c kbdoc.Commit) (kbdoc.CommitReceipt, error) {
	f.record("commit")
	if f.err != nil {
		return kbdoc.CommitReceipt{}, f.err
	}
	return kbdoc.CommitReceipt{DomainID: c.DomainID, Revision: 3, Created: true}, nil
}

func (f *recordingKBDocStoreFake) UpdateBook(_ context.Context, id kbdoc.DomainID, p kbdoc.BookPatch) (int64, error) {
	f.record("update-book")
	if f.err != nil {
		return 0, f.err
	}
	return 7, nil
}

func (f *recordingKBDocStoreFake) PutAsset(_ context.Context, id kbdoc.DomainID, a kbdoc.AssetPut) (kbdoc.AssetRef, error) {
	f.record("put-asset")
	if f.err != nil {
		return kbdoc.AssetRef{}, f.err
	}
	return kbdoc.AssetRef{ID: a.ID, Kind: a.Kind, MIME: a.MIME, Bytes: int64(len(a.Data)), Revision: 2}, nil
}

func (f *recordingKBDocStoreFake) GetAsset(_ context.Context, id kbdoc.DomainID, assetID kbdoc.AssetID, offset, max int64) (kbdoc.AssetChunk, error) {
	f.record("get-asset")
	if f.err != nil {
		return kbdoc.AssetChunk{}, f.err
	}
	return kbdoc.AssetChunk{Ref: kbdoc.AssetRef{ID: assetID, Bytes: 3}, Data: []byte("abc"), Next: offset + 3}, nil
}

func (f *recordingKBDocStoreFake) ReadSnapshot(_ context.Context, id kbdoc.DomainID, parts ...kbdoc.DocKind) (kbdoc.Snapshot, error) {
	f.record("read-snapshot")
	if f.err != nil {
		return kbdoc.Snapshot{}, f.err
	}
	return kbdoc.Snapshot{DomainID: id, Revision: 9}, nil
}

func (f *recordingKBDocStoreFake) ReadPart(_ context.Context, id kbdoc.DomainID, kind kbdoc.DocKind) (kbdoc.DocPart, error) {
	f.record("read-part")
	if f.err != nil {
		return kbdoc.DocPart{}, f.err
	}
	return kbdoc.DocPart{Kind: kind, Content: []byte("meeting"), Revision: 4}, nil
}

func (f *recordingKBDocStoreFake) ReadBook(_ context.Context, id kbdoc.DomainID, book kbdoc.BookName) (kbdoc.BookPatch, error) {
	f.record("read-book")
	if f.err != nil {
		return kbdoc.BookPatch{}, f.err
	}
	return kbdoc.BookPatch{Book: book, Revision: 6, Data: []byte(`{"followup":{"pending":true}}`)}, nil
}

func (f *recordingKBDocStoreFake) List(_ context.Context, q kbdoc.ListQuery) (kbdoc.ListPage, error) {
	f.record("list")
	if f.err != nil {
		return kbdoc.ListPage{}, f.err
	}
	return kbdoc.ListPage{Next: "cursor-2", More: true}, nil
}

type recordingBridgeProviderFake struct {
	HostPorts
	mu        sync.Mutex
	docs      []recordingwire.KBDocStore
	docCalls  int
	core      any
	session   any
	targetRef string
	targetPin string
}

func (p *recordingBridgeProviderFake) RecordingKBDocStore(context.Context) (recordingwire.KBDocStore, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.docs) == 0 {
		return nil, &kbdoc.Error{Code: kbdoc.CodeUnavailable}
	}
	index := p.docCalls
	if index >= len(p.docs) {
		index = len(p.docs) - 1
	}
	p.docCalls++
	return p.docs[index], nil
}

func (p *recordingBridgeProviderFake) RecordingCore(context.Context) (any, error) {
	return p.core, nil
}

func (p *recordingBridgeProviderFake) HostSessionPort() any { return p.session }

func (p *recordingBridgeProviderFake) HostTranscriptionTarget(context.Context) (string, string, error) {
	return p.targetRef, p.targetPin, nil
}

func recordingBridgeHTTP(t *testing.T, socketPath, token, endpoint string, body []byte) (int, []byte) {
	t.Helper()
	dial := (&net.Dialer{Timeout: 5 * time.Second}).DialContext
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return dial(ctx, "unix", socketPath)
	}}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 5 * time.Second}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
		"http://persona-session-bridge"+endpoint, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, (16<<20)+2))
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, raw
}

func TestRecordingKBDocTransportForwardsAllEightMethods(t *testing.T) {
	h := newSessionBridgeHarness(t)
	store := &recordingKBDocStoreFake{}
	provider := &recordingBridgeProviderFake{docs: []recordingwire.KBDocStore{store}}
	h.bridge.mountAuthenticated(meetingbook.RecordingSessionPrefix,
		meetingbook.NewSessionHandler(provider.RecordingKBDocStore, provider.RecordingCore))

	const id = "00000000-0000-4000-8000-000000000001"
	tests := []struct {
		name     string
		endpoint string
		body     string
		want     string
	}{
		{"commit", "/recording/kbdoc/commit", `{"domain_id":"` + id + `","base_revision":0}`, `"revision":3`},
		{"update book", "/recording/kbdoc/update-book", `{"domain_id":"` + id + `","patch":{"book":"meeting","revision":2,"data":"e30="}}`, `"revision":7`},
		{"put asset", "/recording/kbdoc/put-asset", `{"domain_id":"` + id + `","asset":{"id":"a1","kind":"image","mime":"image/png","data":"YWJj"}}`, `"bytes":3`},
		{"get asset", "/recording/kbdoc/get-asset", `{"domain_id":"` + id + `","asset_id":"a1","offset":0,"max":3}`, `"data":"YWJj"`},
		{"snapshot", "/recording/kbdoc/read-snapshot", `{"domain_id":"` + id + `","parts":["meeting"]}`, `"revision":9`},
		{"part", "/recording/kbdoc/read-part", `{"domain_id":"` + id + `","kind":"meeting"}`, `"revision":4`},
		{"book", "/recording/kbdoc/read-book", `{"domain_id":"` + id + `","book":"meeting"}`, `"revision":6`},
		{"list", "/recording/kbdoc/list", `{"limit":2}`, `"next":"cursor-2"`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			status, raw := recordingBridgeHTTP(t, h.path, h.token, tc.endpoint, []byte(tc.body))
			if status != http.StatusOK || !bytes.Contains(raw, []byte(tc.want)) {
				t.Fatalf("%s status=%d body=%s, want 200 and %s", tc.endpoint, status, raw, tc.want)
			}
		})
	}
	wantCalls := []string{"commit", "update-book", "put-asset", "get-asset", "read-snapshot", "read-part", "read-book", "list"}
	if len(store.calls) != len(wantCalls) {
		t.Fatalf("store calls = %v, want %v", store.calls, wantCalls)
	}
	for i, want := range wantCalls {
		if store.calls[i] != want {
			t.Fatalf("store calls = %v, want %v", store.calls, wantCalls)
		}
	}

	if status, _ := recordingBridgeHTTP(t, h.path, "wrong-token", "/recording/kbdoc/list", []byte(`{}`)); status != http.StatusUnauthorized {
		t.Fatalf("wrong token status = %d, want 401", status)
	}
	store.err = &kbdoc.Error{Code: kbdoc.CodeConflict}
	if status, raw := recordingBridgeHTTP(t, h.path, h.token, "/recording/kbdoc/commit", []byte(`{"domain_id":"`+id+`"}`)); status != http.StatusConflict || !bytes.Contains(raw, []byte(`"error":"conflict"`)) {
		t.Fatalf("conflict status=%d body=%s", status, raw)
	}
}

func TestRecordingKBDocTransportResolvesCurrentStoreAndAssetLimit(t *testing.T) {
	h := newSessionBridgeHarness(t)
	first := &recordingKBDocStoreFake{}
	second := &recordingKBDocStoreFake{}
	provider := &recordingBridgeProviderFake{docs: []recordingwire.KBDocStore{first, second}}
	h.bridge.mountAuthenticated(meetingbook.RecordingSessionPrefix,
		meetingbook.NewSessionHandler(provider.RecordingKBDocStore, provider.RecordingCore))

	for i := 0; i < 2; i++ {
		status, raw := recordingBridgeHTTP(t, h.path, h.token, "/recording/kbdoc/read-part",
			[]byte(`{"domain_id":"00000000-0000-4000-8000-000000000001","kind":"meeting"}`))
		if status != http.StatusOK {
			t.Fatalf("read %d status=%d body=%s", i, status, raw)
		}
	}
	if len(first.calls) != 1 || len(second.calls) != 1 {
		t.Fatalf("resolver did not advance engines: first=%v second=%v", first.calls, second.calls)
	}

	oversized := base64.StdEncoding.EncodeToString(make([]byte, kbdoc.MaxAssetBytes+1))
	body := []byte(`{"domain_id":"00000000-0000-4000-8000-000000000001","asset":{"id":"a1","kind":"file","data":"` + oversized + `"}}`)
	status, raw := recordingBridgeHTTP(t, h.path, h.token, "/recording/kbdoc/put-asset", body)
	if status != http.StatusBadRequest || !bytes.Contains(raw, []byte(`"field":"data"`)) {
		t.Fatalf("oversized asset status=%d body=%s", status, raw)
	}
}

type recordingAuxReadResponse struct {
	Found  bool   `json:"found"`
	Data   []byte `json:"data,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
}

type recordingAuxCoreFake struct {
	dir      string
	readOnly bool
	now      time.Time
	meta     recordingwire.AudioStagingMeta
	held     [][2]float64
	err      error
	acked    [][2]float64
	notify   []string
	meeting  []string
}

func (f *recordingAuxCoreFake) Recording(recordingwire.ID) (*recordingwire.Recording, bool) {
	return &recordingwire.Recording{}, true
}
func (f *recordingAuxCoreFake) Tombstoned(recordingwire.ID) bool { return false }
func (f *recordingAuxCoreFake) ReadOnly() bool                   { return f.readOnly }
func (f *recordingAuxCoreFake) Now() time.Time                   { return f.now }
func (f *recordingAuxCoreFake) Path(id recordingwire.ID, file recordingwire.File) string {
	return filepath.Join(f.dir, string(id), string(file))
}
func (f *recordingAuxCoreFake) Locks() recordingwire.Locks {
	mu := &sync.Mutex{}
	return recordingwire.Locks{Files: mu, FilesRead: mu}
}
func (f *recordingAuxCoreFake) WriteDurable(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}
func (f *recordingAuxCoreFake) Notify(id recordingwire.ID, what recordingwire.Change) {
	f.notify = append(f.notify, string(id)+":"+string(what))
}
func (f *recordingAuxCoreFake) MeetingChanged(id recordingwire.ID, parts []recordingwire.MeetingPart) {
	for _, part := range parts {
		f.meeting = append(f.meeting, string(id)+":"+string(part))
	}
}
func (f *recordingAuxCoreFake) ReadDayAudioState(recordingwire.ID, time.Time) (recordingwire.AudioStagingMeta, error) {
	return f.meta, f.err
}
func (f *recordingAuxCoreFake) SealDayAudioState(recordingwire.ID, time.Time) ([][2]float64, recordingwire.AudioStagingMeta, bool, error) {
	return f.held, f.meta, true, f.err
}
func (f *recordingAuxCoreFake) AckDayAudioState(_ recordingwire.ID, held [][2]float64, _ time.Time) error {
	f.acked = held
	return f.err
}

func TestRecordingNarrowFilesAndDayAudioUseCASAndSameGrants(t *testing.T) {
	h := newSessionBridgeHarness(t)
	core := &recordingAuxCoreFake{dir: t.TempDir(), now: time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)}
	core.meta.Until = core.now.Add(time.Hour)
	core.held = [][2]float64{{0, 1.5}, {2, 3}}
	provider := &recordingBridgeProviderFake{core: core}
	h.bridge.mountAuthenticated(meetingbook.RecordingSessionPrefix,
		meetingbook.NewSessionHandler(provider.RecordingKBDocStore, provider.RecordingCore))

	const id = "00000000-0000-4000-8000-000000000001"
	for _, file := range []string{"live.json", "hub_segments.json", "speaker_turns.json"} {
		body := []byte(`{"domain_id":"` + id + `","file":"` + file + `","data":"aGVsbG8=","create_only":true}`)
		if status, raw := recordingBridgeHTTP(t, h.path, h.token, "/recording/kbdoc/aux/write", body); status != http.StatusOK {
			t.Fatalf("create %s status=%d body=%s", file, status, raw)
		}
		if status, _ := recordingBridgeHTTP(t, h.path, h.token, "/recording/kbdoc/aux/write", body); status != http.StatusConflict {
			t.Fatalf("duplicate create %s status=%d, want 409", file, status)
		}
	}

	readBody := []byte(`{"domain_id":"` + id + `","file":"live.json"}`)
	status, raw := recordingBridgeHTTP(t, h.path, h.token, "/recording/kbdoc/aux/read", readBody)
	if status != http.StatusOK {
		t.Fatalf("aux read status=%d body=%s", status, raw)
	}
	var read recordingAuxReadResponse
	if err := json.Unmarshal(raw, &read); err != nil || !read.Found || string(read.Data) != "hello" {
		t.Fatalf("aux read = %+v, %v", read, err)
	}

	stale := []byte(`{"domain_id":"` + id + `","file":"live.json","data":"eA==","expected_sha256":"` + strings.Repeat("0", 64) + `"}`)
	if status, _ := recordingBridgeHTTP(t, h.path, h.token, "/recording/kbdoc/aux/write", stale); status != http.StatusConflict {
		t.Fatalf("stale aux write status=%d, want 409", status)
	}
	fresh := []byte(`{"domain_id":"` + id + `","file":"live.json","data":"eA==","expected_sha256":"` + read.SHA256 + `"}`)
	if status, raw := recordingBridgeHTTP(t, h.path, h.token, "/recording/kbdoc/aux/write", fresh); status != http.StatusOK {
		t.Fatalf("fresh aux write status=%d body=%s", status, raw)
	}
	if status, _ := recordingBridgeHTTP(t, h.path, "", "/recording/kbdoc/aux/read", readBody); status != http.StatusUnauthorized {
		t.Fatalf("unauthenticated aux read status=%d, want 401", status)
	}
	badFile := []byte(`{"domain_id":"` + id + `","file":"meta.json"}`)
	if status, _ := recordingBridgeHTTP(t, h.path, h.token, "/recording/kbdoc/aux/read", badFile); status != http.StatusBadRequest {
		t.Fatalf("non-whitelisted file status=%d, want 400", status)
	}

	readAudio := []byte(`{"domain_id":"` + id + `"}`)
	if status, raw := recordingBridgeHTTP(t, h.path, h.token, "/recording/kbdoc/day-audio/read", readAudio); status != http.StatusOK || !bytes.Contains(raw, []byte(`"until"`)) {
		t.Fatalf("day-audio read status=%d body=%s", status, raw)
	}
	if status, raw := recordingBridgeHTTP(t, h.path, h.token, "/recording/kbdoc/day-audio/seal", readAudio); status != http.StatusOK || !bytes.Contains(raw, []byte(`"changed":true`)) {
		t.Fatalf("day-audio seal status=%d body=%s", status, raw)
	}
	ack := []byte(`{"domain_id":"` + id + `","held":[[0,1.5],[2,3]]}`)
	if status, raw := recordingBridgeHTTP(t, h.path, h.token, "/recording/kbdoc/day-audio/ack", ack); status != http.StatusOK {
		t.Fatalf("day-audio ack status=%d body=%s", status, raw)
	}
	if len(core.acked) != 2 || core.acked[0][1] != 1.5 {
		t.Fatalf("acked spans = %v", core.acked)
	}
}

func TestRecordingBridgesStartAndClose(t *testing.T) {
	adapter := meetingsessionapp.NewPortAdapter(nil, nil)
	provider := &bridgeProviderFake{session: adapter, targetRef: "transcribe.test", targetPin: "install-1"}
	svc := New("", shortTempDir(t), WithProvider(func() HostPorts { return provider }))
	admission := svc.Start()
	defer svc.Close()
	if svc.audio == nil || svc.transcription == nil || svc.session == nil {
		t.Fatalf("bridges not started: audio=%v transcription=%v session=%v", svc.audio, svc.transcription, svc.session)
	}
	if svc.transcription.target == nil {
		t.Fatal("authoritative transcription target was not installed")
	}
	ref, pin, err := svc.transcription.target(context.Background())
	if err != nil || ref != "transcribe.test" || pin != "install-1" {
		t.Fatalf("target = %q, %q, %v", ref, pin, err)
	}
	_ = admission
	sessionPath := svc.session.path
	svc.Close()
	if _, err := os.Stat(sessionPath); !os.IsNotExist(err) {
		t.Fatalf("session socket still present after close: %v", err)
	}
}

func errorsIsNotExist(err error) bool { return err != nil && os.IsNotExist(err) }
