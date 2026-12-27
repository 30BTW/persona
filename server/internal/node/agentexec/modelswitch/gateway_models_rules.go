// Gateway model discovery rules: which ids an Anthropic Messages gateway's
// /v1/models list can contribute to the Claude Code /model menu, whether a
// base URL is Anthropic's own API, whether a discovery switch is on, and how
// discovered rows merge after the CLI's own list without duplicates. These
// rules used to live in the node root package; the HTTP fetch and the Node
// environment/settings resolution stay there.

package modelswitch

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/proto"
)

// GatewayDiscoveryVar turns Claude Code's gateway model discovery on.
const GatewayDiscoveryVar = "CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY"

// GatewayModelsBaseURL parses and normalizes an effective Anthropic Messages
// base URL (from ManagedLauncher.BaseURL or ANTHROPIC_BASE_URL in Env) using
// net/url so trailing /v1 or /v1/messages segments are never doubled when
// building /v1/models. Non-http(s) schemes, missing hosts, opaque URLs,
// userinfo, queries, and fragments are rejected with "".
func GatewayModelsBaseURL(base string) string {
	trimmed := strings.TrimSpace(base)
	if trimmed == "" || strings.ContainsAny(trimmed, "?#") {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || !validGatewayBaseURL(u) {
		return ""
	}
	normalized := strings.TrimRight(proto.MessagesBaseURL(u.String()), "/")
	u, err = url.Parse(normalized)
	if err != nil || !validGatewayBaseURL(u) {
		return ""
	}
	u.Path = strings.TrimRight(u.Path, "/")
	if u.RawPath != "" {
		u.RawPath = strings.TrimRight(u.RawPath, "/")
	}
	return u.String()
}

func validGatewayBaseURL(u *url.URL) bool {
	return u != nil &&
		(u.Scheme == "http" || u.Scheme == "https") &&
		u.Host != "" && u.Hostname() != "" &&
		u.Opaque == "" && u.User == nil &&
		u.RawQuery == "" && !u.ForceQuery && u.Fragment == ""
}

func gatewayModelsEndpoint(base, afterID string) (string, bool) {
	u, err := url.Parse(base)
	if err != nil || !validGatewayBaseURL(u) {
		return "", false
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/v1/models"
	if u.RawPath != "" {
		u.RawPath = strings.TrimRight(u.RawPath, "/") + "/v1/models"
	}
	q := url.Values{}
	q.Set("limit", "1000")
	if afterID != "" {
		q.Set("after_id", afterID)
	}
	u.RawQuery = q.Encode()
	return u.String(), true
}

// GatewayChatModelID reports whether id from an Anthropic Messages gateway's
// /v1/models list is a usable chat model ID.
func GatewayChatModelID(id string) bool {
	return proto.GatewayChatModelID(id)
}

// ParseGatewayModelsPage decodes one /v1/models JSON page (supporting both
// {"data":[...]} and {"models":[...]} shapes), filters entries through
// GatewayChatModelID, and returns any pagination cursor for the next page.
// A page declaring has_more=true without a non-empty last_id cursor fails parsing.
func ParseGatewayModelsPage(raw []byte) (models []proto.AgentModel, nextAfterID string, ok bool) {
	type entry struct {
		ID          string `json:"id"`
		DisplayName string `json:"display_name"`
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	var body struct {
		Data    []entry `json:"data"`
		Models  []entry `json:"models"`
		HasMore bool    `json:"has_more"`
		LastID  string  `json:"last_id"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, "", false
	}
	items := body.Data
	if items == nil {
		items = body.Models
	}
	if items == nil {
		return nil, "", false
	}
	out := make([]proto.AgentModel, 0, len(items))
	for _, m := range items {
		id := strings.TrimSpace(m.ID)
		if !GatewayChatModelID(id) {
			continue
		}
		out = append(out, proto.AgentModel{
			ID:          id,
			Name:        cmp.Or(strings.TrimSpace(m.DisplayName), strings.TrimSpace(m.Name), id),
			Description: cmp.Or(strings.TrimSpace(m.Description), "From gateway"),
		})
	}
	if body.HasMore {
		nextAfterID = strings.TrimSpace(body.LastID)
		if nextAfterID == "" {
			return nil, "", false
		}
	}
	return out, nextAfterID, true
}

// FetchGatewayModels reads paginated /v1/models responses from an Anthropic Messages
// gateway using client (which enforces proxy and no-redirect rules), normalizing
// base so trailing /v1 or /v1/messages segments are never doubled. Returns nil on
// any transport, HTTP status, budget, decode, or abnormal pagination failure
// (missing/repeated cursor or page cap exhaustion) so partial lists are never
// treated as complete.
func FetchGatewayModels(ctx context.Context, client *http.Client, base, token, key, customHeaders string, logf func(string)) []proto.AgentModel {
	base = GatewayModelsBaseURL(base)
	if base == "" || FirstPartyHost(base) || (token == "" && key == "") || client == nil {
		return nil
	}
	const maxPages = 16
	remaining := int64(16 << 20)
	var out []proto.AgentModel
	seenIDs := map[string]bool{}
	seenCursors := map[string]bool{}
	afterID := ""
	for range maxPages {
		endpoint, ok := gatewayModelsEndpoint(base, afterID)
		if !ok {
			return nil
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if key != "" {
			req.Header.Set("x-api-key", key)
		}
		req.Header.Set("anthropic-version", "2023-06-01")
		for _, line := range strings.Split(customHeaders, "\n") {
			if k, v, ok := strings.Cut(strings.TrimSpace(line), ":"); ok && strings.TrimSpace(k) != "" {
				req.Header.Set(strings.TrimSpace(k), strings.TrimSpace(v))
			}
		}
		modelhttp.SetDefaultUserAgent(req.Header)
		modelhttp.SetOpenCodeSession(req.Header, req.URL.String(), "")
		resp, err := client.Do(req)
		if err != nil {
			if logf != nil {
				logf(fmt.Sprintf("its gateway's model list: %v", err))
			}
			return nil
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, remaining+1))
		resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			if logf != nil {
				logf(fmt.Sprintf("its gateway's model list answered %d", resp.StatusCode))
			}
			return nil
		}
		if readErr != nil || int64(len(raw)) > remaining ||
			resp.StatusCode == http.StatusPartialContent || resp.Header.Get("Content-Range") != "" {
			return nil
		}
		remaining -= int64(len(raw))
		page, nextAfterID, ok := ParseGatewayModelsPage(raw)
		if !ok {
			return nil
		}
		for _, m := range page {
			if !seenIDs[m.ID] {
				seenIDs[m.ID] = true
				out = append(out, m)
			}
		}
		if nextAfterID == "" {
			return out
		}
		if seenCursors[nextAfterID] {
			return nil
		}
		seenCursors[nextAfterID] = true
		afterID = nextAfterID
	}
	return nil
}

// GatewayEnvOn reports whether an environment switch Claude Code reads as on.
func GatewayEnvOn(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// FirstPartyHost reports whether base is Anthropic's own API host, whose /v1
// /models list Claude Code does not ask for (it is not a gateway).
func FirstPartyHost(base string) bool {
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil {
		return false
	}
	h := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	return h == "anthropic.com" || strings.HasSuffix(h, ".anthropic.com")
}

// WithGatewayModels adds the gateway's models after the CLI list, leaving out
// those it already has (by id, or as an alias resolves, with or without [1m]):
// the CLI lists them itself when its cache was this gateway's. The input list
// is never mutated.
func WithGatewayModels(list, gateway []proto.AgentModel) []proto.AgentModel {
	if len(gateway) == 0 {
		return list
	}
	offered := make(map[string]bool, len(gateway))
	for _, m := range gateway {
		offered[m.ID] = true
	}
	list = slices.Clone(list)
	seen := map[string]bool{}
	for i, m := range list {
		seen[strings.TrimSuffix(m.ID, oneMillionSuffix)] = true
		if m.Resolved != "" {
			seen[strings.TrimSuffix(m.Resolved, oneMillionSuffix)] = true
			if m.ID != m.Resolved && offered[m.Resolved] {
				list[i].ResolvedOffered = true
			}
		}
	}
	for _, m := range gateway {
		id := strings.TrimSuffix(m.ID, oneMillionSuffix)
		if seen[id] {
			continue
		}
		seen[id] = true
		list = append(list, m)
	}
	return list
}
