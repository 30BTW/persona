package healthhost

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type tellTestTransport struct {
	method string
	path   string
	header http.Header
	body   string
	status int
	resp   string
}

func (t *tellTestTransport) ServeInternalHTTP(w http.ResponseWriter, r *http.Request, _, path string, header http.Header) error {
	t.method = r.Method
	t.path = path
	t.header = header.Clone()
	raw, _ := io.ReadAll(r.Body)
	t.body = string(raw)
	if t.status == 0 {
		t.status = http.StatusOK
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(t.status)
	if t.resp != "" {
		_, _ = w.Write([]byte(t.resp))
	}
	return nil
}

func TestClaimedTellsFailClosedWithoutTransport(t *testing.T) {
	if err := NewClaimedTells(nil).MarkExecuted(context.Background(), "tell-1", "exec-1", "conv-1"); err == nil {
		t.Fatal("nil transport must fail closed")
	}
}

func TestClaimedTellsMarkExecutedRequest(t *testing.T) {
	tr := &tellTestTransport{}
	client := NewClaimedTells(tr)
	if err := client.MarkExecuted(context.Background(), "tell-1", "proc-1-2", "conv-1"); err != nil {
		t.Fatalf("MarkExecuted: %v", err)
	}
	if tr.method != http.MethodPost {
		t.Fatalf("method = %q, want POST", tr.method)
	}
	if tr.path != compatInternalPrefix+compatTellExecutedSuffix {
		t.Fatalf("path = %q", tr.path)
	}
	if got := tr.header.Get(compatMarkerHeader); got != "1" {
		t.Fatalf("marker = %q, want 1", got)
	}
	for _, want := range []string{`"tell_id":"tell-1"`, `"execution_id":"proc-1-2"`, `"conversation_id":"conv-1"`} {
		if !strings.Contains(tr.body, want) {
			t.Fatalf("body %q missing %s", tr.body, want)
		}
	}
}

func TestClaimedTellsMapsHTTPError(t *testing.T) {
	tr := &tellTestTransport{status: http.StatusConflict, resp: `{"code":"conflict","error":"invalid state transition"}`}
	err := NewClaimedTells(tr).MarkExecuted(context.Background(), "tell-1", "exec-1", "conv-1")
	var coded *CompatHTTPError
	if !errors.As(err, &coded) {
		t.Fatalf("error = %v, want *CompatHTTPError", err)
	}
	if coded.Status() != http.StatusConflict || coded.code != "conflict" {
		t.Fatalf("coded = %+v", coded)
	}
}
