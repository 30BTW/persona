package grouptest

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	Root     = "/api/v1/assistant"
	Main     = "conv-a-0001"
	Other    = "conv-b-0002"
	Groups   = Root + "/conversation-groups"
	Rename   = Groups + "/rename"
	Move     = Root + "/conversations/" + Other + "/group"
	Tags     = Root + "/conversations/" + Other + "/tags"
	Planning = `[{"tag":"planning","color":"blue"}]`
	Trip     = `{"group":"trip","expected_conversation_groups":` + Planning + `}`
	Clear    = `{"conversation_groups":[],"expected_conversation_groups":` + Planning + `}`
)

type requestKey struct{}

// Trace belongs to one request. Competing requests and unrelated background
// publications never inherit it. Store hooks run synchronously at the actual read/CAS.
type Trace struct {
	BeforeCAS, AfterBookRead, AfterDigestRead func()
	OnSettings                                func(context.Context)
	Calls                                     int
	Expected                                  map[string]int64
	Writes                                    []string
	mu                                        sync.Mutex
	snapshots                                 int
	managers                                  []w.ManagerID
}

func (p *Trace) Context(ctx context.Context) context.Context {
	return context.WithValue(ctx, requestKey{}, p)
}
func observation(ctx context.Context) *Trace { p, _ := ctx.Value(requestKey{}).(*Trace); return p }
func (p *Trace) WantCAS(t *testing.T, n int, expected map[string]int64, keys ...string) {
	t.Helper()
	slices.Sort(keys)
	if p.Calls != n || !maps.Equal(p.Expected, expected) || !slices.Equal(p.Writes, keys) {
		t.Fatalf("CAS calls=%d expected=%v writes=%v; want %d, %v, %v", p.Calls, p.Expected, p.Writes, n, expected, keys)
	}
}
func (p *Trace) WantEvents(t *testing.T, n int, managers ...w.ManagerID) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.snapshots != n || !slices.Equal(p.managers, managers) {
		t.Fatalf("published %d snapshots and notified %v; want %d, %v", p.snapshots, p.managers, n, managers)
	}
}

// WantEditEvents asserts the notifications of a successful mutation. The settings broadcast list is exact.
// A request may observe zero manager.snapshot calls: an unchanged Hub-visible payload is dropped by the #49422
// digest, or a background publish already sent the resulting payload and this request's queued snapshot was
// coalesced. At most one snapshot may carry the request context; no-op and refusal paths still use WantEvents
// with an exact zero count.
func (p *Trace) WantEditEvents(t *testing.T, managers ...w.ManagerID) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.snapshots > 1 || !slices.Equal(p.managers, managers) {
		t.Fatalf("published %d snapshots and notified %v; want at most 1 and %v", p.snapshots, p.managers, managers)
	}
}

type ObservedHub struct{ ports.Hub }

func (h ObservedHub) Snapshot(ctx context.Context, s w.Snapshot) (w.SnapshotResult, error) {
	if p := observation(ctx); p != nil {
		p.mu.Lock()
		p.snapshots++
		p.mu.Unlock()
	}
	return h.Hub.Snapshot(ctx, s)
}
func (h ObservedHub) Broadcast(ctx context.Context, b w.Broadcast) {
	if p := observation(ctx); p != nil {
		var e w.SettingsChangedEvent
		if json.Unmarshal(b.Message, &e) == nil && e.Type == w.SettingsChangedEventType {
			p.mu.Lock()
			p.managers = append(p.managers, e.Manager)
			p.mu.Unlock()
			if p.OnSettings != nil {
				p.OnSettings(ctx)
			}
		}
	}
	h.Hub.Broadcast(ctx, b)
}
func HTTP(ctx context.Context, h http.Handler, role, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
	r.Header.Set(w.RoleHeader, role)
	r.Header.Set(w.ManagerHeader, w.AssistantID)
	r.Header.Set(feedwindow.Header, feedwindow.Feature)
	out := httptest.NewRecorder()
	h.ServeHTTP(out, r)
	return out
}
func (p *Trace) Do(t *testing.T, h http.Handler, method, path, body string, status int) *httptest.ResponseRecorder {
	t.Helper()
	out := HTTP(p.Context(t.Context()), h, "full", method, path, body)
	if out.Code != status {
		t.Fatalf("%s %s = %d, want %d: %s", method, path, out.Code, status, out.Body)
	}
	return out
}

// Edit checks the real response as well as success publication: tag and placement changes emit no settings
// broadcast, group changes one settings event, and refusals neither. Changed writes use WantEditEvents because
// snapshot coalescing may already have published the same payload from a background goroutine.
func (p *Trace) Edit(t *testing.T, h http.Handler, method, path, body string, status int, changed bool) {
	t.Helper()
	out := p.Do(t, h, method, path, body, status)
	tags := strings.HasSuffix(path, "/tags")
	if status == http.StatusOK {
		var a w.ConversationGroupAnswer
		if err := json.Unmarshal(out.Body.Bytes(), &a); err != nil || (!tags && !a.OK) || a.Changed != changed {
			t.Fatalf("%s %s: want changed=%v; got %s", method, path, changed, out.Body)
		}
	}
	switch {
	case !changed:
		p.WantEvents(t, 0)
	case tags:
		p.WantEditEvents(t)
	default:
		p.WantEditEvents(t, w.AssistantID)
	}
}
func (p *Trace) Refusal(t *testing.T, h http.Handler, method, path, body string) {
	t.Helper()
	p.Do(t, h, method, path, body, http.StatusConflict)
	p.WantEvents(t, 0)
}
