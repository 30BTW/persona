package node

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

var errWebBundleReviewSession = i18n.Err("web-bundle.restricted_session")

func webBundleSessionReserved(ids ...string) bool {
	return slices.ContainsFunc(ids, extwire.IsWebBundleReviewSession)
}

const webBundleReviewSchema = `{"type":"object","properties":{"verdict":{"type":"string","enum":["PASS","HIGH_RISK","INCOMPLETE"]},"summary":{"type":"string"},"findings":{"type":"array","items":{"type":"string"}}},"required":["verdict","summary","findings"],"additionalProperties":false}`

func init() { nodeRPC(extwire.DeviceWebBundleReview, (*Node).webBundleReview) }

func (n *Node) webBundleReview(ctx context.Context, req extwire.WebBundleNodeReview) (extwire.WebBundleReviewCompletion, error) {
	s, job := req.Run.Snapshot, req.Run.Job
	b := job.Binding
	if b.Identity != s.Identity || b.Digest != s.Digest || b.ActivationID == "" || b.JobID == "" || b.RunID == "" ||
		b.MachineID == "" || !extwire.IsWebBundleReviewSession(string(b.SessionID)) || !s.Valid() {
		return extwire.WebBundleReviewCompletion{}, errors.New("invalid custom Web review binding")
	}
	ctx, cancel := context.WithDeadline(ctx, job.ExpiresAt)
	defer cancel()
	out := extwire.WebBundleReviewCompletion{Binding: b}
	out.Result = n.runWebBundleReview(ctx, req)
	return out, nil
}

func (n *Node) runWebBundleReview(ctx context.Context, req extwire.WebBundleNodeReview) extwire.WebBundleReviewResult {
	incomplete := extwire.IncompleteWebBundleReview
	s, cliID := req.Run.Snapshot, string(req.Run.Job.Binding.SessionID)
	if s.EvidenceTooLarge {
		return incomplete(extwire.ReviewTruncated)
	}
	if !s.CompleteFiles() {
		return incomplete(extwire.ReviewMissing)
	}
	input := webBundleReviewData(s)
	if len(input) == 0 || len(input) > extwire.WebBundleReviewEvidenceLimit {
		return incomplete(extwire.ReviewTruncated)
	}
	select {
	case modelRunSlots <- struct{}{}:
		defer func() { <-modelRunSlots }()
	case <-ctx.Done():
		return incomplete(extwire.ReviewTimeout)
	}
	env, ok := n.webBundleReviewEnv(ctx, req.Launcher)
	if !ok {
		return incomplete(extwire.ReviewIsolation)
	}
	if (modelExecution{Model: req.Model}).checkModel() != nil || validModesFor("claude", "", req.Effort) != nil {
		return incomplete(extwire.ReviewUnavailable)
	}
	bin := agentExecutableOnDisk("claude")
	if !filepath.IsAbs(bin) {
		return incomplete(extwire.ReviewUnavailable)
	}
	dir, err := mkModelRunTempDir()
	if err != nil {
		return incomplete(extwire.ReviewUnavailable)
	}
	defer os.RemoveAll(dir)
	args := webBundleReviewArgs(cliID, req.Lang)
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	if req.Effort != "" {
		args = append(args, "--effort", req.Effort)
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Env = append(env, "PATH="+filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"), "CLAUDE_CONFIG_DIR="+dir,
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "CLAUDE_CODE_DISABLE_REFUSAL_FALLBACK=1", "DISABLE_AUTO_COMPACT=1", "DISABLE_AUTOUPDATER=1")
	cmd.Stdin = bytes.NewReader(input)
	output := &cappedBuffer{max: 256 << 10}
	cmd.Stdout = output
	killGroupOnCancel(cmd)
	err = cmd.Run()
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return incomplete(extwire.ReviewTimeout)
	case output.dropped > 0:
		return incomplete(extwire.ReviewTruncated)
	case err != nil || ctx.Err() != nil:
		return incomplete(extwire.ReviewUnavailable)
	default:
		return decodeWebBundleReview(output.buf, cliID)
	}
}

func webBundleReviewArgs(cliID, lang string) []string {
	return []string{"--bare", "--print", "--tools", "", "--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`,
		"--setting-sources", "", "--settings", `{"disableAllHooks":true}`, "--disable-slash-commands",
		"--no-session-persistence", "--session-id", cliID, "--max-turns", "1", "--output-format", "stream-json", "--verbose",
		"--json-schema", webBundleReviewSchema, "--system-prompt", prompts.RenderWebBundleReview(prompts.WebBundleReview{Language: lang})}
}

// webBundleReviewEnv keeps model and transport configuration from a local
// Claude launcher. The launcher cannot attach arguments, tools, hooks or plugins.
func (n *Node) webBundleReviewEnv(ctx context.Context, launcher string) ([]string, bool) {
	profile := os.Getenv("CLAUDE_CONFIG_DIR")
	if d := n.claudeStartDir.Load(); d != nil && *d != "" {
		profile = *d
	}
	if profile == "" {
		profile = filepath.Join(n.home, ".claude")
	}
	profile = shellPath(profile, n.home)
	for _, p := range claudePolicyPaths(profile) {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			return nil, false
		}
	}
	env := os.Environ()
	if _, managed := n.managedLauncher(launcher); managed {
		l, err := n.readyManagedLauncher(ctx, launcher)
		if err != nil || l.AgentType() != "claude" {
			return nil, false
		}
		clear := envClearFor(l)
		env = slices.DeleteFunc(env, func(entry string) bool {
			name, _, _ := strings.Cut(entry, "=")
			return slices.Contains(clear, name)
		})
		env = append(env, managedEnv(l)...)
	} else if launcher != "claude" || n.runtimeOf(launcher) != nil {
		return nil, false
	} else if settings, err := readLauncherSettings(filepath.Join(profile, "settings.json"), profile, n.home); err == nil {
		if values, ok := settings["env"].(map[string]any); ok {
			for k, v := range values {
				if value, ok := v.(string); ok {
					env = append(env, k+"="+value)
				}
			}
		}
		if model, ok := settings["model"].(string); ok {
			env = append(env, "ANTHROPIC_MODEL="+model)
		}
	}
	return slices.DeleteFunc(env, func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		switch name {
		case "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "ANTHROPIC_CUSTOM_HEADERS", "ANTHROPIC_MODEL",
			"ANTHROPIC_DEFAULT_OPUS_MODEL", "ANTHROPIC_DEFAULT_SONNET_MODEL", "ANTHROPIC_DEFAULT_HAIKU_MODEL",
			"HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY", "https_proxy", "http_proxy", "no_proxy", "NODE_EXTRA_CA_CERTS",
			"SYSTEMROOT", "SystemRoot", "TMP", "TEMP", "TMPDIR", "LANG":
			return false
		default:
			return true
		}
	}), true
}

func webBundleReviewData(s extwire.PageSnapshot) []byte {
	type content struct {
		Encoding string `json:"encoding"`
		Data     string `json:"data"`
	}
	files := make(map[string]content, len(s.Contents))
	for p, b := range s.Contents {
		if utf8.Valid(b) {
			files[p] = content{Encoding: "utf-8", Data: string(b)}
		} else {
			files[p] = content{Encoding: "base64", Data: base64.StdEncoding.EncodeToString(b)}
		}
	}
	data, _ := json.Marshal(struct {
		extwire.PageSnapshot
		Contents map[string]content `json:"contents"`
	}{s, files})
	return data
}

func decodeWebBundleReview(raw []byte, cliID string) extwire.WebBundleReviewResult {
	incomplete := extwire.IncompleteWebBundleReview
	var result extwire.WebBundleReviewResult
	var isolated bool
	for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte{'\n'}) {
		var e struct {
			Type       string                  `json:"type"`
			Subtype    string                  `json:"subtype"`
			SessionID  string                  `json:"session_id"`
			Tools      []string                `json:"tools"`
			MCPServers []json.RawMessage       `json:"mcp_servers"`
			Skills     []string                `json:"skills"`
			Plugins    []struct{ Path string } `json:"plugins"`
			IsError    *bool                   `json:"is_error"`
			StopReason string                  `json:"stop_reason"`
			Structured json.RawMessage         `json:"structured_output"`
			ParentTool string                  `json:"parent_tool_use_id"`
			Message    json.RawMessage         `json:"message"`
		}
		if json.Unmarshal(line, &e) != nil || e.SessionID != cliID {
			return incomplete(extwire.ReviewTruncated)
		}
		if e.ParentTool != "" || e.Type == "assistant" && !webBundleReviewToolUse(e.Message) {
			return incomplete(extwire.ReviewIsolation)
		}
		if e.Type == "system" && e.Subtype == "init" {
			if isolated || !slices.Equal(e.Tools, []string{"StructuredOutput"}) || len(e.MCPServers) != 0 || len(e.Skills) != 0 ||
				slices.ContainsFunc(e.Plugins, func(p struct{ Path string }) bool { return p.Path != "builtin" }) {
				return incomplete(extwire.ReviewIsolation)
			}
			isolated = true
		}
		if e.Type != "result" {
			continue
		}
		if !isolated {
			return incomplete(extwire.ReviewIsolation)
		}
		if result.Verdict != "" || e.Subtype != "success" || e.IsError == nil || *e.IsError || e.StopReason != "tool_use" {
			return incomplete(extwire.ReviewTruncated)
		}
		dec := json.NewDecoder(bytes.NewReader(e.Structured))
		dec.DisallowUnknownFields()
		if dec.Decode(&result) != nil || dec.Decode(new(any)) != io.EOF || result.Failure != "" || !result.Valid() {
			return incomplete(extwire.ReviewTruncated)
		}
	}
	if !isolated || !result.Valid() {
		return incomplete(extwire.ReviewTruncated)
	}
	return result
}

func webBundleReviewToolUse(raw json.RawMessage) bool {
	type block struct{ Type, Name string }
	var message struct{ Content []block }
	return json.Unmarshal(raw, &message) == nil && !slices.ContainsFunc(message.Content, func(b block) bool {
		return b.Type == "server_tool_use" || b.Type == "tool_use" && b.Name != "StructuredOutput"
	})
}
