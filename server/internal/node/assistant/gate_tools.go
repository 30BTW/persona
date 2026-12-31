// Wave 12-3 runtime gate-tool and skill/instruction restoration core. The
// node root owns Lark configuration/credential leases, the phone approval
// outcome type and the skills mutex; this package runs the gate tool policy,
// script execution and instruction fallback behind the narrow GateDeps port.
package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/identity"
	larkgate "github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// gateToolTimeout bounds one gated tool run.
const gateToolTimeout = 6 * time.Minute

// gateOutputCap is how much of a gated command's output returns to the
// assistant before gateOutputNotice follows it.
const gateOutputCap = 64 * 1024

// gateOutputNotice tells the model the output was truncated.
const gateOutputNotice = "\n\u2026\uff08\u8f93\u51fa\u592a\u957f\uff0c\u540e\u9762\u7684\u6ca1\u6709\u653e\u8fdb\u6765\uff1b\u7528 -o \u5199\u5230\u6587\u4ef6\u91cc\u518d\u8bfb\uff09"

// LarkGateOutcome is the node phone-approval result projected without the
// root outcome type.
type LarkGateOutcome struct {
	decision   string
	reason     string
	userNote   string
	editedText string
	editedFrom string
	card       proto.LarkLetThrough
	pending    bool
	dismiss    bool
	userDenied bool
}

// NewLarkGateOutcome builds an approval-outcome projection.
func NewLarkGateOutcome(decision, reason, userNote, editedText, editedFrom string, card proto.LarkLetThrough, pending, dismiss, userDenied bool) LarkGateOutcome {
	return LarkGateOutcome{
		decision: decision, reason: reason, userNote: userNote,
		editedText: editedText, editedFrom: editedFrom, card: card,
		pending: pending, dismiss: dismiss, userDenied: userDenied,
	}
}

// Decision returns "allow" when the gate passed.
func (o LarkGateOutcome) Decision() string { return o.decision }

// Reason returns the gate's plain-text reason.
func (o LarkGateOutcome) Reason() string { return o.reason }

// UserNote returns the user's deny note.
func (o LarkGateOutcome) UserNote() string { return o.userNote }

// EditedText returns the phone-edited text.
func (o LarkGateOutcome) EditedText() string { return o.editedText }

// EditedFrom returns the text the edit replaced.
func (o LarkGateOutcome) EditedFrom() string { return o.editedFrom }

// Card returns the let-through card to mutate and apply.
func (o LarkGateOutcome) Card() proto.LarkLetThrough { return o.card }

// Pending reports a detached pending card.
func (o LarkGateOutcome) Pending() bool { return o.pending }

// Dismiss reports the user dismissed the approval.
func (o LarkGateOutcome) Dismiss() bool { return o.dismiss }

// UserDenied reports an explicit user deny.
func (o LarkGateOutcome) UserDenied() bool { return o.userDenied }

// gateScriptDeps is the process preparation runGateScript needs; the node
// root implements it through GateDeps because it only touches package
// environment and process-group helpers.
type gateScriptDeps interface {
	BaseEnv() []string
	PrepareCommand(cmd *exec.Cmd)
}

// GateDeps is the node state the runtime gate/skills core needs.
type GateDeps interface {
	gateScriptDeps
	Lark(ctx context.Context) proto.AssistantLark
	GateScript(cwd string, g *proto.CommandGate) string
	StateCwd(session string) string
	Home() string
	LarkEnv(cwd, session string) (env []string, release func())
	RuntimeTitle(session string) (string, bool)
	EditableCall(cfg proto.AssistantLark, command, cwd string) (call any, original string, editable bool)
	CheckOutcome(ctx context.Context, session, cwd, command string, ix proto.Interaction) (LarkGateOutcome, error)
	ApplyEdit(ctx context.Context, cfg proto.AssistantLark, session string, card proto.LarkLetThrough, call any, edited string) error
	DirectoryPrepared(cwd string) bool
	InstructionPrepared(cwd string) bool
	SyncSkillDir(cwd, target string)
	LockSkills()
	UnlockSkills()
	Logf(format string, args ...any)
	RandHex(n int) string
}

// RuntimeInstructionsWithTools builds the runtime first-turn instructions and
// appends the gates whose skill script exists on disk.
func RuntimeInstructionsWithTools(d GateDeps, cwd, memDir string, memoryTools, writer bool) string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cfg := d.Lark(ctx)
	r := prompts.RuntimeInstructions{Dir: memDir, MemoryTools: memoryTools, PrimaryMemoryWriter: writer}
	for _, g := range cfg.Gates {
		if g.Tool != nil && d.GateScript(cwd, &g) != "" {
			r.Gates = append(r.Gates, prompts.RuntimeGate{Title: g.Title, Command: g.Command, Tool: g.Tool.Name})
		}
	}
	return runtimeextras.FirstTurnInstructions(r)
}

// AssistantRuntimeSkillsForSend refreshes skills only while the process still
// has the prepare connector state; otherwise it restores the instruction
// fallback.
func AssistantRuntimeSkillsForSend(d GateDeps, cwd string) {
	if d.DirectoryPrepared(cwd) {
		AssistantRuntimeSkills(d, cwd)
		return
	}
	if d.InstructionPrepared(cwd) {
		restoreInstructionFallback(d, cwd)
	}
}

// AssistantRuntimeSkills syncs the assistant skills into a runtime project's
// .agents/skills directory and restores the instruction fallback.
func AssistantRuntimeSkills(d GateDeps, cwd string) {
	d.SyncSkillDir(cwd, filepath.Join(cwd, ".agents", "skills"))
	restoreInstructionFallback(d, cwd)
}

// restoreInstructionFallback restores the complete instruction files when the
// views mode was selected and its guide is no longer prepared.
func restoreInstructionFallback(d GateDeps, cwd string) {
	d.LockSkills()
	defer d.UnlockSkills()
	if assistantskills.ViewsGuideReady(cwd) {
		return
	}
	mode, err := os.ReadFile(filepath.Join(cwd, AssistantInstructionMode))
	if err != nil || string(mode) != AssistantInstructionModeViews {
		return // compact view instructions were never selected for this directory
	}
	full, err := os.ReadFile(filepath.Join(cwd, AssistantInstructionFallback))
	if err != nil {
		d.Logf("assistant: restore complete instructions: %v", err)
		return
	}
	nonClaude, err := os.ReadFile(filepath.Join(cwd, AssistantNonClaudeFallback))
	if err != nil && !os.IsNotExist(err) {
		d.Logf("assistant: restore complete non-Claude instructions: %v", err)
		return
	}
	if err := WriteAssistantInstructionFiles(cwd, string(full), string(nonClaude)); err != nil {
		d.Logf("assistant: restore complete instructions: %v", err)
		return
	}
	// Stay on the complete form until a later prepare verifies the managed skill again.
	if err := WriteIfChanged(filepath.Join(cwd, AssistantInstructionMode), []byte(AssistantInstructionModeFull)); err != nil {
		d.Logf("assistant: record complete-instruction fallback: %v", err)
	}
}

// GateTool finds the command gate offering the runtime tool name.
func GateTool(d GateDeps, name string) *proto.CommandGate {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, g := range d.Lark(ctx).Gates {
		if g.Tool != nil && g.Tool.Name == name {
			return &g
		}
	}
	return nil
}

// GateTools lists runtime tools of gates whose skill is present on disk.
func GateTools(d GateDeps) []proto.Tool {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var out []proto.Tool
	for _, g := range d.Lark(ctx).Gates {
		if g.Tool == nil || g.Tool.Name == "" {
			continue
		}
		if d.GateScript(identity.AssistantDir(d.Home()), &g) == "" {
			continue
		}
		out = append(out, proto.Tool{Name: g.Tool.Name, Description: g.Tool.Description, InputSchema: gateToolSchema(g),
			Shell: []string{g.Command, g.Script}})
	}
	return out
}

// gateToolSchema builds the JSON input schema for a gate tool.
func gateToolSchema(g proto.CommandGate) json.RawMessage {
	raw, _ := json.Marshal(map[string]any{"type": "object", "required": []string{"args"}, "properties": map[string]any{
		"args": map[string]any{"type": "array", "items": map[string]any{"type": "string"},
			"description": "The words after " + g.Command + ": METHOD PATH [JSON body] and its flags, one per item"}}})
	return raw
}

// AssistantGateTool runs a gated command after the phone gate decision, then
// executes its skill script with the gate credentials in its environment.
func AssistantGateTool(ctx context.Context, d GateDeps, g *proto.CommandGate, session string, raw json.RawMessage) proto.ToolResult {
	var a struct {
		Args []string `json:"args"`
	}
	if json.Unmarshal(raw, &a) != nil || len(a.Args) == 0 {
		return proto.TextResult(`args: the words after `+g.Command+`, e.g. ["GET", "/me"]`, true)
	}
	if larkgate.GateUsageRequested(a.Args) {
		return proto.TextResult(larkgate.GateUsageText(g.Command), true)
	}
	cwd := d.StateCwd(session)
	if cwd == "" {
		cwd = identity.AssistantDir(d.Home())
	}
	env, release := d.LarkEnv(cwd, session) // also syncs the skills into .claude/skills
	defer release()
	script := d.GateScript(cwd, g)
	if script == "" {
		return proto.TextResult("\u8fd9\u53f0\u7535\u8111\u4e0a\u6ca1\u6709 "+g.Command+" \u6240\u5728\u7684\u6280\u80fd\uff08"+g.Script+"\uff09", true)
	}
	words := make([]string, len(a.Args))
	for i, w := range a.Args {
		words[i] = osproc.ShellQuote(w)
	}
	command := g.Command + " " + strings.Join(words, " ")
	ix := proto.Interaction{
		ID:           "ix_" + d.RandHex(6),
		SessionID:    session,
		Cwd:          cwd,
		CreatedAt:    time.Now().UTC(),
		ExpiresAt:    time.Now().Add(nodeclient.HookTimeout).UTC(),
		ToolName:     g.Tool.Name,
		ToolInput:    raw,
		SessionTitle: filepath.Base(cwd),
	}
	if title, ok := d.RuntimeTitle(session); ok && title != "" {
		ix.SessionTitle = title
	}
	cfg := d.Lark(ctx)
	call, original, editable := d.EditableCall(cfg, command, cwd)
	if editable {
		ix.EditableText = original
	}
	out, err := d.CheckOutcome(ctx, session, cwd, command, ix)
	if err != nil {
		return proto.TextResult("\u6ca1\u6709\u6267\u884c\uff1a"+err.Error(), true)
	}
	if out.Decision() != "allow" {
		return gateToolDenyResult(out)
	}
	editedApplied := editable && out.EditedText() != "" && (out.EditedText() != original || out.EditedFrom() != "")
	if editable && out.EditedText() != "" && out.EditedText() != original {
		card := out.Card()
		if card.InteractionID == "" {
			card.InteractionID = ix.ID
		}
		if err := d.ApplyEdit(ctx, cfg, session, card, call, out.EditedText()); err != nil {
			return proto.TextResult("\u6ca1\u6709\u6267\u884c\uff1a"+err.Error(), true)
		}
	}
	rctx, cancel := context.WithTimeout(ctx, gateToolTimeout)
	defer cancel()
	res := runGateScript(rctx, d, g.Command, script, a.Args, cwd, env)
	if editedApplied {
		res = appendEditedExecutionErrorNotice(res, out.EditedText())
	}
	return res
}

// appendEditedExecutionErrorNotice appends the edited-execution notice to an
// error result when the tool failed after a user edit.
func appendEditedExecutionErrorNotice(res proto.ToolResult, editedText string) proto.ToolResult {
	if !res.IsError {
		return res
	}
	notice := proto.EditedExecutionErrorNotice(editedText)
	if notice == "" {
		return res
	}
	if len(res.Content) == 0 {
		res.Content = []proto.Content{{Type: "text", Text: notice}}
		return res
	}
	res.Content = slices.Clone(res.Content)
	for i := len(res.Content) - 1; i >= 0; i-- {
		if res.Content[i].Type == "text" {
			if strings.TrimSpace(res.Content[i].Text) == "" {
				res.Content[i].Text = notice
			} else {
				res.Content[i].Text = strings.TrimRight(res.Content[i].Text, "\n") + "\n\n" + notice
			}
			return res
		}
	}
	res.Content = append(res.Content, proto.Content{Type: "text", Text: notice})
	return res
}

// gateToolDenyResult maps a non-allow outcome to an MCP tool result, keeping
// detached pending cards non-error and preserving owner deny notes.
func gateToolDenyResult(out LarkGateOutcome) proto.ToolResult {
	switch {
	case out.Pending():
		msg := strings.TrimSpace(out.Reason())
		if msg == "" {
			msg = approvalops.WaitingText + " The command was not executed."
		}
		return proto.TextResult(msg, false)
	case out.Dismiss():
		msg := strings.TrimSpace(out.Reason())
		if msg == "" {
			msg = "\u5ba1\u6279\u5df2\u53d6\u6d88\u6216\u672a\u5b8c\u6210\uff0c\u6ca1\u6709\u6267\u884c\uff0c\u8bf7\u52ff\u81ea\u52a8\u91cd\u8bd5\u3002"
		}
		return proto.TextResult(msg, true)
	case out.UserDenied():
		if out.UserNote() != "" {
			return proto.TextResult("\u6ca1\u6709\u6267\u884c\uff08\u7528\u6237\u5df2\u62d2\u7edd\uff09\uff1a"+out.UserNote(), true)
		}
		msg := strings.TrimSpace(out.Reason())
		if msg == "" {
			msg = "\u7528\u6237\u62d2\u7edd\u4e86\u8fd9\u6b21\u64cd\u4f5c\uff0c\u6ca1\u6709\u6267\u884c\u3002"
		}
		return proto.TextResult(msg, true)
	default:
		msg := strings.TrimSpace(out.Reason())
		if msg == "" {
			msg = "\u6743\u9650\u6821\u9a8c\u672a\u653e\u884c\uff0c\u65e0\u6cd5\u6267\u884c\u8be5\u64cd\u4f5c\u3002"
		}
		return proto.TextResult("\u6ca1\u6709\u6267\u884c\uff1a"+msg, true)
	}
}

// runGateScript runs a gated command's skill script with bash in cwd and
// returns its combined output as a tool result.
func runGateScript(ctx context.Context, d gateScriptDeps, name, script string, args []string, cwd string, env []string) proto.ToolResult {
	cmd := osproc.BashCommand(ctx, append([]string{script}, args...)...) // Windows: Git Bash, never WSL's bash.exe
	cmd.Dir, cmd.Env = cwd, append(d.BaseEnv(), env...)
	d.PrepareCommand(cmd)
	out := &cappedBuffer{max: gateOutputCap}
	cmd.Stdout, cmd.Stderr = out, out // the same comparable writer: exec calls it from one goroutine at a time
	if err := cmd.Start(); err != nil {
		return proto.TextResult(name+": "+err.Error(), true)
	}
	err := cmd.Wait()
	if runtime.GOOS != "windows" {
		// The group outlives its leader while a member is left; already empty is ESRCH. Not on Windows: there the
		// stop is taskkill /T by the leader's pid, which is gone (and may be reused) once it has exited.
		_ = osproc.StopGroup(cmd.Process.Pid, true)
	}
	if errors.Is(err, exec.ErrWaitDelay) { // the script exited 0; a child it left held the pipe until WaitDelay
		err = nil
	}
	text := string(out.buf)
	if out.dropped > 0 {
		text += gateOutputNotice
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return proto.TextResult(name+": "+err.Error(), true)
	}
	return proto.TextResult(text, err != nil)
}

// cappedBuffer keeps the first max bytes written to it and counts the rest.
type cappedBuffer struct {
	buf     []byte
	max     int
	dropped int64
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	keep := min(len(p), b.max-len(b.buf))
	b.buf = append(b.buf, p[:keep]...)
	b.dropped += int64(len(p) - keep)
	return len(p), nil
}
