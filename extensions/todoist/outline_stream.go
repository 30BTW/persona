package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

var errOutlineBodyLimit = errors.New("Todoist returned an oversized response")

// Each decoder receives one bounded reader. Keep the actual transport
// error separate from malformed JSON, including an error that arrives
// after an otherwise valid closing brace.
type outlineBody struct {
	ctx    context.Context
	stream io.LimitedReader
	failed error
}

func (b *outlineBody) Read(dst []byte) (int, error) {
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := b.stream.Read(dst)
	if err != nil && !errors.Is(err, io.EOF) {
		b.failed = err
	}
	return n, err
}

type outlinePage struct {
	items []outlineTask
	next  string
}

func (p *outlinePage) readResponse(ctx context.Context, body io.Reader) error {
	return p.readBounded(ctx, body, maxResponseBody)
}

// Publish only after the cursor, the entire results array, all extra
// metadata and the response tail have passed validation.
func (p *outlinePage) readBounded(ctx context.Context, body io.Reader, limit int64) error {
	*p = outlinePage{}
	if limit < 1 || limit > maxResponseBody {
		return errOutlineBodyLimit
	}
	reader := &outlineBody{ctx: ctx, stream: io.LimitedReader{R: body, N: limit + 1}}
	var next outlinePage
	err := next.parse(ctx, json.NewDecoder(reader))
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case reader.stream.N == 0:
		return errOutlineBodyLimit
	case reader.failed != nil:
		return errUnavailable
	case err != nil:
		return errOutlineData
	}
	*p = next
	return nil
}

func outlineDelimiter(d *json.Decoder, want json.Delim) bool {
	v, err := d.Token()
	return err == nil && v == want
}

func (p *outlinePage) parse(ctx context.Context, d *json.Decoder) error {
	if !outlineDelimiter(d, '{') {
		return errOutlineData
	}
	seen := map[string]bool{}
	for d.More() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		token, err := d.Token()
		key, ok := token.(string)
		if err != nil || !ok || strings.ContainsRune(key, utf8.RuneError) ||
			key != strings.ToLower(foldJSONKey(key)) || seen[key] {
			return errOutlineData
		}
		seen[key] = true
		switch key {
		case "results":
			if err := p.results(ctx, d); err != nil {
				return err
			}
		case "next_cursor":
			token, err := d.Token()
			if err != nil {
				return errOutlineData
			}
			if token == nil {
				continue
			}
			cursor, ok := token.(string)
			if !ok || len(cursor) > 2048 || strings.ContainsRune(cursor, utf8.RuneError) ||
				strings.IndexFunc(cursor, unicode.IsControl) >= 0 || strings.TrimSpace(cursor) != cursor {
				return errOutlineData
			}
			p.next = cursor
		default:
			var skip outlineMetadata
			if d.Decode(&skip) != nil {
				return errOutlineData
			}
		}
	}
	if !outlineDelimiter(d, '}') || !seen["results"] || !seen["next_cursor"] || p.next != "" && len(p.items) == 0 {
		return errOutlineData
	}
	if _, err := d.Token(); err != io.EOF {
		return errOutlineData
	}
	return nil
}

// A custom unmarshaler receives the decoder's temporary view of one
// record. Never append a RawMessage or copy the full array to a map.
type outlineEntry struct{ task outlineTask }

func (row *outlineEntry) UnmarshalJSON(raw []byte) error {
	if !utf8.Valid(raw) ||
		checkStrictReader(bytes.NewReader(raw), true, false, maxJSONNestDepth-2) != nil ||
		json.Unmarshal(raw, &row.task) != nil {
		return errOutlineData
	}
	t := &row.task
	if len(t.Content) > 16<<10 || len(t.OrderKey) > 1024 || len(t.Section) > 128 ||
		t.Deadline != nil && len(t.Deadline.Date) > 80 {
		return errOutlineData
	}
	if t.Due != nil {
		if len(t.Due.Date) > 80 {
			return errOutlineData
		}
		t.Due.String, t.Due.Timezone = "", ""
	}
	return nil
}

func (p *outlinePage) results(ctx context.Context, d *json.Decoder) error {
	if !outlineDelimiter(d, '[') {
		return errOutlineData
	}
	p.items = make([]outlineTask, 0, apiPageSize)
	for d.More() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if len(p.items) >= apiPageSize {
			return errOutlineData
		}
		var entry outlineEntry
		if err := d.Decode(&entry); err != nil {
			return errOutlineData
		}
		p.items = append(p.items, entry.task)
	}
	if !outlineDelimiter(d, ']') {
		return errOutlineData
	}
	return nil
}

// Preserve strict duplicate-key and nesting checks on future, unused
// envelope fields. A synthetic enclosing object restores their depth
// without copying their value or keeping any of it after this call.
type outlineMetadata struct{}

func (*outlineMetadata) UnmarshalJSON(raw []byte) error {
	if !utf8.Valid(raw) {
		return errOutlineData
	}
	value := io.MultiReader(strings.NewReader(`{"extra":`), bytes.NewReader(raw), strings.NewReader("}"))
	return checkStrictReader(value, true, true, maxJSONNestDepth)
}
