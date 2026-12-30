package nodekit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/pelletier/go-toml/v2"
)

// WriteTaskInstructionFile keeps instructions outside shell command lines and user messages.
// The file is shared by content and retained for later starts and terminal restores.
func WriteTaskInstructionFile(dataDir, text string) (string, error) {
	dir := taskInstructionDir(dataDir)
	if err := prepareTaskInstructionDir(dir); err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(text))
	path := filepath.Join(dir, hex.EncodeToString(sum[:])+".txt")
	if matchesPrivateTaskInstruction(path, text) {
		return path, nil
	}
	f, err := os.CreateTemp(dir, ".instructions-")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	if _, err = f.WriteString(text); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	if err = os.Rename(f.Name(), path); err != nil {
		// A concurrent start can have published the same file and already opened it on Windows.
		if matchesPrivateTaskInstruction(path, text) {
			return path, nil
		}
		return "", err
	}
	return path, nil
}

func taskInstructionDir(dataDir string) string { return filepath.Join(dataDir, "task-instructions") }

func matchesPrivateTaskInstruction(path, text string) bool {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || !privateTaskInstructionPath(path, st) {
		return false
	}
	kept, err := os.ReadFile(path)
	return err == nil && string(kept) == text
}

// TaskFallback appends the rules to the prompt ahead of any trailing image attachments.
func TaskFallback(prompt, rules string) string {
	if strings.TrimSpace(rules) == "" {
		return prompt
	}
	// Keep an image block at the end so terminal senders still recognize attachments.
	if i := strings.LastIndex(prompt, "\n\n<attached_images>"); i >= 0 && strings.HasSuffix(strings.TrimSpace(prompt), "</attached_images>") {
		return strings.TrimSpace(prompt[:i]) + "\n\n" + rules + prompt[i:]
	}
	return strings.TrimSpace(prompt) + "\n\n" + rules
}

// TaskFallbackPrompt folds task instructions and trailing attachments into a single user prompt.
func TaskFallbackPrompt(prompt, instructions, attachments string) string {
	return TaskFallback(TaskFallback(prompt, instructions), attachments)
}

// TaskInstructionChannelRuntime identifies runtime.sock dedicated task_instructions delivery.
const TaskInstructionChannelRuntime = "runtime"

// CodexProjectAllowsTaskInstructions checks every ancestor .codex/config.toml for existing instruction overrides.
func CodexProjectAllowsTaskInstructions(dir string) bool {
	for ; ; dir = filepath.Dir(dir) {
		if !CodexConfigAllowsTaskInstructions(filepath.Join(dir, ".codex", "config.toml")) {
			return false
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	return true
}

// CodexConfigAllowsTaskInstructions allows a missing file or a readable TOML file without instruction overrides.
func CodexConfigAllowsTaskInstructions(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return os.IsNotExist(err)
	}
	if !info.Mode().IsRegular() {
		return false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var config map[string]any
	if err := toml.Unmarshal(raw, &config); err != nil || codexConfigHasInstructions(config) {
		return false
	}
	profiles, _ := config["profiles"].(map[string]any)
	for _, value := range profiles {
		if profile, ok := value.(map[string]any); ok && codexConfigHasInstructions(profile) {
			return false
		}
	}
	return true
}

func codexConfigHasInstructions(config map[string]any) bool {
	for _, key := range [...]string{"developer_instructions", "instructions", "model_instructions_file", "experimental_instructions_file"} {
		if _, exists := config[key]; exists {
			return true
		}
	}
	return false
}

// TaskResumeFallback folds rules into a start or continuation prompt unless history already carries them,
// refusing a bare resume that would drop formerly dedicated instructions.
func TaskResumeFallback(ctx context.Context, prompt, rules string, resume bool, previousChannel string) (string, error) {
	if !resume {
		return TaskFallback(prompt, rules), nil
	}
	if previousChannel == "" {
		return prompt, nil
	}
	if strings.TrimSpace(prompt) == "" {
		b, _ := json.Marshal(map[string]any{"delivered": "none"})
		return "", &rpc.Error{
			Code:    "task_instructions_resume",
			Message: i18n.T(i18n.From(ctx), "rpc-errors.task_instructions_resume"),
			Data:    b,
		}
	}
	return TaskFallback(prompt, rules), nil
}

type runtimeTaskInstructionReceiptKey struct{}

// ClaudeProbeAllowsTaskInstructions checks whether a Claude launcher wrapper forwards --append-system-prompt-file
// without overriding or duplicating system prompt flags.
func ClaudeProbeAllowsTaskInstructions(agent string, args []string, marker string) bool {
	if agent != "claude" {
		return false
	}
	forwarded := false
	for i, a := range args {
		if a == "--append-system-prompt-file" && i+1 < len(args) && args[i+1] == marker {
			forwarded = true
		} else if strings.HasPrefix(a, "--append-system-prompt") || strings.HasPrefix(a, "--system-prompt") {
			return false
		}
	}
	return forwarded
}

// RuntimeTaskInstructionReceipt records the delivered echo text and confirmed channel from runtimeStartOn.
type RuntimeTaskInstructionReceipt struct {
	recorded   bool
	echoPrompt string
	channel    string
}

// EchoText returns the runtime-delivered prompt when recorded, falling back to fallbackPrompt otherwise.
func (r *RuntimeTaskInstructionReceipt) EchoText(fallbackPrompt string) string {
	if r != nil && r.recorded {
		return r.echoPrompt
	}
	return fallbackPrompt
}

// AttachResult injects task_instruction_channel into a successful session.start map response.
func (r *RuntimeTaskInstructionReceipt) AttachResult(result any, err error) {
	if r == nil || err != nil || r.channel == "" {
		return
	}
	if m, ok := result.(map[string]any); ok {
		m["task_instruction_channel"] = r.channel
	}
}

// WithRuntimeTaskInstructionReceipt attaches a receipt carrier to a session.start context.
func WithRuntimeTaskInstructionReceipt(ctx context.Context, receipt *RuntimeTaskInstructionReceipt) context.Context {
	return context.WithValue(ctx, runtimeTaskInstructionReceiptKey{}, receipt)
}

// RecordRuntimeTaskInstructionReceipt records the final echo text and dedicated channel for the start receipt.
func RecordRuntimeTaskInstructionReceipt(ctx context.Context, echoPrompt, channel string) {
	if receipt, _ := ctx.Value(runtimeTaskInstructionReceiptKey{}).(*RuntimeTaskInstructionReceipt); receipt != nil {
		receipt.recorded = true
		receipt.echoPrompt = echoPrompt
		receipt.channel = channel
	}
}

// ResolveRuntimeTaskInstructions decides whether a runtime.sock start/resume carries task instructions
// on its dedicated system-rule channel or falls back to appending them ahead of trailing attachments.
func ResolveRuntimeTaskInstructions(ctx context.Context, prompt, taskInstructions, taskAttachments, resume string, continueFollowUp, supportsDedicated bool, prevInstructions, prevChannel string) (wirePrompt, wireInstructions, effectiveRules, channel string, trackState bool, err error) {
	wirePrompt = prompt
	effectiveRules = taskInstructions
	if resume != "" && effectiveRules == "" {
		effectiveRules = prevInstructions
	}
	if effectiveRules != "" {
		switch {
		case supportsDedicated && (resume == "" || taskInstructions != "" || prevChannel != ""):
			wireInstructions = effectiveRules
			channel = TaskInstructionChannelRuntime
			trackState = true
		case resume != "" && taskInstructions == "" && continueFollowUp:
			// continueInRuntime applies TaskResumeFallback to the immediate follow-up send instead of the empty takeover prompt.
		default:
			wirePrompt, err = TaskResumeFallback(ctx, wirePrompt, effectiveRules, resume != "", prevChannel)
			if err != nil {
				return "", "", "", "", false, err
			}
			trackState = resume == "" || prevChannel != "" || taskInstructions != ""
		}
	}
	wirePrompt = TaskFallback(wirePrompt, taskAttachments)
	return wirePrompt, wireInstructions, effectiveRules, channel, trackState, nil
}

// ApplyRuntimeTaskInstructionFallback clears the dedicated channel when a capable runtime reports CLI fallback.
func ApplyRuntimeTaskInstructionFallback(fallback, deferMCP bool, prompt, instructions, attachments, wirePrompt, channel string) (nextChannel, echoPrompt string) {
	if !fallback || channel == "" {
		return channel, wirePrompt
	}
	if !deferMCP {
		return "", TaskFallbackPrompt(prompt, instructions, attachments)
	}
	return "", wirePrompt
}
