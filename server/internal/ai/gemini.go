package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// geminiEndpoint resolves the Google Gemini generateContent endpoint from a base URL and model ID.
// Accepts roots such as https://generativelanguage.googleapis.com, .../v1beta, or a pasted
// .../v1beta/models/<model>:generateContent path.
func geminiEndpoint(base, model string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	model = strings.TrimPrefix(strings.TrimSpace(model), "models/")
	if idx := strings.Index(base, "/models/"); idx >= 0 && strings.Contains(base[idx:], ":generateContent") {
		return base
	}
	if !strings.HasSuffix(base, "/v1beta") && !strings.HasSuffix(base, "/v1") {
		base += "/v1beta"
	}
	return base + "/models/" + url.PathEscape(model) + ":generateContent"
}

// geminiGenerateContent calls Google Gemini's native generateContent API, passing text and inline_data image parts.
func (c *Client) geminiGenerateContent(ctx context.Context, hc *http.Client, key string, r Request) (Reply, bool, error) {
	contents := make([]any, 0, len(r.Messages))
	for i, m := range r.Messages {
		role := "user"
		if m.Role == RoleAssistant {
			role = "model"
		}
		parts := effectiveTurnParts(m, r.turnParts(i))
		gparts := make([]any, 0, len(parts))
		for _, part := range parts {
			if part.isImage {
				if part.imageBase64 == "" {
					continue
				}
				gparts = append(gparts, map[string]any{
					"inline_data": map[string]any{
						"mime_type": part.mime,
						"data":      part.imageBase64,
					},
				})
				continue
			}
			if part.text == "" {
				continue
			}
			gparts = append(gparts, map[string]any{"text": part.text})
		}
		contents = append(contents, map[string]any{"role": role, "parts": gparts})
	}
	bodyMap := map[string]any{"contents": contents}
	if r.System != "" {
		bodyMap["system_instruction"] = map[string]any{
			"parts": []any{map[string]any{"text": r.System}},
		}
	}
	if r.MaxTokens > 0 {
		bodyMap["generationConfig"] = map[string]any{"maxOutputTokens": r.MaxTokens}
	}
	encoded, _ := json.Marshal(bodyMap)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, geminiEndpoint(c.cfg.BaseURL, c.cfg.Model), bytes.NewReader(encoded))
	if err != nil {
		return Reply{}, false, err
	}
	c.setCustomHeaders(req)
	req.Header.Set("content-type", "application/json")
	req.Header.Set("accept", "application/json")
	if c.cfg.Bearer {
		req.Header.Set("authorization", "Bearer "+key)
	} else {
		req.Header.Set("x-goog-api-key", key)
	}
	c.setGatewayHeaders(ctx, req, r)
	resp, err := hc.Do(req)
	if err != nil {
		return Reply{}, false, fmt.Errorf("ai: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return Reply{}, false, c.newHTTPError(resp, raw, key)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return Reply{}, true, fmt.Errorf("ai: read response: %w", err)
	}
	var out struct {
		ModelVersion   string `json:"modelVersion"`
		PromptFeedback *struct {
			BlockReason string `json:"blockReason"`
		} `json:"promptFeedback"`
		Candidates []struct {
			FinishReason string `json:"finishReason"`
			Content      struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
		UsageMetadata *struct {
			PromptTokenCount        int `json:"promptTokenCount"`
			CandidatesTokenCount    int `json:"candidatesTokenCount"`
			CachedContentTokenCount int `json:"cachedContentTokenCount"`
		} `json:"usageMetadata"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return Reply{}, true, fmt.Errorf("ai: decode response: %w", err)
	}
	var usage Usage
	if u := out.UsageMetadata; u != nil {
		cached := max(0, min(u.PromptTokenCount, u.CachedContentTokenCount))
		usage = Usage{
			InputTokens:          u.PromptTokenCount - cached,
			OutputTokens:         u.CandidatesTokenCount,
			CacheReadInputTokens: cached,
		}
	}
	reply := Reply{Model: out.ModelVersion, Usage: usage}
	if out.PromptFeedback != nil && out.PromptFeedback.BlockReason != "" && out.PromptFeedback.BlockReason != "BLOCK_REASON_UNSPECIFIED" {
		return reply, true, &RefusalError{StopReason: "content_filter"}
	}
	if len(out.Candidates) == 0 {
		return reply, true, errors.New("ai: empty gemini candidates")
	}
	cand := out.Candidates[0]
	switch strings.ToUpper(cand.FinishReason) {
	case "SAFETY", "IMAGE_SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII":
		return reply, true, &RefusalError{StopReason: "content_filter"}
	case "MAX_TOKENS":
		reply.Truncated = true
	}
	var text strings.Builder
	for _, part := range cand.Content.Parts {
		text.WriteString(part.Text)
	}
	reply.Text = text.String()
	if strings.TrimSpace(reply.Text) == "" && !reply.Truncated {
		return reply, true, errors.New("ai: empty gemini reply")
	}
	return reply, true, nil
}
