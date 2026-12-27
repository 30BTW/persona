package t3code

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/agentjson"
	"pgregory.net/rapid"
)

func TestT3CodeMCPSSEContentTypeCaseAndUTF8BOM(t *testing.T) {
	var callNum atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := callNum.Add(1)
		switch n {
		case 1:
			w.Header().Set("Content-Type", " Text/Event-Stream; charset=utf-8")
			_, _ = w.Write([]byte("\xef\xbb\xbfdata: {\"jsonrpc\":\"2.0\",\"id\":\"persona-1\",\"result\":{\"structuredContent\":{\"ok\":true}}}\n\n"))
		default:
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = w.Write([]byte("\xef\xbb\xbf{\"jsonrpc\":\"2.0\",\"id\":\"persona-2\",\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"\ufeff{\\\"ok\\\":true}\"}]}}"))
		}
	}))
	defer srv.Close()

	m := newT3CodeMCP(srv.URL, "tok")
	var out struct {
		OK bool `json:"ok"`
	}
	if err := m.call(context.Background(), "t3_test", agentjson.Object{}, &out); err != nil || !out.OK {
		t.Fatalf("SSE mixed-case + BOM call = (%+v, %v), want ok=true", out, err)
	}
	out.OK = false
	if err := m.call(context.Background(), "t3_test", agentjson.Object{}, &out); err != nil || !out.OK {
		t.Fatalf("JSON BOM call = (%+v, %v), want ok=true", out, err)
	}
}

func TestT3CodeMCPNullIDNotificationAndNestedRequestDepth(t *testing.T) {
	t.Run("null_id_notification_not_replied", func(t *testing.T) {
		var posts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			posts.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(
				"data: {\"jsonrpc\":\"2.0\",\"id\":null,\"method\":\"notifications/progress\",\"params\":{}}\n\n" +
					"data: {\"jsonrpc\":\"2.0\",\"id\":\"persona-1\",\"result\":{}}\n\n",
			))
		}))
		defer srv.Close()

		m := newT3CodeMCP(srv.URL, "tok")
		if _, err := m.request(context.Background(), "tools/list", agentjson.Object{}); err != nil {
			t.Fatalf("request failed: %v", err)
		}
		if got := posts.Load(); got != 1 {
			t.Fatalf("POST count = %d, want 1 (id:null notification must not trigger reply POST)", got)
		}
	})

	t.Run("nested_server_ping_recursion_bounded", func(t *testing.T) {
		var posts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := posts.Add(1)
			if n > 20 {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if n == 1 {
				_, _ = w.Write([]byte(`[{"jsonrpc":"2.0","id":"srv-1","method":"ping"},{"jsonrpc":"2.0","id":"persona-1","result":{}}]`))
				return
			}
			// Pathological server replies to every ping answer with another ping.
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":"srv-next","method":"ping"}`))
		}))
		defer srv.Close()

		m := newT3CodeMCP(srv.URL, "tok")
		if _, err := m.request(context.Background(), "tools/list", agentjson.Object{}); err != nil {
			t.Fatalf("request failed: %v", err)
		}
		if got := posts.Load(); got > 10 {
			t.Fatalf("POST count = %d, want bounded nested server-request replies <= 10", got)
		}
	})
}

func TestT3CodeMCPUnicodeEscapedIDAndStructuredIsErrorFallback(t *testing.T) {
	var callNum atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := callNum.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch n {
		case 1:
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":"persona\u002d1","result":{"ok":true}}`))
		default:
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":"persona-2","result":{"isError":true,"structuredContent":{"code":"runtime_mode_escalation_denied","message":"need full access"},"content":[]}}`))
		}
	}))
	defer srv.Close()

	m := newT3CodeMCP(srv.URL, "tok")
	res, err := m.request(context.Background(), "tools/list", agentjson.Object{})
	if err != nil {
		t.Fatalf("unicode-escaped ID request failed: %v", err)
	}
	var obj map[string]bool
	if err := json.Unmarshal(res, &obj); err != nil || !obj["ok"] {
		t.Fatalf("unexpected result %s (%v)", res, err)
	}

	err = m.call(context.Background(), "t3_thread_update", agentjson.Object{}, nil)
	var te *t3codeToolError
	if !errors.As(err, &te) {
		t.Fatalf("call error = %T (%v), want *t3codeToolError", err, err)
	}
	if te.Code != "runtime_mode_escalation_denied" || te.Message != "need full access" {
		t.Fatalf("toolError = %+v, want code=runtime_mode_escalation_denied message='need full access'", te)
	}
}

func TestT3CodeMCPToolTakesStopsOnCyclicCursor(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		id := "persona-" + string(rune('0'+n))
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":"` + id + `","result":{"tools":[],"nextCursor":"cursor-loop"}}`))
	}))
	defer srv.Close()

	m := newT3CodeMCP(srv.URL, "tok")
	if m.toolTakes(context.Background(), "t3_missing", "title") {
		t.Fatal("toolTakes returned true for missing tool")
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("toolTakes made %d requests on cyclic cursor, want 2 (initial + first repeat detection)", got)
	}
}

func TestRapidT3CodeStreamPayloadsBOMAndEventEquivalence(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nEvents := rapid.IntRange(1, 6).Draw(rt, "nEvents")
		eol := rapid.SampledFrom([]string{"\n", "\r\n"}).Draw(rt, "eol")
		var stream strings.Builder
		var want [][]byte
		for range nEvents {
			if rapid.Bool().Draw(rt, "comment") {
				stream.WriteString(": keepalive" + eol)
			}
			nLines := rapid.IntRange(1, 3).Draw(rt, "nLines")
			var parts []string
			for range nLines {
				tok := rapid.SampledFrom([]string{`{"a":1}`, `{"b":"x"}`, `hello`, ``}).Draw(rt, "line")
				parts = append(parts, tok)
				if rapid.Bool().Draw(rt, "spaceAfterColon") {
					stream.WriteString("data: " + tok + eol)
				} else {
					stream.WriteString("data:" + tok + eol)
				}
			}
			stream.WriteString(eol)
			want = append(want, []byte(strings.Join(parts, "\n")))
		}
		plain, err := t3codeStreamPayloads(strings.NewReader(stream.String()))
		if err != nil {
			rt.Fatalf("plain t3codeStreamPayloads error: %v", err)
		}
		bom, err := t3codeStreamPayloads(strings.NewReader("\xef\xbb\xbf" + stream.String()))
		if err != nil {
			rt.Fatalf("BOM t3codeStreamPayloads error: %v", err)
		}
		if len(plain) != len(want) || len(bom) != len(want) {
			rt.Fatalf("len mismatch: plain=%d bom=%d want=%d", len(plain), len(bom), len(want))
		}
		for i := range want {
			if !bytes.Equal(plain[i], want[i]) || !bytes.Equal(bom[i], want[i]) {
				rt.Fatalf("event %d mismatch: plain=%q bom=%q want=%q", i, plain[i], bom[i], want[i])
			}
		}
	})
}
