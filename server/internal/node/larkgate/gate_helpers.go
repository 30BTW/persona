package larkgate

import (
	"bytes"
	"cmp"
	"encoding/json"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/actionbatch"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/proto"
)

var GateAuthRef = lazyre.New(`\$\{([A-Z_][A-Z0-9_]*)\}`)

// The small pure gate helpers below serve the classification and the proxy (gate_proxy.go) alike.

func GateAgentToken(g proto.CommandGate) (string, bool) {
	if execpolicy.GatePathPrefix(g.PathPrefix) != "/agent/v1" || g.Auth == nil || !strings.EqualFold(g.Auth.Header, "Authorization") {
		return "", false
	}
	token, ok := strings.CutPrefix(GateAuthValue(g.Auth.Value, g.Env), "Bearer ")
	token = strings.TrimSpace(token)
	return token, ok && token != ""
}

func NormalizeAgentAccount(account string) string {
	if account == "1" {
		return ""
	}
	return account
}

func GateAgentQueryAccount(raw string) string {
	query, _ := url.ParseQuery(raw)
	return query.Get("ol_account")
}

func GateAgentAccountHeader(g proto.CommandGate) string {
	for i := len(g.Headers) - 1; i >= 0; i-- {
		if strings.HasSuffix(g.Headers[i], "-account") {
			return g.Headers[i]
		}
	}
	return ""
}

func GateAgentAccountEnv(g proto.CommandGate) string {
	for i := len(g.AllowedEnv) - 1; i >= 0; i-- {
		if strings.HasSuffix(strings.ToLower(g.AllowedEnv[i]), "_account") {
			return g.AllowedEnv[i]
		}
	}
	return ""
}

func IsAmbiguousJSONPayload(raw []byte) bool {
	if len(bytes.TrimSpace(raw)) == 0 {
		return false
	}
	if !utf8.Valid(raw) {
		return true
	}
	trimmed := bytes.TrimLeftFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) })
	if len(trimmed) == 0 {
		return false
	}
	if json.Valid(trimmed) {
		return true
	}
	var first any
	return json.NewDecoder(bytes.NewReader(trimmed)).Decode(&first) == nil
}

// GateRefreshInterval is how often the hub is asked again while a gate's address is missing.
const GateRefreshInterval = 2 * time.Second

// GateAddressMissing says whether command's gate has no address of its API to send requests to. A relayed gate needs
// none, and a command no gate has is not one that misses it; no command at all is.
func GateAddressMissing(gates []proto.CommandGate, command string) bool {
	for i := range gates {
		if g := &gates[i]; g.Command == command {
			return !g.Relay && g.Env[g.BaseEnv] == ""
		}
	}
	return command == ""
}

// BatchAction is c, a call of g's command, as an approved batch lists it. ok is false for a call no batch covers: only
// an owner's own message is one. Before it is sent (sending false) the body must also be the one that will go out, so a
// body the shell still expands is not covered.
func BatchAction(g proto.CommandGate, c LarkCall, sending bool) (a proto.ExternalAction, ok bool) {
	if c.Method != "POST" || !LarkCallUserMessageSend(c) || !sending && !c.BodyLiteral && strings.Contains(c.Body, "$") {
		return proto.ExternalAction{}, false
	}
	return proto.ExternalAction{Connector: actionbatch.Lark, Command: g.Command, Account: cmp.Or(c.Account, "1"), Method: c.Method, Path: c.Path, Query: c.Query, Body: c.Body}, true
}

func DecodeGateJSON(data []byte) (any, bool) { return actionbatch.DecodeJSON(data) }

func InspectableJSONObject(data []byte) bool {
	v, ok := DecodeGateJSON(data)
	if !ok {
		return false
	}
	_, isObj := v.(map[string]any)
	return isObj
}

func GateJSONEqual(a, b any) bool { return actionbatch.EqualJSON(a, b) }

func GateAuthValue(tmpl string, env map[string]string) string {
	return GateAuthRef.ReplaceAllStringFunc(tmpl, func(m string) string { return env[m[2:len(m)-1]] })
}
