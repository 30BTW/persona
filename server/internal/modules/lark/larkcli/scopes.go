package larkcli

import (
	"errors"
	"slices"
	"strings"
	"unicode"
)

// SendAsUserScope is the Feishu/Lark user OAuth scope required to send or reply
// to messages as the signed-in user (`--as user`).
const SendAsUserScope = "im:message:send_as_user"

// ErrDisallowedLoginScope is returned when a caller asks for an incremental
// lark-cli login scope outside the closed allowlist.
var ErrDisallowedLoginScope = errors.New("disallowed lark-cli login scope")

// allowedIncrementalScopes is the closed allowlist of optional scopes that
// Persona's built-in device-code login may append to ReadAsMeScopes.
var allowedIncrementalScopes = []string{
	SendAsUserScope,
}

// AllowedIncrementalScopes returns a copy of the closed allowlist of
// incremental scopes that StartLoginWithScopes accepts.
func AllowedIncrementalScopes() []string {
	return slices.Clone(allowedIncrementalScopes)
}

// IsAllowedIncrementalScope reports whether scope is an exact member of the
// closed incremental-scope allowlist.
func IsAllowedIncrementalScope(scope string) bool {
	return slices.Contains(allowedIncrementalScopes, scope)
}

// NormalizeIncrementalScopes validates every entry against the closed
// incremental-scope allowlist and returns a deduplicated, order-preserving
// slice. Any unknown, empty, whitespace-bearing, or flag-like value fails
// closed with ErrDisallowedLoginScope.
func NormalizeIncrementalScopes(extra []string) ([]string, error) {
	if len(extra) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(extra))
	out := make([]string, 0, len(extra))
	for _, scope := range extra {
		if !IsAllowedIncrementalScope(scope) {
			return nil, ErrDisallowedLoginScope
		}
		if _, dup := seen[scope]; dup {
			continue
		}
		seen[scope] = struct{}{}
		out = append(out, scope)
	}
	return out, nil
}

// ResolveLoginScopes merges ReadAsMeScopes with any validated incremental
// scopes in deterministic, deduplicated order. Passing no extra scopes returns
// a fresh copy of ReadAsMeScopes (default least privilege). Any disallowed
// scope fails closed with ErrDisallowedLoginScope.
func ResolveLoginScopes(extra []string) ([]string, error) {
	validated, err := NormalizeIncrementalScopes(extra)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]struct{}, len(ReadAsMeScopes)+len(validated))
	out := make([]string, 0, len(ReadAsMeScopes)+len(validated))
	for _, scope := range ReadAsMeScopes {
		if _, dup := seen[scope]; dup {
			continue
		}
		seen[scope] = struct{}{}
		out = append(out, scope)
	}
	for _, scope := range validated {
		if _, dup := seen[scope]; dup {
			continue
		}
		seen[scope] = struct{}{}
		out = append(out, scope)
	}
	return out, nil
}

// ParseLoginScopesInput parses a comma-separated incremental scope value from
// a LoginStep request. Empty input means no incremental scopes. Whitespace,
// control characters, empty segments, and any scope outside the closed
// allowlist fail closed with ErrDisallowedLoginScope.
func ParseLoginScopesInput(raw string) ([]string, error) {
	if raw == "" {
		return nil, nil
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f || unicode.IsSpace(r) {
			return nil, ErrDisallowedLoginScope
		}
	}
	return NormalizeIncrementalScopes(strings.Split(raw, ","))
}
