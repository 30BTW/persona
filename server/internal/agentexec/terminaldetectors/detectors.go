// Built-in read-only terminal detectors for the four Persona core families:
// Claude Code, Codex, Antigravity (agy) and TRAE CLI (traex).
//
// These are pure functions of an agentexec.TerminalSnapshot: they never read
// the process table, the filesystem or a socket and never mutate the host. The
// node collects the pane facts (foreground argv, environment, writer locks and
// native host status) and reduces them to a snapshot; the recognition rules
// here mirror the established node/host rules so the SPI is the same authority
// the central switch used. The node-owned, filesystem/process-coupled passes
// stay in internal/node; this package only owns the deterministic recognition.
//
// The priority is the generalized traex order: explicit argv/resume first, then
// per-pane writer lock / environment binding, then native host status, then
// title/screen heuristics. Title and screen never identify a family on their
// own in the existing rules (a stale title survives an exited program), so they
// corroborate an argv/env/host claim or drive state classification; the one
// branded fallback (the default "Claude Code" title) is gated on a non-shell
// foreground and stays low confidence.
//
// This is a library layer: the contract DTOs and arbitrator live in
// internal/agentexec (a pure contract), while these rules may reuse the
// established host command classifiers and the codex/traex grammar core.
//
//persona:layer library
package terminaldetectors

import (
	"context"
	"errors"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/agentexec"
)

// errNilRegistry is returned when assembly asks to register into a nil table.
var errNilRegistry = errors.New("builtin: cannot register terminal detectors into a nil registry")

// RegisterBuiltinTerminalDetectors registers the four built-in detectors into
// r's Detectors table under their canonical adapter keys. It is assembly-time;
// a duplicate key is a programming error and returned.
func RegisterBuiltinTerminalDetectors(r *agentexec.Registry) error {
	if r == nil {
		return errNilRegistry
	}
	entries := []struct {
		key      agentexec.AdapterKey
		detector agentexec.TerminalDetector
	}{
		{agentexec.AdapterKey{Family: agentexec.FamilyClaude, Protocol: agentexec.ProtocolCLI}, ClaudeTerminalDetector{}},
		{agentexec.AdapterKey{Family: agentexec.FamilyCodex, Protocol: agentexec.ProtocolAppServer}, CodexTerminalDetector{}},
		{agentexec.AdapterKey{Family: agentexec.FamilyAgy, Protocol: agentexec.ProtocolACP}, AgyTerminalDetector{}},
		{agentexec.AdapterKey{Family: agentexec.FamilyTraex, Protocol: agentexec.ProtocolCLI}, TraexTerminalDetector{}},
	}
	for _, e := range entries {
		if err := r.Detectors.Register(e.key, e.detector); err != nil {
			return err
		}
	}
	return nil
}

// Detector constructors are stateless; the registered values are safe for
// concurrent Detect calls.

// ClaudeTerminalDetector recognizes Claude Code panes.
type ClaudeTerminalDetector struct{}

// Detect implements agentexec.TerminalDetector.
func (ClaudeTerminalDetector) Detect(_ context.Context, panes []agentexec.TerminalSnapshot) ([]agentexec.PaneClaim, error) {
	out := make([]agentexec.PaneClaim, 0, len(panes))
	for _, snap := range panes {
		if c, ok := detectClaude(snap); ok {
			out = append(out, c)
		}
	}
	return out, nil
}

// ClassifyState implements agentexec.TerminalClaimer.
func (ClaudeTerminalDetector) ClassifyState(_ context.Context, snap agentexec.TerminalSnapshot) (agentexec.TerminalState, error) {
	return ClassifySnapshotState(snap), nil
}

// CodexTerminalDetector recognizes Codex panes.
type CodexTerminalDetector struct{}

// Detect implements agentexec.TerminalDetector.
func (CodexTerminalDetector) Detect(_ context.Context, panes []agentexec.TerminalSnapshot) ([]agentexec.PaneClaim, error) {
	out := make([]agentexec.PaneClaim, 0, len(panes))
	for _, snap := range panes {
		if c, ok := detectCodex(snap); ok {
			out = append(out, c)
		}
	}
	return out, nil
}

// ClassifyState implements agentexec.TerminalClaimer.
func (CodexTerminalDetector) ClassifyState(_ context.Context, snap agentexec.TerminalSnapshot) (agentexec.TerminalState, error) {
	return ClassifySnapshotState(snap), nil
}

// AgyTerminalDetector recognizes Antigravity (agy) panes.
type AgyTerminalDetector struct{}

// Detect implements agentexec.TerminalDetector.
func (AgyTerminalDetector) Detect(_ context.Context, panes []agentexec.TerminalSnapshot) ([]agentexec.PaneClaim, error) {
	out := make([]agentexec.PaneClaim, 0, len(panes))
	for _, snap := range panes {
		if c, ok := detectAgy(snap); ok {
			out = append(out, c)
		}
	}
	return out, nil
}

// ClassifyState implements agentexec.TerminalClaimer.
func (AgyTerminalDetector) ClassifyState(_ context.Context, snap agentexec.TerminalSnapshot) (agentexec.TerminalState, error) {
	return ClassifySnapshotState(snap), nil
}

// TraexTerminalDetector recognizes TRAE CLI panes, including the shared
// app-server writer guard.
type TraexTerminalDetector struct{}

// Detect implements agentexec.TerminalDetector.
func (TraexTerminalDetector) Detect(_ context.Context, panes []agentexec.TerminalSnapshot) ([]agentexec.PaneClaim, error) {
	out := make([]agentexec.PaneClaim, 0, len(panes))
	for _, snap := range panes {
		if c, ok := detectTraex(snap); ok {
			out = append(out, c)
		}
	}
	return out, nil
}

// ClassifyState implements agentexec.TerminalClaimer.
func (TraexTerminalDetector) ClassifyState(_ context.Context, snap agentexec.TerminalSnapshot) (agentexec.TerminalState, error) {
	return ClassifySnapshotState(snap), nil
}

// ---- shared pure helpers ----

// validSessionID mirrors nodeclient.ValidSessionID's lenient grammar: 8..64
// characters of hex digits and hyphens. Claude argv ids such as an 8-hex
// short id are accepted; this is deliberately not a strict UUID.
func validSessionID(id string) bool {
	if len(id) < 8 || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case '0' <= c && c <= '9', 'a' <= c && c <= 'f', 'A' <= c && c <= 'F', c == '-':
		default:
			return false
		}
	}
	return true
}

var strictUUIDRe = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func validUUID(id string) bool { return strictUUIDRe.MatchString(id) }

// argvBase returns the lower-cased base program name of argv0 with common
// executable/script extensions stripped. Both slash styles are handled so a
// Windows fixture path is classified on a Linux test runner.
func argvBase(arg0 string) string {
	if arg0 == "" {
		return ""
	}
	a := strings.ReplaceAll(arg0, "\\", "/")
	b := path.Base(a)
	b = strings.TrimSuffix(b, ".exe")
	b = strings.TrimSuffix(b, ".cmd")
	b = strings.TrimSuffix(b, ".bat")
	return strings.ToLower(b)
}

var shellPrograms = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true, "ash": true,
	"ksh": true, "fish": true, "pwsh": true, "powershell": true, "cmd": true,
}

func isShellArgv(argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	return shellPrograms[argvBase(argv[0])]
}

// envTruthy mirrors the node marker rule: a non-empty value that is not
// 0/false/no (case-insensitive).
func envTruthy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "0", "false", "no":
		return false
	default:
		return true
	}
}

// hostAppFamily maps the native OSC 7501 status.app token to a family, matching
// herdr-core's hcAgents table. Unknown tokens map to "".
func hostAppFamily(app string) agentexec.Family {
	switch strings.ToLower(strings.TrimSpace(app)) {
	case "claude-code", "claude":
		return agentexec.FamilyClaude
	case "codex":
		return agentexec.FamilyCodex
	case "antigravity":
		return agentexec.FamilyAgy
	case "traex", "traecli", "trae-cli", "trae_cli", "trae":
		return agentexec.FamilyTraex
	default:
		return ""
	}
}

// leadingSpinnerRune reports the first non-space rune and whether it is a busy
// spinner glyph (braille patterns, quarter-circle frames or the ✳ waiting mark).
func leadingSpinnerRune(title string) (r rune, ok bool) {
	t := strings.TrimSpace(title)
	if t == "" {
		return 0, false
	}
	r, _ = utf8.DecodeRuneInString(t)
	switch {
	case r >= 0x2800 && r <= 0x28FF, r >= 0x25D0 && r <= 0x25D3, r == '✳':
		return r, true
	default:
		return r, false
	}
}

// ClassifySnapshotState reduces the closed snapshot hints to a lifecycle state.
// It is conservative: absent positive evidence returns unknown rather than
// guessing idle/done. Host status wins when the host reported a real state.
func ClassifySnapshotState(snap agentexec.TerminalSnapshot) agentexec.TerminalState {
	if snap.HostStatus.Valid() && snap.HostStatus != agentexec.TerminalStateUnknown {
		return snap.HostStatus
	}
	if snap.ScreenHint.NumberedChoice {
		return agentexec.TerminalStateBlocked
	}
	if snap.ScreenHint.Spinner || snap.ScreenHint.InterruptHint {
		return agentexec.TerminalStateWorking
	}
	if strings.Contains(snap.RawTitle, "Action Required") {
		return agentexec.TerminalStateBlocked
	}
	if _, spinner := leadingSpinnerRune(snap.RawTitle); spinner {
		return agentexec.TerminalStateWorking
	}
	return agentexec.TerminalStateUnknown
}

func claim(pane agentexec.PaneRef, adapter agentexec.AdapterKey, session agentexec.SessionID,
	conf agentexec.ClaimConfidence, evidence ...agentexec.ClaimEvidence) agentexec.PaneClaim {
	return agentexec.PaneClaim{
		Adapter:    adapter,
		Pane:       pane,
		SessionID:  session,
		Evidence:   evidence,
		Confidence: conf,
	}
}
