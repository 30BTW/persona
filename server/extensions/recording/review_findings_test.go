package recordingext

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/kbport"
	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
	"github.com/nwverse/persona/server/extensions/recording/meetingroom"
	"github.com/nwverse/persona/server/extensions/recording/sessionport"
)

type reviewSessionServer struct {
	mu             sync.Mutex
	reply          string
	turnRunning    []bool
	sendMsgIDs     []string
	startRequest   string
	sendRequest    string
	deliverKinds   []string
	deliverCount   int
	modelInputUser string
}

func startReviewSessionServer(t *testing.T) (*sessionport.Client, *reviewSessionServer) {
	t.Helper()
	impl := &reviewSessionServer{reply: `{"question":"","answer":"Answered from material.","sources":[]}`}
	path := filepath.Join(t.TempDir(), "r.sock")
	mux := http.NewServeMux()
	mux.HandleFunc("/session/assigned-model", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Slot  string `json:"slot"`
			Input struct {
				Messages []struct {
					Content string `json:"content"`
				} `json:"messages"`
			} `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		impl.mu.Lock()
		if len(req.Input.Messages) > 0 {
			impl.modelInputUser = req.Input.Messages[0].Content
		}
		reply := impl.reply
		impl.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"text": reply, "model": "m", "stop_reason": "end_turn"})
	})
	mux.HandleFunc("/session/bound/send", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := json.Marshal(map[string]string{})
		_ = raw
		var body struct {
			ClientMessageID string `json:"client_message_id"`
			Text            string `json:"text"`
			Mode            string `json:"mode"`
		}
		buf := new(strings.Builder)
		_, _ = ioCopy(buf, r)
		_ = json.Unmarshal([]byte(buf.String()), &body)
		impl.mu.Lock()
		impl.sendMsgIDs = append(impl.sendMsgIDs, body.ClientMessageID)
		impl.sendRequest = buf.String()
		impl.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]string{"state": "sent"})
	})
	mux.HandleFunc("/session/bound/start", func(w http.ResponseWriter, r *http.Request) {
		buf := new(strings.Builder)
		_, _ = ioCopy(buf, r)
		impl.mu.Lock()
		impl.startRequest = buf.String()
		impl.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]string{"machine_id": "m1", "session_id": "s-new"})
	})
	mux.HandleFunc("/session/turn/running", func(w http.ResponseWriter, r *http.Request) {
		impl.mu.Lock()
		running := false
		if len(impl.turnRunning) > 0 {
			running = impl.turnRunning[0]
			impl.turnRunning = impl.turnRunning[1:]
		}
		impl.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]bool{"running": running})
	})
	mux.HandleFunc("/session/deliver", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Kind string `json:"kind"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		impl.mu.Lock()
		impl.deliverKinds = append(impl.deliverKinds, req.Kind)
		impl.deliverCount++
		impl.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"accepted": true, "results": []map[string]string{{"destination": "phone", "state": "sent"}},
		})
	})
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	c, err := sessionport.NewClient(path, "tok", sessionport.WithCallTimeout(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c, impl
}

func ioCopy(dst *strings.Builder, r *http.Request) (int64, error) {
	raw, err := ioReadAll(r)
	if err != nil {
		return 0, err
	}
	dst.Write(raw)
	return int64(len(raw)), nil
}

func ioReadAll(r *http.Request) ([]byte, error) {
	var buf []byte
	tmp := make([]byte, 4096)
	for {
		n, err := r.Body.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if err != nil {
			if err.Error() == "EOF" {
				return buf, nil
			}
			return buf, nil
		}
	}
}

func reviewRoomState(transcription *docwriter.TranscriptionInfo, hub bool, room *docwriter.RoomInfo) *fakeStateDocs {
	return &fakeStateDocs{
		meta: &docwriter.Meta{
			ID: docwriter.RecordID(httpContractID), Name: "Weekly", Title: "Weekly", Kind: "meeting",
			StartedAt: time.Now().Add(-time.Hour), EndedAt: time.Now().Add(-50 * time.Minute),
			Complete: true, Updated: time.Now().Add(-time.Hour), Chars: 10,
		},
		attendanceRole: "participant", room: room, transcription: transcription, hub: hub,
	}
}

func TestRoomAskListenerWritesAnswerAndRetryIncrementsAttempt(t *testing.T) {
	ctx := context.Background()
	client, srv := startReviewSessionServer(t)
	room := &docwriter.RoomInfo{State: "ready", MachineID: "m1", SessionID: "s-room"}
	docs := reviewRoomState(&docwriter.TranscriptionInfo{Mode: "hub", State: "live"}, true, room)
	app := &runtimeApp{
		docs: docs, sessions: client, zone: time.UTC, ownerName: "Alex",
		askHold: 30 * time.Millisecond, askTimeout: 2 * time.Second,
		askLiveWait: 50 * time.Millisecond, askLivePoll: 5 * time.Millisecond,
	}
	srv.mu.Lock()
	srv.turnRunning = []bool{true, false}
	srv.mu.Unlock()
	api := &recordingAPI{app: app}
	askID := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	rec := postAsk(t, app, `{"id":"`+askID+`","question":"What did we decide?","at":5}`)
	if rec.Code != http.StatusOK && rec.Code != http.StatusAccepted {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	deadline := time.Now().Add(2 * time.Second)
	var got *docwriter.LiveAsk
	for time.Now().Before(deadline) {
		live, err := docs.ReadLiveDoc(ctx, httpContractID)
		if err == nil {
			got = findLiveAsk(live.Asks, askID)
			if got != nil && got.State == "answered" {
				break
			}
		}
		<-time.After(5 * time.Millisecond)
	}
	if got == nil || got.State != "answered" || got.Answer == "" {
		t.Fatalf("room ask = %+v, want answered", got)
	}
	srv.mu.Lock()
	msgIDs := append([]string(nil), srv.sendMsgIDs...)
	srv.mu.Unlock()
	if len(msgIDs) != 1 || msgIDs[0] != "ask-"+askID+"-1" {
		t.Fatalf("send msg ids = %v", msgIDs)
	}

	// A failed room ask retried under the same id uses the next attempt number.
	docs.mu.Lock()
	now := time.Now().UTC().Truncate(time.Second)
	for i := range docs.live.Asks {
		if docs.live.Asks[i].ID == askID {
			docs.live.Asks[i].State = "failed"
			docs.live.Asks[i].Attempts = []docwriter.AskAttempt{{K: 1, MsgID: "ask-" + askID + "-1", SentAt: now}}
			docs.live.Asks[i].AskedAt = now.Add(-time.Minute)
		}
	}
	docs.mu.Unlock()
	srv.mu.Lock()
	srv.turnRunning = []bool{true, false}
	srv.mu.Unlock()
	rec = postAsk(t, app, `{"id":"`+askID+`","question":"What did we decide?","at":5}`)
	if rec.Code != http.StatusOK && rec.Code != http.StatusAccepted {
		t.Fatalf("retry status=%d body=%s", rec.Code, rec.Body.String())
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		live, _ := docs.ReadLiveDoc(ctx, httpContractID)
		if got = findLiveAsk(live.Asks, askID); got != nil && got.State == "answered" {
			break
		}
		<-time.After(5 * time.Millisecond)
	}
	srv.mu.Lock()
	msgIDs = append([]string(nil), srv.sendMsgIDs...)
	srv.mu.Unlock()
	if len(msgIDs) != 2 || msgIDs[1] != "ask-"+askID+"-2" {
		t.Fatalf("retry msg ids = %v, want second attempt ask-%s-2", msgIDs, askID)
	}
	_ = api
}

func TestSettleStaleAsksDoesNotOverwriteConcurrentAnswer(t *testing.T) {
	ctx := context.Background()
	old := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	answeredAt := old.Add(time.Minute)
	docs := &fakeStateDocs{
		meta:           &docwriter.Meta{ID: docwriter.RecordID(httpContractID), Kind: "meeting", StartedAt: old},
		attendanceRole: "participant",
		live: docwriter.Live{Asks: []docwriter.LiveAsk{
			{ID: "ask-1", State: "answered", Answer: "Fresh answer", AskedAt: old, AnsweredAt: &answeredAt},
			{ID: "ask-2", State: "pending", AskedAt: old, Sources: []docwriter.AskSource{}},
		}},
	}
	api := &recordingAPI{app: &runtimeApp{docs: docs, zone: time.UTC}}
	snapshot := docwriter.Live{Asks: []docwriter.LiveAsk{
		{ID: "ask-1", State: "pending", AskedAt: old, Sources: []docwriter.AskSource{}},
		{ID: "ask-2", State: "pending", AskedAt: old, Sources: []docwriter.AskSource{}},
	}}
	api.settleStaleAsks(ctx, httpContractID, &snapshot)
	docs.mu.Lock()
	defer docs.mu.Unlock()
	if docs.live.Asks[0].State != "answered" || docs.live.Asks[0].Answer != "Fresh answer" {
		t.Fatalf("concurrent answer overwritten: %+v", docs.live.Asks[0])
	}
	if docs.live.Asks[1].State != "failed" || docs.live.Asks[1].Error != "interrupted" {
		t.Fatalf("stale ask not settled: %+v", docs.live.Asks[1])
	}
}

func TestAskMaterialIncludesPhotos(t *testing.T) {
	client, srv := startReviewSessionServer(t)
	docs := reviewRoomState(nil, false, nil)
	docs.attendanceRole = "participant"
	docs.meta.EndedAt = time.Time{}
	docs.meta.Complete = false
	docs.photos = []materialalgo.Photo{{N: 1, At: 3, Caption: "whiteboard caption", Text: "OCR words", Note: "room note"}}
	app := &runtimeApp{
		docs: docs, sessions: client, zone: time.UTC, ownerName: "Alex",
		askHold: 500 * time.Millisecond, askTimeout: 2 * time.Second,
		askLiveWait: 50 * time.Millisecond, askLivePoll: 5 * time.Millisecond,
	}
	askID := "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	rec := postAsk(t, app, `{"id":"`+askID+`","question":"What is on the board?","at":4}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	srv.mu.Lock()
	user := srv.modelInputUser
	srv.mu.Unlock()
	for _, want := range []string{"whiteboard caption", "OCR words", "room note", "photo 1"} {
		if !strings.Contains(user, want) {
			t.Fatalf("answer prompt missing %q:\n%s", want, user)
		}
	}
}

func TestFollowupAndHandoffIncludeHubTranscriptAndPhotos(t *testing.T) {
	ctx := context.Background()
	client, srv := startReviewSessionServer(t)
	meta := &docwriter.Meta{
		ID: docwriter.RecordID(httpContractID), Name: "Hub only", Title: "Hub only", Kind: "meeting",
		StartedAt: time.Now().Add(-2 * time.Hour), EndedAt: time.Now().Add(-time.Hour),
		Complete: true, Updated: time.Now().Add(-2 * time.Hour), Chars: 0,
	}
	docs := &followupFakeDocs{fakeStateDocs: fakeStateDocs{
		meta: meta, attendanceRole: "participant",
		recordSegs: []docwriter.Segment{{Start: 1, End: 2, Text: "hub-only sentence", Source: "hub"}},
		photos:     []materialalgo.Photo{{N: 2, At: 5, Caption: "photo cap", Text: "photo ocr", Note: "photo note"}},
	}}
	app := &runtimeApp{
		docs: docs, sessions: client, zone: time.UTC,
		policySnapshot: func(context.Context, string) (sessionport.PolicySnapshot, error) {
			return sessionport.PolicySnapshot{Main: &sessionport.PolicySessionRef{MachineID: "m1", SessionID: "main"}}, nil
		},
	}
	app.rooms = meetingroom.New(
		meetingroom.WithSessions(client),
		meetingroom.WithDocs(docs),
		meetingroom.WithAgents(&sessionAgentPort{app: app}),
		meetingroom.WithSettings(&sessionSettings{app: app}),
		meetingroom.WithFollowupFinder(&sessionFollowupFinder{app: app}),
	)
	handler := newRecordingAPI(app)
	post := func(path, body string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, recordingAPIPrefix+"/"+httpContractID+path, strings.NewReader(body))
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	rec := post("/followup", `{"id":"cccccccc-cccc-4ccc-8ccc-cccccccccccc","text":"Follow up"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("followup status=%d body=%s", rec.Code, rec.Body.String())
	}
	srv.mu.Lock()
	startReq := srv.startRequest
	srv.mu.Unlock()
	for _, want := range []string{"hub-only sentence", "photo cap", "photo ocr", "photo note"} {
		if !strings.Contains(startReq, want) && !strings.Contains(unescapeJSON(startReq), want) {
			t.Fatalf("followup seed missing %q:\n%s", want, startReq)
		}
	}
	// A hub-only recording with no minutes still has handoff material.
	rec = post("/handoff", `{"machine_id":"m1","session_id":"s-agent","text":"Take this","transcript":true}`,
		map[string]string{"X-Persona-Recording-Owner-Action": "opaque-ref"})
	if rec.Code != http.StatusOK {
		t.Fatalf("handoff status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		Handoff handoffRecordWire `json:"handoff"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out.Handoff.State != "sent" || !out.Handoff.Transcript {
		t.Fatalf("handoff = %+v", out.Handoff)
	}
	srv.mu.Lock()
	sendReq := srv.sendRequest
	srv.mu.Unlock()
	if !strings.Contains(unescapeJSON(sendReq), "hub-only sentence") {
		t.Fatalf("handoff missing hub transcript:\n%s", sendReq)
	}
	_ = ctx
}

func unescapeJSON(s string) string {
	var out string
	if err := json.Unmarshal([]byte(`"`+strings.ReplaceAll(s, `"`, `\"`)+`"`), &out); err == nil {
		return out
	}
	return s
}

// fakeListingStore exposes only List for maintenance guard scans.
type fakeListingStore struct {
	kbport.Store
	ids []kbdoc.DomainID
}

func (s fakeListingStore) List(context.Context, kbdoc.ListQuery) (kbdoc.ListPage, error) {
	items := make([]kbdoc.Snapshot, 0, len(s.ids))
	for _, id := range s.ids {
		items = append(items, kbdoc.Snapshot{DomainID: id})
	}
	return kbdoc.ListPage{Items: items}, nil
}

func TestGuardLoopChecksActiveMeetingAndKeepSuppresses(t *testing.T) {
	ctx := context.Background()
	client, srv := startReviewSessionServer(t)
	docs := &followupFakeDocs{fakeStateDocs: fakeStateDocs{
		meta: &docwriter.Meta{
			ID: docwriter.RecordID(httpContractID), Name: "Guard", Kind: "meeting",
			StartedAt: time.Now().Add(-time.Hour), Updated: time.Now().Add(-time.Hour), Device: "phone",
		},
		attendanceRole: "participant", hub: true,
		transcription: &docwriter.TranscriptionInfo{Mode: "hub", State: "live"},
	}}
	app := &runtimeApp{
		docs: docs, sessions: client, zone: time.UTC, guardKeep: time.Hour, guardAutoEnd: 10 * time.Minute,
		store: fakeListingStore{ids: []kbdoc.DomainID{kbdoc.DomainID(httpContractID)}},
		policySnapshot: func(context.Context, string) (sessionport.PolicySnapshot, error) {
			return sessionport.PolicySnapshot{Guard: sessionport.PolicyGuardSnapshot{QuietSeconds: 60, LimitSeconds: 7200}}, nil
		},
	}
	app.rooms = meetingroom.New(meetingroom.WithDocs(docs))
	app.maintenance = newMaintenanceLoop(app, nil)
	// First scan delivers a quiet reminder (started an hour ago with no speech).
	app.maintenance.run(ctx)
	srv.mu.Lock()
	first := len(srv.deliverKinds)
	firstKind := ""
	if first > 0 {
		firstKind = srv.deliverKinds[0]
	}
	srv.mu.Unlock()
	if first != 1 || firstKind != "guard" {
		t.Fatalf("guard delivers = %v, want one guard reminder", srv.deliverKinds)
	}
	// Keep Recording silences quiet for the keep window; a second scan adds none.
	if !app.rooms.KeepGuard(httpContractID, meetingroom.ReminderQuiet, time.Now(), time.Hour, 0) {
		t.Fatal("keep returned false")
	}
	app.maintenance.run(ctx)
	srv.mu.Lock()
	after := len(srv.deliverKinds)
	srv.mu.Unlock()
	if after != first {
		t.Fatalf("reminders after keep = %d, want %d", after, first)
	}
}

func TestGuardLoopAutoEndsUnansweredQuietReminder(t *testing.T) {
	ctx := context.Background()
	client, _ := startReviewSessionServer(t)
	docs := &followupFakeDocs{fakeStateDocs: fakeStateDocs{
		meta: &docwriter.Meta{
			ID: docwriter.RecordID(httpContractID), Name: "Guard", Kind: "meeting",
			StartedAt: time.Now().Add(-time.Hour), Updated: time.Now().Add(-time.Hour), Device: "phone",
		},
		attendanceRole: "participant", hub: true,
		transcription: &docwriter.TranscriptionInfo{Mode: "hub", State: "live"},
	}}
	app := &runtimeApp{
		docs: docs, sessions: client, zone: time.UTC, guardKeep: time.Hour, guardAutoEnd: 5 * time.Millisecond,
		store: fakeListingStore{ids: []kbdoc.DomainID{kbdoc.DomainID(httpContractID)}},
		policySnapshot: func(context.Context, string) (sessionport.PolicySnapshot, error) {
			return sessionport.PolicySnapshot{Guard: sessionport.PolicyGuardSnapshot{QuietSeconds: 60, LimitSeconds: 7200, AutoEnd: true}}, nil
		},
	}
	app.rooms = meetingroom.New(meetingroom.WithDocs(docs))
	app.maintenance = newMaintenanceLoop(app, nil)
	app.maintenance.run(ctx)
	<-time.After(10 * time.Millisecond)
	app.maintenance.run(ctx)
	docs.fuMu.Lock()
	stops := docs.stopCalls
	docs.fuMu.Unlock()
	if stops != 1 {
		t.Fatalf("auto-end Stop calls = %d, want 1", stops)
	}
}

func TestFinalTriesIncrementEveryAttempt(t *testing.T) {
	ctx := context.Background()
	docs := &fakeStateDocs{
		meta:          &docwriter.Meta{ID: docwriter.RecordID(httpContractID), Kind: "meeting"},
		transcription: &docwriter.TranscriptionInfo{Mode: "hub", State: "live"},
	}
	app := &runtimeApp{docs: docs, zone: time.UTC}
	final := newFinalCoordinator(app, nil)
	final.beginFinalTry(ctx, httpContractID)
	final.beginFinalTry(ctx, httpContractID)
	docs.mu.Lock()
	defer docs.mu.Unlock()
	if docs.transcription.FinalTries != 2 || docs.transcription.State != "finishing" {
		t.Fatalf("transcription after two tries = %+v", docs.transcription)
	}
}

func TestPhotoForwardRetriesOnTransientFailureAndRoomReady(t *testing.T) {
	ctx := context.Background()
	client, srv := startReviewSessionServer(t)
	room := &docwriter.RoomInfo{State: "starting", MachineID: "m1", SessionID: "s-room"}
	docs := reviewRoomState(nil, false, room)
	docs.photoQueued = []materialalgo.Photo{{N: 1, ID: "pid-1", At: 3, Caption: "cap", Text: "ocr"}}
	app := &runtimeApp{docs: docs, sessions: client, zone: time.UTC}
	// Not ready: kept pending, nothing sent.
	if app.forwardRoomPhotos(ctx, httpContractID) {
		t.Fatal("forward reported done before room was ready")
	}
	app.queuePhotoForward(httpContractID)
	docs.mu.Lock()
	docs.room.State = "ready"
	docs.room.MachineID, docs.room.SessionID = "m1", "s-room"
	docs.photoSendErr = true
	docs.mu.Unlock()
	// First retry hits a transient PhotoSending failure, keeping the photo queued.
	app.retryPendingPhotos(ctx)
	docs.mu.Lock()
	stillQueued := len(docs.photoQueued)
	docs.mu.Unlock()
	if stillQueued != 1 {
		t.Fatalf("queued photos after transient failure = %d, want 1", stillQueued)
	}
	// Next retry succeeds and clears the queue.
	app.retryPendingPhotos(ctx)
	docs.mu.Lock()
	remaining := len(docs.photoQueued)
	docs.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("remaining queued photos = %d, want 0", remaining)
	}
	srv.mu.Lock()
	sent := len(srv.sendMsgIDs)
	msgID := ""
	if sent > 0 {
		msgID = srv.sendMsgIDs[0]
	}
	srv.mu.Unlock()
	if sent != 1 || msgID != "photo-pid-1" {
		t.Fatalf("photo sends = %v", srv.sendMsgIDs)
	}
}

func TestAnsweredAskAndStopGraceAreTrackedByDrain(t *testing.T) {
	client, srv := startAnswerSessionServer(t)
	gateCh := make(chan struct{})
	srv.mu.Lock()
	srv.gate = gateCh
	srv.mu.Unlock()
	docs := &fakeStateDocs{
		meta:           &docwriter.Meta{ID: docwriter.RecordID(httpContractID), Kind: "meeting", StartedAt: time.Now().Add(-time.Minute)},
		attendanceRole: "participant",
	}
	app := newAskTestApp(docs, client)
	app.capture = nil
	askID := "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	rec := postAsk(t, app, `{"id":"`+askID+`","question":"Still there?","at":3}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	gateway := newRecordingGateway()
	gateway.app.Store(app)
	if result, err := gateway.drainRPC(context.Background(), wire.DrainParams{Action: wire.DrainActionDrain, TimeoutMS: 20}); err == nil || result.Drained {
		t.Fatalf("drain while answer pending = %+v err=%v, want timeout", result, err)
	}
	close(gateCh)
	result, err := gateway.drainRPC(context.Background(), wire.DrainParams{Action: wire.DrainActionDrain, TimeoutMS: 2000})
	if err != nil || !result.Drained {
		t.Fatalf("drain after answer = %+v err=%v, want drained", result, err)
	}
	_, _ = gateway.drainRPC(context.Background(), wire.DrainParams{Action: wire.DrainActionResume})

	// Stop grace runs under the same admission gate until its timer fires.
	stopDocs := &followupFakeDocs{fakeStateDocs: fakeStateDocs{
		meta: &docwriter.Meta{ID: docwriter.RecordID(httpContractID), Kind: "meeting", StartedAt: time.Now()},
	}}
	stopApp := &runtimeApp{docs: stopDocs, sessions: client, zone: time.UTC, stopGrace: 30 * time.Millisecond}
	stopApp.rooms = meetingroom.New(meetingroom.WithDocs(stopDocs))
	stopAPI := &recordingAPI{app: stopApp}
	stopAPI.scheduleStopGrace(httpContractID)
	if q, active := stopApp.gate.status(); q || active != 1 {
		t.Fatalf("stop grace gate = %v/%d, want false/1", q, active)
	}
	stopApp.gate.beginQuiesce()
	if _, active := stopApp.gate.status(); active != 1 {
		t.Fatalf("stop grace active = %d, want 1", active)
	}
	<-time.After(50 * time.Millisecond)
	if err := stopApp.gate.drain(context.Background()); err != nil {
		t.Fatalf("stop grace drain: %v", err)
	}
	if _, active := stopApp.gate.status(); active != 0 {
		t.Fatalf("stop grace active after timer = %d, want 0", active)
	}
}
