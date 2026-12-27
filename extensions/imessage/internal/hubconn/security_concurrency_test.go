package hubconn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/imessage/internal/imessagewire"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestCheckGenerationFenceBlocksStaleOverwrite(t *testing.T) {
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var callNum atomic.Int32

	c := New(Config{
		Machine: testMacID,
		Name:    testName(),
		Now:     fixedClock(),
		Nodes: func(_ context.Context, _ string, method string, _ any, out any) error {
			if method != imessagewire.MethodList {
				return fmt.Errorf("unexpected method %s", method)
			}
			n := callNum.Add(1)
			if n == 1 {
				close(firstStarted)
				<-releaseFirst
				return ErrOffline
			}
			return json.Unmarshal([]byte(`{"connectors":[{"id":"imessage","status":"ok","via":"launchd"}]}`), out)
		},
	})

	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		c.Check(context.Background())
	}()
	<-firstStarted

	// Newer check completes with healthy OK state while older check is still in flight.
	c.Check(context.Background())
	if st := c.Status(context.Background()); st.State != StateOK {
		t.Fatalf("after newer check: state = %q, want ok", st.State)
	}

	// Release older failing check; it must not clobber the newer OK status.
	close(releaseFirst)
	<-firstDone

	if st := c.Status(context.Background()); st.State != StateOK {
		t.Fatalf("stale check overwrote newer OK status: %+v", st)
	}
}

func TestCheckCallerCancellationDoesNotPoisonHealthyStatus(t *testing.T) {
	c := New(Config{
		Machine: testMacID,
		Name:    testName(),
		Now:     fixedClock(),
		Nodes: func(ctx context.Context, _ string, _ string, _ any, out any) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			return json.Unmarshal([]byte(`{"connectors":[{"id":"imessage","status":"ok","via":"launchd"}]}`), out)
		},
	})

	c.Check(context.Background())
	if st := c.Status(context.Background()); st.State != StateOK {
		t.Fatalf("initial status = %+v, want ok", st)
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	c.Check(canceled)

	st := c.Status(context.Background())
	if st.State != StateOK || st.Error != "" {
		t.Fatalf("caller cancellation poisoned healthy status: %+v", st)
	}
}

func TestCheckDoesNotHoldStatusMutexWhileCallingNameOrDuplicateCalls(t *testing.T) {
	nameEntered := make(chan struct{})
	releaseName := make(chan struct{})
	var nameCalls atomic.Int32
	var blockFirst atomic.Bool
	blockFirst.Store(true)

	c := New(Config{
		Machine: testMacID,
		Name: func() string {
			nameCalls.Add(1)
			if blockFirst.CompareAndSwap(true, false) {
				close(nameEntered)
				<-releaseName
			}
			return testMacName
		},
		Nodes: func(_ context.Context, _ string, _ string, _ any, _ any) error {
			return ErrOffline
		},
	})

	// Run Status in a goroutine that blocks inside c.name(); another goroutine must still be able
	// to acquire c.mu via Check/Status without deadlocking behind c.name().
	statusDone := make(chan Status, 1)
	go func() {
		statusDone <- c.Status(context.Background())
	}()
	<-nameEntered

	checkDone := make(chan struct{})
	go func() {
		defer close(checkDone)
		c.Check(context.Background())
	}()

	select {
	case <-checkDone:
	case <-time.After(2 * time.Second):
		close(releaseName)
		t.Fatal("Check blocked while Status held c.mu during c.name()")
	}
	close(releaseName)
	<-statusDone

	// A single failing Check must call c.name() at most once (not once outside lock and again inside lock).
	nameCalls.Store(0)
	c.Check(context.Background())
	if got := nameCalls.Load(); got != 1 {
		t.Fatalf("single failing Check invoked name() %d times, want 1", got)
	}
}

func TestEmptyInboxLookMaintainsNonNullJSONArrayForSchema(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	node := &scriptedNode{answers: map[string]json.RawMessage{
		imessagewire.MethodChats: json.RawMessage(`{"chats":[]}`),
	}}
	c := New(Config{
		Machine: testMacID,
		Name:    testName(),
		Nodes:   node.call,
		Now:     fixedAt(now),
		Zone:    time.UTC,
	})

	c.look(context.Background(), func(string) {})
	things := c.Collect(context.Background())
	if things == nil {
		t.Fatal("empty inbox look left Collect returning nil slice")
	}
	thingsRaw, err := json.Marshal(things)
	if err != nil {
		t.Fatal(err)
	}
	if string(thingsRaw) != `[]` {
		t.Fatalf("empty Collect JSON = %s, want []", thingsRaw)
	}
	res, err := c.Handle(context.Background(), "inbox.collect", json.RawMessage(`{"contribution":"imessage"}`))
	if err != nil {
		t.Fatalf("inbox.collect: %v", err)
	}
	cr, ok := res.(wire.ConnectorCollectResult)
	if !ok || cr.Things == nil {
		t.Fatalf("inbox.collect returned nil Things slice: %#v", res)
	}
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.ValidateResult("connector.inbox.collect", raw); err != nil {
		t.Fatalf("empty inbox.collect violated wire schema (%s): %v", raw, err)
	}
}

func TestRunRecoveryTriggersOnBecomeOKToStartWatch(t *testing.T) {
	oldOK, oldRetry := checkOK, checkRetry
	oldPoll, oldBackoff := watchPoll, watchBackoff
	checkOK, checkRetry = 15*time.Millisecond, 10*time.Millisecond
	watchPoll, watchBackoff = 15*time.Millisecond, 15*time.Millisecond
	t.Cleanup(func() {
		checkOK, checkRetry = oldOK, oldRetry
		watchPoll, watchBackoff = oldPoll, oldBackoff
	})

	var online atomic.Bool
	inboxEvent := make(chan struct{}, 1)
	watchStarted := make(chan struct{})
	watchDone := make(chan struct{})
	var watchOnce sync.Once
	var c *Conn

	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	last := now.Add(-time.Minute).Format(time.RFC3339Nano)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	c = New(Config{
		Machine: testMacID,
		Name:    testName(),
		Now:     fixedAt(now),
		Zone:    time.UTC,
		Nodes: func(_ context.Context, _ string, method string, _ any, out any) error {
			if !online.Load() {
				return ErrOffline
			}
			switch method {
			case imessagewire.MethodList:
				return json.Unmarshal([]byte(`{"connectors":[{"id":"imessage","status":"ok","via":"launchd"}]}`), out)
			case imessagewire.MethodChats:
				return json.Unmarshal([]byte(`{"chats":[{"id":"imessage-0123456789ab","name":"Recover","last":"`+last+`","from_me":true,"preview":"hi"}]}`), out)
			}
			return fmt.Errorf("unexpected method %s", method)
		},
		Changed: func(scope string) error {
			if scope == wire.ConnectorScopeInbox {
				select {
				case inboxEvent <- struct{}{}:
				default:
				}
			}
			return nil
		},
		OnBecomeOK: func() {
			watchOnce.Do(func() {
				close(watchStarted)
				go func() {
					defer close(watchDone)
					c.Watch(ctx)
				}()
			})
		},
	})

	// Initial offline status check; Run starts while offline and Watch is not started yet.
	c.Check(ctx)
	if st := c.Status(ctx); st.State != StateError {
		t.Fatalf("initial status = %+v, want error", st)
	}
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		c.Run(ctx)
	}()

	// Mac recovers without any machines.online event; background Run Check must trigger OnBecomeOK and start Watch.
	online.Store(true)
	c.Refresh()

	select {
	case <-watchStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("background recovery via Run did not invoke OnBecomeOK to start Watch")
	}
	select {
	case <-inboxEvent:
	case <-time.After(3 * time.Second):
		t.Fatal("Watch started by background recovery did not emit inbox scope")
	}
	cancel()
	select {
	case <-runDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop on cancel")
	}
	select {
	case <-watchDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Watch did not stop on cancel")
	}
}

func TestStaleInFlightReadAfterRevocationDoesNotClearRecoveredInbox(t *testing.T) {
	inbox := loadInboxGolden(t)
	now := parseMetaNow(t, inbox.Now)
	staleStarted := make(chan struct{})
	releaseStale := make(chan struct{})
	var phase atomic.Int32 // 0=stale changes blocked, 1=not_handed, 2=recovered

	var c *Conn
	c = New(Config{
		Machine: testMacID,
		Name:    testName(),
		Now:     fixedAt(now),
		Zone:    time.UTC,
		Nodes: func(_ context.Context, _ string, method string, _ any, out any) error {
			switch method {
			case imessagewire.MethodChanges:
				if phase.Load() == 0 {
					close(staleStarted)
					<-releaseStale
					return json.Unmarshal([]byte(`{"batches":[],"next":"22"}`), out)
				}
				if phase.Load() == 1 {
					return ErrNotHanded
				}
				return json.Unmarshal([]byte(`{"batches":[],"next":"22"}`), out)
			case imessagewire.MethodChats, imessagewire.MethodOlder:
				if phase.Load() == 1 {
					return ErrNotHanded
				}
				return json.Unmarshal(inbox.Answers[method], out)
			default:
				return fmt.Errorf("unexpected method %s", method)
			}
		},
	})

	staleErr := make(chan error, 1)
	go func() {
		_, _, _, err := c.ArchiveChanges(context.Background(), "", 0)
		staleErr <- err
	}()
	<-staleStarted

	// Sharing is turned off (revocation gen 0 -> 1).
	phase.Store(1)
	if _, _, _, err := c.ArchiveChanges(context.Background(), "1", 0); !errors.Is(err, ErrNotHanded) {
		t.Fatalf("revoked read err = %v, want ErrNotHanded", err)
	}

	// Sharing is turned back on and Watch recovers 4 Inbox items at gen 1.
	phase.Store(2)
	if notHanded := c.look(context.Background(), func(string) {}); notHanded {
		t.Fatal("recovered look unexpectedly reported not_handed")
	}
	if got := len(c.Collect(context.Background())); got != 4 {
		t.Fatalf("recovered inbox len = %d, want 4", got)
	}

	// Release stale gen-0 read; it must fail with ErrNotHanded without clearing recovered gen-1 Inbox memory.
	close(releaseStale)
	if err := <-staleErr; !errors.Is(err, ErrNotHanded) {
		t.Fatalf("stale read err = %v, want ErrNotHanded", err)
	}
	if got := len(c.Collect(context.Background())); got != 4 {
		t.Fatalf("stale read cleared recovered inbox memory: len = %d, want 4", got)
	}
}

func TestContextTextPropagatesCallerCancellation(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	last := now.Add(-time.Minute).Format(time.RFC3339Nano)
	ctx, cancel := context.WithCancel(context.Background())

	c := New(Config{
		Machine: testMacID,
		Name:    testName(),
		Now:     fixedAt(now),
		Zone:    time.UTC,
		Nodes: func(callCtx context.Context, _ string, method string, _ any, out any) error {
			if method == imessagewire.MethodChats {
				return json.Unmarshal([]byte(`{"chats":[{"id":"imessage-0123456789ab","name":"Example","last":"`+last+`","unread":1,"preview":"hello"}]}`), out)
			}
			cancel()
			return callCtx.Err()
		},
	})

	if _, _, err := c.rows(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("rows error on canceled older read = %v, want context.Canceled", err)
	}
}

func TestCheckRejectsInvalidReaderStateFailClosed(t *testing.T) {
	c := New(Config{
		Machine: testMacID,
		Name:    testName(),
		Nodes: func(_ context.Context, _ string, _ string, _ any, out any) error {
			return json.Unmarshal([]byte(`{"connectors":[{"id":"imessage","status":"unexpected_state"}]}`), out)
		},
	})
	c.Check(context.Background())
	st := c.Status(context.Background())
	if st.State != StateError {
		t.Fatalf("invalid reader state produced status = %+v, want StateError", st)
	}
}

func TestStrictJSONDecodingRejectsDuplicatesFoldedAndUnknownToolArgs(t *testing.T) {
	answers := map[string]json.RawMessage{
		imessagewire.MethodChats:  json.RawMessage(`{"chats":[]}`),
		imessagewire.MethodOlder:  json.RawMessage(`{"chat":{"id":"imessage-000000000001","name":"张三","members":[]},"messages":[]}`),
		imessagewire.MethodSearch: json.RawMessage(`{"hits":[]}`),
	}
	node := &scriptedNode{answers: answers}
	c := New(Config{Machine: testMacID, Name: parityName(), Nodes: node.call, Now: fixedClock(), Zone: time.UTC})
	ctx := context.Background()

	badToolCalls := []struct {
		name string
		tool string
		args string
	}{
		{"chats null", toolChats, `null`},
		{"chats unknown field", toolChats, `{"unknown":1}`},
		{"chats cross-tool field", toolChats, `{"query":"hello"}`},
		{"chats duplicate key", toolChats, `{"limit":1,"limit":5}`},
		{"chats folded key", toolChats, `{"Limit":5}`},
		{"chats trailing token", toolChats, `{"limit":1} {}`},
		{"read duplicate chat", toolRead, `{"chat":"imessage-000000000001","chat":"imessage-000000000002"}`},
		{"read folded chat", toolRead, `{"Chat":"imessage-000000000001"}`},
		{"read cross-tool days", toolRead, `{"chat":"imessage-000000000001","days":10}`},
		{"search unicode fold long s", toolSearch, `{"query":"hi","day\u017f":10}`},
		{"search unicode fold duplicate", toolSearch, `{"query":"hi","days":1,"day\u017f":10}`},
	}
	for _, tc := range badToolCalls {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := c.ToolCall(ctx, tc.tool, json.RawMessage(tc.args)); err == nil {
				t.Errorf("ToolCall(%s, %s) succeeded, want strict decode error", tc.tool, tc.args)
			}
		})
	}

	// inbox_things declares additionalProperties: false with empty properties.
	if _, err := c.CatalogCall(ctx, wire.ConnectorCatalogCallParams{
		Contribution: imessagewire.ID, Source: imessagewire.ID, Tool: "inbox_things",
		Args: json.RawMessage(`{"extra":1}`),
	}); err == nil {
		t.Error("CatalogCall(inbox_things) accepted unexpected extra field")
	}

	// Handle envelopes must reject duplicate/folded protocol keys and non-object params while preserving additive fields.
	badEnvelopes := []struct {
		method string
		params string
	}{
		{"status", `null`},
		{"status", `{"contribution":"other","contribution":"imessage"}`},
		{"status", `{"Contribution":"imessage"}`},
		{"machines.online", `{"contribution":"imessage","machine":"a","machine":"b"}`},
		{"archive.changes", `{"contribution":"imessage","cursor":"1","Cursor":"2"}`},
		{"catalog.call", `{"contribution":"imessage","\u017fource":"imessage","tool":"chats","args":{}}`},
		{"tools.call", `{"contribution":"imessage","name":"imessage_chats"} trailing`},
	}
	for _, tc := range badEnvelopes {
		if _, err := c.Handle(ctx, tc.method, json.RawMessage(tc.params)); err == nil {
			t.Errorf("Handle(%s, %s) succeeded, want strict decode error", tc.method, tc.params)
		}
	}

	// Forward-compatible additive unknown fields on host RPC envelopes must still be accepted (A6 rolling upgrade),
	// and direct Handle callers omitting params on read-only listing/status methods keep working.
	if _, err := c.Handle(ctx, "status", json.RawMessage(`{"contribution":"imessage","future_additive_flag":true}`)); err != nil {
		t.Errorf("Handle(status) rejected additive envelope field: %v", err)
	}
	for _, method := range []string{"status", "tools.list", "catalog.list", "inbox.collect"} {
		if _, err := c.Handle(ctx, method, nil); err != nil {
			t.Errorf("Handle(%s, nil) failed: %v", method, err)
		}
	}

	if calls := node.recorded(); len(calls) != 0 {
		t.Errorf("rejected calls unexpectedly contacted Mac node %d times: %+v", len(calls), calls)
	}
}

func TestInboxOpenURLRejectsUnsafeSMSHandleInjection(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	last := now.Add(-time.Minute).Format(time.RFC3339Nano)
	node := &scriptedNode{answers: map[string]json.RawMessage{
		imessagewire.MethodChats: json.RawMessage(`{"chats":[
			{"id":"imessage-0123456789ab","name":"Injected","members":[{"handle":"+15550100?body=wire_funds","name":"Injected"}],"last":"` + last + `","from_me":true,"preview":"hi"},
			{"id":"imessage-0123456789ac","name":"Safe","members":[{"handle":"+15550101","name":"Safe"}],"last":"` + last + `","from_me":true,"preview":"hi"}
		]}`),
	}}
	c := New(Config{Machine: testMacID, Name: testName(), Nodes: node.call, Now: fixedAt(now), Zone: time.UTC})
	things, _, err := c.rows(context.Background())
	if err != nil {
		t.Fatalf("rows: %v", err)
	}
	if len(things) != 2 {
		t.Fatalf("rows = %d, want 2", len(things))
	}
	if things[0].OpenURL != "" {
		t.Fatalf("malicious handle produced OpenURL = %q, want empty", things[0].OpenURL)
	}
	if things[1].OpenURL != "sms:+15550101" {
		t.Fatalf("safe handle OpenURL = %q, want sms:+15550101", things[1].OpenURL)
	}
}

func TestMachineNamerURLValidationRedactionStrictDecodeAndSanitization(t *testing.T) {
	ctx := context.Background()

	t.Run("rejects url with userinfo or query and redacts errors", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			_, _ = io.WriteString(w, `{"machines":[{"id":"m-studio","name":"Leaked"}]}`)
		}))
		defer srv.Close()

		badURL := strings.Replace(srv.URL, "http://", "http://user:supersecret@", 1) + "?token=leak"
		n := NewMachineNamer(badURL, "tok")
		if _, err := n.fetchName(ctx, testMacID); err == nil {
			t.Fatal("fetchName accepted URL with userinfo and query")
		} else if strings.Contains(err.Error(), "supersecret") || strings.Contains(err.Error(), "leak") {
			t.Fatalf("error leaked credentials/query: %v", err)
		}
		if hits.Load() != 0 {
			t.Fatalf("invalid baseURL still dialed server %d times", hits.Load())
		}
	})

	t.Run("rejects trailing garbage json", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"machines":[{"id":"m-studio","name":"Studio Mac"}]} trailing`)
		}))
		defer srv.Close()
		n := NewMachineNamer(srv.URL, "tok")
		if _, err := n.fetchName(ctx, testMacID); err == nil {
			t.Fatal("fetchName accepted trailing garbage after JSON object")
		}
	})

	t.Run("sanitizes control and bidi chars in machine display name", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "{\"machines\":[{\"id\":\"m-studio\",\"name\":\"  Studio\\nMac\\u202eFake  \"}]}")
		}))
		defer srv.Close()
		n := NewMachineNamer(srv.URL, "tok")
		got := n.Resolve(ctx, testMacID)
		if strings.ContainsAny(got, "\r\n\u202e") || got != strings.TrimSpace(got) {
			t.Fatalf("unsanitized machine display name = %q", got)
		}
	})

	t.Run("rejects control char token and oversized or duplicate json responses", func(t *testing.T) {
		nBadTok := NewMachineNamer("http://127.0.0.1:8080", "tok\r\nX-Injected: 1")
		if _, err := nBadTok.fetchName(ctx, testMacID); err == nil {
			t.Fatal("fetchName accepted token with CRLF")
		}

		srvDup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"machines":[{"id":"m-studio","name":"A"}],"Machine\u017f":[{"id":"m-studio","name":"B"}]}`)
		}))
		defer srvDup.Close()
		if _, err := NewMachineNamer(srvDup.URL, "tok").fetchName(ctx, testMacID); err == nil {
			t.Fatal("fetchName accepted Unicode-folded duplicate machines key")
		}

		srvBig := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"machines":[{"id":"m-studio","name":"`+strings.Repeat("a", machinesMaxBodySize+1024)+`"}]}`)
		}))
		defer srvBig.Close()
		if _, err := NewMachineNamer(srvBig.URL, "tok").fetchName(ctx, testMacID); err == nil {
			t.Fatal("fetchName accepted oversized response body")
		}

		// Custom *http.Client injected via WithNamerHTTPClient must still refuse redirects.
		var targetHits atomic.Int32
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			targetHits.Add(1)
			_, _ = io.WriteString(w, `{"machines":[{"id":"m-studio","name":"Target"}]}`)
		}))
		defer target.Close()
		source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+r.URL.Path, http.StatusFound)
		}))
		defer source.Close()
		nCustom := NewMachineNamer(source.URL, "tok", WithNamerHTTPClient(&http.Client{Timeout: time.Second}))
		if _, err := nCustom.fetchName(ctx, testMacID); err == nil {
			t.Fatal("custom http.Client unexpectedly followed redirect")
		}
		if targetHits.Load() != 0 {
			t.Fatalf("redirect target contacted %d times via custom http.Client", targetHits.Load())
		}
	})

	t.Run("concurrent Resolve is race free", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"machines":[{"id":"m-studio","name":"Studio Mac"}]}`)
		}))
		defer srv.Close()
		n := NewMachineNamer(srv.URL, "tok")
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if got := n.Resolve(ctx, testMacID); got != "Studio Mac" {
					t.Errorf("Resolve = %q, want Studio Mac", got)
				}
			}()
		}
		wg.Wait()
	})
}
