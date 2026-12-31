package kbcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"pgregory.net/rapid"
)

// fakeDial is a nodeclient.Dialer that records the request and returns a canned answer line.
type fakeDial struct {
	mu   sync.Mutex
	reqs []nodeclient.Request
	line []byte
	err  error
	fn   func(ctx context.Context, req any) ([]byte, error)
}

func (d *fakeDial) dial(ctx context.Context, req any) ([]byte, error) {
	if d.fn != nil {
		return d.fn(ctx, req)
	}
	r := req.(nodeclient.Request)
	d.mu.Lock()
	d.reqs = append(d.reqs, r)
	d.mu.Unlock()
	if d.err != nil {
		return nil, d.err
	}
	return d.line, nil
}

func (d *fakeDial) requests() []nodeclient.Request {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]nodeclient.Request(nil), d.reqs...)
}

func replyLine(t *testing.T, rep kbSockReply) []byte {
	t.Helper()
	b, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	return append(b, '\n')
}

func resultLine(t *testing.T, res kbwire.DocWriteResult) []byte {
	t.Helper()
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	return replyLine(t, kbSockReply{OK: true, Result: raw})
}

func runCLI(t *testing.T, d *fakeDial, stdin io.Reader, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	r := runner{dial: d.dial, readFile: os.ReadFile}
	code := r.run(context.Background(), args, stdin, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestKBCLIHelpAndDispatch(t *testing.T) {
	d := &fakeDial{}
	if code, out, errOut := runCLI(t, d, nil, "-h"); code != exitOK || !strings.Contains(out, kbUsage) || errOut != "" {
		t.Fatalf("kb -h: code=%d out=%q err=%q", code, out, errOut)
	}
	if code, out, errOut := runCLI(t, d, nil, "put-doc", "-h"); code != exitOK ||
		!strings.Contains(out, "--body-file") || !strings.Contains(out, "Exit codes") || errOut != "" {
		t.Fatalf("kb put-doc -h: code=%d out=%q err=%q", code, out, errOut)
	}
	if code, _, _ := runCLI(t, d, nil); code != exitUsage {
		t.Fatalf("kb with no args: code=%d want 2", code)
	}
	if code, _, errOut := runCLI(t, d, nil, "bogus"); code != exitUsage || !strings.Contains(errOut, `unknown subcommand "bogus"`) {
		t.Fatalf("kb bogus: code=%d err=%q", code, errOut)
	}
	if code, _, errOut := runCLI(t, d, nil, "--nope"); code != exitUsage || !strings.Contains(errOut, "unknown option") {
		t.Fatalf("kb --nope: code=%d err=%q", code, errOut)
	}
	if len(d.requests()) != 0 {
		t.Fatalf("help/dispatch mistakes must not dial the node: %+v", d.requests())
	}
}

func TestKBCLIValidation(t *testing.T) {
	longTitle := strings.Repeat("t", kbwire.DocWriteMaxTitleRunes+1)
	longBody := strings.Repeat("b", kbwire.DocWriteMaxBodyBytes+1)
	tooManyTags := strings.Repeat("tag,", kbwire.DocWriteMaxTags+1)
	cases := []struct {
		name string
		args []string
	}{
		{"no flags", []string{"put-doc"}},
		{"missing title", []string{"put-doc", "--id", "doc-1", "--body", "body"}},
		{"missing body", []string{"put-doc", "--id", "doc-1", "--title", "T"}},
		{"empty id", []string{"put-doc", "--id", "", "--title", "T", "--body", "B"}},
		{"traversal id", []string{"put-doc", "--id", "../escape", "--title", "T", "--body", "B"}},
		{"double dot id", []string{"put-doc", "--id", "a..b", "--title", "T", "--body", "B"}},
		{"separator edge id", []string{"put-doc", "--id", "-bad", "--title", "T", "--body", "B"}},
		{"title too long", []string{"put-doc", "--id", "doc-1", "--title", longTitle, "--body", "B"}},
		{"body too large", []string{"put-doc", "--id", "doc-1", "--title", "T", "--body", longBody}},
		{"bad category", []string{"put-doc", "--id", "doc-1", "--title", "T", "--body", "B", "--category", "bad cat"}},
		{"too many tags", []string{"put-doc", "--id", "doc-1", "--title", "T", "--body", "B", "--tags", tooManyTags}},
		{"bad at", []string{"put-doc", "--id", "doc-1", "--title", "T", "--body", "B", "--at", "2026/11/30"}},
		{"negative revision", []string{"put-doc", "--id", "doc-1", "--title", "T", "--body", "B", "--expected-revision", "-1"}},
		{"body and body-file", []string{"put-doc", "--id", "doc-1", "--title", "T", "--body", "x", "--body-file", "/tmp/whatever"}},
		{"unknown flag", []string{"put-doc", "--id", "doc-1", "--title", "T", "--body", "B", "--bogus"}},
		{"positional args", []string{"put-doc", "extra"}},
		{"bad input json", []string{"put-doc", "--input-json", "/nonexistent/kb-input.json"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := &fakeDial{}
			code, _, errOut := runCLI(t, d, strings.NewReader(""), tc.args...)
			if code != exitUsage {
				t.Fatalf("code=%d want %d; stderr=%s", code, exitUsage, errOut)
			}
			if len(d.requests()) != 0 {
				t.Fatalf("validation failure must not dial: %+v", d.requests())
			}
		})
	}
}

func TestKBCLIBodyFileAndStdin(t *testing.T) {
	dir := t.TempDir()
	bodyPath := filepath.Join(dir, "summary.md")
	if err := os.WriteFile(bodyPath, []byte("# Synthetic monthly summary\n\nAggregated figures only."), 0o600); err != nil {
		t.Fatal(err)
	}
	d := &fakeDial{line: resultLine(t, kbwire.DocWriteResult{ID: "finance-monthly-2026-11", Revision: 1, Created: true})}
	code, out, errOut := runCLI(t, d, nil, "put-doc",
		"--id", "finance-monthly-2026-11", "--title", "Finance Monthly 2026-11",
		"--body-file", bodyPath, "--category", "finance", "--json")
	if code != exitOK {
		t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
	}
	reqs := d.requests()
	if len(reqs) != 1 || reqs[0].Kind != nodeclient.KBPutDocKind {
		t.Fatalf("requests=%+v", reqs)
	}
	var w kbwire.DocWrite
	if err := json.Unmarshal(reqs[0].Input, &w); err != nil {
		t.Fatal(err)
	}
	if w.Body != "# Synthetic monthly summary\n\nAggregated figures only." || w.Category != "finance" {
		t.Fatalf("payload = %+v", w)
	}

	// --body-file - reads the body from stdin.
	d2 := &fakeDial{line: resultLine(t, kbwire.DocWriteResult{ID: "health-weekly-w49", Revision: 1, Created: true})}
	code, _, errOut = runCLI(t, d2, strings.NewReader("synthetic health summary body"), "put-doc",
		"--id", "health-weekly-w49", "--title", "Health Weekly W49", "--body-file", "-", "--category", "health")
	if code != exitOK {
		t.Fatalf("stdin body: code=%d err=%q", code, errOut)
	}
	var w2 kbwire.DocWrite
	if err := json.Unmarshal(d2.requests()[0].Input, &w2); err != nil {
		t.Fatal(err)
	}
	if w2.Body != "synthetic health summary body" || w2.Category != "health" {
		t.Fatalf("stdin payload = %+v", w2)
	}
}

func TestKBCLISuccessOutputsAndPayload(t *testing.T) {
	d := &fakeDial{line: resultLine(t, kbwire.DocWriteResult{
		ID: "finance-collection-status", Revision: 1, Created: true, Sensitive: true, Category: "finance",
	})}
	code, out, errOut := runCLI(t, d, nil, "put-doc",
		"--id", "finance-collection-status", "--title", "Collection Status",
		"--body", "status body", "--category", "Finance", // uppercase is normalized to the canonical slug
		"--tags", "finance,bills", "--tags", "auto-sync",
		"--projects", "bills", "--sensitive=false",
		"--at", "2026-12-05T12:34:42Z", "--json")
	if code != exitOK || errOut != "" {
		t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
	}
	var res kbwire.DocWriteResult
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &res); err != nil || !res.Created || !res.Sensitive {
		t.Fatalf("json output = %q err=%v", out, err)
	}
	var w kbwire.DocWrite
	if err := json.Unmarshal(d.requests()[0].Input, &w); err != nil {
		t.Fatal(err)
	}
	if w.Category != "finance" {
		t.Errorf("category not normalized: %q", w.Category)
	}
	if got := strings.Join(w.Tags, ","); got != "finance,bills,auto-sync" {
		t.Errorf("tags = %v", w.Tags)
	}
	if len(w.Projects) != 1 || w.Projects[0] != "bills" {
		t.Errorf("projects = %v", w.Projects)
	}
	if w.Sensitive {
		t.Errorf("--sensitive=false must override; the manager forces sensitivity from the category")
	}
	if w.At.IsZero() || w.At.Format(time.RFC3339) != "2026-12-05T12:34:42Z" {
		t.Errorf("at = %v", w.At)
	}

	// Human output for created / unchanged / updated states.
	for _, tc := range []struct {
		res  kbwire.DocWriteResult
		want string
	}{
		{kbwire.DocWriteResult{ID: "d1", Revision: 1, Created: true}, "(created)"},
		{kbwire.DocWriteResult{ID: "d1", Revision: 1, Unchanged: true}, "(unchanged)"},
		{kbwire.DocWriteResult{ID: "d1", Revision: 2}, "(updated)"},
	} {
		hd := &fakeDial{line: resultLine(t, tc.res)}
		code, out, errOut := runCLI(t, hd, nil, "put-doc", "--id", "d1", "--title", "T", "--body", "B")
		if code != exitOK || !strings.Contains(out, tc.want) || errOut != "" {
			t.Fatalf("human %+v: code=%d out=%q err=%q", tc.res, code, out, errOut)
		}
	}
}

func TestKBCLIInputJSONAndOverride(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "doc.json")
	payload := `{
		"id": "finance-monthly-2026-10",
		"title": "Old Title",
		"summary": "from feed",
		"body": "feed body",
		"category": "finance",
		"tags": ["finance"],
		"projects": ["bills"],
		"at": "2026-10-31T23:59:59Z"
	}`
	if err := os.WriteFile(in, []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	d := &fakeDial{line: resultLine(t, kbwire.DocWriteResult{ID: "finance-monthly-2026-10", Revision: 1, Created: true})}
	code, _, errOut := runCLI(t, d, nil, "put-doc", "--input-json", in, "--title", "New Title")
	if code != exitOK {
		t.Fatalf("input-json: code=%d err=%q", code, errOut)
	}
	var w kbwire.DocWrite
	if err := json.Unmarshal(d.requests()[0].Input, &w); err != nil {
		t.Fatal(err)
	}
	if w.Title != "New Title" || w.Body != "feed body" || w.Category != "finance" || len(w.Projects) != 1 {
		t.Fatalf("merge payload = %+v", w)
	}

	// --input-json - reads the structured feed from stdin.
	d2 := &fakeDial{line: resultLine(t, kbwire.DocWriteResult{ID: "health-w49", Revision: 1, Created: true})}
	code, _, errOut = runCLI(t, d2, strings.NewReader(`{"id":"health-w49","title":"H","body":"hb","category":"health"}`),
		"put-doc", "--input-json", "-")
	if code != exitOK {
		t.Fatalf("input-json stdin: code=%d err=%q", code, errOut)
	}
	var w2 kbwire.DocWrite
	_ = json.Unmarshal(d2.requests()[0].Input, &w2)
	if w2.ID != "health-w49" || w2.Category != "health" {
		t.Fatalf("stdin feed payload = %+v", w2)
	}

	// Strict decoding rejects unknown fields in the feed.
	bad := filepath.Join(dir, "bad.json")
	_ = os.WriteFile(bad, []byte(`{"id":"x","title":"T","body":"B","mystery":1}`), 0o600)
	d3 := &fakeDial{}
	if code, _, _ := runCLI(t, d3, nil, "put-doc", "--input-json", bad); code != exitUsage {
		t.Fatalf("unknown feed field: code=%d want 2", code)
	}
}

func TestKBCLIErrorMapping(t *testing.T) {
	cases := []struct {
		name     string
		dial     *fakeDial
		args     []string
		stdin    io.Reader
		wantCode int
		wantErr  string
		jsonErr  bool
	}{
		{
			name:     "no node socket",
			dial:     &fakeDial{err: nodeclient.ErrNoNode},
			args:     []string{"put-doc", "--id", "d1", "--title", "T", "--body", "B"},
			wantCode: exitUnavailable, wantErr: "node",
		},
		{
			name:     "transport failure",
			dial:     &fakeDial{err: errors.New("dial unix /tmp/node.sock: connect: connection refused")},
			args:     []string{"put-doc", "--id", "d1", "--title", "T", "--body", "B"},
			wantCode: exitUnavailable, wantErr: "local Persona node",
		},
		{
			name: "cross writer denied",
			dial: &fakeDial{line: replyLine(t, kbSockReply{
				OK: false, Code: assistantwire.CodeKBNotWriter, Error: kbwire.ErrNotDocWriter.Error()})},
			args:     []string{"put-doc", "--id", "d1", "--title", "T", "--body", "B"},
			wantCode: exitFailed, wantErr: "not the caller's own",
		},
		{
			name: "server invalid params maps to usage",
			dial: &fakeDial{line: replyLine(t, kbSockReply{
				OK: false, Code: bus.CodeInvalidParams, Error: "kb.cli_put_doc: invalid document"})},
			args:     []string{"put-doc", "--id", "d1", "--title", "T", "--body", "B"},
			wantCode: exitUsage, wantErr: "invalid document",
		},
		{
			name: "kb read only is unavailable",
			dial: &fakeDial{line: replyLine(t, kbSockReply{
				OK: false, Code: assistantwire.CodeKBReadOnly, Error: "knowledge base is read-only"})},
			args:     []string{"put-doc", "--id", "d1", "--title", "T", "--body", "B"},
			wantCode: exitUnavailable, wantErr: "read-only",
		},
		{
			name:     "legacy unknown kind",
			dial:     &fakeDial{line: []byte(`{"error":"unknown kind"}` + "\n")},
			args:     []string{"put-doc", "--id", "d1", "--title", "T", "--body", "B"},
			wantCode: exitUnavailable, wantErr: "unknown kind",
		},
		{
			name:     "garbage answer",
			dial:     &fakeDial{line: []byte("not json\n")},
			args:     []string{"put-doc", "--id", "d1", "--title", "T", "--body", "B"},
			wantCode: exitUnavailable, wantErr: "bad answer",
		},
		{
			name: "json error line",
			dial: &fakeDial{line: replyLine(t, kbSockReply{
				OK: false, Code: assistantwire.CodeKBConflict, Error: "document revision conflict"})},
			args:     []string{"put-doc", "--id", "d1", "--title", "T", "--body", "B", "--json"},
			wantCode: exitFailed, wantErr: `"code":"conflict"`, jsonErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, out, errOut := runCLI(t, tc.dial, tc.stdin, tc.args...)
			if code != tc.wantCode {
				t.Fatalf("code=%d want %d; stdout=%q stderr=%q", code, tc.wantCode, out, errOut)
			}
			if !strings.Contains(errOut, tc.wantErr) {
				t.Fatalf("stderr %q does not contain %q", errOut, tc.wantErr)
			}
			if tc.jsonErr && !strings.Contains(errOut, `"ok":false`) {
				t.Fatalf("json error expected in stderr: %q", errOut)
			}
		})
	}
}

func TestKBCLIInterrupted(t *testing.T) {
	d := &fakeDial{fn: func(ctx context.Context, _ any) ([]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var stdout, stderr bytes.Buffer
	r := runner{dial: d.dial, readFile: os.ReadFile}
	code := r.run(ctx, []string{"put-doc", "--id", "d1", "--title", "T", "--body", "B"}, strings.NewReader(""), &stdout, &stderr)
	if code != exitInterrupted {
		t.Fatalf("code=%d want %d stderr=%q", code, exitInterrupted, stderr.String())
	}
}

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

func TestKBCLICallKBNodeRejectsMalformedEnvelopes(t *testing.T) {
	for _, tc := range []struct {
		name string
		line string
	}{
		{"null", "null\n"},
		{"empty object", "{}\n"},
		{"missing ok without error", `{"result":{"id":"d1","revision":1}}` + "\n"},
		{"array", "[]\n"},
		{"trailing token", `{"ok":true,"result":{"id":"d1","revision":1}} {}` + "\n"},
		{"non-json whitespace prefix", "\v{\"ok\":true}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &fakeDial{line: []byte(tc.line)}
			code, out, errOut := runCLI(t, d, nil, "put-doc", "--id", "d1", "--title", "T", "--body", "B")
			if code != exitUnavailable || out != "" || !strings.Contains(errOut, "bad answer") {
				t.Fatalf("line=%q: code=%d want %d stdout=%q stderr=%q", tc.line, code, exitUnavailable, out, errOut)
			}
		})
	}
}

func TestKBCLIPutDocRejectsNullOrIncompleteResult(t *testing.T) {
	for _, tc := range []struct {
		name string
		line string
	}{
		{"missing result", `{"ok":true}` + "\n"},
		{"null result", `{"ok":true,"result":null}` + "\n"},
		{"empty object result", `{"ok":true,"result":{}}` + "\n"},
		{"zero revision", `{"ok":true,"result":{"id":"d1","revision":0}}` + "\n"},
		{"invalid id", `{"ok":true,"result":{"id":"../bad","revision":1}}` + "\n"},
		{"array result", `{"ok":true,"result":[]}` + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &fakeDial{line: []byte(tc.line)}
			code, out, errOut := runCLI(t, d, nil, "put-doc", "--id", "d1", "--title", "T", "--body", "B")
			if code != exitFailed || out != "" || !strings.Contains(errOut, "bad result") {
				t.Fatalf("line=%q: code=%d want %d stdout=%q stderr=%q", tc.line, code, exitFailed, out, errOut)
			}
		})
	}
}

func TestKBCLIPutDocJSONErrorConsistency(t *testing.T) {
	checkJSONErr := func(t *testing.T, errOut, wantCode string) {
		t.Helper()
		var payload struct {
			OK    *bool  `json:"ok"`
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(errOut)), &payload); err != nil {
			t.Fatalf("stderr is not valid JSON: %q (%v)", errOut, err)
		}
		if payload.OK == nil || *payload.OK || payload.Code != wantCode || payload.Error == "" {
			t.Fatalf("json error = %+v, want ok=false code=%q non-empty error", payload, wantCode)
		}
	}

	t.Run("flag parse error", func(t *testing.T) {
		d := &fakeDial{}
		code, out, errOut := runCLI(t, d, nil, "put-doc", "--json", "--expected-revision", "invalid")
		if code != exitUsage || out != "" || len(d.requests()) != 0 {
			t.Fatalf("code=%d out=%q err=%q reqs=%d", code, out, errOut, len(d.requests()))
		}
		checkJSONErr(t, errOut, bus.CodeInvalidParams)
	})

	t.Run("unexpected positional arg", func(t *testing.T) {
		d := &fakeDial{}
		code, out, errOut := runCLI(t, d, nil, "put-doc", "--json", "extra")
		if code != exitUsage || out != "" || len(d.requests()) != 0 {
			t.Fatalf("code=%d out=%q err=%q reqs=%d", code, out, errOut, len(d.requests()))
		}
		checkJSONErr(t, errOut, bus.CodeInvalidParams)
	})

	t.Run("validation", func(t *testing.T) {
		d := &fakeDial{}
		code, out, errOut := runCLI(t, d, nil, "put-doc", "--id", "../bad", "--title", "T", "--body", "B", "--json")
		if code != exitUsage || out != "" {
			t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
		}
		checkJSONErr(t, errOut, bus.CodeInvalidParams)
	})

	t.Run("unavailable", func(t *testing.T) {
		d := &fakeDial{err: nodeclient.ErrNoNode}
		code, out, errOut := runCLI(t, d, nil, "put-doc", "--id", "d1", "--title", "T", "--body", "B", "--json")
		if code != exitUnavailable || out != "" {
			t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
		}
		checkJSONErr(t, errOut, "unavailable")
	})

	t.Run("bad result", func(t *testing.T) {
		d := &fakeDial{line: []byte(`{"ok":true,"result":null}` + "\n")}
		code, out, errOut := runCLI(t, d, nil, "put-doc", "--id", "d1", "--title", "T", "--body", "B", "--json")
		if code != exitFailed || out != "" {
			t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
		}
		checkJSONErr(t, errOut, "failed")
	})

	t.Run("interrupted", func(t *testing.T) {
		d := &fakeDial{fn: func(ctx context.Context, _ any) ([]byte, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var stdout, stderr bytes.Buffer
		r := runner{dial: d.dial}
		code := r.run(ctx, []string{"put-doc", "--id", "d1", "--title", "T", "--body", "B", "--json"}, nil, &stdout, &stderr)
		if code != exitInterrupted || stdout.Len() != 0 {
			t.Fatalf("code=%d out=%q err=%q", code, stdout.String(), stderr.String())
		}
		checkJSONErr(t, stderr.String(), "interrupted")
	})
}

func TestKBCLIInputJSONStrictAndBoundedReads(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		name    string
		content string
	}{
		{"null", "null"},
		{"array", "[]"},
		{"number", "42"},
		{"empty", "   "},
		{"trailing object", `{"id":"d1","title":"T","body":"B"} {}`},
		{"invalid utf8", "{\"id\":\"d1\",\"title\":\"T\",\"body\":\"bad\xffbyte\"}"},
	} {
		t.Run("input_json_"+tc.name, func(t *testing.T) {
			p := filepath.Join(dir, tc.name+".json")
			if err := os.WriteFile(p, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			d := &fakeDial{}
			code, _, _ := runCLI(t, d, nil, "put-doc", "--input-json", p, "--id", "d1", "--title", "T", "--body", "B")
			if code != exitUsage || len(d.requests()) != 0 {
				t.Fatalf("content=%q: code=%d reqs=%d", tc.content, code, len(d.requests()))
			}
		})
	}

	// Explicit empty path flags must fail instead of being silently ignored.
	for _, args := range [][]string{
		{"put-doc", "--input-json", "", "--id", "d1", "--title", "T", "--body", "B"},
		{"put-doc", "--body-file", "", "--id", "d1", "--title", "T"},
	} {
		d := &fakeDial{}
		if code, _, _ := runCLI(t, d, nil, args...); code != exitUsage || len(d.requests()) != 0 {
			t.Fatalf("args=%v: code=%d want %d", args, code, exitUsage)
		}
	}

	// Nil stdin with "-" must fail closed without panicking.
	d := &fakeDial{}
	if code, _, _ := runCLI(t, d, nil, "put-doc", "--id", "d1", "--title", "T", "--body-file", "-"); code != exitUsage {
		t.Fatalf("nil stdin body-file: code=%d want %d", code, exitUsage)
	}
	if code, _, _ := runCLI(t, d, nil, "put-doc", "--input-json", "-"); code != exitUsage {
		t.Fatalf("nil stdin input-json: code=%d want %d", code, exitUsage)
	}

	// Default bounded file reader rejects directories and files larger than limit without slurping.
	r := runner{dial: d.dial}
	if _, err := r.readBytes(dir, nil, 16); err == nil {
		t.Fatal("readBytes(dir) succeeded; want error")
	}
	bigFile := filepath.Join(dir, "big.txt")
	if err := os.WriteFile(bigFile, bytes.Repeat([]byte("x"), 64), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.readBytes(bigFile, nil, 17); err == nil {
		t.Fatal("readBytes(oversized file) succeeded; want error")
	}
	exactFile := filepath.Join(dir, "exact.txt")
	if err := os.WriteFile(exactFile, bytes.Repeat([]byte("y"), 16), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := r.readBytes(exactFile, nil, 17); err != nil || len(got) != 16 {
		t.Fatalf("readBytes(exact limit) = len %d, %v; want 16, nil", len(got), err)
	}
}

func TestKBCLIWriteErrorsAndNilStreams(t *testing.T) {
	d := &fakeDial{line: resultLine(t, kbwire.DocWriteResult{ID: "d1", Revision: 1, Created: true})}
	r := runner{dial: d.dial}
	for _, extra := range [][]string{nil, {"--json"}} {
		var stderr bytes.Buffer
		args := append([]string{"put-doc", "--id", "d1", "--title", "T", "--body", "B"}, extra...)
		code := r.run(context.Background(), args, nil, failingWriter{err: errors.New("broken pipe")}, &stderr)
		if code != exitFailed || stderr.Len() == 0 {
			t.Fatalf("args=%v: code=%d stderr=%q, want exitFailed", args, code, stderr.String())
		}
	}

	// Nil ctx/stdout/stderr must not panic.
	var nilCtx context.Context
	code := r.run(nilCtx, []string{"put-doc", "--id", "d1", "--title", "T", "--body", "B"}, nil, nil, nil)
	if code != exitOK {
		t.Fatalf("nil ctx/streams: code=%d want %d", code, exitOK)
	}
}

func TestKBCLICallKBNodeEnvelopeProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		kind := rapid.IntRange(0, 4).Draw(rt, "kind")
		var line []byte
		switch kind {
		case 0: // valid ok=true/false envelope
			okVal := rapid.Bool().Draw(rt, "ok")
			msg := rapid.StringMatching(`[a-z0-9 _-]{0,20}`).Draw(rt, "msg")
			b, _ := json.Marshal(kbSockReply{OK: okVal, Error: msg, Result: json.RawMessage(`{"id":"d1","revision":1}`)})
			line = b
		case 1: // legacy error without ok
			msg := rapid.StringMatching(`[a-z0-9 _-]{1,20}`).Draw(rt, "err")
			b, _ := json.Marshal(map[string]string{"error": msg})
			line = b
		case 2: // missing ok and empty/missing error
			line = []byte(rapid.SampledFrom([]string{`{}`, `{"code":"x"}`, `{"result":{}}`, `{"error":""}`}).Draw(rt, "badObj"))
		case 3: // non-object JSON
			line = []byte(rapid.SampledFrom([]string{`null`, `[]`, `123`, `"hi"`, `true`}).Draw(rt, "nonObj"))
		case 4: // trailing garbage after valid object
			line = []byte(`{"ok":true} ` + rapid.SampledFrom([]string{`{}`, `null`, `1`, `junk`}).Draw(rt, "trail"))
		}
		d := &fakeDial{line: line}
		rep, err := callKBNode(context.Background(), d.dial, nodeclient.KBPutDocKind, json.RawMessage(`{}`))
		switch kind {
		case 0:
			if err != nil {
				rt.Fatalf("valid envelope %q failed: %v", line, err)
			}
		case 1:
			if err != nil || rep.OK || rep.Code != "unavailable" || rep.Error == "" {
				rt.Fatalf("legacy envelope %q = (%+v, %v)", line, rep, err)
			}
		default:
			if err == nil {
				rt.Fatalf("malformed envelope %q unexpectedly succeeded: %+v", line, rep)
			}
		}
	})
}
