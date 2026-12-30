package nodekit

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestTaskInstructionFileReuseAndRecreate(t *testing.T) {
	dir := t.TempDir()
	rules := "Keep scope.\n<closeout status=\"done\">\n</closeout>"
	file, err := WriteTaskInstructionFile(dir, rules)
	if err != nil {
		t.Fatal(err)
	}
	again, err := WriteTaskInstructionFile(dir, rules)
	if err != nil || again != file {
		t.Fatalf("file=%q, %v", again, err)
	}
	raw, err := os.ReadFile(file)
	if err != nil || string(raw) != rules {
		t.Fatalf("policy=%q %v", raw, err)
	}
	if info, err := os.Stat(file); err != nil || (osproc.PosixFileMode && info.Mode().Perm() != 0o600) {
		t.Fatalf("instructions are not private: %v, %v", info, err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if restored, err := WriteTaskInstructionFile(dir, rules); err != nil || restored != file {
		t.Fatalf("recreate instructions: %q, %v", restored, err)
	}
	if raw, err := os.ReadFile(file); err != nil || string(raw) != rules {
		t.Fatalf("recreated instructions changed: %v", err)
	}
}

func TestTaskInstructionsFallbackKeepsAssignmentAndImages(t *testing.T) {
	prompt := "Summarize the checks\n\n<attached_images>\n/image.png\n</attached_images>"
	got := TaskFallback(prompt, "Keep scope")
	if !strings.HasPrefix(got, "Summarize the checks") || !strings.HasSuffix(got, "</attached_images>") || strings.Count(got, "Keep scope") != 1 {
		t.Fatal(got)
	}
}

func TestResolveRuntimeTaskInstructions(t *testing.T) {
	const (
		prompt      = "Inspect the failing test."
		rules       = "Keep the accepted task scope."
		attachments = "<attached_images>\n/tmp/screen.png\n</attached_images>"
	)
	rpcCode := func(err error) string {
		var re *rpc.Error
		if errors.As(err, &re) {
			return re.Code
		}
		return ""
	}

	t.Run("fresh dedicated start keeps prompt clean and appends attachments", func(t *testing.T) {
		wirePrompt, wireRules, effective, channel, track, err := ResolveRuntimeTaskInstructions(context.Background(), prompt, rules, attachments, "", false, true, "", "")
		if err != nil {
			t.Fatal(err)
		}
		if wireRules != rules || effective != rules || channel != TaskInstructionChannelRuntime || !track {
			t.Fatalf("wireRules=%q effective=%q channel=%q track=%v", wireRules, effective, channel, track)
		}
		if want := prompt + "\n\n" + attachments; wirePrompt != want {
			t.Fatalf("wire=%q, want %q", wirePrompt, want)
		}
	})

	t.Run("fresh legacy start folds rules ahead of attachments", func(t *testing.T) {
		wirePrompt, wireRules, effective, channel, track, err := ResolveRuntimeTaskInstructions(context.Background(), prompt, rules, attachments, "", false, false, "", "")
		if err != nil {
			t.Fatal(err)
		}
		if wireRules != "" || effective != rules || channel != "" || !track {
			t.Fatalf("wireRules=%q effective=%q channel=%q track=%v", wireRules, effective, channel, track)
		}
		if want := prompt + "\n\n" + rules + "\n\n" + attachments; wirePrompt != want {
			t.Fatalf("wire=%q, want %q", wirePrompt, want)
		}
	})

	t.Run("bare resume on capable runtime preserves dedicated channel", func(t *testing.T) {
		wirePrompt, wireRules, effective, channel, track, err := ResolveRuntimeTaskInstructions(context.Background(), "", "", "", "s1", false, true, rules, TaskInstructionChannelRuntime)
		if err != nil || wirePrompt != "" || wireRules != rules || effective != rules || channel != TaskInstructionChannelRuntime || !track {
			t.Fatalf("wirePrompt=%q wireRules=%q effective=%q channel=%q track=%v err=%v", wirePrompt, wireRules, effective, channel, track, err)
		}
	})

	t.Run("bare resume of fallback history session does not repeat rules or refuse", func(t *testing.T) {
		for _, supports := range []bool{true, false} {
			wirePrompt, wireRules, _, channel, track, err := ResolveRuntimeTaskInstructions(context.Background(), "", "", "", "s1", false, supports, rules, "")
			if err != nil || wirePrompt != "" || wireRules != "" || channel != "" || track {
				t.Fatalf("supports=%v wirePrompt=%q wireRules=%q channel=%q track=%v err=%v", supports, wirePrompt, wireRules, channel, track, err)
			}
		}
	})

	t.Run("downgraded resume appends on explicit prompt and refuses bare resume", func(t *testing.T) {
		if _, _, _, _, _, err := ResolveRuntimeTaskInstructions(context.Background(), "", "", "", "s1", false, false, rules, TaskInstructionChannelRuntime); rpcCode(err) != "task_instructions_resume" {
			t.Fatalf("bare downgraded resume err=%v, want task_instructions_resume", err)
		}
		wirePrompt, wireRules, effective, channel, track, err := ResolveRuntimeTaskInstructions(context.Background(), "Continue", "", "", "s1", false, false, rules, TaskInstructionChannelRuntime)
		if err != nil || wirePrompt != "Continue\n\n"+rules || wireRules != "" || effective != rules || channel != "" || !track {
			t.Fatalf("explicit downgraded resume wirePrompt=%q wireRules=%q effective=%q channel=%q track=%v err=%v", wirePrompt, wireRules, effective, channel, track, err)
		}
	})

	t.Run("continueInRuntime takeover defers fallback to follow-up send without refusal", func(t *testing.T) {
		wirePrompt, wireRules, _, channel, track, err := ResolveRuntimeTaskInstructions(context.Background(), "", "", "", "s1", true, false, rules, "claude")
		if err != nil || wirePrompt != "" || wireRules != "" || channel != "" || track {
			t.Fatalf("continueInRuntime wirePrompt=%q wireRules=%q channel=%q track=%v err=%v", wirePrompt, wireRules, channel, track, err)
		}
	})

	t.Run("isolated starts disable dedicated channel so immediate and deferred paths stay lossless", func(t *testing.T) {
		wirePrompt, wireRules, effective, channel, track, err := ResolveRuntimeTaskInstructions(context.Background(), prompt, rules, attachments, "", false, false, "", "")
		if err != nil {
			t.Fatal(err)
		}
		if wireRules != "" || effective != rules || channel != "" || !track {
			t.Fatalf("isolated start wireRules=%q effective=%q channel=%q track=%v", wireRules, effective, channel, track)
		}
		if want := prompt + "\n\n" + rules + "\n\n" + attachments; wirePrompt != want {
			t.Fatalf("isolated start wirePrompt=%q, want %q", wirePrompt, want)
		}
	})

	t.Run("CLI fallback reply clears dedicated channel and restores immediate echo", func(t *testing.T) {
		wirePrompt, _, _, channel, _, err := ResolveRuntimeTaskInstructions(context.Background(), prompt, rules, attachments, "", false, true, "", "")
		if err != nil {
			t.Fatal(err)
		}
		nextChannel, echoPrompt := ApplyRuntimeTaskInstructionFallback(true, false, prompt, rules, attachments, wirePrompt, channel)
		if nextChannel != "" || echoPrompt != prompt+"\n\n"+rules+"\n\n"+attachments {
			t.Fatalf("immediate fallback nextChannel=%q echoPrompt=%q", nextChannel, echoPrompt)
		}
		deferredChannel, deferredEcho := ApplyRuntimeTaskInstructionFallback(true, true, prompt, rules, attachments, wirePrompt, channel)
		if deferredChannel != "" || deferredEcho != wirePrompt {
			t.Fatalf("deferred fallback deferredChannel=%q deferredEcho=%q", deferredChannel, deferredEcho)
		}
	})

	t.Run("receipt carries recorded echo and attaches channel to result map", func(t *testing.T) {
		var r RuntimeTaskInstructionReceipt
		ctx := WithRuntimeTaskInstructionReceipt(context.Background(), &r)
		RecordRuntimeTaskInstructionReceipt(ctx, "clean prompt", TaskInstructionChannelRuntime)
		if got := r.EchoText("fallback"); got != "clean prompt" {
			t.Fatalf("EchoText = %q, want clean prompt", got)
		}
		res := map[string]any{"session": "s1"}
		r.AttachResult(res, nil)
		if res["task_instruction_channel"] != TaskInstructionChannelRuntime {
			t.Fatalf("AttachResult did not set channel: %+v", res)
		}
	})
}
