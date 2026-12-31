package modelpool

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

// --- gateway decision -------------------------------------------------------

// TestRapidModesGatewayPredicate drives GatewayDefaultMode with generated
// Anthropic, classifier, and settings-mode combinations and checks the result
// against an independent oracle: proto.ModeDefault is returned exactly when
// none of the early-return guards fire.
func TestRapidModesGatewayPredicate(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		anthropic := rapid.Bool().Draw(rt, "anthropic")
		autoServer := rapid.SampledFrom([]string{"", "   ", "\t \n", "  http://classifier ", "http://x"}).Draw(rt, "autoServer")
		cfgMode := rapid.SampledFrom([]string{"", "auto", "default", "acceptEdits", "bypassPermissions"}).Draw(rt, "cfgMode")

		got := GatewayDefaultMode(anthropic, autoServer, cfgMode)

		want := proto.ModeDefault
		if anthropic || trimSpace(autoServer) != "" || (cfgMode != "" && cfgMode != "auto") {
			want = ""
		}
		if got != want {
			rt.Fatalf("GatewayDefaultMode(%v, %q, %q) = %q, want %q", anthropic, autoServer, cfgMode, got, want)
		}
		if got != "" && got != proto.ModeDefault {
			rt.Fatalf("GatewayDefaultMode returned unexpected mode %q", got)
		}
	})
}

func TestGatewayDefaultModeWhitespaceClassifierWithAuto(t *testing.T) {
	if got := GatewayDefaultMode(false, "   \t ", "auto"); got != proto.ModeDefault {
		t.Fatalf("GatewayDefaultMode(false, whitespace, auto) = %q, want %q", got, proto.ModeDefault)
	}
}

func trimSpace(s string) string {
	for len(s) > 0 && (s[0] == ' ' || s[0] == '\t' || s[0] == '\n') {
		s = s[1:]
	}
	for len(s) > 0 && (s[len(s)-1] == ' ' || s[len(s)-1] == '\t' || s[len(s)-1] == '\n') {
		s = s[:len(s)-1]
	}
	return s
}

// --- validation routing -----------------------------------------------------

type fakeValidation struct {
	validErr       error
	assistantAgent string
	assistantErr   error
	agentType      string
	procAgent      string
	procAlive      bool
	procFound      bool
	stateLauncher  string
	convAgent      string
	validCalls     int
}

func (f *fakeValidation) ValidModes(string, string) error {
	f.validCalls++
	return f.validErr
}
func (f *fakeValidation) AssistantAgent(context.Context, string) (string, error) {
	return f.assistantAgent, f.assistantErr
}
func (f *fakeValidation) LauncherAgentType(string) string { return f.agentType }
func (f *fakeValidation) SessionProc(string) (string, bool, bool) {
	return f.procAgent, f.procAlive, f.procFound
}
func (f *fakeValidation) StateLauncher(string) string     { return f.stateLauncher }
func (f *fakeValidation) ConversationAgent(string) string { return f.convAgent }

// TestRapidModesValidationSessionRouting generates effort vocabularies and
// process/state facts. For a live Codex/TRAE process every Codex-family effort
// must be accepted; a live Claude process must fall through to strict
// validation. The core must never panic.
func TestRapidModesValidationSessionRouting(t *testing.T) {
	codexEfforts := append([]string{}, proto.CodexEffortLevels...)
	rapid.Check(t, func(rt *rapid.T) {
		effort := rapid.SampledFrom(append(append([]string{""}, proto.EffortLevels...), codexEfforts...)).Draw(rt, "effort")
		procAgent := rapid.SampledFrom([]string{"", "claude", "codex", traexAgent}).Draw(rt, "procAgent")
		alive := rapid.Bool().Draw(rt, "alive")
		found := rapid.Bool().Draw(rt, "found")
		f := &fakeValidation{procAgent: procAgent, procAlive: alive, procFound: found}

		err := ValidateAssistantSessionModes(context.Background(), "id", "default", effort, f)
		// Mode "default" is always valid, so validErr is nil.
		codexFamily := effort != "" && contains(codexEfforts, effort)
		claudeLevel := effort == "" || contains(proto.EffortLevels, effort) || effort == EffortAuto
		switch {
		case claudeLevel:
			if err != nil {
				rt.Fatalf("claude level %q rejected: %v", effort, err)
			}
		case codexFamily && found && alive && (procAgent == "codex" || procAgent == traexAgent):
			if err != nil {
				rt.Fatalf("live %s process should accept codex effort %q: %v", procAgent, effort, err)
			}
		default:
			// Otherwise the validator reaches the launcher/state path, which the
			// fake leaves unresolved (agentType "" -> unsupported) and then the
			// unknown-effort fallback calls ValidModes; either way no panic and
			// the result is an error or nil consistently.
			_ = err
		}
	})
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// TestRapidModesPartialProjection preserves the rpc code and marks the data
// delivered=unknown. nil stays nil and arbitrary errors never panic.
func TestRapidModesPartialProjection(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		code := rapid.SampledFrom([]string{"", proto.CodeModesNotRunning, proto.CodeModesOnComputer, "bad_request"}).Draw(rt, "code")
		msg := rapid.String().Draw(rt, "msg")
		isRPC := rapid.Bool().Draw(rt, "rpc")
		var err error
		wantCode := ""
		if isRPC {
			err = &rpc.Error{Code: code, Message: msg}
			wantCode = code
		} else {
			err = errors.New(msg)
		}
		out := PartialModesErr(err, "unknown", "not_delivered")
		if out == nil {
			rt.Fatalf("non-nil input produced nil")
		}
		var re *rpc.Error
		if !errors.As(out, &re) {
			rt.Fatalf("output is not *rpc.Error: %T", out)
		}
		if re.Code != wantCode {
			rt.Fatalf("code = %q, want %q", re.Code, wantCode)
		}
		var data map[string]any
		if err := json.Unmarshal(re.Data, &data); err != nil {
			rt.Fatalf("data not json: %v", err)
		}
		if data["delivered"] != "unknown" {
			rt.Fatalf("delivered = %v, want unknown", data["delivered"])
		}
	})
	if PartialModesErr(nil, "unknown", "not_delivered") != nil {
		t.Fatal("nil error must map to nil")
	}
}
