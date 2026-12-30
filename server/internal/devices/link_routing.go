package devices

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/linkwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Cross-machine link routing configuration (docs/...; PR1). The devices manager is the only writer of the
// link_routing.v1 settings row; the hub only relays the two routes. Rules name machines and opaque browser/profile ids
// discovered on a node, never local paths. The web client evaluates the rules; the server validates and persists them.
const (
	linkRoutingConfigKey = "link_routing.v1"
	linkRoutingVersion   = 1

	maxLinkRoutingRules   = 100
	maxLinkRoutingHostLen = 256
	maxLinkRoutingIDLen   = 128
	maxLinkRoutingRuleID  = 64
)

var (
	errLinkRoutingInvalid = errors.New("invalid link routing configuration")
	errLinkRoutingStale   = errors.New("link routing revision is stale")
	errLinkRoutingNoStore = errors.New("link routing settings are unavailable")
)

// linkRoutingBook is the process-local read-through cache of the single settings row. The mutex makes the
// revision compare-and-set atomic within this manager; the settings row itself is the durable record.
type linkRoutingBook struct {
	mu     sync.Mutex
	loaded bool
	cfg    linkwire.LinkRoutingConfig
}

func defaultLinkRoutingConfig() linkwire.LinkRoutingConfig {
	return linkwire.LinkRoutingConfig{
		Version:       linkRoutingVersion,
		Revision:      0,
		DefaultAction: linkwire.LinkRoutingDefaultChoiceOpenLocal,
		Rules:         []linkwire.LinkRoutingRule{},
	}
}

// loadLocked reads the stored config, falling back to the default when the key is absent. The caller holds b.mu.
func (b *linkRoutingBook) loadLocked(ctx context.Context, store Store) (linkwire.LinkRoutingConfig, error) {
	if b.loaded {
		return b.cfg, nil
	}
	cfg := defaultLinkRoutingConfig()
	if store != nil {
		var stored linkwire.LinkRoutingConfig
		found, err := store.Setting(ctx, linkRoutingConfigKey, &stored)
		if err != nil {
			return cfg, err
		}
		if found {
			cfg = normalizeStoredLinkRouting(stored)
		}
	}
	b.cfg = cfg
	b.loaded = true
	return cfg, nil
}

// normalizeStoredLinkRouting repairs a value hand-edited in the settings table: unknown enums and nil rules fall back
// to safe defaults so an older/newer row never blocks reads.
func normalizeStoredLinkRouting(in linkwire.LinkRoutingConfig) linkwire.LinkRoutingConfig {
	out := defaultLinkRoutingConfig()
	if in.Version > 0 {
		out.Version = in.Version
	}
	if in.Revision >= 0 {
		out.Revision = in.Revision
	}
	if in.DefaultAction.Valid() {
		out.DefaultAction = in.DefaultAction
	}
	if in.Rules != nil {
		out.Rules = in.Rules
	}
	return out
}

func (d *Devices) linkRoutingConfig(ctx context.Context) (linkwire.LinkRoutingConfig, error) {
	b := &d.linkRouting
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.loadLocked(ctx, d.opts.Store)
}

func (d *Devices) putLinkRoutingConfig(ctx context.Context, in linkwire.LinkRoutingConfigInput, explicitPorts map[int]bool) (linkwire.LinkRoutingConfig, error) {
	if d.opts.Store == nil {
		return linkwire.LinkRoutingConfig{}, errLinkRoutingNoStore
	}
	b := &d.linkRouting
	b.mu.Lock()
	defer b.mu.Unlock()
	current, err := b.loadLocked(ctx, d.opts.Store)
	if err != nil {
		return linkwire.LinkRoutingConfig{}, err
	}
	if in.Revision != current.Revision {
		return current, errLinkRoutingStale
	}
	next, err := validateLinkRoutingInput(in, explicitPorts)
	if err != nil {
		return linkwire.LinkRoutingConfig{}, err
	}
	next.Revision = current.Revision + 1
	next.Version = linkRoutingVersion
	if err := d.opts.Store.PutSetting(ctx, linkRoutingConfigKey, next); err != nil {
		return linkwire.LinkRoutingConfig{}, err
	}
	b.cfg = next
	return next, nil
}

// rulesFieldState reports whether the rules key exists and whether its JSON value is null. A missing or null rules
// field must not be normalized to an empty slice and silently erase every stored rule.
func rulesFieldState(body []byte) (present bool, isNull bool, err error) {
	var raw struct {
		Rules json.RawMessage `json:"rules"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return false, false, err
	}
	if len(raw.Rules) == 0 {
		return false, false, nil
	}
	trimmed := strings.TrimSpace(string(raw.Rules))
	return true, trimmed == "null", nil
}

// explicitRulePorts reports the rule indices that carried a "port" key, so an explicit 0 is distinguishable from
// an omitted optional port (both decode to the zero value in the generated int field).
func explicitRulePorts(body []byte) (map[int]bool, error) {
	var raw struct {
		Rules []json.RawMessage `json:"rules"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, err
	}
	explicit := map[int]bool{}
	for i, rule := range raw.Rules {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(rule, &fields); err != nil {
			return nil, err
		}
		if _, ok := fields["port"]; ok {
			explicit[i] = true
		}
	}
	return explicit, nil
}

// validateHostPatternSubset restricts host patterns to the intersection of Go RE2 and the browser's JS RegExp
// semantics. RE2-only anchors/escapes and inline flag/named-group syntax would otherwise compile on the hub but
// silently differ (or be interpreted differently) in the web engine.
// hasPOSIXCharClass detects a POSIX character class such as [:alpha:] or the negated form [:^digit:], including when
// nested inside a bracket expression (for example [a-z[:^digit:]]). It scans bytes instead of compiling a package-level
// regexp, which the lazy-regex guard forbids at package scope.
func hasPOSIXCharClass(pattern string) bool {
	for i := 0; i+2 < len(pattern); i++ {
		if pattern[i] != '[' || pattern[i+1] != ':' {
			continue
		}
		j := i + 2
		if j < len(pattern) && pattern[j] == '^' {
			j++
		}
		start := j
		for j < len(pattern) {
			c := pattern[j]
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
				j++
				continue
			}
			break
		}
		if j == start || j+1 >= len(pattern) {
			continue
		}
		if pattern[j] == ':' && pattern[j+1] == ']' {
			return true
		}
	}
	return false
}

func validateHostPatternSubset(pattern string) error {
	// POSIX character classes ([[:alpha:]]) are not supported by the browser's non-Unicode RegExp.
	if strings.Contains(pattern, "[[:") || hasPOSIXCharClass(pattern) {
		return fmt.Errorf("POSIX character classes are not in the shared RE2/JS subset")
	}
	for i := 0; i < len(pattern); i++ {
		if pattern[i] == '\\' && i+1 < len(pattern) {
			switch pattern[i+1] {
			case 'A', 'z', 'C', 'Q', 'p', 'P':
				return fmt.Errorf("\\%c is not in the shared RE2/JS subset", pattern[i+1])
			}
			i++
			continue
		}
		if strings.HasPrefix(pattern[i:], "(?") && !strings.HasPrefix(pattern[i:], "(?:") {
			return fmt.Errorf("inline flags, named groups and lookaround are not in the shared RE2/JS subset")
		}
	}
	return nil
}

// validateLinkRoutingInput checks the owner's PUT body and returns the canonical config (revision left untouched).
func validateLinkRoutingInput(in linkwire.LinkRoutingConfigInput, explicitPorts ...map[int]bool) (linkwire.LinkRoutingConfig, error) {
	if !in.DefaultAction.Valid() {
		return linkwire.LinkRoutingConfig{}, fmt.Errorf("%w: default_action must be one of %s", errLinkRoutingInvalid, defaultActionNames())
	}
	if len(in.Rules) > maxLinkRoutingRules {
		return linkwire.LinkRoutingConfig{}, fmt.Errorf("%w: at most %d rules", errLinkRoutingInvalid, maxLinkRoutingRules)
	}
	rules := make([]linkwire.LinkRoutingRule, 0, len(in.Rules))
	seen := map[string]bool{}
	for i, r := range in.Rules {
		if !r.Action.Valid() {
			return linkwire.LinkRoutingConfig{}, fmt.Errorf("%w: rule %d action is invalid", errLinkRoutingInvalid, i)
		}
		if r.Priority < -10000 || r.Priority > 10000 {
			return linkwire.LinkRoutingConfig{}, fmt.Errorf("%w: rule %d priority out of range", errLinkRoutingInvalid, i)
		}
		portExplicit := false
		if len(explicitPorts) > 0 && explicitPorts[0] != nil {
			_, portExplicit = explicitPorts[0][i]
		}
		// An explicit port: 0 is invalid even though the optional field also decodes an omitted port as zero.
		if (portExplicit || r.Port != 0) && (r.Port < 1 || r.Port > 65535) {
			return linkwire.LinkRoutingConfig{}, fmt.Errorf("%w: rule %d port out of range", errLinkRoutingInvalid, i)
		}
		if err := validateRoutingScopeID("source_machine_id", string(r.SourceMachineID)); err != nil {
			return linkwire.LinkRoutingConfig{}, fmt.Errorf("%w: rule %d %v", errLinkRoutingInvalid, i, err)
		}
		if err := validateRoutingScopeID("session_id", string(r.SessionID)); err != nil {
			return linkwire.LinkRoutingConfig{}, fmt.Errorf("%w: rule %d %v", errLinkRoutingInvalid, i, err)
		}
		if r.SessionID != "" && r.SourceMachineID == "" {
			return linkwire.LinkRoutingConfig{}, fmt.Errorf("%w: rule %d session_id requires source_machine_id", errLinkRoutingInvalid, i)
		}
		if r.HostPattern != "" {
			if utf8.RuneCountInString(r.HostPattern) > maxLinkRoutingHostLen {
				return linkwire.LinkRoutingConfig{}, fmt.Errorf("%w: rule %d host_pattern is too long", errLinkRoutingInvalid, i)
			}
			if hasControl(r.HostPattern) {
				return linkwire.LinkRoutingConfig{}, fmt.Errorf("%w: rule %d host_pattern contains control characters", errLinkRoutingInvalid, i)
			}
			if err := validateHostPatternSubset(r.HostPattern); err != nil {
				return linkwire.LinkRoutingConfig{}, fmt.Errorf("%w: rule %d host_pattern uses a JS/RE2-only construct: %v", errLinkRoutingInvalid, i, err)
			}
			// The web matcher is case-insensitive; compile the same semantics server-side.
			pattern := r.HostPattern
			if !strings.HasPrefix(pattern, "(?i)") {
				pattern = "(?i)" + pattern
			}
			if _, err := regexp.Compile(pattern); err != nil {
				return linkwire.LinkRoutingConfig{}, fmt.Errorf("%w: rule %d host_pattern is not a valid RE2 expression: %v", errLinkRoutingInvalid, i, err)
			}
		}
		if err := validateOpaqueBrowserID("browser_id", string(r.BrowserID)); err != nil {
			return linkwire.LinkRoutingConfig{}, fmt.Errorf("%w: rule %d %v", errLinkRoutingInvalid, i, err)
		}
		if err := validateOpaqueBrowserID("profile_id", string(r.ProfileID)); err != nil {
			return linkwire.LinkRoutingConfig{}, fmt.Errorf("%w: rule %d %v", errLinkRoutingInvalid, i, err)
		}
		if r.Action == linkwire.LinkRoutingRuleKindOpenMachine {
			if r.TargetMachineID == "" {
				return linkwire.LinkRoutingConfig{}, fmt.Errorf("%w: rule %d open_machine requires target_machine_id", errLinkRoutingInvalid, i)
			}
		}
		if err := validateRoutingScopeID("target_machine_id", string(r.TargetMachineID)); err != nil {
			return linkwire.LinkRoutingConfig{}, fmt.Errorf("%w: rule %d %v", errLinkRoutingInvalid, i, err)
		}
		id := string(r.ID)
		if id == "" {
			id = newLinkRoutingRuleID()
		} else if err := validateLinkRoutingRuleID(id); err != nil {
			return linkwire.LinkRoutingConfig{}, fmt.Errorf("%w: rule %d %v", errLinkRoutingInvalid, i, err)
		}
		if seen[id] {
			return linkwire.LinkRoutingConfig{}, fmt.Errorf("%w: duplicate rule id %q", errLinkRoutingInvalid, id)
		}
		seen[id] = true
		rules = append(rules, linkwire.LinkRoutingRule{
			ID:                  linkwire.LinkRoutingRuleID(id),
			Priority:            r.Priority,
			SourceMachineID:     r.SourceMachineID,
			SessionID:           r.SessionID,
			HostPattern:         r.HostPattern,
			Port:                r.Port,
			Action:              r.Action,
			TargetMachineID:     r.TargetMachineID,
			BrowserID:           r.BrowserID,
			ProfileID:           r.ProfileID,
			AllowPrivateNetwork: r.AllowPrivateNetwork,
		})
	}
	return linkwire.LinkRoutingConfig{
		Version:       linkRoutingVersion,
		DefaultAction: in.DefaultAction,
		Rules:         rules,
	}, nil
}

func validateRoutingScopeID(field, v string) error {
	if v == "" {
		return nil
	}
	if !utf8.ValidString(v) {
		return fmt.Errorf("%s is not valid UTF-8", field)
	}
	if len(v) > maxLinkRoutingIDLen {
		return fmt.Errorf("%s is too long", field)
	}
	for _, r := range v {
		if r < 0x20 || r == 0x7f || unicode.IsSpace(r) {
			return fmt.Errorf("%s contains whitespace or control characters", field)
		}
	}
	return nil
}

// validateLinkRoutingRuleID keeps a client-supplied rule id bounded and free of whitespace/control characters,
// matching the opaque-id convention used by ids.schema (which imposes no pattern).
func validateLinkRoutingRuleID(id string) error {
	if !utf8.ValidString(id) {
		return fmt.Errorf("id is not valid UTF-8")
	}
	if len(id) > maxLinkRoutingRuleID {
		return fmt.Errorf("id is too long")
	}
	for _, r := range id {
		if r < 0x20 || r == 0x7f || unicode.IsSpace(r) {
			return fmt.Errorf("id contains whitespace or control characters")
		}
	}
	return nil
}

// validateOpaqueBrowserID keeps browser/profile references opaque: bounded, control- and path-free. The node rejects
// anything not present in its discovered whitelist regardless of what is stored here.
func validateOpaqueBrowserID(field, v string) error {
	if v == "" {
		return nil
	}
	if len(v) > maxLinkRoutingIDLen || hasControl(v) || strings.ContainsAny(v, `/\`) {
		return fmt.Errorf("%s is invalid", field)
	}
	return nil
}

func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func defaultActionNames() string {
	names := make([]string, 0, len(linkwire.LinkRoutingDefaultChoices))
	for _, a := range linkwire.LinkRoutingDefaultChoices {
		names = append(names, string(a))
	}
	return strings.Join(names, ", ")
}

func newLinkRoutingRuleID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "rule_" + fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return "rule_" + hex.EncodeToString(b[:])
}

// linkRoutingRoutes registers the owner-wide config routes on the manager mux.
func (d *Devices) linkRoutingRoutes(mux *http.ServeMux) {
	mux.HandleFunc(devicewire.LinkRoutingConfigGetRoute, d.getLinkRoutingConfig)
	mux.HandleFunc(devicewire.LinkRoutingConfigPutRoute, d.handlePutLinkRoutingConfig)
}

func (d *Devices) getLinkRoutingConfig(w http.ResponseWriter, r *http.Request) {
	cfg, err := d.linkRoutingConfig(r.Context())
	if err != nil {
		d.logf("link routing config read: %v", err)
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, cfg)
}

func (d *Devices) handlePutLinkRoutingConfig(w http.ResponseWriter, r *http.Request) {
	if !fullRole(r) {
		writeErrCode(w, http.StatusForbidden, "forbidden", errors.New("only a signed-in full device can change link routing rules"))
		return
	}
	if d.opts.Store == nil {
		writeErrCode(w, http.StatusServiceUnavailable, "unavailable", errLinkRoutingNoStore)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 256<<10))
	if err != nil {
		writeErrCode(w, http.StatusBadRequest, "link_routing_invalid", fmt.Errorf("bad body: %w", err))
		return
	}
	var in linkwire.LinkRoutingConfigInput
	if err := json.Unmarshal(body, &in); err != nil {
		writeErrCode(w, http.StatusBadRequest, "link_routing_invalid", fmt.Errorf("bad body: %w", err))
		return
	}
	rulesPresent, rulesNull, err := rulesFieldState(body)
	if err != nil {
		writeErrCode(w, http.StatusBadRequest, "link_routing_invalid", fmt.Errorf("bad body: %w", err))
		return
	}
	if !rulesPresent || rulesNull {
		writeErrCode(w, http.StatusBadRequest, "link_routing_invalid",
			errors.New("rules must be present and an array; send \"rules\": [] to clear all rules"))
		return
	}
	explicitPorts, err := explicitRulePorts(body)
	if err != nil {
		writeErrCode(w, http.StatusBadRequest, "link_routing_invalid", fmt.Errorf("bad body: %w", err))
		return
	}
	cfg, err := d.putLinkRoutingConfig(r.Context(), in, explicitPorts)
	switch {
	case errors.Is(err, errLinkRoutingStale):
		writeErrCode(w, http.StatusConflict, "revision_conflict", err)
		return
	case errors.Is(err, errLinkRoutingInvalid):
		writeErrCode(w, http.StatusBadRequest, "link_routing_invalid", err)
		return
	case err != nil:
		d.logf("link routing config write: %v", err)
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	// Keep the event type as a call-site string literal: hub bus_broadcast_test.go inventories manager
	// event types by reading the broadcast call's source AST.
	d.broadcast(proto.AgentPreferenceEvent{Type: "link_routing.changed"})
	writeJSON(w, cfg)
}
