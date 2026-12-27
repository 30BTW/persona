package models

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// maxReportedModelLen bounds ProviderModel.ReportedModel in runes.
const maxReportedModelLen = 256

// checkReportedModel validates a user- or probe-supplied upstream echoed model ID.
// Empty is valid (it clears or leaves the expectation unset).
func checkReportedModel(modelID, raw string) error {
	if hasControlRune(raw) {
		return i18n.Err("assistant-models_launchers.err_model_reported_invalid", i18n.Args{"model": modelID, "max": maxReportedModelLen})
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	if len([]rune(s)) > maxReportedModelLen {
		return i18n.Err("assistant-models_launchers.err_model_reported_invalid", i18n.Args{"model": modelID, "max": maxReportedModelLen})
	}
	return nil
}

func hasControlRune(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// sanitizeReportedModel normalizes a model ID observed in an upstream probe response.
// Returns "" when absent, a placeholder (such as "<synthetic>"), over-long, or containing control characters.
func sanitizeReportedModel(raw string) string {
	if hasControlRune(raw) {
		return ""
	}
	s := strings.TrimSpace(raw)
	if s == "" || len([]rune(s)) > maxReportedModelLen {
		return ""
	}
	if len(s) >= 2 && s[0] == '<' && s[len(s)-1] == '>' {
		return ""
	}
	return s
}

// messagesProbeResult reads a 2xx Anthropic Messages probe response, handling both SSE streams and non-streaming JSON
// objects (as well as empty or plain-text test doubles). An explicit Anthropic {"type":"error",...} payload or SSE
// error event fails the probe and returns its raw error JSON so callers can surface a redacted failure message.
func messagesProbeResult(body io.Reader) (ok bool, reported string, errRaw []byte) {
	raw, err := io.ReadAll(io.LimitReader(body, 256<<10))
	if err != nil {
		return false, "", nil
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return true, "", nil
	}
	if trimmed[0] == '{' {
		var doc struct {
			Type    string          `json:"type"`
			Model   string          `json:"model"`
			Message json.RawMessage `json:"message"`
			Error   json.RawMessage `json:"error"`
		}
		if json.Unmarshal(trimmed, &doc) == nil {
			typ := strings.ToLower(strings.TrimSpace(doc.Type))
			if typ == "error" || (typ == "" && isNonNullJSONError(doc.Error)) {
				return false, "", trimmed
			}
			var msg struct {
				Model string `json:"model"`
			}
			_ = json.Unmarshal(doc.Message, &msg)
			return true, sanitizeReportedModel(cmp.Or(doc.Model, msg.Model)), nil
		}
		return true, "", nil
	}
	failed := false
	_ = ai.SSEEvents(bytes.NewReader(trimmed), func(data string) bool {
		var ev struct {
			Type    string          `json:"type"`
			Model   string          `json:"model"`
			Message json.RawMessage `json:"message"`
			Error   json.RawMessage `json:"error"`
		}
		if json.Unmarshal([]byte(data), &ev) != nil {
			return false
		}
		typ := strings.ToLower(strings.TrimSpace(ev.Type))
		if typ == "error" || (typ == "" && isNonNullJSONError(ev.Error)) {
			failed = true
			errRaw = []byte(data)
			return true
		}
		var msg struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(ev.Message, &msg)
		if m := sanitizeReportedModel(cmp.Or(msg.Model, ev.Model)); m != "" {
			reported = m
		}
		return false
	})
	if failed {
		return false, "", errRaw
	}
	return true, reported, nil
}

// isNonNullJSONError reports whether raw carries a non-null, non-empty JSON error field.
func isNonNullJSONError(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "null" && s != `""` && s != "false"
}

// messagesStreamFailure formats an explicit {"type":"error",...} payload received inside a 2xx Messages response,
// redacting secrets and preserving classified failure codes (such as model_not_found).
func (t probeTarget) messagesStreamFailure(ctx context.Context, raw []byte) (msg, code string) {
	l := i18n.From(ctx)
	if len(raw) > 0 && ai.FailureKindFor(http.StatusBadRequest, raw) == ai.FailureModelUnavailable {
		head := pt(l, "status_model_not_found")
		if said := gatewayMessage(raw); said != "" {
			head = pt(l, "said", i18n.Args{"head": head, "said": said})
		}
		return textfmt.Clip(textfmt.OneLine(t.redact(head)), 300), "model_not_found"
	}
	if said := gatewayMessage(raw); said != "" {
		return textfmt.Clip(textfmt.OneLine(t.redact(said)), 300), ""
	}
	return pt(l, "response_unfinished"), ""
}

// messagesRejectsStream reports whether an HTTP 400 body from a Messages probe specifically rejects the "stream"
// parameter itself (so the probe can safely retry once without stream: true). Model-not-found, recognized machine
// error codes, and unrelated 400 errors always return false.
func messagesRejectsStream(raw []byte) bool {
	if len(raw) == 0 || ai.HasRecognizedErrorCode(raw) || ai.FailureKindFor(http.StatusBadRequest, raw) != ai.FailureOther {
		return false
	}
	var doc struct {
		Param   string `json:"param"`
		Message string `json:"message"`
		Error   struct {
			Param   string `json:"param"`
			Message string `json:"message"`
		} `json:"error"`
	}
	var param, text string
	if json.Unmarshal(raw, &doc) == nil {
		param = strings.ToLower(strings.TrimSpace(cmp.Or(doc.Error.Param, doc.Param)))
		text = strings.ToLower(strings.TrimSpace(cmp.Or(doc.Error.Message, doc.Message)))
	}
	if text == "" {
		text = strings.ToLower(strings.TrimSpace(gatewayMessage(raw)))
	}
	if param != "" && param != "stream" {
		return false
	}
	if param != "stream" && !mentionsStreamField(text) {
		return false
	}
	for _, marker := range []string{
		"not supported",
		"unsupported",
		"unknown field",
		"unknown parameter",
		"unexpected field",
		"extra inputs are not permitted",
		"unrecognized",
		"does not support",
		"not allowed",
		"invalid parameter",
		"cannot be true",
		"must be false",
		"disabled",
	} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func mentionsStreamField(lower string) bool {
	for _, needle := range []string{
		"\"stream\"",
		"'stream'",
		"`stream`",
		"stream parameter",
		"parameter stream",
		"field stream",
		"stream field",
		"streaming",
		"stream=true",
		"stream: true",
		"stream is ",
		"stream not ",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

// responsesProbeResult reads a Responses API SSE stream for both completion and any echoed response model ID.
func responsesProbeResult(body io.Reader) (ok bool, reported string) {
	completed := false
	err := ai.SSEEvents(io.LimitReader(body, 8<<20), func(data string) bool {
		var event struct {
			Type     string `json:"type"`
			Model    string `json:"model"`
			Response struct {
				Model string `json:"model"`
			} `json:"response"`
		}
		if json.Unmarshal([]byte(data), &event) != nil {
			return false
		}
		if m := sanitizeReportedModel(cmp.Or(event.Response.Model, event.Model)); m != "" {
			reported = m
		}
		switch event.Type {
		case "response.completed":
			completed = true
			return true
		case "response.failed", "response.incomplete", "error":
			return true
		}
		return false
	})
	if err != nil || !completed {
		return false, ""
	}
	return true, reported
}

// chatProbeResult follows a Chat Completions SSE stream's first choice to a terminal event and captures any echoed model ID.
func chatProbeResult(body io.Reader) (ok bool, reported string) {
	sc := bufio.NewScanner(io.LimitReader(body, 8<<20))
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	finished, hasText := false, false
	var lines []string
	// An SSE event can span several data lines. A terminal result returns stop=true.
	consume := func() (stop, success bool) {
		if len(lines) == 0 {
			return false, false
		}
		data := strings.Join(lines, "\n")
		lines = nil
		if strings.TrimSpace(data) == "[DONE]" {
			return true, hasText
		}
		var event struct {
			Model   string          `json:"model"`
			Error   json.RawMessage `json:"error"`
			Choices []struct {
				Index        int    `json:"index"`
				FinishReason string `json:"finish_reason"`
				Delta        struct {
					Content string `json:"content"`
					Refusal string `json:"refusal"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if json.Unmarshal([]byte(data), &event) != nil || len(event.Error) > 0 && string(event.Error) != "null" {
			return true, false
		}
		if m := sanitizeReportedModel(event.Model); m != "" {
			reported = m
		}
		for _, choice := range event.Choices {
			if choice.Index != 0 {
				continue
			}
			if choice.FinishReason == "content_filter" || choice.Delta.Refusal != "" {
				return true, false
			}
			hasText = hasText || strings.TrimSpace(choice.Delta.Content) != ""
			finished = finished || choice.FinishReason != ""
		}
		return false, false
	}
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			if stop, success := consume(); stop {
				if !success {
					return false, ""
				}
				return true, reported
			}
			continue
		}
		if data, ok := strings.CutPrefix(line, "data:"); ok {
			lines = append(lines, strings.TrimPrefix(data, " "))
		}
	}
	if sc.Err() != nil {
		return false, ""
	}
	if stop, success := consume(); stop {
		if !success {
			return false, ""
		}
		return true, reported
	}
	if !hasText || !finished {
		return false, ""
	}
	return true, reported
}

// launcherReportedModels collects configured pick -> expected upstream echoed model mappings for l.
// Returns nil when no model on l declares ReportedModel.
func launcherReportedModels(l StoredLauncher) map[string]string {
	var out map[string]string
	for _, m := range l.Models {
		id := strings.TrimSpace(m.ID)
		rep := sanitizeReportedModel(m.ReportedModel)
		if id == "" || rep == "" {
			continue
		}
		if out == nil {
			out = make(map[string]string)
		}
		out[id] = rep
	}
	if len(out) == 0 {
		return nil
	}
	lookup := func(target string) string {
		target = strings.TrimSpace(target)
		if target == "" {
			return ""
		}
		if rep, ok := out[target]; ok {
			return rep
		}
		trimmed := proto.TrimModelWindow(target)
		if trimmed != target {
			if rep, ok := out[trimmed]; ok {
				return rep
			}
		}
		for id, rep := range out {
			if strings.EqualFold(id, target) || (trimmed != target && strings.EqualFold(id, trimmed)) {
				return rep
			}
		}
		return ""
	}
	for _, slot := range [][2]string{
		{"default", l.Model},
		{"opus", l.OpusModel},
		{"sonnet", l.SonnetModel},
		{"haiku", l.HaikuModel},
		{"fable", l.FableModel},
	} {
		if _, exists := out[slot[0]]; exists {
			continue
		}
		if rep := lookup(slot[1]); rep != "" {
			out[slot[0]] = rep
		}
	}
	return out
}

// PrepareAssistantModel attaches a conversation's persisted pick and reconciles its requested model and folded effort.
func PrepareAssistantModel(sess *proto.Session, pick *proto.ModelPick) {
	sess.ModelPick = pick
	FillRequestedModel(sess)
	ReconcileFoldedEffort(sess)
}

// notifyReportedModelsChanged informs the assistant to republish fleet sessions when a launcher's
// reported_model mapping changed. Must be called without holding c.models.Mu.
func (c *Component) notifyReportedModelsChanged(ctx context.Context, launcher string) {
	if c.policy != nil {
		go c.policy.ReportedModelsChanged(context.WithoutCancel(ctx), launcher)
	}
}

// DecorateReportedModels attaches each session launcher's configured pick -> reported_model map to list (#43195).
// Covers both Assistant conversations and ordinary Agent sessions without touching RequestedModel or Item.Model.
// Sessions whose launcher has no configured reported_model remain unallocated (Hierarchy untouched when empty).
func (c *Component) DecorateReportedModels(ctx context.Context, list []proto.Session) {
	if len(list) == 0 {
		return
	}
	view, ok := c.managedLaunchersView(ctx)
	if !ok {
		return
	}
	for i := range list {
		list[i].SetReportedModels(view.reportedModelsFor(list[i].Launcher))
	}
}
