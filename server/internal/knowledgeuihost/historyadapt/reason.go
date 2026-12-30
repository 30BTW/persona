package historyadapt

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

// historyReason is why something happened in the history import (a stop, a pause, a slowdown, the end of a run): a
// code and its arguments, kept as they are in STOP, status.json and the log, and put into words only when a person
// reads it (assistant-kb_history.reason_<code>, in their language). Args hold only codes, numbers, method names and
// chat hashes; Text is words that came from a person (kb_history_stop, a STOP written by hand) or from the source
// itself (Pace.Reason), shown as they are and never written to the log.
type historyReason struct {
	Code string            `json:"code,omitempty"`
	Args map[string]string `json:"args,omitempty"`
	Text string            `json:"text,omitempty"`
}

// reason is a historyReason of code with args given as key, value pairs.
func newReason(code string, kv ...string) historyReason {
	r := historyReason{Code: code}
	for i := 0; i+1 < len(kv); i += 2 {
		if r.Args == nil {
			r.Args = map[string]string{}
		}
		r.Args[kv[i]] = kv[i+1]
	}
	return r
}

// String is the reason for the server's own log: its code and arguments, never Text.
func (r historyReason) String() string {
	var b strings.Builder
	b.WriteString(r.Code)
	for _, k := range slices.Sorted(maps.Keys(r.Args)) {
		b.WriteString(" " + k + "=" + r.Args[k])
	}
	return b.String()
}

// logged is the reason as the import's log keeps it: without Text.
func (r historyReason) logged() historyReason {
	r.Text = ""
	return r
}

// historyReasonText is r in l's words. A code without words of its own (a newer version's, say) reads as itself.
func historyReasonText(l i18n.Lang, r historyReason) string {
	if r.Code == "" && r.Text != "" {
		return r.Text
	}
	key := "assistant-kb_history.reason_" + r.Code
	if r.Args["minutes"] == "" && r.Args["seconds"] != "" {
		if i18n.Has(key + "_seconds") {
			key += "_seconds"
		} else if i18n.Has(key) && strings.Contains(i18n.T(l, key), "{minutes}") {
			s := r.String()
			if r.Text != "" {
				s += ": " + r.Text
			}
			return s
		}
	}
	if r.Code == "" || !i18n.Has(key) {
		s := r.String()
		if r.Text != "" {
			s += ": " + r.Text
		}
		return s
	}
	if r.Text != "" && i18n.Has(key+"_text") { // the same reason, with a person's or the source's own words
		key += "_text"
	}
	args := i18n.Args{}
	for k, v := range r.Args {
		args[k] = v
	}
	if r.Text != "" || args["text"] == nil {
		args["text"] = r.Text
	}
	return i18n.T(l, key, args)
}

func errCode(err error) string {
	var re interface {
		WireError() (string, json.RawMessage)
	}
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case isHistoryQueryErr(err):
		return "query"
	case errors.As(err, &re):
		if code, _ := re.WireError(); code != "" {
			return normCode(code)
		}
	}
	if errors.Is(err, rpc.ErrClosed) {
		return "connection_closed"
	}
	return "error"
}

func normCode(c string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(c)), "-", "_")
}

func isHistoryQueryErr(err error) bool {
	return errors.Is(err, history.ErrQuery) || strings.HasPrefix(err.Error(), history.ErrQuery.Error()+":")
}

// Connector errors and old checkpoint diagnostics can contain free text.
// Only protocol values that affect the engine cross the process boundary.
func (g *grant) code(value string) string {
	switch value {
	case "", "dm", "group", "channel", "unlisted", "full", "anchor", "resting", "quiet", "retry_wait", "idle", "unavailable", "running", "done", "paused", "error", "unreadable", "deferred", "remote", "local", "ephemeral",
		"visibility_excluded", "history_cursor_unknown", "history_around_incomplete", "config_deferred", "read_timeout", "stopped", "source_stop",
		"busy", "not_ready", "rate_limited", "too_many_requests", "not_found", "gone", "conversation_not_found",
		"forbidden", "permission_denied", "no_permission", "not_member", "conversation_not_member", "timeout", "connection_closed", "query",
		"bad_request", "cursor_expired", "cursor_invalid", "cursor_too_large", "cursor_too_long", "invalid_argument", "invalid_cursor",
		"invalid_input", "invalid_parameter", "invalid_request", "invalid_window", "range_too_large", "window_too_large", "history_anchors_refused", "anchors_refused", "search_refused":
		return value
	}
	ref := g.alias("code:" + value)
	if strings.Contains(value, "timeout") || strings.Contains(value, "timed_out") {
		return "timeout_" + ref
	}
	return ref
}
func (g *grant) restore(value string) string {
	if s, ok := strings.CutPrefix(g.original[strings.TrimPrefix(value, "timeout_")], "code:"); ok {
		return s
	}
	return value
}
func (g *grant) resolve(why *historyReason) {
	if ref := why.Args["chat"]; ref != "" {
		why.Args["chat"] = g.statusRef(ref, true)
	}
	if v := why.Args["code"]; v != "" {
		why.Args["code"] = g.restore(v)
	}
}
