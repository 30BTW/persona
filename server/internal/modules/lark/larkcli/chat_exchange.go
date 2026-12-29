package larkcli

import (
	"context"
	"encoding/json"
	"strconv"

	"github.com/nwverse/persona/server/extensions/lark/formats"
)

// VerifiedChatID returns a numeric chat ID only when both read-only conversions
// agree under one CLI profile. Not all tenants support the exchange endpoints.
// A missing mapping must not take the native sender choices away.
func (r *Runner) VerifiedChatID(ctx context.Context, openID string) string {
	if !formats.ValidChatID(openID) {
		return ""
	}
	profile, err := r.resolveProfile(ctx)
	if err != nil {
		return ""
	}

	// The v3 exchange response has top-level fields. The CLI's default JSON
	// success envelope only retains data, which is empty for these endpoints.
	lookup := func(path, field, value string) string {
		body, _ := json.Marshal(map[string]string{field: value})
		res, err := r.invoke(ctx, profile, []string{"api", "POST", path, "--as", "bot", "--data", "-", "--format", "ndjson"}, outputRaw, "", body)
		if err != nil || res.Truncated() {
			return ""
		}
		var record struct {
			Code       *int   `json:"code"`
			ChatID     string `json:"chat_id"`
			OpenChatID string `json:"open_chat_id"`
		}
		if json.Unmarshal(res.Stdout(), &record) != nil || record.Code == nil || *record.Code != 0 {
			return ""
		}
		if field == "open_chat_id" {
			return record.ChatID
		}
		return record.OpenChatID
	}
	numeric := lookup("/open-apis/exchange/v3/ocid2cid/", "open_chat_id", openID)
	id, err := strconv.ParseUint(numeric, 10, 64)
	if err != nil || id == 0 || strconv.FormatUint(id, 10) != numeric {
		return ""
	}
	if lookup("/open-apis/exchange/v3/cid2ocid/", "chat_id", numeric) != openID {
		return ""
	}
	return numeric
}
