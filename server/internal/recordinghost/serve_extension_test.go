package recordinghost

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
)

type classifierFake struct {
	bridgeProviderFake
	owner int
	ids   []string
}

func (c *classifierFake) ClassifyUpload(_ context.Context, id string, _ []byte) (int, error) {
	c.ids = append(c.ids, id)
	return c.owner, nil
}

type assistantFake struct {
	err  error
	path string
	body []byte
}

func (a *assistantFake) CallHTTP(_ context.Context, _, path string, _ http.Header, body []byte) (int, http.Header, []byte, error) {
	a.path, a.body = path, body
	return http.StatusOK, nil, nil, a.err
}

func admitted(r *http.Request) (*http.Request, func(), bool) { return r, func() {}, true }

func entryService(t testing.TB, classifier *classifierFake, assistant AssistantHTTP) *Service {
	return New(moduleID, t.TempDir(), WithProvider(func() HostPorts { return classifier }), WithAssistantHTTP(assistant))
}

// An upload's body is whole for whichever writer the classification picks.
func TestServeExtensionRestoresUploadBody(t *testing.T) {
	const path = "/api/v1/recordings/rec-1?attended=1"
	body := bytes.Repeat([]byte("0123456789abcdef"), 1<<20) // the 16 MiB read limit
	for owner, forwarded := range map[int]bool{meetingbook.UploadKB: false, meetingbook.UploadSpace: true} {
		assistant := &assistantFake{}
		var proxied []byte
		entryService(t, &classifierFake{owner: owner}, assistant).ServeExtension(httptest.NewRecorder(),
			httptest.NewRequest(http.MethodPut, path, bytes.NewReader(body)), moduleID, host.Caller{}, admitted,
			func(r *http.Request) { proxied, _ = io.ReadAll(r.Body) })
		got, other := proxied, assistant.body
		if forwarded {
			got, other = other, got
			if assistant.path != path {
				t.Errorf("forwarded path = %q, want %q", assistant.path, path)
			}
		}
		if !bytes.Equal(got, body) || other != nil {
			t.Errorf("owner %d: the writer got %d bytes and the other one %d, want %d and none", owner, len(got), len(other), len(body))
		}
	}
}

// The apps recognise an offline assistant by its code.
func TestForwardedUploadTellsTheAssistantIsOffline(t *testing.T) {
	w := httptest.NewRecorder()
	entryService(t, &classifierFake{owner: meetingbook.UploadSpace}, &assistantFake{err: errors.New("no connection")}).ServeExtension(w,
		httptest.NewRequest(http.MethodPut, "/api/v1/recordings/rec-1", strings.NewReader("{}")), moduleID, host.Caller{}, admitted,
		func(*http.Request) { t.Error("an Assistant-owned upload went to the extension") })
	want := httptest.NewRecorder()
	apierr.WriteCode(want, http.StatusServiceUnavailable, assistantwire.CodeAssistantOffline, i18n.Err("hub-assistant_link.offline"))
	if w.Code != want.Code || w.Header().Get("Content-Type") != want.Header().Get("Content-Type") || w.Body.String() != want.Body.String() ||
		!strings.Contains(w.Body.String(), `"code":"assistant_offline"`) {
		t.Errorf("answer = %d %q %s, want %d %q %s", w.Code, w.Header().Get("Content-Type"), w.Body, want.Code, want.Header().Get("Content-Type"), want.Body)
	}
}

func TestUploadWithoutAClassifierFailsClosed(t *testing.T) {
	w := httptest.NewRecorder()
	New(moduleID, t.TempDir(), WithProvider(func() HostPorts { return &bridgeProviderFake{} })).ServeExtension(w,
		httptest.NewRequest(http.MethodPut, "/api/v1/recordings/rec-1", strings.NewReader("{}")), moduleID, host.Caller{}, admitted,
		func(*http.Request) { t.Error("an unclassified upload went to the extension") })
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "recording_ownership_unavailable") {
		t.Errorf("answer = %d %s", w.Code, w.Body)
	}
}

// uploadTreatment serves one request and reports whether it held the item's upload lock and what was classified.
func uploadTreatment(t testing.TB, method, path, id string) (locked bool, classified []string) {
	classifier := &classifierFake{owner: meetingbook.UploadKB}
	r := httptest.NewRequest(method, path, strings.NewReader("{}"))
	unlock, locked := lockUpload(r)
	unlock()
	entryService(t, classifier, nil).ServeExtension(httptest.NewRecorder(), r, id, host.Caller{}, admitted, func(*http.Request) {})
	return locked, classifier.ids
}

// Only PUT /{id} is an upload. The writes below an item are not, whatever they are called.
func TestOnlyTheItemPutIsAnUpload(t *testing.T) {
	puts := 0
	for _, route := range assistantwire.MigratableRecordingRoutes {
		method, pattern, _ := strings.Cut(route, " ")
		path := strings.NewReplacer("{id}", "rec-1", "{n}", "1").Replace(pattern)
		want := route == "PUT /api/v1/recordings/{id}"
		if method == http.MethodPut {
			puts++
		}
		if locked, classified := uploadTreatment(t, method, path, moduleID); locked != want || (len(classified) == 1) != want {
			t.Errorf("%s: locked %v, classified %v, want an upload: %v", route, locked, classified, want)
		}
	}
	if puts < 5 {
		t.Fatalf("only %d PUT routes were checked", puts)
	}
	// Another extension's upload holds the lock the assistant's own writer takes, but is not ours to classify.
	if locked, classified := uploadTreatment(t, http.MethodPut, "/api/v1/recordings/rec-1", "other"); !locked || classified != nil {
		t.Errorf("another extension: locked %v, classified %v", locked, classified)
	}
}

// For any path, the request is an upload exactly when it is a PUT of one non-empty segment below the prefix.
func TestUploadPathProperty(t *testing.T) {
	segment := rapid.SampledFrom([]string{"rec-1", "a%2Fb", "%2F", "day-audio-upload", "title", "private", "audio", "", ".", "r%20x"})
	rapid.Check(t, func(rt *rapid.T) {
		method := rapid.SampledFrom([]string{http.MethodPut, http.MethodPost, http.MethodGet}).Draw(rt, "method")
		prefix := rapid.SampledFrom([]string{"/api/v1/recordings", "/api/v1/kb/recordings", "/api/v1/recordingsx"}).Draw(rt, "prefix")
		segments := rapid.SliceOfN(segment, 0, 4).Draw(rt, "segments")
		path := strings.Join(append([]string{prefix}, segments...), "/")
		want := method == http.MethodPut && prefix == "/api/v1/recordings" && len(segments) == 1 && segments[0] != ""
		locked, classified := uploadTreatment(t, method, path, moduleID)
		if locked != want || (len(classified) == 1) != want {
			rt.Fatalf("%s %s: locked %v, classified %v, want an upload: %v", method, path, locked, classified, want)
		}
	})
}

// Admission waits for the upload lock and is given back at the end; a refusal stops the request.
func TestAdmissionFollowsTheUploadLock(t *testing.T) {
	svc := entryService(t, &classifierFake{owner: meetingbook.UploadKB}, nil)
	events := make(chan string, 8)
	serve := func(ok bool) {
		svc.ServeExtension(httptest.NewRecorder(), httptest.NewRequest(http.MethodPut, "/api/v1/recordings/rec-1", strings.NewReader("{}")),
			moduleID, host.Caller{}, func(r *http.Request) (*http.Request, func(), bool) {
				events <- "admit"
				return r, func() { events <- "release" }, ok
			}, func(*http.Request) { events <- "next" })
		events <- "end"
	}
	unlock := kb.LockRecordingUpload("rec-1")
	go serve(true)
	select {
	case e := <-events:
		t.Errorf("%s while another upload held the lock", e)
	case <-time.After(100 * time.Millisecond):
		unlock()
		for _, want := range []string{"admit", "next", "release", "end"} {
			if got := <-events; got != want {
				t.Errorf("event %s, want %s", got, want)
			}
		}
		serve(false)
		if first, second := <-events, <-events; first != "admit" || second != "end" {
			t.Errorf("a refused request went on: %s, %s", first, second)
		}
	}
}
