package connector

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/connectorwire"
)

// CallerRoleAuditAction is the plugin_audit action written when a caller_roles rule lets a write through without a
// phone confirmation. Its detail contains attribution and a redacted write summary, never argument values.
const CallerRoleAuditAction = "connector_caller_role_allowed"

const callerRoleIDMost = 128

// ValidCallerRole reports whether role is the main conversation, any leader, or the leader identified by conversation
// id or direction project slug. It follows the rulebook writer-role syntax.
func ValidCallerRole(role string) bool {
	if role == "main" || role == "leader" {
		return true
	}
	want, ok := strings.CutPrefix(role, "leader:")
	return ok && want != "" && len(want) <= callerRoleIDMost && strings.IndexFunc(want, func(r rune) bool {
		return r == '/' || unicode.IsSpace(r) || unicode.IsControl(r)
	}) < 0
}

// matchCallerRoles returns the first configured role held by the caller. The grants are exact strings resolved by the
// assistant from its authoritative main/leader records; no prefix or wildcard matching happens here.
func matchCallerRoles(want, have []string) (string, bool) {
	for _, role := range want {
		if slices.Contains(have, role) {
			return role, true
		}
	}
	return "", false
}

// NeedsCallerRoles avoids a transcript read when no configured gate needs one.
func (r *Registry) NeedsCallerRoles() bool {
	if r == nil {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.ContainsFunc(r.rules, func(rule Rule) bool { return len(rule.CallerRoles) > 0 })
}

// CallerRoleAudit is the safe attribution of one role-based let-through, defined with the connector wire contracts so
// it does not add a domain record to the connector package. WriteSummary hashes the complete arguments but records
// neither their values nor their names, so credentials and other typed fields cannot enter the audit.
type CallerRoleAudit = connectorwire.CallerRoleAudit

// CallerRoleAuditSink persists a role-based let-through in the platform audit store. It must not retain raw arguments.
type CallerRoleAuditSink func(context.Context, CallerRoleAudit) bool

// A missing or failed audit store leaves the write on the confirmation path.
// Only a persisted grant is logged as allowed. Never log a store error containing data.
func emitCallerRoleAudit(ctx context.Context, sink CallerRoleAuditSink, a CallerRoleAudit) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if sink == nil || !sink(ctx, a) {
		slog.WarnContext(ctx, "connector role audit unavailable", "connector", a.Text("connector"), "action", a.Text("action"))
		return false
	}
	detail := a.Detail()
	attrs := make([]slog.Attr, 0, len(detail)+1)
	attrs = append(attrs, slog.String("event", CallerRoleAuditAction))
	for k, v := range detail {
		attrs = append(attrs, slog.Any(k, v))
	}
	slog.Default().LogAttrs(ctx, slog.LevelInfo, "connector caller role let-through", attrs...)
	return true
}

// newCallerRoleAudit redacts the write to its action, top-level argument count and canonical payload hash.
func newCallerRoleAudit(c Connector, rule *Rule, cc CallContext, name string, args json.RawMessage) CallerRoleAudit {
	payloadHash := PayloadHash(c.ID(), name, args)
	argumentFields := -1
	var fields map[string]json.RawMessage
	if json.Unmarshal(args, &fields) == nil && fields != nil {
		argumentFields = len(fields)
	}
	a := CallerRoleAudit{
		"conversation_id": cc.ConversationID,
		"source":          "assistant",
		"matched_role":    rule.matchedRole,
		"rule_id":         rule.auditID(),
		"rule_hash":       rule.auditHash(),
		"connector":       c.ID(),
		"action":          name,
		"payload_hash":    payloadHash,
		"argument_fields": argumentFields,
		"write_summary":   fmt.Sprintf("action=%s argument_fields=%d payload_sha256=%s", name, argumentFields, payloadHash),
	}
	for k, v := range map[string]string{
		"origin_device_id": cc.OriginDeviceID,
		"track":            cc.Track,
	} {
		if v != "" {
			a[k] = v
		}
	}
	if ic, ok := c.(IdentifiedConnector); ok {
		if ident, ok := ic.ExtensionIdentity(); ok {
			for k, v := range map[string]string{
				"extension":         ident.Extension,
				"extension_version": ident.Version,
				"extension_source":  ident.Source,
			} {
				if v != "" {
					a[k] = v
				}
			}
		}
	}
	return a
}

// auditID names a user rule by its existing id and a hand-written rule by its position in the combined gate list.
func (r *Rule) auditID() string {
	if id := r.UserRuleID(); id != "" {
		return id
	}
	return fmt.Sprintf("connector_gate[%d]", r.ruleIndex)
}

// auditHash is a stable content fingerprint for the rule. Its input can contain match values, but only the digest is
// exposed in the audit.
func (r *Rule) auditHash() string {
	if r == nil {
		return ""
	}
	raw, err := json.Marshal(struct {
		Connector   string         `json:"connector"`
		Action      string         `json:"action"`
		Match       map[string]any `json:"match,omitempty"`
		Decision    string         `json:"decision"`
		CallerRoles []string       `json:"caller_roles,omitempty"`
	}{r.Connector, r.Action, r.Match, r.Decision, r.CallerRoles})
	if err != nil {
		raw = []byte(r.Connector + "\x00" + r.Action + "\x00" + r.Decision)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:12])
}
