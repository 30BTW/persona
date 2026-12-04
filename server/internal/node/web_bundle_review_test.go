package node

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extwire"
)

func TestWebBundleReviewRequiresIsolatedStructuredCompletion(t *testing.T) {
	id := string(extwire.WebBundleReviewSessionID([10]byte{1}))
	init := fmt.Sprintf(`{"type":"system","subtype":"init","session_id":%q,"tools":["StructuredOutput"],"mcp_servers":[],"skills":[]}`, id)
	pass := fmt.Sprintf(`{"type":"result","subtype":"success","session_id":%q,"is_error":false,"stop_reason":"tool_use","structured_output":{"verdict":"PASS","summary":"Reviewed the sealed files.","findings":[]}}`, id)
	for _, c := range []struct {
		name, stream string
		verdict      extwire.WebBundleVerdict
		failure      extwire.WebBundleReviewFailure
	}{
		{"pass", init + "\n" + pass, extwire.WebBundlePass, ""},
		{"high risk", init + "\n" + strings.Replace(pass, `"PASS"`, `"HIGH_RISK"`, 1), extwire.WebBundleHighRisk, ""},
		{"model incomplete", init + "\n" + strings.Replace(pass, `"PASS"`, `"INCOMPLETE"`, 1), extwire.WebBundleIncomplete, ""},
		{"chat text", init + "\n" + fmt.Sprintf(`{"type":"assistant","session_id":%q,"message":{"content":[{"type":"text","text":%q}]}}`, id, pass), extwire.WebBundleIncomplete, extwire.ReviewTruncated},
		{"without init", pass, extwire.WebBundleIncomplete, extwire.ReviewIsolation},
		{"unexpected tool", strings.Replace(init, `"StructuredOutput"`, `"StructuredOutput","Bash"`, 1) + "\n" + pass, extwire.WebBundleIncomplete, extwire.ReviewIsolation},
		{"loaded MCP", strings.Replace(init, `"mcp_servers":[]`, `"mcp_servers":[{"name":"addon"}]`, 1) + "\n" + pass, extwire.WebBundleIncomplete, extwire.ReviewIsolation},
		{"loaded plugin", strings.TrimSuffix(init, "}") + `,"plugins":[{"path":"/fixture/plugin"}]}` + "\n" + pass, extwire.WebBundleIncomplete, extwire.ReviewIsolation},
		{"unexpected tool in turn", init + "\n" + fmt.Sprintf(`{"type":"assistant","session_id":%q,"message":{"content":[{"type":"tool_use","name":"Agent"}]}}`, id) + "\n" + pass, extwire.WebBundleIncomplete, extwire.ReviewIsolation},
		{"other session", init + "\n" + strings.Replace(pass, id, "different-session", 1), extwire.WebBundleIncomplete, extwire.ReviewTruncated},
		{"truncated", init + "\n" + pass[:len(pass)-1], extwire.WebBundleIncomplete, extwire.ReviewTruncated},
		{"token limit", init + "\n" + strings.Replace(pass, `"tool_use"`, `"max_tokens"`, 1), extwire.WebBundleIncomplete, extwire.ReviewTruncated},
		{"duplicate result", init + "\n" + pass + "\n" + pass, extwire.WebBundleIncomplete, extwire.ReviewTruncated},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := decodeWebBundleReview([]byte(c.stream), id)
			if got.Verdict != c.verdict || got.Failure != c.failure {
				t.Fatalf("got %+v, want %s/%s", got, c.verdict, c.failure)
			}
		})
	}
}

func TestWebBundleReviewNodeDoesNotExposeOrResumeItsSession(t *testing.T) {
	n := &Node{}
	id := string(extwire.WebBundleReviewSessionID([10]byte{10}))
	arg := func(key string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{%q:%q,"text":"hello"}`, key, id))
	}
	for _, c := range []struct{ method, key string }{
		{"assistant.send", "session_id"}, {"assistant.send", "new_session_id"},
		{"session.send", "session_id"}, {"session.start", "resume_session_id"},
	} {
		if _, err := n.handleMethod(context.Background(), c.method, arg(c.key)); err != errWebBundleReviewSession {
			t.Fatalf("%s with %s: %v", c.method, c.key, err)
		}
	}
	args := webBundleReviewArgs(id, "en")
	for _, flag := range []string{"--bare", "--strict-mcp-config", "--no-session-persistence", "--disable-slash-commands", "--json-schema"} {
		if !hasArg(args, flag) {
			t.Fatalf("restricted launcher missing %s", flag)
		}
	}
	if !hasArg(args, "--tools") || argAfter(args, "--tools") != "" || argAfter(args, "--session-id") != id {
		t.Fatal("wrong tool surface or native session ID")
	}
}

func TestWebBundleReviewInputIsUntrustedAndUnsupportedLauncherFailsClosed(t *testing.T) {
	s := extwire.PageSnapshot{
		Identity: extwire.PageSnapshotIdentity{PageSnapshotRef: extwire.PageSnapshotRef{
			Owner: "fixture-owner", Manager: "assistant", ExtensionID: "example", PageID: "page",
		}, InstallID: "fixture-install"},
		Digest: extwire.PageDigest(strings.Repeat("a", 64)), Tier: extwire.WebBundleStatic, Entry: "index.html",
		Files:    []extwire.PageSnapshotFile{{Path: "index.html", SHA256: "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824", Bytes: 5}},
		Contents: map[string][]byte{"index.html": []byte("hello")}, ActionContract: extwire.NewPageActionContract(nil),
		StaticScanSummary: extwire.StaticScanSummary{Findings: []string{`<tag>untrusted & quoted</tag>`}},
	}
	data := webBundleReviewData(s)
	if !json.Valid(data) || !bytes.Contains(data, []byte(`"encoding":"utf-8","data":"hello"`)) || bytes.Contains(data, []byte(`<tag>`)) {
		t.Fatalf("review data changed, escaped incorrectly or lost files: %s", data)
	}
	n := &Node{home: t.TempDir()}
	b := extwire.WebBundleReviewBinding{Identity: s.Identity, ActivationID: "active", Digest: s.Digest, JobID: "job",
		MachineID: "fixture-computer", SessionID: extwire.WebBundleReviewSessionID([10]byte{2}), RunID: "run"}
	req := extwire.WebBundleNodeReview{
		Run:      extwire.WebBundleReviewRun{Snapshot: s, Job: extwire.WebBundleReviewJob{Binding: b, ExpiresAt: time.Now().Add(time.Minute)}},
		Launcher: "unsupported-launcher", Lang: "en",
	}
	got, err := n.webBundleReview(context.Background(), req)
	if err != nil || got.Binding != b || got.Result.Verdict != extwire.WebBundleIncomplete || got.Result.Failure != extwire.ReviewIsolation {
		t.Fatalf("unsupported runtime completion: %+v %v", got, err)
	}
	delete(req.Run.Snapshot.Contents, s.Entry)
	got, err = n.webBundleReview(context.Background(), req)
	if err != nil || got.Result.Verdict != extwire.WebBundleIncomplete || got.Result.Failure != extwire.ReviewMissing {
		t.Fatalf("missing evidence completion: %+v %v", got, err)
	}
}
