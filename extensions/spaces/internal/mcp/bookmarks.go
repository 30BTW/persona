package mcp

import (
	"encoding/json"
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/bookmarks"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

type bookmarkRequest struct {
	Space    string `json:"space_id"`
	HTML     string `json:"html"`
	Revision string `json:"revision"`
	Offset   int    `json:"offset"`
	Rows     []int  `json:"rows"`
}

func bookmarkInput(apply bool) map[string]any {
	fields := map[string]any{
		"space_id": str("Exact reading space ID from schema."),
		"html":     str("Owner-supplied UTF-8 Netscape bookmark export only, at most 1 MiB. Never read a browser profile."),
		"revision": str("Revision from the same bookmark preview. Required to save or continue."),
	}
	if apply {
		fields["rows"] = map[string]any{"type": "array", "minItems": 1, "maxItems": bookmarks.MaxSelected, "uniqueItems": true,
			"items":       map[string]any{"type": "integer", "minimum": 1, "maximum": bookmarks.MaxRows},
			"description": "Only new row numbers the owner selected after preview."}
		return object(fields, "space_id", "html", "revision", "rows")
	}
	fields["offset"] = offset()
	return object(fields, "space_id", "html")
}

func runBookmarkPreview(b *kernel.Base, _ time.Time, raw json.RawMessage) (any, error) {
	var a bookmarkRequest
	if !readBoundedArgs(raw, bookmarkInput(false), &a, maxLineBytes) {
		return nil, bookmarks.ErrInput
	}
	return bookmarks.Preview(b, a.Space, a.HTML, a.Revision, a.Offset)
}

func runBookmarkApply(b *kernel.Base, now time.Time, raw json.RawMessage) (any, error) {
	var a bookmarkRequest
	if !readBoundedArgs(raw, bookmarkInput(true), &a, maxLineBytes) {
		return nil, bookmarks.ErrInput
	}
	return bookmarks.Apply(b, a.Space, a.HTML, a.Revision, a.Rows, now)
}
