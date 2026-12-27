package meetingbook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/internal/assistant/lifecycle"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Rules of the retired in-process recording module that the host side of the extension keeps.

type keptHost struct {
	returnHost
	notifyErr error
	per       map[string]error
	refs      []string
}

func (h *keptHost) Notify(ctx context.Context, n assistantwire.Notification) (assistantwire.NotifyResult, error) {
	res, _ := h.returnHost.Notify(ctx, n)
	return res, h.notifyErr
}

func (h *keptHost) ChannelPushTo(_ context.Context, _, _, _, _, ref string, _ func(string) bool) (map[string]error, error) {
	h.refs = append(h.refs, ref)
	return h.per, nil
}

// A copy goes out only for a notice the hub released, a day's recap is told to a channel under one ref however often,
// and a channel that failed is not taken for one that was told.
func TestWhereADayRecapGoes(t *testing.T) {
	devices := 1
	released := assistantwire.NotifyResult{OK: true, Devices: &devices}
	for name, tc := range map[string]struct {
		phone           assistantwire.NotifyResult
		err             error
		channel         error
		state, channels string // "" when no copy goes
		unknown         bool
	}{
		"released":            {phone: released, state: "sent", channels: "sent"},
		"held, asked again":   {phone: assistantwire.NotifyResult{OK: true}, state: "held"},
		"refused by the hub":  {err: &rpc.Error{Code: "invalid_params", Message: "no"}, state: "refused"},
		"the hub is away":     {err: errors.New("connection reset"), state: "unknown", unknown: true},
		"the hub's store is":  {err: &rpc.Error{Code: "store_unavailable", Message: "no"}, state: "unknown", unknown: true},
		"asked to try again":  {err: &rpc.Error{Code: "try_again", Message: "no"}, state: "unknown", unknown: true},
		"a channel is away":   {phone: released, channel: errors.New("connection reset"), state: "sent", channels: "unknown", unknown: true},
		"a channel's refusal": {phone: released, channel: &rpc.Error{Code: "push_refused", Message: "no"}, state: "sent", channels: "sent"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newReturnBench(t, "phone", nil)
			host := &keptHost{returnHost: returnHost{notify: tc.phone}, notifyErr: tc.err, per: map[string]error{"chat": tc.channel}}
			b.backend.ports = b.backend.ports.WithC5c2Assistant(host)
			out, err := b.backend.Deliver(t.Context(), DeliverRequest{Kind: DeliverDayRecap, OccurrenceKey: "day_recap_2026-12-01",
				Title: "Ready", Body: "b", Destinations: []string{DestinationPhone, DestinationChannels},
				DomainRef: DomainRef{RecordingID: returnRecID}, RecordingID: returnRecID})
			if err != nil || out.Unknown != tc.unknown {
				t.Fatalf("%+v, %v", out, err)
			}
			got := map[string]string{}
			for _, r := range out.Results {
				got[r.Destination] = r.State
			}
			if got[DestinationPhone] != tc.state || got[DestinationChannels] != tc.channels {
				t.Errorf("told %v", got)
			}
			if want := tc.channels != ""; want != (len(host.refs) == 1) || want && host.refs[0] != "ntf_recording_day_recap_2026-12-01" {
				t.Errorf("channel refs %q", host.refs)
			}
		})
	}
}

// A confirmed action's to-do says its due date and links to its recording, and the id the hub gave it is one the action
// may name again. Another to-do's never is.
func TestTheToDoOfAnAction(t *testing.T) {
	const made = "todo_0123456789abcdef0123456789abcdef"
	due := time.Date(2027, 1, 8, 0, 0, 0, 0, time.UTC)
	var notes, prior string
	var claim error
	host := &keptHost{returnHost: returnHost{web: "https://persona.example.com"}}
	backend := &c5c2Backend{ports: (&Ports{}).WithC5c2Assistant(NewC5c2Assistant(host, C5c2Deps{
		PublishTodo: func(context.Context, db.TodoRow) error { return nil },
		EnsureTodo: func(_ context.Context, _, _, n, _, p string) (db.TodoRow, bool, bool, error) {
			notes, prior = n, p
			return db.TodoRow{ID: made, DueDate: &due}, true, false, claim
		}}))}
	req := EnsureSourceTodoRequest{SourceRef: returnRecID, Revision: 2, ItemKey: "a1", Title: "T", Notes: "From the minutes.", DueDate: "2027-01-08"}
	out, err := backend.EnsureSourceTodo(t.Context(), req)
	if err != nil || out.Item.DueDate != "2027-01-08" {
		t.Fatalf("%+v, %v", out, err)
	}
	if notes != "From the minutes.\nhttps://persona.example.com/kb/recordings/"+returnRecID {
		t.Errorf("notes %q", notes)
	}
	// Notes as long as the host takes give way to the link, at a whole character.
	link := "\nhttps://persona.example.com/kb/recordings/" + returnRecID
	for _, more := range []int{-1, 0, 1} {
		long := strings.Repeat("é", 100) + strings.Repeat("a", sourceTodoNotesMost-len(link)-200+more)
		wide := req
		if wide.Notes = long; more > 0 {
			wide.Notes = strings.Repeat("é", sourceTodoNotesMost/2)
		}
		if _, err := backend.EnsureSourceTodo(t.Context(), wide); err != nil {
			t.Fatal(err)
		}
		kept, linked := strings.CutSuffix(notes, link)
		if !linked || !strings.HasPrefix(wide.Notes, kept) || more <= 0 && kept != wide.Notes || len(wide.Notes)-len(kept) > len(link)+1 {
			t.Errorf("%d bytes of notes: %d kept, linked %v", len(wide.Notes), len(kept), linked)
		}
		if err := lifecycle.ValidateSourceTodo(&assistantwire.SourceTodoRequest{Source: "recording", SourceKey: "k", Title: "T", Notes: notes}); err != nil {
			t.Errorf("%d bytes of notes: %v", len(wide.Notes), err)
		}
	}
	req.PriorTodoID = made
	if _, err := backend.EnsureSourceTodo(t.Context(), req); err != nil || prior != made {
		t.Errorf("named again: %q, %v", prior, err)
	}
	claim = db.ErrSourceTodoPriorForeign
	if _, err := backend.EnsureSourceTodo(t.Context(), req); !errors.Is(err, ErrSourceTodoBindingInvalid) {
		t.Errorf("a to-do of something else: %v", err)
	}
	claim, prior = nil, ""
	for _, id := range []string{"todo_random", "todo_", made + "0", "todo_mtg_0123456789abcdef"} {
		req.PriorTodoID = id
		if _, err := backend.EnsureSourceTodo(t.Context(), req); !errors.Is(err, ErrSourceTodoBindingInvalid) || prior != "" {
			t.Errorf("%s: %v", id, err)
		}
	}
}

// readOnlyAuxCore is a knowledge base the owner made read-only.
type readOnlyAuxCore struct{ sessionAuxTestCore }

func (*readOnlyAuxCore) ReadOnly() bool { return true }

// The extension is told what the owner set about the knowledge base apart from a failure that passes.
func TestTheBridgeSaysWhatTheOwnerSet(t *testing.T) {
	const id = recordingwire.ID("0f8fad5b-d9cb-469f-a165-70867728950e")
	body, err := json.Marshal(recordingAuxWriteRequest{DomainID: string(id), File: string(recordingwire.FileLive), Data: []byte(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		core   any
		err    error
		status int
		code   string
	}{
		"read-only":    {core: &readOnlyAuxCore{sessionAuxTestCore{dir: t.TempDir(), id: id, files: &sessionAuxTestLocker{}}}, status: http.StatusForbidden, code: "kb_read_only"},
		"off":          {err: kbwire.ErrKBOff, status: http.StatusServiceUnavailable, code: "kb_disabled"},
		"not open yet": {err: errors.New("no word from the hub"), status: http.StatusServiceUnavailable, code: "kb_unavailable"},
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			NewSessionHandler(nil, func(context.Context) (any, error) { return tc.core, tc.err }).
				ServeHTTP(rec, httptest.NewRequest(http.MethodPost, RecordingSessionPrefix+"aux/write", strings.NewReader(string(body))))
			var out struct{ Error, Message string }
			if _ = json.Unmarshal(rec.Body.Bytes(), &out); rec.Code != tc.status || out.Error != tc.code {
				t.Errorf("%d %s, want %d %s", rec.Code, rec.Body, tc.status, tc.code)
			}
			if name == "not open yet" && strings.Contains(out.Message, "read-only") {
				t.Errorf("a failure is called read-only: %s", out.Message)
			}
		})
	}
}

// failingDayAudio is a knowledge base whose day audio cannot be sealed now, for err.
type failingDayAudio struct {
	recordingDayAudioCore
	err error
}

func (failingDayAudio) Now() time.Time { return time.Time{} }

func (c failingDayAudio) SealDayAudioState(recordingwire.ID, time.Time) ([][2]float64, recordingwire.AudioStagingMeta, bool, error) {
	return nil, recordingwire.AudioStagingMeta{}, false, c.err
}

// Sealing day audio tells the owner's settings apart from a failure too, whether the knowledge base was closed before the
// request or while it ran.
func TestSealingDayAudioSaysWhatTheOwnerSet(t *testing.T) {
	for name, tc := range map[string]struct {
		core   any
		err    error
		status int
		code   string
	}{
		"read-only":             {core: failingDayAudio{err: kb.ErrReadOnly}, status: http.StatusForbidden, code: "kb_read_only"},
		"off":                   {err: kbwire.ErrKBOff, status: http.StatusServiceUnavailable, code: "kb_disabled"},
		"switched off since":    {core: failingDayAudio{err: fmt.Errorf("seal: %w", kbwire.ErrKBOff)}, status: http.StatusServiceUnavailable, code: "kb_disabled"},
		"a failure that passes": {core: failingDayAudio{err: errors.New("disk I/O error")}, status: http.StatusServiceUnavailable, code: "kb_unavailable"},
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			NewSessionHandler(nil, func(context.Context) (any, error) { return tc.core, tc.err }).
				ServeHTTP(rec, httptest.NewRequest(http.MethodPost, RecordingSessionPrefix+"day-audio/seal", strings.NewReader(`{"domain_id":"`+returnRecID+`"}`)))
			var out struct{ Error string }
			if _ = json.Unmarshal(rec.Body.Bytes(), &out); rec.Code != tc.status || out.Error != tc.code {
				t.Errorf("%d %s, want %d %s", rec.Code, rec.Body, tc.status, tc.code)
			}
		})
	}
}

// The document store's refusal of a read-only knowledge base is known as such through every wrapping.
func TestAReadOnlyDocumentStoreSaysSo(t *testing.T) {
	store, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeRecordingFile(t, store, returnRecID, "meta.json", recordingwire.Recording{ID: returnRecID, Kind: kb.RecordingMeeting, StartedAt: time.Now()})
	frozen, err := kb.OpenReadOnly(store.Dir)
	if err != nil {
		t.Fatal(err)
	}
	_, err = (&kb.Engine{Store: frozen}).KBDoc().CommitDomain(t.Context(), kbdoc.Commit{DomainID: returnRecID,
		IdempotencyKey: "k", Docs: []kbdoc.DocPart{{Kind: kbdoc.DocSummary, Content: []byte("s")}}})
	if !errors.Is(err, kb.ErrReadOnly) {
		t.Fatalf("commit: %v", err)
	}
	rec := httptest.NewRecorder()
	if writeRecordingKBDocError(rec, err); rec.Code != http.StatusForbidden {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}
