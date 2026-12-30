//go:build orcaiso && (!node_shard || node_host)

package node

// The box probe (#17042) and the send check that uses it (#19340) against a real Claude Code in an isolated Orca
// runtime:
//
//	PERSONA_ORCA_ISO_SERVER=<Orca server install> PERSONA_ORCA_ISO_CLAUDE=<claude binary> \
//	  go test -tags orcaiso -run OrcaIsolatedClaude ./internal/node/ -v
//
// Claude Code runs in a terminal of the isolated runtime (startOrcaIso: its own HOME, profile and repository) with a
// stand-in Messages API on loopback and a placeholder key: no model, no account, nothing of the user's ~/.claude. It
// answers two turns, so Claude Code (2.1.331 checked) draws its grey suggestion in the box; the probe must see the
// suggestion, leave every kind of draft exactly as it was, and submit nothing; a message must go in over the
// suggestion, be refused by a draft, and after "clear and send" reach the model alone.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/inputbox"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/screen"
)

// typedMessages are the messages typed into the Claude Code session in o's temporary HOME, as its transcript records
// them (each user record whose content is plain text, Claude Code's own notes left out), in order.
func (o *orcaIso) typedMessages(t *testing.T) []string {
	t.Helper()
	paths, _ := filepath.Glob(filepath.Join(o.Home, ".claude", "projects", "*", "*.jsonl"))
	var out []string
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		for _, line := range bytes.Split(b, []byte("\n")) {
			var rec struct {
				Type    string `json:"type"`
				IsMeta  bool   `json:"isMeta"`
				Message struct {
					Content json.RawMessage `json:"content"`
				} `json:"message"`
			}
			var text string
			if json.Unmarshal(line, &rec) != nil || rec.Type != "user" || rec.IsMeta || json.Unmarshal(rec.Message.Content, &text) != nil {
				continue
			}
			if !strings.HasPrefix(strings.TrimSpace(text), "<") {
				out = append(out, text)
			}
		}
	}
	return out
}

// isoClaude is a real Claude Code in a terminal of an isolated Orca runtime (startOrcaIso), answered by the stand-in.
type isoClaude struct {
	o    *orcaIso
	pane host.PaneRef
	api  *orcaisotest.ClaudeStandIn
}

// startIsoClaude starts Claude Code (PERSONA_ORCA_ISO_CLAUDE; the test is skipped without it) in a new terminal of a new
// isolated Orca runtime, with its own settings in the temporary HOME and the stand-in as its API, and waits for its box.
func startIsoClaude(t *testing.T, suggestion string) *isoClaude {
	t.Helper()
	claude := os.Getenv("PERSONA_ORCA_ISO_CLAUDE")
	if claude == "" {
		t.Skip("PERSONA_ORCA_ISO_CLAUDE is not set: the Claude Code binary to run in the isolated runtime")
	}
	o := startOrcaIso(t)
	ctx := isoCtx(t)
	api := orcaisotest.NewClaudeStandIn(t, suggestion)

	// Claude Code's own settings in the temporary HOME: onboarding done, the placeholder key approved, the repository
	// trusted. Run as `claude` (a link), the name the process scan knows.
	key := "sk-ant-api03-standin-" + strings.Repeat("0", 40)
	cfg := map[string]any{"hasCompletedOnboarding": true, "theme": "dark", "numStartups": 3,
		"customApiKeyResponses": map[string]any{"approved": []string{key[len(key)-20:]}, "rejected": []string{}},
		"projects":              map[string]any{o.Repo: map[string]any{"hasTrustDialogAccepted": true, "hasCompletedProjectOnboarding": true}}}
	b, _ := json.Marshal(cfg)
	bin := filepath.Join(o.Root, "bin")
	for _, err := range []error{os.WriteFile(filepath.Join(o.Home, ".claude.json"), b, 0o600), os.MkdirAll(bin, 0o700),
		os.Symlink(claude, filepath.Join(bin, "claude"))} {
		if err != nil {
			t.Fatal(err)
		}
	}
	env := []string{"ANTHROPIC_BASE_URL=" + api.URL, "ANTHROPIC_API_KEY=" + key, "CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION=1",
		"DISABLE_AUTOUPDATER=1", "DISABLE_TELEMETRY=1", "DISABLE_ERROR_REPORTING=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1"}
	created, err := o.h.CreateSlotEnv(ctx, o.Space, o.Repo, "iso-claude", env)
	if err != nil {
		t.Fatalf("open a terminal: %v", err)
	}
	c := &isoClaude{o: o, pane: created.Pane, api: api}
	o.inFront(t, c.pane, "cat", false) // the shell is up
	if err := o.h.Run(ctx, c.pane, shellQuote(filepath.Join(bin, "claude"))); err != nil {
		t.Fatalf("start claude: %v", err)
	}
	c.waitBox(t, "Claude's input box", func(string) bool { return true })
	return c
}

// box is the text of Claude's box as the node reads it (tuiPromptText of the host's plain read).
func (c *isoClaude) box(t *testing.T) (string, bool) {
	s, err := c.o.h.Read(isoCtx(t), c.pane, host.ReadOpts{Source: "visible", Lines: 60})
	if err != nil {
		return "", false
	}
	return inputbox.Text(s)
}

func (c *isoClaude) waitBox(t *testing.T, what string, ok func(string) bool) {
	t.Helper()
	waitWithin(t, 60*time.Second, what, func() bool { text, found := c.box(t); return found && ok(text) })
}

func TestOrcaIsolatedClaudeBoxProbe(t *testing.T) {
	const suggestion = "run the tests"
	c := startIsoClaude(t, suggestion)
	o, pane, api, ctx := c.o, c.pane, c.api, isoCtx(t)
	box := func() (string, bool) { return c.box(t) }
	waitBox := func(what string, ok func(string) bool) { t.Helper(); c.waitBox(t, what, ok) }
	for _, msg := range []string{"say hello", "again"} {
		before := api.TurnCount()
		if err := o.h.Prompt(ctx, pane, msg); err != nil {
			t.Fatalf("send %q: %v", msg, err)
		}
		waitWithin(t, 60*time.Second, "the answer to "+msg, func() bool { return api.TurnCount() > before })
	}
	waitBox("Claude's suggestion in the box", func(text string) bool { return text == suggestion })
	turns := api.TurnCount()

	probe := func(before string) inputbox.Verdict {
		t.Helper()
		b, err := o.h.PinBox(ctx, pane)
		if err != nil {
			t.Fatalf("pin: %v", err)
		}
		v, why := inputbox.Probe(ctx, b, before)
		if v == inputbox.Unclear() {
			t.Fatalf("the probe could not tell %q: %s", before, why)
		}
		return v
	}
	if v := probe(suggestion); v != inputbox.Suggestion() {
		t.Fatalf("Claude's suggestion read as %v", v)
	}
	waitBox("the suggestion back", func(text string) bool { return text == suggestion })

	// Drafts: typed (one line, ending in spaces, two lines pasted). Each is left exactly as it was: a character typed
	// after the probe lands right after the draft's own last one (its spaces kept).
	for _, d := range []struct{ typed, shown string }{
		{"fix the flaky test", "fix the flaky test"},
		{"fix the test   ", "fix the test"},
		{pasteStart + "line one\nline two" + pasteEnd, "line one\nline two"},
	} {
		if err := o.h.SendText(ctx, pane, d.typed); err != nil {
			t.Fatal(err)
		}
		waitBox("the draft "+d.shown, func(text string) bool { return text == d.shown })
		if v := probe(d.shown); v != inputbox.Draft() {
			t.Fatalf("draft %q read as %v", d.shown, v)
		}
		if text, _ := box(); text != d.shown {
			t.Fatalf("draft left as %q, was %q", text, d.shown)
		}
		if err := o.h.SendText(ctx, pane, "Q"); err != nil {
			t.Fatal(err)
		}
		raw := strings.TrimSuffix(strings.TrimPrefix(d.typed, pasteStart), pasteEnd)
		waitBox("the draft as typed, then Q", func(text string) bool { return text == strings.TrimSpace(raw+"Q") })
		if err := o.h.SendText(ctx, pane, strings.Repeat("\x7f", len([]rune(raw))+1)); err != nil {
			t.Fatal(err)
		}
		waitBox("the box empty again", func(text string) bool { return text == suggestion || text == "" })
	}

	// After the probe a slash command goes in over the suggestion: /effort opens its picker.
	waitBox("the suggestion back", func(text string) bool { return text == suggestion })
	if v := probe(suggestion); v != inputbox.Suggestion() {
		t.Fatalf("Claude's suggestion read as %v", v)
	}
	if err := o.h.SendText(ctx, pane, "/effort"); err != nil {
		t.Fatal(err)
	}
	waitBox("/effort in the box", func(text string) bool { return text == "/effort" })
	if err := o.h.SendKeys(ctx, pane, "enter"); err != nil {
		t.Fatal(err)
	}
	o.shows(t, pane, "Esc to cancel", 1)
	if err := o.h.SendKeys(ctx, pane, "esc"); err != nil {
		t.Fatal(err)
	}
	if got := api.TurnCount(); got != turns {
		t.Fatalf("%d turns went to the model during the probes", got-turns)
	}
}

// Messages to a real Claude Code in an isolated Orca (#19340), through the node's send check (checkPaneFor) and the
// host's paste, as a send from the phone goes: over Claude's suggestion the message goes in as before; a draft typed at
// the computer refuses it with the draft's text (clearable when it fills one row), the draft left exactly as it was
// and nothing sent to the model; "clear and send" clears that draft and the model gets the message alone; a draft of
// several rows (pasted lines, a long line wrapped) is never offered for clearing, nor cleared. The send check's time
// is logged ("latency:") with an empty box (the new-session tip), with Claude's suggestion, and for the clear.
func TestOrcaIsolatedClaudeSend(t *testing.T) {
	const suggestion = "run the tests"
	c := startIsoClaude(t, suggestion)
	o, pane, api, ctx := c.o, c.pane, c.api, isoCtx(t)
	n := o.node(t)
	key := pane.String()
	check := func(opts sendOpts) (time.Duration, error) {
		start := time.Now()
		err := n.checkPaneFor(ctx, key, "claude", opts)
		return time.Since(start), err
	}
	median := func(ds []time.Duration) time.Duration {
		slices.Sort(ds)
		return ds[len(ds)/2]
	}
	sent := 0
	send := func(msg string, opts sendOpts) (checked, total time.Duration) {
		t.Helper()
		before := api.TurnCount()
		checked, err := check(opts)
		if err != nil {
			t.Fatalf("send check before %q: %v", msg, err)
		}
		start := time.Now()
		if err := o.h.Prompt(ctx, pane, msg); err != nil {
			t.Fatalf("send %q: %v", msg, err)
		}
		total = checked + time.Since(start)
		sent++
		waitWithin(t, 60*time.Second, "the turn for "+msg, func() bool { return api.TurnCount() > before })
		waitWithin(t, 20*time.Second, msg+" in the transcript", func() bool { return slices.Contains(o.typedMessages(t), msg) })
		return checked, total
	}
	refused := func(opts sendOpts, draft string, clearable bool) time.Duration {
		t.Helper()
		took, err := check(opts)
		code, data := refusalOf(t, err)
		if code != screen.InputDraft || data["draft"] != draft {
			t.Fatalf("refusal %q %v, want input_draft with %q", code, data, draft)
		}
		if got, ok := data["clearable"]; ok != clearable || ok && got != draft {
			t.Fatalf("clearable %v (%v), want %v", got, ok, clearable)
		}
		return took
	}
	typeDraft := func(typed, shown string) {
		t.Helper()
		if err := o.h.SendText(ctx, pane, typed); err != nil {
			t.Fatal(err)
		}
		c.waitBox(t, "the draft "+shown, func(text string) bool { return text == shown })
	}
	erase := func(shown string) {
		t.Helper()
		if err := o.h.SendText(ctx, pane, strings.Repeat("\x7f", len([]rune(shown))+1)); err != nil {
			t.Fatal(err)
		}
		c.waitBox(t, "the box free again", func(text string) bool { return text == suggestion || text == "" })
	}

	// The new-session tip: nothing to probe.
	var tip []time.Duration
	for range 5 {
		took, err := check(sendOpts{})
		if err != nil {
			t.Fatalf("send check with the tip: %v", err)
		}
		tip = append(tip, took)
	}
	_, tipSend := send("say hello", sendOpts{})
	send("again", sendOpts{})
	c.waitBox(t, "Claude's suggestion in the box", func(text string) bool { return text == suggestion })

	// Claude's suggestion: probed each time, and back after.
	var sug []time.Duration
	for range 5 {
		took, err := check(sendOpts{})
		if err != nil {
			t.Fatalf("send check with the suggestion: %v", err)
		}
		sug = append(sug, took)
		c.waitBox(t, "the suggestion back", func(text string) bool { return text == suggestion })
	}
	_, sugSend := send("check the logs", sendOpts{})
	c.waitBox(t, "Claude's suggestion in the box", func(text string) bool { return text == suggestion })

	// A draft: refused, left as it was (a Q typed after it lands right after its last letter), nothing to the model.
	turns := api.TurnCount()
	const draft = "fix the flaky test"
	typeDraft(draft, draft)
	first := refused(sendOpts{}, draft, true)
	if text, _ := c.box(t); text != draft {
		t.Fatalf("draft left as %q", text)
	}
	again := refused(sendOpts{}, draft, true) // remembered: not probed again
	if err := o.h.SendText(ctx, pane, "Q"); err != nil {
		t.Fatal(err)
	}
	c.waitBox(t, "the draft, then Q", func(text string) bool { return text == draft+"Q" })
	if err := o.h.SendText(ctx, pane, "\x7f"); err != nil {
		t.Fatal(err)
	}
	c.waitBox(t, "the draft as typed", func(text string) bool { return text == draft })
	if got := api.TurnCount(); got != turns {
		t.Fatalf("%d turns went to the model while the draft was refused", got-turns)
	}
	// Clear and send: the model gets the message alone.
	clearCheck, _ := send("summarize the change", sendOpts{ClearDraft: draft})
	c.waitBox(t, "Claude's suggestion in the box", func(text string) bool { return text == suggestion })

	// Several rows: refused without clearable; a clear_draft for them is refused too, the draft untouched.
	for _, d := range []struct{ typed, shown string }{
		{pasteStart + "line one\nline two" + pasteEnd, "line one\nline two"},
		{strings.Repeat("w", 200), ""},
	} {
		if err := o.h.SendText(ctx, pane, d.typed); err != nil {
			t.Fatal(err)
		}
		shown := d.shown
		c.waitBox(t, "the draft", func(text string) bool {
			if shown == "" && strings.Count(text, "w") == 200 { // a long line: Orca gives each row of the box a line
				shown = text
			}
			return text == shown
		})
		if !strings.Contains(shown, "\n") {
			t.Fatalf("a draft of several rows read as one: %q", shown)
		}
		refused(sendOpts{}, shown, false)
		refused(sendOpts{ClearDraft: shown}, shown, false)
		if text, _ := c.box(t); text != shown {
			t.Fatalf("draft left as %q, was %q", text, shown)
		}
		erase(strings.ReplaceAll(shown, "\n", ""))
	}
	// Claude got each message once and alone, as the transcript records them: no draft in front of one, no probe's or
	// clear's key in one, nothing else submitted.
	if got, want := o.typedMessages(t), []string{"say hello", "again", "check the logs", "summarize the change"}; !slices.Equal(got, want) || sent != len(want) {
		t.Fatalf("Claude got %q, want %q", got, want)
	}
	t.Logf("latency: send check, box empty (tip): median %v of %v", median(tip), tip)
	t.Logf("latency: send check, Claude's suggestion (probed): median %v of %v", median(sug), sug)
	t.Logf("latency: whole send (check + paste + enter): tip %v, suggestion %v", tipSend, sugSend)
	t.Logf("latency: draft refused: first %v (probed), again %v (remembered); clear and send's check %v", first, again, clearCheck)
}
