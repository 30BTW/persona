package wa

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/pluginkit"
)

const (
	defaultAgentPrefix            = "/agent"
	agentContinueQuote            = "quote"
	agentContinueThread           = "thread" // compatibility alias for quote
	agentContinueChat             = "chat"
	agentContinueNever            = "never"
	defaultAgentContinueHours     = 4
	defaultAgentContinueIdleHours = 12
	defaultAgentContinueMaxTokens = 150000
	minAgentContinueMaxTokens     = 10000
	maxAgentContinueMaxTokens     = 10000000

	agentPermissionDefault = "default"
	agentPermissionBypass  = "bypassPermissions"

	maxAgentPrefixAliases = 20
	maxAgentPrefixRunes   = 100
	maxAgentReplySuffix   = 500
	maxAgentLaunchers     = 50
)

type rawConfigJSON struct {
	QuietPresence           *bool                  `json:"quiet_presence"`
	MaxStorageMB            *int                   `json:"max_storage_mb"`
	Agent                   *bool                  `json:"agent"`
	AgentTriggerPrefix      *bool                  `json:"agent_trigger_prefix"`
	AgentTriggerSelfMention *bool                  `json:"agent_trigger_self_mention"`
	AgentPrefix             *string                `json:"agent_prefix"`
	AgentPrefixAliases      []string               `json:"agent_prefix_aliases"`
	AgentRoutesListPrefix   *string                `json:"agent_routes_list_prefix"`
	AgentPrefixRoutes       []AgentRouteConfigItem `json:"agent_prefix_routes"`
	AgentModelAliases       []AgentRouteConfigItem `json:"agent_model_aliases"`
	AgentTrustedRules       []AgentTrustedRule     `json:"agent_trusted_rules"`
	AgentLauncher           *string                `json:"agent_launcher"`
	AgentMachine            *string                `json:"agent_machine"`
	AgentLaunchers          []string               `json:"agent_launchers"`
	AgentMachines           []string               `json:"agent_machines"`
	AgentPermissionMode     *string                `json:"agent_permission_mode"`
	AgentLiveProgress       *string                `json:"agent_live_progress"`
	AgentContinue           *string                `json:"agent_continue"`
	AgentContinueHours      *int                   `json:"agent_continue_hours"`
	AgentContinueGate       *bool                  `json:"agent_continue_gate"`
	AgentContinueIdleHours  *int                   `json:"agent_continue_idle_hours"`
	AgentContinueMaxTokens  *int                   `json:"agent_continue_max_tokens"`
	AgentReplySuffix        *string                `json:"agent_reply_suffix"`
}

var knownConfigFields = makeKnownFoldedFields(
	"triage_rules",
	"quiet_presence",
	"max_storage_mb",
	"agent",
	"agent_trigger_prefix",
	"agent_trigger_self_mention",
	"agent_prefix",
	"agent_prefix_aliases",
	"agent_routes_list_prefix",
	"agent_prefix_routes",
	"agent_model_aliases",
	"agent_trusted_rules",
	"agent_launcher",
	"agent_machine",
	"agent_launchers",
	"agent_machines",
	"agent_permission_mode",
	"agent_live_progress",
	"agent_continue",
	"agent_continue_hours",
	"agent_continue_gate",
	"agent_continue_idle_hours",
	"agent_continue_max_tokens",
	"agent_reply_suffix",
)

// ParseConfig parses the extension configuration JSON from initialize.
func ParseConfig(raw json.RawMessage) Config {
	cfg, _ := parseConfigStrict(raw)
	if cfg.MaxStorageMB < 16 || cfg.MaxStorageMB > 1024 {
		cfg.MaxStorageMB = DefaultConfig().MaxStorageMB
	}
	return cfg
}

func parseConfigStrict(raw json.RawMessage) (Config, error) {
	cfg := DefaultConfig()
	cfg.TriageRules = pluginkit.TriageRules(raw)
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return cfg, nil
	}
	if err := checkStrictJSONObject(trimmed, maxConfigJSONBytes, false, knownConfigFields); err != nil {
		return cfg, fmt.Errorf("invalid configuration JSON: %w", err)
	}
	var c rawConfigJSON
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if err := dec.Decode(&c); err != nil {
		return cfg, fmt.Errorf("invalid configuration JSON: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return cfg, fmt.Errorf("invalid configuration JSON: trailing data")
	}
	if c.QuietPresence != nil {
		cfg.QuietPresence = *c.QuietPresence
	}
	if c.MaxStorageMB != nil {
		cfg.MaxStorageMB = *c.MaxStorageMB
	}
	if c.Agent != nil {
		cfg.Agent = *c.Agent
	}
	if c.AgentTriggerPrefix != nil {
		cfg.AgentTriggerPrefix = *c.AgentTriggerPrefix
	}
	if c.AgentTriggerSelfMention != nil {
		cfg.AgentTriggerSelfMention = *c.AgentTriggerSelfMention
	}
	if c.AgentPrefix != nil {
		cfg.AgentPrefix = *c.AgentPrefix
	}
	if c.AgentPrefixAliases != nil {
		cfg.AgentPrefixAliases = append([]string(nil), c.AgentPrefixAliases...)
	}
	if c.AgentRoutesListPrefix != nil {
		cfg.AgentRoutesListPrefix = strings.TrimSpace(*c.AgentRoutesListPrefix)
	}
	if c.AgentPrefixRoutes != nil {
		cfg.AgentPrefixRoutes = append([]AgentRouteConfigItem(nil), c.AgentPrefixRoutes...)
	}
	if c.AgentModelAliases != nil {
		cfg.AgentModelAliases = append([]AgentRouteConfigItem(nil), c.AgentModelAliases...)
	}
	if c.AgentTrustedRules != nil {
		cfg.AgentTrustedRules = append([]AgentTrustedRule(nil), c.AgentTrustedRules...)
	}
	if c.AgentLauncher != nil {
		cfg.AgentLauncher = strings.TrimSpace(*c.AgentLauncher)
	}
	if c.AgentMachine != nil {
		cfg.AgentMachine = strings.TrimSpace(*c.AgentMachine)
	}
	if c.AgentLaunchers != nil {
		cfg.AgentLaunchers = append([]string(nil), c.AgentLaunchers...)
	}
	if c.AgentMachines != nil {
		cfg.AgentMachines = append([]string(nil), c.AgentMachines...)
	}
	if c.AgentPermissionMode != nil {
		cfg.AgentPermissionMode = strings.TrimSpace(*c.AgentPermissionMode)
	}
	if c.AgentLiveProgress != nil {
		cfg.AgentLiveProgress = strings.TrimSpace(*c.AgentLiveProgress)
	}
	if c.AgentContinue != nil {
		cfg.AgentContinue = strings.TrimSpace(*c.AgentContinue)
	}
	if c.AgentContinueHours != nil {
		cfg.AgentContinueHours = *c.AgentContinueHours
	}
	if c.AgentContinueGate != nil {
		cfg.AgentContinueGate = *c.AgentContinueGate
	}
	if c.AgentContinueIdleHours != nil {
		cfg.AgentContinueIdleHours = *c.AgentContinueIdleHours
	}
	if c.AgentContinueMaxTokens != nil {
		cfg.AgentContinueMaxTokens = *c.AgentContinueMaxTokens
	}
	if c.AgentReplySuffix != nil {
		cfg.AgentReplySuffix = *c.AgentReplySuffix
	}
	return cfg, nil
}

// ValidateConfigJSON validates raw extension configuration JSON for settings.check.
func ValidateConfigJSON(raw json.RawMessage) error {
	cfg, err := parseConfigStrict(raw)
	if err != nil {
		return err
	}
	return cfg.Validate()
}

// Validate checks all /agent settings for consistency and safety, matching the existing Feishu extension's rules.
func (c Config) Validate() error {
	if c.MaxStorageMB != 0 && (c.MaxStorageMB < 16 || c.MaxStorageMB > 1024) {
		return fmt.Errorf("max_storage_mb must be between 16 and 1024")
	}
	if err := c.validateAgentReplySuffix(); err != nil {
		return err
	}
	if err := c.validateAgentPrefixes(); err != nil {
		return err
	}
	if err := c.validateAgentRoutesAndAliases(); err != nil {
		return err
	}
	if err := c.validateAgentRoutesListPrefix(); err != nil {
		return err
	}
	if err := c.validateAgentTrustedRules(); err != nil {
		return err
	}
	if err := c.validateAgentPicks(); err != nil {
		return err
	}
	if err := c.validateAgentPermissionMode(); err != nil {
		return err
	}
	if err := c.validateAgentLiveProgress(); err != nil {
		return err
	}
	if err := c.validateAgentContinue(); err != nil {
		return err
	}
	return nil
}

func (c Config) agentPrefixOn() bool {
	return c.AgentTriggerPrefix
}

func (c Config) agentSelfMentionOn() bool {
	return c.AgentTriggerSelfMention
}

func (c Config) agentPrimaryPrefix() string {
	p := strings.TrimSpace(c.AgentPrefix)
	if p == "" {
		return defaultAgentPrefix
	}
	return p
}

func (c Config) agentDefaultPrefixes() []string {
	primary := c.agentPrimaryPrefix()
	out := make([]string, 0, 1+len(c.AgentPrefixAliases))
	seen := map[string]bool{foldJSONKey(primary): true}
	out = append(out, primary)
	for _, raw := range c.AgentPrefixAliases {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		key := foldJSONKey(p)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, p)
	}
	return out
}

// agentReplySuffix returns the effective AI reply footer.
// Empty string restores the default footer; a single space (" ") disables the footer.
func (c Config) agentReplySuffix() string {
	if c.AgentReplySuffix == "" {
		return defaultAgentReplySuffix
	}
	if strings.TrimSpace(c.AgentReplySuffix) == "" {
		return ""
	}
	return strings.ReplaceAll(strings.TrimSpace(c.AgentReplySuffix), `\n`, "\n")
}

func (c Config) agentContinue() string {
	switch strings.ToLower(strings.TrimSpace(c.AgentContinue)) {
	case agentContinueNever:
		return agentContinueNever
	case agentContinueQuote, agentContinueThread:
		return agentContinueQuote
	default:
		return agentContinueChat
	}
}

func (c Config) agentContinueWindow() time.Duration {
	h := c.AgentContinueHours
	if h < 1 {
		h = defaultAgentContinueHours
	}
	if h > 72 {
		h = 72
	}
	return time.Duration(h) * time.Hour
}

func (c Config) agentContinueIdle() time.Duration {
	h := c.AgentContinueIdleHours
	if h < 1 {
		h = defaultAgentContinueIdleHours
	}
	if h > 72 {
		h = 72
	}
	return time.Duration(h) * time.Hour
}

func (c Config) agentContinueMaxTokens() int {
	n := c.AgentContinueMaxTokens
	if n < minAgentContinueMaxTokens {
		return defaultAgentContinueMaxTokens
	}
	if n > maxAgentContinueMaxTokens {
		return maxAgentContinueMaxTokens
	}
	return n
}

func (c Config) validateAgentReplySuffix() error {
	if utf8.RuneCountInString(c.AgentReplySuffix) > maxAgentReplySuffix {
		return fmt.Errorf("agent_reply_suffix must be at most %d characters", maxAgentReplySuffix)
	}
	return nil
}

func (c Config) validateAgentPermissionMode() error {
	switch c.AgentPermissionMode {
	case "", agentPermissionDefault, agentPermissionBypass:
		return nil
	default:
		return fmt.Errorf("unknown agent_permission_mode %q", c.AgentPermissionMode)
	}
}

func (c Config) validateAgentLiveProgress() error {
	switch c.AgentLiveProgress {
	case "", agentLiveProgressOff, agentLiveProgressDirect, agentLiveProgressAll:
		return nil
	default:
		return fmt.Errorf("unknown agent_live_progress %q", c.AgentLiveProgress)
	}
}

func (c Config) validateAgentContinue() error {
	switch strings.ToLower(strings.TrimSpace(c.AgentContinue)) {
	case "", agentContinueQuote, agentContinueThread, agentContinueChat, agentContinueNever:
	default:
		return fmt.Errorf("unknown agent_continue %q", c.AgentContinue)
	}
	if c.AgentContinueHours != 0 && (c.AgentContinueHours < 1 || c.AgentContinueHours > 72) {
		return fmt.Errorf("agent_continue_hours must be between 1 and 72")
	}
	if c.AgentContinueIdleHours != 0 && (c.AgentContinueIdleHours < 1 || c.AgentContinueIdleHours > 72) {
		return fmt.Errorf("agent_continue_idle_hours must be between 1 and 72")
	}
	if c.AgentContinueMaxTokens != 0 && (c.AgentContinueMaxTokens < minAgentContinueMaxTokens || c.AgentContinueMaxTokens > maxAgentContinueMaxTokens) {
		return fmt.Errorf("agent_continue_max_tokens must be between %d and %d", minAgentContinueMaxTokens, maxAgentContinueMaxTokens)
	}
	return nil
}

func (c Config) validateAgentPrefixes() error {
	suffix := c.agentReplySuffix()
	primary := c.agentPrimaryPrefix()
	if err := validateSingleAgentPrefix(primary, "agent_prefix", suffix, false); err != nil {
		return err
	}
	if len(c.AgentPrefixAliases) > maxAgentPrefixAliases {
		return fmt.Errorf("agent_prefix_aliases allows at most %d items", maxAgentPrefixAliases)
	}
	seen := []string{primary}
	for i, raw := range c.AgentPrefixAliases {
		p := strings.TrimSpace(raw)
		if p == "" {
			return fmt.Errorf("agent_prefix_aliases[%d] must not be empty", i)
		}
		if err := validateSingleAgentPrefix(p, fmt.Sprintf("agent_prefix_aliases[%d]", i), suffix, false); err != nil {
			return err
		}
		for _, prev := range seen {
			if strings.EqualFold(prev, p) {
				return fmt.Errorf("agent_prefix_aliases[%d] (%q) duplicates prefix %q", i, p, prev)
			}
			if prefixesOverlap(prev, p) {
				return fmt.Errorf("agent_prefix_aliases[%d] (%q) overlaps with %q", i, p, prev)
			}
		}
		seen = append(seen, p)
	}
	return nil
}

// validateSingleAgentPrefix enforces the same trigger prefix rules as the existing Feishu extension.
func validateSingleAgentPrefix(prefix, field, suffix string, forbidKVDelims bool) error {
	p := strings.TrimSpace(prefix)
	if utf8.RuneCountInString(p) < 2 || utf8.RuneCountInString(p) > maxAgentPrefixRunes {
		return fmt.Errorf("%s must be 2 to %d characters", field, maxAgentPrefixRunes)
	}
	first, _ := utf8.DecodeRuneInString(p)
	if first == '@' || first == '＠' {
		return fmt.Errorf("%s must not start with @", field)
	}
	for _, r := range p {
		if unicode.IsSpace(r) || unicode.IsControl(r) || isBiDiControl(r) || isLineBreakControl(r) {
			return fmt.Errorf("%s must not contain whitespace or control characters", field)
		}
		if forbidKVDelims && (r == '=' || r == ':' || r == '：' || r == ',' || r == '，') {
			return fmt.Errorf("%s must not contain separator %q", field, r)
		}
	}
	for _, stopWord := range agentStopWords {
		if strings.EqualFold(p, stopWord) {
			return fmt.Errorf("%s cannot use reserved stop command %q", field, stopWord)
		}
	}
	if suffix != "" {
		plainSuffix := strings.TrimSpace(formatWhatsAppText(suffix))
		if _, ok := matchRawAgentPrefix(strings.TrimSpace(suffix), p); ok {
			return fmt.Errorf("%s %q conflicts with agent_reply_suffix", field, p)
		}
		if plainSuffix != "" {
			if _, ok := matchRawAgentPrefix(plainSuffix, p); ok {
				return fmt.Errorf("%s %q conflicts with agent_reply_suffix", field, p)
			}
		}
	}
	return nil
}

func agentPrefixNeedsBoundary(prefix string) bool {
	last, _ := utf8.DecodeLastRuneInString(prefix)
	return unicode.IsLetter(last) || unicode.IsDigit(last)
}

// matchRawAgentPrefix matches prefix at the start of trimmed text (case-insensitively).
// Prefixes ending with a letter or digit require whitespace, a colon or end-of-text after them;
// symbol-ending prefixes (such as ">>") may precede the task text directly.
func matchRawAgentPrefix(text, prefix string) (string, bool) {
	if prefix == "" {
		return "", false
	}
	n := utf8.RuneCountInString(prefix)
	head, rest := text, ""
	for i := range text {
		if n == 0 {
			head, rest = text[:i], text[i:]
			break
		}
		n--
	}
	if n > 0 || !strings.EqualFold(head, prefix) {
		return "", false
	}
	if rest != "" && agentPrefixNeedsBoundary(prefix) {
		next, _ := utf8.DecodeRuneInString(rest)
		if !unicode.IsSpace(next) && next != ':' && next != '：' {
			return "", false
		}
	}
	return strings.TrimSpace(strings.TrimLeft(rest, ":：")), true
}

// prefixesOverlap reports whether two trigger prefixes would collide on the same message.
func prefixesOverlap(a, b string) bool {
	if strings.EqualFold(a, b) {
		return true
	}
	if _, ok := matchRawAgentPrefix(a, b); ok {
		return true
	}
	if _, ok := matchRawAgentPrefix(b, a); ok {
		return true
	}
	return false
}
