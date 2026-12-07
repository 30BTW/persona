package transcript

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/devicewire"
)

func TestShareSanitizerBeforeDisplayClipping(t *testing.T) {
	secret := "PRIVATE-BLOCK-SECRET"
	input := strings.Repeat("x", ShareDisplayLimit-40) + "-----BEGIN RSA PRIVATE KEY-----\n" + strings.Repeat(secret, 4000)
	sanitized, err := SanitizeShareText(input)
	if err != nil {
		t.Fatal(err)
	}
	shown := ShareDisplayText(sanitized)
	if strings.Contains(shown, secret) || strings.Contains(shown, "BEGIN RSA") {
		t.Fatal("private-key block escaped redaction before clipping")
	}
	for _, text := range []string{"Authorization: Bearer synthetic-secret", `password="synthetic-password"`, "https://me:synthetic-password@example.test/?token=synthetic-token", "sk-abcdefghijklmnopqrstuvwxyz123456"} {
		clean, err := SanitizeShareText(text)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(clean, "synthetic-secret") || strings.Contains(clean, "synthetic-password") || strings.Contains(clean, "synthetic-token") || strings.Contains(clean, "sk-abcdef") {
			t.Fatalf("credential retained: %s", clean)
		}
	}
	raw := json.RawMessage(`{"outer":{"password":"synthetic-secret","text":"Authorization: Bearer synthetic-token"}}`)
	clean, err := SanitizeShareArguments(raw)
	if err != nil || strings.Contains(clean, "synthetic-secret") || strings.Contains(clean, "synthetic-token") {
		t.Fatalf("arguments: %s %v", clean, err)
	}
	if _, err := SanitizeShareText(strings.Repeat("x", ShareMessageLimit+1)); err == nil {
		t.Fatal("oversized component accepted")
	}
}
func shareSyntheticHistory() []byte {
	return []byte(`{"type":"user","uuid":"u1","origin":{"kind":"human"},"message":{"role":"user","content":"Synthetic input"}}
{"type":"assistant","uuid":"a1","parentUuid":"u1","message":{"role":"assistant","content":[{"type":"text","text":"Synthetic narration"},{"type":"tool_use","id":"t1","name":"Read","input":{"password":"synthetic-secret","content":"Synthetic argument"}}]}}
{"type":"user","uuid":"r1","parentUuid":"a1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"Synthetic result"}]}}
{"type":"assistant","uuid":"a2","parentUuid":"r1","message":{"role":"assistant","content":[{"type":"text","text":"Synthetic final answer"}]}}
{"type":"system","subtype":"turn_duration","uuid":"end1","parentUuid":"a2"}
`)
}
func TestShareProjectionCompleteUnclippedAndProvenance(t *testing.T) {
	data := shareSyntheticHistory()
	out, err := ProjectShareBytes(context.Background(), data, "synthetic-source", "synthetic-incarnation", nil)
	if err != nil || !out.Complete || len(out.Messages) != 2 {
		t.Fatalf("projection: %+v %v", out, err)
	}
	if out.Messages[0].Message.Role != devicewire.PublicShareRoleUser || out.Messages[0].Message.Text != "Synthetic input" {
		t.Fatalf("user message: %+v", out.Messages[0].Message)
	}
	answer := out.Messages[1].Message
	if answer.Text != "Synthetic final answer" || len(answer.Execution) != 2 {
		t.Fatalf("answer: %+v", answer)
	}
	if strings.Contains(answer.Execution[0].Arguments, "synthetic-secret") {
		t.Fatal("tool secret leaked")
	}
	unknown := strings.Replace(string(data), `"origin":{"kind":"human"},`, "", 1)
	plain, err := ProjectShareBytes(context.Background(), []byte(unknown), "synthetic-source", "synthetic-incarnation", nil)
	if err != nil || len(plain.Messages) != 2 || plain.Omitted != 0 {
		t.Fatalf("user without origin: %+v %v", plain, err)
	}
	if plain.Messages[0].Message.Role != devicewire.PublicShareRoleUser || plain.Messages[0].Message.Text != "Synthetic input" {
		t.Fatalf("expected ordinary user message without origin, got %+v", plain.Messages[0].Message)
	}
	peer := strings.Replace(string(data), `"kind":"human"`, `"kind":"peer"`, 1)
	peerOut, _ := ProjectShareBytes(context.Background(), []byte(peer), "synthetic-source", "synthetic-incarnation", nil)
	if len(peerOut.Messages) != 1 || peerOut.OmissionCounts["relayed_turn"] != 1 {
		t.Fatalf("peer promoted to human input or wrong omission: %+v", peerOut)
	}
}

func TestShareClaudeInterruptedUnverifiedRelayedRunningAndIncompleteTool(t *testing.T) {
	oversized := strings.Repeat("a", ShareMessageLimit+10)
	data := []byte(strings.Join([]string{
		// Local CLI noise skipped cleanly without creating omissions.
		`{"type":"user","uuid":"c0","message":{"role":"user","content":"<command-name>/model</command-name>"}}`,
		`{"type":"user","uuid":"c1","message":{"role":"user","content":"<local-command-stdout>Set model</local-command-stdout>"}}`,
		// Verified human prompt followed by a turn with 1 good tool + 1 oversized tool, interrupted by Esc.
		`{"type":"user","uuid":"u1","origin":{"kind":"human"},"message":{"role":"user","content":"Start task"}}`,
		`{"type":"assistant","uuid":"a1","parentUuid":"u1","message":{"role":"assistant","content":[{"type":"text","text":"Working on it"},{"type":"tool_use","id":"ok1","name":"Read","input":{"path":"/a"}},{"type":"tool_use","id":"big1","name":"Read","input":{"path":"/b"}}]}}`,
		`{"type":"user","uuid":"r1","parentUuid":"a1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"ok1","content":"ok"},{"type":"tool_result","tool_use_id":"big1","content":"` + oversized + `"}]}}`,
		`{"type":"user","uuid":"int1","parentUuid":"r1","message":{"role":"user","content":[{"type":"text","text":"[Request interrupted by user]"}]}}`,
		// Unverified prompt (no origin) followed by a turn interrupted by another prompt.
		`{"type":"user","uuid":"u2","parentUuid":"int1","message":{"role":"user","content":"Second prompt"}}`,
		`{"type":"assistant","uuid":"a2","parentUuid":"u2","message":{"role":"assistant","content":[{"type":"text","text":"Partial answer two"}]}}`,
		// Positively identified relayed & unattended inputs stay omitted.
		`{"type":"user","uuid":"p1","parentUuid":"a2","origin":{"kind":"peer"},"message":{"role":"user","content":"Peer message"}}`,
		`{"type":"user","uuid":"n1","parentUuid":"p1","origin":{"kind":"task-notification"},"message":{"role":"user","content":"<task-notification>done</task-notification>"}}`,
		// Genuinely still-running trailing turn stays omitted as unfinished_turn.
		`{"type":"user","uuid":"u3","parentUuid":"n1","origin":{"kind":"human"},"message":{"role":"user","content":"Third prompt"}}`,
		`{"type":"assistant","uuid":"a3","parentUuid":"u3","message":{"role":"assistant","content":[{"type":"text","text":"Still streaming"}]}}`,
	}, "\n") + "\n")

	out, err := ProjectShareBytes(context.Background(), data, "synthetic-claude", "inc-1", nil)
	if err != nil || !out.Complete {
		t.Fatalf("projection failed: %+v %v", out, err)
	}
	// Expected chronological order:
	// 0: u1 (verified)
	// 1: a1 ("Working on it", interrupted=true, 1 surviving tool execution)
	// 2: u2 (unverified)
	// 3: a2 ("Partial answer two", interrupted=true)
	// 4: u3 (verified)
	if len(out.Messages) != 5 {
		t.Fatalf("messages = %d, want 5: %+v", len(out.Messages), out.Messages)
	}
	if out.Messages[0].Message.Role != devicewire.PublicShareRoleUser || out.Messages[0].Message.Text != "Start task" {
		t.Fatalf("msg 0 mismatch: %+v", out.Messages[0].Message)
	}
	if out.Messages[1].Message.Text != "Working on it" || len(out.Messages[1].Message.Execution) != 1 {
		t.Fatalf("msg 1 mismatch: %+v", out.Messages[1].Message)
	}
	if out.Messages[2].Message.Role != devicewire.PublicShareRoleUser || out.Messages[2].Message.Text != "Second prompt" {
		t.Fatalf("msg 2 mismatch: %+v", out.Messages[2].Message)
	}
	if out.Messages[3].Message.Text != "Partial answer two" {
		t.Fatalf("msg 3 mismatch: %+v", out.Messages[3].Message)
	}
	if out.Messages[4].Message.Role != devicewire.PublicShareRoleUser || out.Messages[4].Message.Text != "Third prompt" {
		t.Fatalf("msg 4 mismatch: %+v", out.Messages[4].Message)
	}
	wantCounts := map[string]int{
		"component_limit": 1,
		"relayed_turn":    1,
		"unattended_turn": 1,
		"unfinished_turn": 1,
	}
	for k, want := range wantCounts {
		if out.OmissionCounts[k] != want {
			t.Fatalf("omission_counts[%q] = %d, want %d (all=%v)", k, out.OmissionCounts[k], want, out.OmissionCounts)
		}
	}
	raw, _ := json.Marshal(out.Messages)
	for _, forbidden := range []string{"Peer message", "task-notification", "Still streaming", "/model"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("forbidden text %q leaked: %s", forbidden, raw)
		}
	}
}
func TestShareProjectionEOFAndRewriteFrontiers(t *testing.T) {
	ctx := context.Background()
	base := shareSyntheticHistory()
	partial := []byte(`{"type":"user","uuid":"u2","origin":{"kind":"human"},"message":{"role":"user","content":"Old partial`)
	observed := append(append([]byte{}, base...), partial...)
	first, err := ProjectShareBytes(ctx, observed, "source", "incarnation", nil)
	if err != nil || !first.Complete {
		t.Fatal(err, first.Reason)
	}
	appended := append(append([]byte{}, observed...), []byte(" row\"}}\n")...)
	next, err := ProjectShareBytes(ctx, appended, "source", "incarnation", &first.Frontier)
	if err != nil || !next.Complete {
		t.Fatal(err, next.Reason)
	}
	last := next.Messages[len(next.Messages)-1]
	if last.FirstSeen >= first.Frontier.EOF {
		t.Fatal("old partial row became future content")
	}
	rewrite := append([]byte{}, appended...)
	rewrite[20] = 'X'
	failed, err := ProjectShareBytes(ctx, rewrite, "source", "incarnation", &next.Frontier)
	if err != nil || failed.Complete || failed.Reason != "source_changed" {
		t.Fatal("same-length rewrite accepted")
	}
	failed, _ = ProjectShareBytes(ctx, appended, "replacement", "incarnation", &next.Frontier)
	if failed.Complete {
		t.Fatal("source replacement accepted")
	}
}
func TestSharePrivateKeyAcrossAssistantSegments(t *testing.T) {
	data := strings.Replace(string(shareSyntheticHistory()), "Synthetic narration", "-----BEGIN RSA PRIVATE KEY-----", 1)
	data = strings.Replace(data, "Synthetic final answer", "SyntheticSecretSuffix", 1)
	out, err := ProjectShareBytes(context.Background(), []byte(data), "synthetic-source", "synthetic-incarnation", nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(out.Messages)
	if strings.Contains(string(raw), "SyntheticSecretSuffix") {
		t.Fatal("cross-segment private-key suffix published")
	}
}

func TestShareCodexCompleteEventsAndFrontier(t *testing.T) {
	data := []byte(`{"type":"session_meta","payload":{"id":"synthetic-thread"}}
{"type":"event_msg","payload":{"type":"task_started","turn_id":"synthetic-turn"}}
{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u1","content":[{"type":"text","text":"Ambiguous input"}]}}}
{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"a1","content":[{"type":"text","text":"Synthetic result"}]}}}
{"type":"event_msg","payload":{"type":"task_complete","turn_id":"synthetic-turn"}}
`)
	out, err := ProjectShareBytes(context.Background(), data, "synthetic-source", "synthetic-incarnation", nil)
	if err != nil || !out.Complete || len(out.Messages) != 2 ||
		out.Messages[0].Message.Role != devicewire.PublicShareRoleUser ||
		out.Messages[0].Message.Text != "Ambiguous input" ||
		out.Messages[1].Message.Text != "Synthetic result" ||
		out.Omitted != 0 {
		t.Fatalf("Codex complete events: %+v %v", out, err)
	}
	rewritten := append([]byte(nil), data...)
	rewritten[10] = 'X'
	bad, _ := ProjectShareBytes(context.Background(), rewritten, "synthetic-source", "synthetic-incarnation", &out.Frontier)
	if bad.Complete {
		t.Fatal("Codex rewrite accepted")
	}
}

func TestShareCodexModernMetadataInterruptedAndFileChange(t *testing.T) {
	oversized := strings.Repeat("q", ShareMessageLimit+10)
	data := []byte(strings.Join([]string{
		`{"timestamp":"2026-02-01T00:00:00Z","type":"session_meta","payload":{"id":"synthetic-thread"}}`,
		`{"timestamp":"2026-02-01T00:00:01Z","type":"world_state","payload":{}}`,
		`{"timestamp":"2026-02-01T00:00:01Z","type":"token_usage_record","payload":{}}`,
		`{"timestamp":"2026-02-01T00:00:01Z","type":"compacted","payload":{}}`,
		`{"timestamp":"2026-02-01T00:00:02Z","type":"event_msg","payload":{"type":"thread_settings_applied"}}`,
		`{"timestamp":"2026-02-01T00:00:02Z","type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}`,
		`{"timestamp":"2026-02-01T00:00:03Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u1","content":[{"type":"text","text":"Check file"}]}}}`,
		`{"timestamp":"2026-02-01T00:00:04Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"FileChange","id":"fc1","changes":{"/workspace/a.txt":{"type":"update","unified_diff":"+ok"}}}}}`,
		`{"timestamp":"2026-02-01T00:00:04Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"cmd1","command":["echo"],"aggregated_output":"` + oversized + `"}}}`,
		`{"timestamp":"2026-02-01T00:00:05Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"a1","content":[{"type":"Text","text":"Updated a.txt"}]}}}`,
		`{"timestamp":"2026-02-01T00:00:06Z","type":"event_msg","payload":{"type":"turn_aborted","turn_id":"t1"}}`,
		// Heartbeat prompt stays omitted as unattended_turn.
		`{"timestamp":"2026-02-01T00:01:00Z","type":"event_msg","payload":{"type":"task_started","turn_id":"t2"}}`,
		`{"timestamp":"2026-02-01T00:01:01Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u2","content":[{"type":"text","text":"<heartbeat><automation_id>auto1</automation_id><current_time_iso>2026-02-01T00:01:00Z</current_time_iso><instructions>check status</instructions></heartbeat>"}]}}}`,
		`{"timestamp":"2026-02-01T00:01:02Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"a2","content":[{"type":"Text","text":"Still running"}]}}}`,
	}, "\n") + "\n")

	out, err := ProjectShareBytes(context.Background(), data, "synthetic-codex-rich", "inc-1", nil)
	if err != nil || !out.Complete {
		t.Fatalf("codex rich projection failed: %+v %v", out, err)
	}
	if len(out.Messages) != 2 {
		t.Fatalf("messages = %d, want 2 (u1 + interrupted a1): %+v", len(out.Messages), out.Messages)
	}
	if out.Messages[0].Message.Role != devicewire.PublicShareRoleUser || out.Messages[0].Message.Text != "Check file" {
		t.Fatalf("u1 mismatch: %+v", out.Messages[0].Message)
	}
	if out.Messages[1].Message.Text != "Updated a.txt" || len(out.Messages[1].Message.Execution) != 1 || out.Messages[1].Message.Execution[0].Name != "Edit" {
		t.Fatalf("a1 mismatch: %+v", out.Messages[1].Message)
	}
	if !out.Messages[0].Timestamp.Before(out.Messages[1].Timestamp) {
		t.Fatalf("expected user timestamp (%v) before assistant timestamp (%v)", out.Messages[0].Timestamp, out.Messages[1].Timestamp)
	}
	wantCounts := map[string]int{
		"component_limit": 1,
		"unattended_turn": 1,
		"unfinished_turn": 1,
	}
	for k, want := range wantCounts {
		if out.OmissionCounts[k] != want {
			t.Fatalf("omission_counts[%q] = %d, want %d (all=%v)", k, out.OmissionCounts[k], want, out.OmissionCounts)
		}
	}
}

func TestShareCodexMcpTextOnly(t *testing.T) {
	data := []byte(`{"type":"event_msg","payload":{"type":"task_started","turn_id":"turn"}}
{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"McpToolCall","id":"mcp","server":"example","tool":"lookup","arguments":{},"result":{"content":[{"type":"text","text":"Synthetic result"},{"type":"image","data":"SyntheticImageBytes","mimeType":"image/png"}],"rawPayload":"SyntheticRawPayload"}}}}
{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"answer","content":[{"type":"text","text":"Done"}]}}}
{"type":"event_msg","payload":{"type":"task_complete","turn_id":"turn"}}
`)
	out, err := ProjectShareBytes(context.Background(), data, "synthetic-source", "synthetic-incarnation", nil)
	if err != nil || !out.Complete || len(out.Messages) != 1 {
		t.Fatalf("share projection: %+v %v", out, err)
	}
	work := out.Messages[0].Message.Execution
	if len(work) != 1 || len(work[0].Results) != 1 || work[0].Results[0].Text != "Synthetic result" {
		t.Fatalf("MCP text export: %+v", work)
	}
	encoded, err := json.Marshal(out.Messages)
	if err != nil || strings.Contains(string(encoded), "SyntheticImageBytes") || strings.Contains(string(encoded), "SyntheticRawPayload") {
		t.Fatalf("image or raw payload exported: %s %v", encoded, err)
	}
}

func TestShareCodexRejectsWrongResultTypes(t *testing.T) {
	for _, test := range []struct {
		name string
		item string
	}{
		{"MCP string", `{"type":"McpToolCall","id":"mcp","result":"opaque"}`},
		{"MCP wrong shape", `{"type":"McpToolCall","id":"mcp","result":{"content":"bad"}}`},
		{"generated string", `{"type":"Extension","kind":"image_gen.generation","id":"generated","savedPath":"/home/example/picture.png","result":"<base64>"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := []byte(`{"type":"event_msg","payload":{"type":"task_started","turn_id":"turn"}}
{"type":"event_msg","payload":{"type":"item_completed","item":` + test.item + `}}
{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"answer","content":[{"type":"text","text":"Done"}]}}}
{"type":"event_msg","payload":{"type":"task_complete","turn_id":"turn"}}
`)
			out, err := ProjectShareBytes(context.Background(), data, "synthetic-source", "synthetic-incarnation", nil)
			if err != nil || out.Complete || out.Reason != "source_incomplete" || len(out.Messages) != 0 {
				t.Fatalf("malformed rollout published: %+v %v", out, err)
			}
		})
	}
}

func TestSharePendingCompletionRetainsFirstSeen(t *testing.T) {
	ctx := context.Background()
	pending := []byte(`{"type":"assistant","uuid":"pending","message":{"role":"assistant","content":[{"type":"text","text":"Pending result"}]}}
`)
	first, _ := ProjectShareBytes(ctx, pending, "source", "incarnation", nil)
	if len(first.Messages) != 0 {
		t.Fatal("pending result published")
	}
	next, _ := ProjectShareBytes(ctx, append(pending, []byte(`{"type":"system","subtype":"turn_duration","uuid":"end","parentUuid":"pending"}`+"\n")...), "source", "incarnation", &first.Frontier)
	if len(next.Messages) != 1 || next.Messages[0].FirstSeen != 0 {
		t.Fatal("completion used completion position")
	}
	var _ *devicewire.ShareFrontier = &next.Frontier
}

func TestShareSanitizerCommonCredentialFormats(t *testing.T) {
	// Synthetic values only: each must lose its secret part, keeping the name.
	leaks := map[string]string{
		"OPENAI_API_KEY=abc123def456ghi789":                                                  "abc123def456ghi789",
		"AWS_SECRET_ACCESS_KEY=wJalrXUtnFEMIK7MDENGbPxRfiCYEX":                               "wJalrXUtnFEMIK7MDENGbPxRfiCYEX",
		"DB_PASSWORD=hunter2hunter2":                                                         "hunter2hunter2",
		"export PGPASSWORD=s3cretvalue":                                                      "s3cretvalue",
		"GITHUB_TOKEN=plain-looking-token-value":                                             "plain-looking-token-value",
		"token: tok_live_synthetic_value":                                                    "tok_live_synthetic_value",
		"client_secret=synthetic-client-secret":                                              "synthetic-client-secret",
		"Authorization: Basic dXNlcjpzeW50aGV0aWM=":                                          "dXNlcjpzeW50aGV0aWM=",
		"password: correct horse battery staple":                                             "battery staple",
		"postgres://app:Sup3rS3cret@db.example.test/app":                                     "Sup3rS3cret",
		"redis://:redispass@cache.example.test:6379":                                         "redispass",
		"slack xoxb-1234567890-synthetic-value":                                              "xoxb-1234567890",
		"https://bucket.example.test/o?X-Amz-Signature=abcdef0123&X-Amz-Credential=AKID":     "abcdef0123",
		"curl -u admin:synthetic-pw https://api.example.test":                                "synthetic-pw",
		"-----BEGIN PGP PRIVATE KEY BLOCK-----\nlQOYBF\n-----END PGP PRIVATE KEY BLOCK-----": "lQOYBF",
	}
	for in, secret := range leaks {
		out, err := SanitizeShareText(in)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out, secret) {
			t.Errorf("leaked %q in %q", secret, out)
		}
	}
	for _, keep := range []string{"max_tokens=4096", "We used 1200 tokens today.", "The author: Synthetic Writer"} {
		if out, _ := SanitizeShareText(keep); out != keep {
			t.Errorf("over-redacted %q to %q", keep, out)
		}
	}
	args, err := SanitizeShareArguments(json.RawMessage(`{"env":{"OPENAI_API_KEY":"sk-proj-syntheticvalue0001","PATH":"/usr/bin"},"headers":{"X-Auth-Token":"opaque-synthetic"},"client_secret":"cs-synthetic","max_tokens":1000}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"sk-proj-syntheticvalue0001", "opaque-synthetic", "cs-synthetic"} {
		if strings.Contains(args, secret) {
			t.Errorf("argument leaked %q: %s", secret, args)
		}
	}
	if !strings.Contains(args, `"max_tokens":1000`) || !strings.Contains(args, "/usr/bin") {
		t.Errorf("argument over-redacted: %s", args)
	}
}
