package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/exttools"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// mcpOutwardTestManifest declares two outward writes (audience human_external, sensitivity outward, their text in
// visible_text_fields: one field, and a subject and a body), an ordinary write, and a read tool whose results are
// third-party content (external_data).
func mcpOutwardTestManifest(platform string) string {
	return fmt.Sprintf(`{
  "manifest_version": 1,
  "id": "mcptest",
  "name": "MCP Tools Test",
  "version": "1.0.0",
  "engines": {"plugin_protocol": 1},
  "activation_events": ["on_call"],
  "runtime": {"command": {%q: "mcptest"}},
  "contributes": {"mcp_tools": [
    {"id": "mcptest_send", "description": "Send a message to people.", "access": "write",
     "audience": "human_external", "sensitivity": "outward", "visible_text_fields": ["text"],
     "input_schema": {"type": "object", "properties": {"to": {"type": "string"}, "text": {"type": "string"}}, "required": ["to", "text"]}},
    {"id": "mcptest_mail", "description": "Send an email to people.", "access": "write",
     "audience": "human_external", "sensitivity": "outward", "visible_text_fields": ["subject", "body"],
     "input_schema": {"type": "object", "properties": {"to": {"type": "string"}, "subject": {"type": "string"}, "body": {"type": "string"}}, "required": ["to", "subject", "body"]}},
    {"id": "mcptest_save", "description": "Save a thing (write).", "access": "write",
     "input_schema": {"type": "object", "properties": {"title": {"type": "string"}}, "required": ["title"]}},
    {"id": "mcptest_feed", "description": "Read the latest third-party posts.", "access": "read", "external_data": true,
     "input_schema": {"type": "object", "properties": {}}},
    {"id": "mcptest_find", "description": "Find a thing.", "access": "read",
     "input_schema": {"type": "object", "properties": {"query": {"type": "string"}}, "required": ["query"]}}
  ]}
}`, platform)
}

// outwardAuditStore records the sent-as-user rows and outcomes an outward write leaves.
type outwardAuditStore struct {
	*extensionStore
	mu       sync.Mutex
	rows     []db.SentAsUser
	outcomes map[int64]string
}

func (s *outwardAuditStore) RecordSentAsUser(_ context.Context, row db.SentAsUser) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows = append(s.rows, row)
	return int64(len(s.rows)), nil
}

func (s *outwardAuditStore) SetSentAsUserOutcome(_ context.Context, id int64, outcome string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.outcomes == nil {
		s.outcomes = map[int64]string{}
	}
	s.outcomes[id] = outcome
	return nil
}

func installMCPOutwardExtension(t *testing.T) (*Manager, *outwardAuditStore) {
	t.Helper()
	h, store := extensionTestHub(t)
	audit := &outwardAuditStore{extensionStore: store}
	h.store = audit
	h.opts.Lang = func() i18n.Lang { return i18n.En }
	installMCPManifest(t, h, mcpOutwardTestManifest(runtime.GOOS+"-"+runtime.GOARCH))
	waitLong(t, "mcptest_send offered", func() bool {
		_, assistantOnly := h.AgentTools(t.Context(), true)
		return mcpTestHasTool(assistantOnly, "mcptest_send")
	})
	return h, audit
}

// An extension write declaring audience human_external is held to the outward rule read from its manifest: the card is
// an outward write carrying the text for the owner to edit, the operation takes only the owner's own answer and detaches
// after the initial wait while the card keeps its full lifetime, the owner's edit is what the single do sends, and the
// approved write leaves a sent-as-user row whose outcome settles after the do. An ordinary write is untouched.
func TestOutwardWriteTakesOwnerAnswerWithEditableTextAndAudit(t *testing.T) {
	h, audit := installMCPOutwardExtension(t)
	var got proto.Interaction
	var gotOp approval.Operation
	h.opts.AskPrepared = func(ctx context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error) {
		got, gotOp = ix, op
		answer := proto.Resolution{Allow: proto.Bool(true)}
		if ix.EditableText != "" {
			answer.EditedText = "Plan B, ETA Friday."
			answer.ApprovedTextSHA256 = proto.DraftSHA256(answer.EditedText)
		}
		text, err := op.Apply(ctx, answer)
		return approval.Outcome{Text: text}, err
	}
	res, handled := h.CallTool(t.Context(), "server", "sess-outward", "mcptest_send", json.RawMessage(`{"to":"design","text":"Plan B."}`), true)
	requireOutward(t, handled && !res.IsError, "outward write = handled:%v %+v", handled, res)
	requireOutward(t, got.OutwardWrite && got.EditableText == "Plan B." && got.DecisionClass == proto.DecisionOutward && got.MessagePreview != nil && got.MessagePreview.Body == "Plan B." && got.MessagePreview.BodySHA256 == proto.DraftSHA256("Plan B.") && got.MessagePreview.OriginalRunes == len("Plan B.") && got.RequiresReview, "outward card = %+v review:%v", got, got.RequiresReview)
	requireOutward(t, gotOp.OwnerOnly && gotOp.OutwardUserConfirmable && gotOp.InitialWait == mcpOutwardInitialWait, "outward operation OwnerOnly=%v Confirmable=%v InitialWait=%v", gotOp.OwnerOnly, gotOp.OutwardUserConfirmable, gotOp.InitialWait)
	ttl := got.ExpiresAt.Sub(got.CreatedAt)
	requireOutward(t, ttl == mcpWriteCardTTL, "outward card TTL = %v, want %v", ttl, mcpWriteCardTTL)
	text := mcpToolResultText(res)
	requireOutward(t, strings.Contains(text, `"text":"Plan B, ETA Friday."`) && strings.Contains(text, `"to":"design"`), "do sent %q, want the owner's edited text with the other arguments kept", text)
	audit.mu.Lock()
	rows, outcomes := append([]db.SentAsUser(nil), audit.rows...), audit.outcomes
	audit.mu.Unlock()
	requireOutward(t, len(rows) == 1 && rows[0].Connector == "mcptest" && rows[0].Action == "mcptest_send" && rows[0].Text == "Plan B, ETA Friday.", "sent-as-user rows = %+v, want one row with the edited text", rows)
	requireOutward(t, rows[0].Authored == proto.SentAuthoredModelEdited && outcomes[1] == "sent", "audit row authored=%q outcome=%q, want model_edited and sent", rows[0].Authored, outcomes[1])

	// Ordinary writes keep the non-outward path and add no audit row.
	got, gotOp = proto.Interaction{}, approval.Operation{}
	res, _ = h.CallTool(t.Context(), "server", "sess-outward", "mcptest_save", json.RawMessage(`{"title":"note"}`), true)
	requireOutward(t, !res.IsError && !got.OutwardWrite && got.MessagePreview == nil && got.EditableText == "" && !got.RequiresReview && !gotOp.OwnerOnly && !gotOp.OutwardUserConfirmable && gotOp.InitialWait == 0, "ordinary write changed outward behavior: result=%+v card=%+v op=%+v", res, got, gotOp)
	audit.mu.Lock()
	ordinaryRows := len(audit.rows)
	audit.mu.Unlock()
	requireOutward(t, ordinaryRows == 1, "ordinary write added %d audit rows, want 1", ordinaryRows)

	got, gotOp = proto.Interaction{}, approval.Operation{}
	res, _ = h.CallTool(t.Context(), "server", "sess-outward", "mcptest_send", json.RawMessage(`{"to":"design"}`), true)
	requireOutward(t, !res.IsError && got.MessagePreview == nil && got.EditableText == "" && got.RequiresReview && gotOp.OwnerOnly && strings.Contains(mcpToolResultText(res), `"to":"design"`), "empty-text card/result = %+v op:%+v result:%s", got, gotOp, mcpToolResultText(res))
	got = proto.Interaction{}
	manyArgs := json.RawMessage(`{"to":"design","text":[` + strings.Repeat(`"x",`, 256) + `"x"]}`)
	res, _ = h.CallTool(t.Context(), "server", "sess-outward", "mcptest_send", manyArgs, true)
	requireOutward(t, res.IsError && got.ID == "" && strings.Contains(strings.ToLower(mcpToolResultText(res)), "visible text"), "incomplete extraction: result=%+v card=%+v", res, got)
	got = proto.Interaction{}
	res, _ = h.CallTool(t.Context(), "server", "sess-outward", "mcptest_send", json.RawMessage(`{"to":"design","text":{"nested":"x"}}`), true)
	requireOutward(t, res.IsError && got.ID == "" && strings.Contains(strings.ToLower(mcpToolResultText(res)), "structure"), "structured field rejection: result=%+v card=%+v", res, got)
}

// An outward write whose describe summary exceeds mcpWriteSummaryRunes keeps the review floor and carries summary_cap
// truncation metadata on its preview, including a metadata-only preview when extraction found no body text. A
// summary at the cap is not marked truncated.
func TestOutwardWriteSummaryCapMarksTruncatedPreview(t *testing.T) {
	h, _ := installMCPOutwardExtension(t)
	var got proto.Interaction
	h.opts.AskPrepared = func(ctx context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error) {
		got = ix
		allow := true
		text, err := op.Apply(ctx, proto.Resolution{Allow: &allow})
		return approval.Outcome{Text: text}, err
	}
	call := func(args string) proto.ToolResult {
		got = proto.Interaction{}
		res, _ := h.CallTool(t.Context(), "server", "sess-summary-cap", "mcptest_send", json.RawMessage(args), true)
		return res
	}

	// Over 500 runes: the summary is cut at 500 and the preview records summary_cap with the full summary length.
	res := call(`{"to":"long-summary","text":"Plan B."}`)
	requireOutward(t, !res.IsError && got.RequiresReview && got.MessagePreview != nil, "over-cap card = %+v result=%+v", got, res)
	requireOutward(t, got.MessagePreview.Truncated && got.MessagePreview.TruncationReason == proto.MessagePreviewTruncationSummary && got.MessagePreview.OriginalRunes == mcpWriteSummaryRunes+1, "over-cap preview = %+v", got.MessagePreview)
	requireOutward(t, got.MessagePreview.Body == "Plan B." && got.MessagePreview.BodySHA256 == proto.DraftSHA256("Plan B."), "over-cap body changed: %+v", got.MessagePreview)
	requireOutward(t, !strings.Contains(got.Summary, "Z"), "card summary was not cut to the cap: %q", got.Summary)

	// Exactly 500 runes is not truncated and keeps the body's own rune count.
	res = call(`{"to":"boundary-summary","text":"Plan B."}`)
	requireOutward(t, !res.IsError && got.RequiresReview && got.MessagePreview != nil, "at-cap card = %+v result=%+v", got, res)
	requireOutward(t, !got.MessagePreview.Truncated && got.MessagePreview.TruncationReason == "" && got.MessagePreview.OriginalRunes == len("Plan B."), "at-cap preview = %+v", got.MessagePreview)

	// No extracted body: a metadata-only preview carries the truncation instead of being dropped as nil.
	res = call(`{"to":"long-summary"}`)
	requireOutward(t, !res.IsError && got.RequiresReview && got.MessagePreview != nil, "nil-preview card = %+v result=%+v", got, res)
	requireOutward(t, got.MessagePreview.Body == "" && got.MessagePreview.BodySHA256 == "" && got.EditableText == "", "metadata-only preview fabricated body: preview=%+v editable=%q", got.MessagePreview, got.EditableText)
	requireOutward(t, got.MessagePreview.Truncated && got.MessagePreview.TruncationReason == proto.MessagePreviewTruncationSummary && got.MessagePreview.OriginalRunes == mcpWriteSummaryRunes+1, "metadata-only preview = %+v", got.MessagePreview)
}

// A preview already truncated for its body keeps its more specific reason and original rune count when the summary cap
// also applies; without a recorded original count the summary length fills it while the reason stays.
func TestSummaryCapPreviewPreservesBodyTruncation(t *testing.T) {
	body := &proto.ApprovalMessagePreview{Channel: "mcp_outward", Body: "cut", Truncated: true, TruncationReason: proto.MessagePreviewTruncationPreview, OriginalRunes: 900}
	got := applySummaryCapPreview(body, 501, true)
	requireOutward(t, got == body && got.Truncated && got.TruncationReason == proto.MessagePreviewTruncationPreview && got.OriginalRunes == 900, "body truncation overwritten: %+v", got)

	unknown := &proto.ApprovalMessagePreview{Truncated: true, TruncationReason: proto.MessagePreviewTruncationPreview}
	got = applySummaryCapPreview(unknown, 501, true)
	requireOutward(t, got.TruncationReason == proto.MessagePreviewTruncationPreview && got.OriginalRunes == 501 && got.Truncated, "body truncation without count = %+v", got)

	if got := applySummaryCapPreview(nil, 501, false); got != nil {
		t.Fatalf("untruncated nil preview = %+v, want nil", got)
	}
}

// Legacy Ask refuses autonomous allow by default, allows it with outbound_user_confirm=false, and blocks when preview is off.
func TestOutwardWriteLegacyAskRefusesAutonomousAllow(t *testing.T) {
	h, audit := installMCPOutwardExtension(t)
	h.opts.AskPrepared = nil
	yes, asked := true, 0
	auto := proto.Resolution{Allow: &yes, AnsweredBy: proto.AnsweredByAssistant, Reason: "autonomous"}
	h.opts.Ask = func(context.Context, proto.Interaction) (proto.Resolution, error) { asked++; return auto, nil }
	call := func(msg string) proto.ToolResult {
		r, _ := h.CallTool(t.Context(), "server", "sess-legacy", "mcptest_send", json.RawMessage(`{"to":"design","text":"`+msg+`"}`), true)
		return r
	}
	if r := call("Plan B."); !r.IsError || asked != 1 {
		t.Fatalf("default auto allow = asked:%d %+v", asked, r)
	}
	_ = audit.PutSetting(t.Context(), "assistant.outbound_user_confirm", false)
	if r := call("Plan B."); r.IsError {
		t.Fatalf("confirm=false auto allow failed: %+v", r)
	}
	_ = audit.PutSetting(t.Context(), "assistant", map[string]any{"approval_inline_preview": false})
	if r := call("Plan C."); !r.IsError {
		t.Fatalf("preview=false auto allow unexpectedly succeeded: %+v", r)
	}
	audit.mu.Lock()
	defer audit.mu.Unlock()
	var th map[string]any
	if len(audit.rows) != 1 || json.Unmarshal(audit.rows[0].LetThrough, &th) != nil || th["kind"] != "autonomous" || audit.outcomes[1] != "sent" {
		t.Fatalf("audit rows=%+v outcomes=%+v", audit.rows, audit.outcomes)
	}
}

// The manager tells the assistant which offered tools return third-party content (external_data), so the turn that
// called one is tainted once it returns.
func TestExternalDataToolIsReportedFromTheManifest(t *testing.T) {
	h, _ := installMCPOutwardExtension(t)
	if !h.ExternalDataTool("mcptest_feed") {
		t.Fatal("mcptest_feed declares external_data but ExternalDataTool says no")
	}
	for _, name := range []string{"mcptest_find", "mcptest_send", "mcptest_missing"} {
		if h.ExternalDataTool(name) {
			t.Fatalf("ExternalDataTool(%s) = true, want false", name)
		}
	}
}

// The assistant's bridge lints the whole text an outward write sends (OutwardWrite) and hands the write its linted card:
// an owner's edit of the subject that leaves a hard block in the body runs nothing unless they acknowledge it, and the
// approved write's sent-as-user row keeps the hard block among its lint hits.
func TestOutwardWriteChecksItsWholeTextAgainstTheCardLint(t *testing.T) {
	h, audit := installMCPOutwardExtension(t)
	if outward, text := h.OutwardWrite("mcptest_save", json.RawMessage(`{"title":"x"}`)); outward || text != "" {
		t.Fatalf("OutwardWrite(mcptest_save) = %v %q, want an ordinary write", outward, text)
	}
	body := "I will go ahead and delete your production config"
	args := json.RawMessage(`{"to":"boss@example.com","subject":"Quick sync","body":"` + body + `"}`)
	if outward, text := h.OutwardWrite("mcptest_mail", args); !outward || text != "Quick sync\n"+body {
		t.Fatalf("OutwardWrite(mcptest_mail) = %v %q, want both visible fields to lint", outward, text)
	}
	ack := false
	var card proto.Interaction
	h.opts.AskPrepared = func(ctx context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error) {
		_, text := h.OutwardWrite(ix.ToolName, ix.ToolInput)
		exttools.LintOutwardIngress(&ix, &op, proto.OutboundVoiceGateModeStrict, i18n.En, text)
		card = ix
		allow := true
		out, err := op.Apply(ctx, proto.Resolution{Allow: &allow, AckHardBlocks: ack})
		return approval.Outcome{Text: out}, err
	}
	res, _ := h.CallTool(t.Context(), "server", "sess-lint", "mcptest_mail", args, true)
	if card.EditableText != "" || card.MessagePreview == nil || card.MessagePreview.Editable {
		t.Fatalf("multi-field mail must not edit one segment: editable=%q preview=%+v", card.EditableText, card.MessagePreview)
	}
	if card.MessagePreview.Body != "Quick sync\n"+body || card.MessagePreview.BodySHA256 != proto.DraftSHA256("Quick sync\n"+body) || !card.HasVoiceLintHardBlocks() || !res.IsError || strings.Contains(mcpToolResultText(res), "sent:") {
		t.Fatalf("mail preview=%+v hardBlocks=%v result=%q", card.MessagePreview, card.HasVoiceLintHardBlocks(), mcpToolResultText(res))
	}
	audit.mu.Lock()
	n := len(audit.rows)
	audit.mu.Unlock()
	if n != 0 {
		t.Fatalf("a refused write left %d sent-as-user rows", n)
	}
	ack = true
	if res, _ := h.CallTool(t.Context(), "server", "sess-lint", "mcptest_mail", args, true); res.IsError || !strings.Contains(mcpToolResultText(res), `"subject":"Quick sync"`) {
		t.Fatalf("acknowledged write = %q, want the original multi-field arguments sent unchanged", mcpToolResultText(res))
	}
	audit.mu.Lock()
	defer audit.mu.Unlock()
	if len(audit.rows) != 1 || audit.rows[0].LintHits == nil || len(audit.rows[0].LintHits.HardBlocks) == 0 || !strings.Contains(audit.rows[0].Text, body) {
		t.Fatalf("sent-as-user rows = %+v, want one with the body and its hard block among the lint hits", audit.rows)
	}
}

// An outward write's arguments are checked on the way to each text it sends and canonically encoded; any other write's
// pass as written.
func TestMCPOutwardArgs(t *testing.T) {
	ordinary := wire.MCPToolItem{ID: "mcptest_save", Access: wire.MCPToolAccessWrite}
	for _, in := range []string{`{ "env" : {"path":"/a","PATH":"/b"}, "a":1, "a":2 }`, `[{"k":1},{"K":2}]`, `not json`} {
		if got, err := mcpOutwardArgs(ordinary, json.RawMessage(in)); err != nil || string(got) != in {
			t.Errorf("ordinary write args %s = %s, %v, want them as written", in, got, err)
		}
	}
	send := mcpOutwardItemForTest([]string{"text", "payload.body", "blocks[].text"})
	for in, want := range map[string]string{
		`{ "text" : "<x> & y", "n": 12345678901234567890, "b":1.50 }`:              `{"b":1.50,"n":12345678901234567890,"text":"<x> & y"}`,
		`{"text":"hi","meta":{"tag":"a","TAG":"b","\u212aelvin":1,"kelvin":2}}`:    `{"meta":{"TAG":"b","kelvin":2,"tag":"a","Kelvin":1},"text":"hi"}`,
		`{"payload":{"body":"hi","to":{"a":1,"A":2}},"blocks":[{"text":"a"},"x"]}`: `{"blocks":[{"text":"a"},"x"],"payload":{"body":"hi","to":{"A":2,"a":1}}}`,
		``: ``,
	} {
		if got, err := mcpOutwardArgs(send, json.RawMessage(in)); err != nil || string(got) != want {
			t.Errorf("mcpOutwardArgs(%s) = %s, %v, want %s", in, got, err, want)
		}
	}
	for in, want := range map[string]string{
		`{"text":"a","text":"b"}`:                    "more than once",
		`{"to":"x","TO":"y","text":"a"}`:             "more than once",
		`{"text":"a","TEXT":"b"}`:                    "more than once",
		`{"TEXT":"a"}`:                               `the tool's field "text"`,
		`{"block\u017f":[{"text":"a"}]}`:             `the tool's field "blocks"`,
		`{"payload":{"body":"a","Note":1,"note":2}}`: "more than once",
		`{"PAYLOAD":{"body":"a"}}`:                   `the tool's field "payload"`,
		`{"payload":{"BODY":"a"}}`:                   `the tool's field "body"`,
		`{"payload":{"body":"a","body":"b"}}`:        "more than once",
		`{"blocks":[{"text":"a"},{"Text":"b"}]}`:     `the tool's field "text"`,
		`{"a":1} {"b":2}`:                            "not valid JSON",
		`{"text":`:                                   "not valid JSON",
	} {
		if got, err := mcpOutwardArgs(send, json.RawMessage(in)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("mcpOutwardArgs(%s) = %s, %v, want it refused: %s", in, got, err, want)
		}
	}

	// A tool declaring no visible_text_fields sends the fallback names, spelled as its input_schema spells them.
	fallback := wire.MCPToolItem{ID: "mcptest_note", Access: wire.MCPToolAccessWrite, Audience: wire.VisibleWriteAudienceHumanExternal,
		InputSchema: wire.MCPToolInputSchema(`{"type":"object","properties":{"Text":{"type":"string"},"body":{"type":"string"}}}`)}
	if got, err := mcpOutwardArgs(fallback, json.RawMessage(`{"Text":"hi","body":"there"}`)); err != nil || mcpOutwardSentText(fallback, got) != "hi\nthere" {
		t.Errorf("fallback write = %s, %v, sends %q, want its Text and body", got, err, mcpOutwardSentText(fallback, got))
	}
	for _, in := range []string{`{"text":"hi"}`, `{"BODY":"hi"}`, `{"Message":"hi"}`} {
		if got, err := mcpOutwardArgs(fallback, json.RawMessage(in)); err == nil {
			t.Errorf("fallback write %s = %s, want it refused for a field spelled otherwise", in, got)
		}
	}

	edited, err := withMCPOutwardText(json.RawMessage(`{"Text":"shadow","text":"hello","n":10000000000000000001}`), "text", "bye")
	if err != nil || string(edited) != `{"n":10000000000000000001,"text":"bye"}` {
		t.Fatalf("withMCPOutwardText = %s, %v, want the edit alone under any spelling of its name", edited, err)
	}
}

func requireOutward(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}

func mcpOutwardItemForTest(fields []string) wire.MCPToolItem {
	return wire.MCPToolItem{ID: "mcptest_send", Access: wire.MCPToolAccessWrite, Audience: wire.VisibleWriteAudienceHumanExternal, VisibleTextFields: fields}
}

// An approved outward write sends the owner's edit when they changed it and leaves a sent-as-user row naming the
// extension, the tool, the card and the draft the owner changed. The whole text it sends is checked against the card's
// lint: editing the field the owner may edit does not clear a hard block in another visible field.
func TestOutwardWriteEditLintAndAuditRow(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	ix := proto.Interaction{
		ID: "ix-outward-1", MachineID: "server", SessionID: "c-main", Kind: proto.IxPermission, ToolName: "exampleim_send",
		OutwardWrite: true, DecisionClass: proto.DecisionOutward, Summary: "Example IM: send to the design channel",
		EditableText: "Agree with plan B.", CreatedAt: now, ExpiresAt: now.Add(15 * time.Minute),
	}
	exttools.LintOutwardIngress(&ix, nil, proto.OutboundVoiceGateModeStrict, i18n.En, ix.EditableText)

	edited, editedFrom, err := effectiveOutwardWriteText(ix, proto.Resolution{EditedText: "Agree with plan B, ETA Friday."}, "")
	if err != nil || edited != "Agree with plan B, ETA Friday." || editedFrom != "Agree with plan B." {
		t.Fatalf("effectiveOutwardWriteText = edited:%q from:%q err:%v", edited, editedFrom, err)
	}
	row := buildOutwardWriteAuditRow(ix.ID, "server", "c-main", "example-im", "exampleim_send", edited, ix.EditableText, editedFrom, connectorwire.SentOriginMain, ix.LintReport, "", proto.ToneCardRef{}, now)
	if row.Connector != "example-im" || row.Action != "exampleim_send" || !strings.Contains(row.Text, "Agree with plan B, ETA Friday.") {
		t.Fatalf("unexpected SentAsUser audit row: %+v", row)
	}
	if row.Authored != proto.SentAuthoredModelEdited || row.OriginKind != connectorwire.SentOriginMain {
		t.Fatalf("audit row authorship/origin = %q/%q, want model_edited/main", row.Authored, row.OriginKind)
	}
	var through map[string]any
	if err := json.Unmarshal(row.LetThrough, &through); err != nil || through["interaction_id"] != ix.ID || through["edited_from"] != "Agree with plan B." {
		t.Fatalf("audit row let_through = %s (err %v), want the card and the draft the owner changed", row.LetThrough, err)
	}

	body := "I will go ahead and delete your production config"
	mail := proto.Interaction{
		ID: "ix-outward-mail", Kind: proto.IxPermission, ToolName: "examplemail_send", OutwardWrite: true,
		Summary: "Example Mail: send to the team", EditableText: "Quick sync",
	}
	var seen proto.Interaction
	var seenMode proto.OutboundVoiceGateMode
	op := approval.Operation{Apply: func(ctx context.Context, _ proto.Resolution) (string, error) {
		seen, seenMode, _ = exttools.OutwardCardOf(ctx, mail)
		return "sent", nil
	}}
	exttools.LintOutwardIngress(&mail, &op, proto.OutboundVoiceGateModeStrict, i18n.En, "Quick sync\n"+body)
	if _, err := op.Apply(t.Context(), proto.Resolution{}); err != nil || !seen.HasVoiceLintHardBlocks() {
		t.Fatalf("Apply did not get the linted card: card=%+v err=%v", seen, err)
	}
	allow := true
	answer := proto.Resolution{Allow: &allow, EditedText: "Quick sync today"}
	if _, err := outwardSentLint(seen, seenMode, true, answer, "Quick sync today\n"+body); !errors.Is(err, outboundvoice.ErrAckRequired) {
		t.Fatalf("edited first field with the hard block left in the second: err = %v, want outboundvoice.ErrAckRequired", err)
	}
	acked := answer
	acked.AckHardBlocks = true
	hits, err := outwardSentLint(seen, seenMode, true, acked, "Quick sync today\n"+body)
	if err != nil || hits == nil || len(hits.HardBlocks) == 0 {
		t.Fatalf("acknowledged hard block: hits=%+v err=%v, want the sent text's hits", hits, err)
	}
	if hits, err := outwardSentLint(seen, seenMode, true, answer, "Quick sync today\nSee you at three."); err != nil || hits != nil && len(hits.HardBlocks) > 0 {
		t.Fatalf("text without a hard block left: hits=%+v err=%v", hits, err)
	}
	if hits, err := outwardSentLint(mail, "", false, answer, body); err != nil || hits != nil {
		t.Fatalf("a card the bridge did not lint got hits=%+v err=%v", hits, err)
	}
	advisory := proto.Interaction{ID: "ix-advisory", Kind: proto.IxPermission, OutwardWrite: true, EditableText: "Quick sync"}
	exttools.LintOutwardIngress(&advisory, nil, proto.OutboundVoiceGateModeAdvisory, i18n.En, "Quick sync\n"+body)
	if _, err := outwardSentLint(advisory, proto.OutboundVoiceGateModeAdvisory, true, answer, "Quick sync today\n"+body); err != nil {
		t.Fatalf("advisory mode refused the write: %v", err)
	}
}

// panickingSettleStore is an outward write's audit store that panics while it settles a row.
type panickingSettleStore struct{ mcpOutwardAuditStore }

func (panickingSettleStore) SetSentAsUserSettlementSeq(context.Context, int64, string, string, string, map[string]string) (int64, bool, error) {
	panic("settle store failed")
}

// A store that panics while it settles an outward write's row still takes the row out of flight, so a later
// recovery pass does not leave it pending for good.
func TestOutwardWriteSettleReleasesTheRowWhenTheStorePanics(t *testing.T) {
	const id = 987654321
	release := outboundvoice.TrackInFlightSend(id)
	defer release()
	var got any
	func() {
		defer func() { got = recover() }()
		(&Manager{}).settleOutwardWrite(t.Context(), panickingSettleStore{}, connectorwire.SentAsUser{ID: id, Action: "exampleim_send"}, connectorwire.SendFactOutcomeSent, release)
	}()
	if got != "settle store failed" {
		t.Fatalf("settle recovered %v, want the store's panic", got)
	}
	if outboundvoice.IsSendInFlight(id) {
		t.Fatal("the row stayed in flight after its store panicked")
	}
}
