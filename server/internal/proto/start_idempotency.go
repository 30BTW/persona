package proto

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

// StartIdempotencyKey identifies one new-Agent start on one computer. Its
// embedded issue time lets a computer reject old keys after pruning receipts.
type StartIdempotencyKey string

const (
	StartIdempotencyKeep        = 48 * time.Hour
	CodeStartIdempotencyExpired = "start_idempotency_expired"
	CodeStartOutcomeUnknown     = "start_outcome_unknown"
)

func NewStartIdempotencyKey(now time.Time) StartIdempotencyKey {
	return StartIdempotencyKey(fmt.Sprintf("%x-%s", now.Unix(), rand.Text()))
}

func (k StartIdempotencyKey) IssuedAt() (time.Time, error) {
	stamp, nonce, ok := strings.Cut(string(k), "-")
	if !ok || len(nonce) != 26 || strings.IndexFunc(nonce, func(r rune) bool {
		return !(r >= 'A' && r <= 'Z' || r >= '2' && r <= '7')
	}) != -1 {
		return time.Time{}, errors.New("invalid start idempotency key")
	}
	unix, err := strconv.ParseInt(stamp, 16, 64)
	if err != nil || unix <= 0 || strconv.FormatInt(unix, 16) != stamp {
		return time.Time{}, errors.New("invalid start idempotency key timestamp")
	}
	return time.Unix(unix, 0), nil
}

// KeyOfStart reads either spelling of a durable start identity sent to a node.
func KeyOfStart(params any) StartIdempotencyKey {
	var p struct {
		IdempotencyKey StartIdempotencyKey `json:"idempotency_key"`
		OpID           StartIdempotencyKey `json:"op_id"`
	}
	raw, _ := json.Marshal(params)
	_ = json.Unmarshal(raw, &p)
	if p.IdempotencyKey != "" {
		return p.IdempotencyKey
	}
	if _, err := p.OpID.IssuedAt(); err == nil {
		return p.OpID
	}
	return ""
}

// VisitorCodexRequest identifies the built-in launcher at the final connection check,
// including after a reconnect to a different node version.
func VisitorCodexRequest(params any) bool {
	if !ParamsHasVisitor(params) {
		return false
	}
	if m, ok := params.(map[string]any); ok {
		return m["launcher"] == "codex"
	}
	raw, _ := json.Marshal(params)
	var p struct {
		Launcher string `json:"launcher"`
	}
	return json.Unmarshal(raw, &p) == nil && p.Launcher == "codex"
}

// ParamsHasVisitor reports whether a node RPC params payload carries the manager-vouched visitor mark.
func ParamsHasVisitor(params any) bool {
	visitor, _ := visitorParams(params)
	return visitor
}

func visitorParams(params any) (bool, string) {
	if m, ok := params.(map[string]any); ok {
		visitor, _ := m["visitor"].(bool)
		start, _ := m["visitor_bind"].(string)
		return visitor, start
	}
	var fields struct {
		Visitor bool   `json:"visitor"`
		Start   string `json:"visitor_bind"`
	}
	raw, err := json.Marshal(params)
	if err != nil || json.Unmarshal(raw, &fields) != nil {
		return false, ""
	}
	return fields.Visitor, fields.Start
}

// MissingVisitorCapability checks the peer that will actually receive a
// request, including a replay after reconnect. Empty means it can proceed.
func MissingVisitorCapability(info NodeInfo, params any) string {
	has := func(capability string) bool {
		return info.Protocol > 0 && slices.Contains(info.Capabilities, capability)
	}
	isolation, binding := has(nodeproto.VisitorIsolation), has(nodeproto.VisitorBinding)
	if isolation && binding {
		return ""
	}
	visitor, start := visitorParams(params)
	if !isolation && visitor {
		return nodeproto.VisitorIsolation
	}
	if !binding && start != "" {
		return nodeproto.VisitorBinding
	}
	return ""
}
