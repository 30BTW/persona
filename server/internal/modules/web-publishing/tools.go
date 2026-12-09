package webpublishing

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

type mcpWebPublishArgs struct {
	Action              modapi.WebPublishAction               `json:"action,omitempty"`
	Title               string                                `json:"title,omitempty"`
	Summary             string                                `json:"summary,omitempty"`
	HTML                string                                `json:"html,omitempty"`
	SourcePath          string                                `json:"source_path,omitempty"`
	Machine             string                                `json:"machine,omitempty"`
	FromView            *modapi.WebPublishFromView            `json:"from_view,omitempty"`
	TargetArtifactID    assistantwire.ArtifactID              `json:"target_artifact_id,omitempty"`
	DraftID             assistantwire.ArtifactDraftID         `json:"draft_id,omitempty"`
	NetworkLevel        modapi.WebPublishNetwork              `json:"network_level,omitempty"`
	DownloadsPolicy     assistantwire.ArtifactDownloadsPolicy `json:"downloads_policy,omitempty"`
	SuggestedExpiryDays *int                                  `json:"suggested_expiry_days,omitempty"`
	Note                string                                `json:"note,omitempty"`
	Scope               assistantwire.ArtifactStateScope      `json:"scope,omitempty"`
	Key                 string                                `json:"key,omitempty"`
	Value               assistantwire.ArtifactStateValue      `json:"value,omitempty"`
	IfMatch             *int64                                `json:"if_match,omitempty"`
	Prefix              string                                `json:"prefix,omitempty"`
	Limit               int                                   `json:"limit,omitempty"`
	Cursor              string                                `json:"cursor,omitempty"`
	IncludeValues       bool                                  `json:"include_values,omitempty"`
	Enabled             *bool                                 `json:"enabled,omitempty"`
}

const webPublishToolDesc = "Draft, update, list, withdraw, or unpublish static web pages/sites on the publishing origin, and read or write their cloud state (state_list/state_get/state_set/state_delete; reading and 'mine' writes run directly, 'public-read' writes/deletes require owner confirmation). First publishes require owner preview and confirmation; same-session updates auto-update only if opted in with no security boundary change; interactive assistant chats may unpublish pages they published. " +
	"Page storage (auto-injected in every HTML on offline/standard/open): window.persona.storage exposes ready, mode ('owner'|'visitor'|'preview'), signIn(), get(scope,key), set(scope,key,val,{ifMatch?}), delete(scope,key,{ifMatch?}), list(scope,{prefix?,limit?,cursor?,includeValues?}). Scopes: 'mine' (owner-only), 'public-read' (owner writes, anyone with link reads) and 'guest-append' (visitor input such as comments; off per page: action guest_append enabled:true asks the owner, false turns it off): anyone adds with append('guest-append',val,{prefix?}) (server-chosen key; item.by 'owner'|'guest'), all read via list/get, owner deletes. Show the form only if (await ready).canAppend; on error show err.code: VALUE_TOO_LARGE (>4 KiB), RATE_LIMITED (err.retryAfter s), QUOTA_EXCEEDED (page full), GUEST_APPEND_DISABLED. Render entries as text. Use persona.storage for cross-device, long-term, or public data; localStorage/IndexedDB work directly with auto per-page key prefixing (any key names work; avoid Storage.prototype.*.call) for local temporary state only (~5 MB shared origin quota, browser may evict). Adapt UI to mode: hide edit controls for visitors; optionally add an owner sign-in button calling signIn() and <meta name=\"persona-login-badge\" content=\"off\"> to hide the corner badge. Never mutate/delete stored data on page load from URL params; never put passwords or secrets in public-read; do not register Service Workers; use relative paths for links and assets."

var webPublishToolSchema = modapi.ToolSchema(`{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "action": {
      "type": "string",
      "enum": ["publish", "list", "withdraw", "unpublish", "state_list", "state_get", "state_set", "state_delete", "guest_append"],
      "description": "Operation: 'publish' (default) drafts/updates a site, 'list' lists pages/drafts, 'withdraw' cancels a draft, 'unpublish' takes down a live page from this chat, 'state_list'/'state_get'/'state_set'/'state_delete' read or update a page's cloud data, 'guest_append' turns visitor entries on (owner confirms) or off for target_artifact_id."
    },
    "title": {
      "type": "string",
      "description": "Short human-readable page title."
    },
    "summary": {
      "type": "string",
      "description": "Optional brief description shown on the owner confirmation card."
    },
    "html": {
      "type": "string",
      "description": "Inline single-page HTML content to publish as index.html. Mutually exclusive with source_path and from_view."
    },
    "source_path": {
      "type": "string",
      "description": "Path (absolute, ~/, or relative to the session working directory on the current computer) to a build output directory, .zip archive, or .html file. For path-mode multi-file sites, build assets with relative URLs (e.g. ./assets/). Mutually exclusive with html and from_view."
    },
    "machine": {
      "type": "string",
      "description": "Optional machine id or name when reading source_path from another trusted computer; defaults to the current computer."
    },
    "from_view": {
      "type": "object",
      "additionalProperties": false,
      "required": ["id", "version"],
      "properties": {
        "id": { "type": "string", "description": "Live card id (view_...) in this assistant conversation." },
        "version": { "type": "integer", "minimum": 1, "description": "Displayed card version." }
      },
      "description": "Publish the HTML component from an existing live card in this assistant conversation (assistant conversations only). Mutually exclusive with html and source_path."
    },
    "target_artifact_id": {
      "type": "string",
      "description": "Existing artifact_id to update ('publish'), take down ('unpublish', interactive assistant chats only), read/write cloud data ('state_list', 'state_get', 'state_set', 'state_delete'), or switch visitor entries ('guest_append')."
    },
    "draft_id": {
      "type": "string",
      "description": "Pending draft_id to withdraw when action is 'withdraw'."
    },
    "network_level": {
      "type": "string",
      "enum": ["offline", "standard", "open"],
      "description": "Requested outbound network policy for the published page. Defaults to the hub's configured default (usually 'standard')."
    },
    "downloads_policy": {
      "type": "string",
      "enum": ["allow", "deny"],
      "description": "Optional file-download permission for the sandboxed page."
    },
    "suggested_expiry_days": {
      "type": "integer",
      "enum": [0, 1, 7, 30],
      "description": "Suggested lifetime in days (1, 7, 30, or 0 for long-term; default 7). The owner can adjust this before confirming."
    },
    "note": {
      "type": "string",
      "description": "Short changelog note recorded on the new version."
    },
    "scope": {
      "type": "string",
      "enum": ["mine", "public-read", "guest-append"],
      "description": "Page storage scope for state_* actions: 'mine' (owner-only), 'public-read' (visible to anyone with the link; writes/deletes require owner confirmation) or 'guest-append' (entries visitors added: read and delete only; each entry <= 4 KiB, at most 1000 entries and 1 MiB per page, 10 appends per minute per visitor)."
    },
    "key": {
      "type": "string",
      "description": "State key for state_get/state_set/state_delete (1-128 bytes matching ^[A-Za-z0-9._:/-]+$ without '..')."
    },
    "value": {
      "type": ["string", "number", "integer", "boolean", "object", "array", "null"],
      "description": "JSON value to store for state_set (serialized <= 256 KiB)."
    },
    "if_match": {
      "type": "integer",
      "minimum": 0,
      "description": "Optional expected revision for state_set/state_delete (0 = create only if absent, n > 0 = require revision n)."
    },
    "prefix": {
      "type": "string",
      "description": "Optional key prefix filter for state_list."
    },
    "limit": {
      "type": "integer",
      "minimum": 1,
      "maximum": 100,
      "description": "Max keys per page for state_list (default 50, max 100)."
    },
    "cursor": {
      "type": "string",
      "description": "Pagination cursor returned by a previous state_list call."
    },
    "include_values": {
      "type": "boolean",
      "description": "Include values in state_list (total values capped at 64 KiB)."
    },
    "enabled": {
      "type": "boolean",
      "description": "For guest_append: true lets anyone with the link add entries to the page's 'guest-append' scope (applies only after the owner confirms a card); false stops new entries at once and keeps existing ones."
    }
  }
}`)

// guestAppendSwitch is the tool's enabled flag as the port's closed switch: unset when the call leaves it out.
func guestAppendSwitch(enabled *bool) modapi.WebPublishSwitch {
	switch {
	case enabled == nil:
		return modapi.WebPublishSwitchUnset
	case *enabled:
		return modapi.WebPublishSwitchOn
	default:
		return modapi.WebPublishSwitchOff
	}
}

func (s service) mcpTool() modapi.MCPTool {
	tool := modapi.Tool(modapi.WebPublishToolName, webPublishToolDesc, webPublishToolSchema,
		func(ctx context.Context, call modapi.ToolCall, args mcpWebPublishArgs) (modapi.ToolResult, error) {
			if s.port == nil {
				return modapi.ToolResult{}, errors.New("web publishing is unavailable")
			}
			res, err := s.port.Execute(ctx, modapi.WebPublishCaller{
				MachineID: call.Machine,
				SessionID: call.Session,
			}, modapi.WebPublishRequest{
				Action:              args.Action,
				Title:               args.Title,
				Summary:             args.Summary,
				HTML:                args.HTML,
				SourcePath:          args.SourcePath,
				Machine:             args.Machine,
				FromView:            args.FromView,
				TargetArtifactID:    args.TargetArtifactID,
				DraftID:             args.DraftID,
				NetworkLevel:        args.NetworkLevel,
				DownloadsPolicy:     args.DownloadsPolicy,
				SuggestedExpiryDays: args.SuggestedExpiryDays,
				Note:                args.Note,
				Scope:               args.Scope,
				Key:                 args.Key,
				Value:               args.Value,
				IfMatch:             args.IfMatch,
				Prefix:              args.Prefix,
				Limit:               args.Limit,
				Cursor:              args.Cursor,
				IncludeValues:       args.IncludeValues,
				GuestAppend:         guestAppendSwitch(args.Enabled),
			})
			if err != nil {
				return modapi.ToolResult{}, err
			}
			raw, err := json.Marshal(res)
			if err != nil {
				return modapi.ToolResult{}, err
			}
			return modapi.ToolText(string(raw)), nil
		},
	)
	tool.Available = func(ctx context.Context) bool {
		return s.port != nil && s.port.Available(ctx)
	}
	return tool
}
