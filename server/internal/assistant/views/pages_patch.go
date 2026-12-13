package views

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// pagePatchItemsMost is the maximum number of components one page patch call may replace.
const pagePatchItemsMost = 50

// pagePatchByWriter runs page patch for a conversation that owns/writes the page.
func (s *Component) pagePatchByWriter(ctx context.Context, st PageStore, c PageCaller, in pageToolInput) (string, error) {
	p, err := s.WritablePage(ctx, st, c, in.ID)
	if err != nil {
		return "", err
	}
	return s.pagePatch(ctx, st, p, db.AssistantPageWriter{Kind: db.AssistantPageByAgent, Machine: c.machine, Session: c.session}, in)
}

type pagePatchWrite struct {
	*Component
	writerItems bool
	items       *db.AssistantPageRow
}

func (write *pagePatchWrite) pageWritten(updatedRow *db.AssistantPageRow) {
	if write.writerItems {
		write.items = updatedRow
		return
	}
	write.Component.pageWritten(updatedRow)
}

// pagePatch writes a watch reading and/or replaces existing components of a kept, unpaused page's view by key.
// Both writing conversations (ByAgent) and a bound routine's current run under its data-only grant (ByRoutine) pass
// through here.
func (c *Component) pagePatch(ctx context.Context, st PageStore, p *db.AssistantPageRow, writer db.AssistantPageWriter, in pageToolInput) (string, error) {
	write := pagePatchWrite{Component: c}
	if !HasNonNullJSON(in.Reading) {
		if writer.Kind != db.AssistantPageByAgent {
			return write.writePagePatch(ctx, st, p, writer, in)
		}
		write.writerItems = true
	}
	var reading *db.AssistantPageRow
	var superseded int64
	var result string
	err := st.WithAssistantPageReading(ctx, func(locked context.Context) (*db.AssistantPageRow, error) {
		var err error
		result, err = write.writePagePatch(context.WithValue(locked, pendingPageReading{}, &reading), st, p, writer, in)
		if err == nil && writer.Kind == db.AssistantPageByAgent {
			row := reading
			if row == nil {
				row = write.items
			}
			superseded = c.pages.events.refresh.runBeforeWrite(row)
		}
		return reading, err
	})
	if err != nil {
		return "", err
	}
	c.pages.events.refresh.supersedeTerminal(p.ID, superseded)
	if reading != nil {
		if writer.Kind == db.AssistantPageByAgent {
			c.pageReadingCommitted(ctx, reading)
		} else {
			c.PageReadingWritten(ctx, reading)
		}
	}
	if items := write.items; items != nil {
		c.pageWritten(items)
	}
	return result, nil
}

func (c *pagePatchWrite) writePagePatch(ctx context.Context, st PageStore, p *db.AssistantPageRow, writer db.AssistantPageWriter, in pageToolInput) (string, error) {
	switch {
	case p.Status == db.AssistantPageDraft:
		return "", PageWriteError(db.ErrAssistantPageNotKept)
	case p.Status == db.AssistantPageRemoved:
		return "", PageWriteError(db.ErrAssistantPageRemoved)
	case p.Paused:
		return "", PageWriteError(db.ErrAssistantPagePaused)
	}
	alertText, err := pageLine("alert_text", in.AlertText, db.AssistantPageAlertTextMost)
	if err != nil {
		return "", err
	}
	note, err := pageLine("note", in.Note, db.AssistantPageNoteMost)
	if err != nil {
		return "", err
	}
	writer.Note = note

	hasReading := HasNonNullJSON(in.Reading)
	var items []json.RawMessage
	if HasNonNullJSON(in.Items) {
		if err := json.Unmarshal(in.Items, &items); err != nil {
			return "", fmt.Errorf("items: JSON array of components required: %w", err)
		}
	}
	if !hasReading && len(items) == 0 {
		return "", errors.New("patch requires at least one of reading or items")
	}

	var expected int64
	if in.ExpectedVersion != nil {
		expected = *in.ExpectedVersion
	}
	key, request, err := patchIdentity(in, writer)
	if err != nil {
		return "", err
	}
	if len(in.Items) == 0 && in.ExpectedVersion == nil && in.IdempotencyKey == "" {
		reading, err := patchReading(p.Watch, in.Reading)
		if err != nil {
			return "", err
		}
		return c.appendReading(ctx, st, db.NewAssistantPageReading{
			PageID: p.ID, Reading: reading, AlertText: alertText, Note: note, At: time.Now(),
			ByKind: writer.Kind, ByMachine: writer.Machine, BySession: writer.Session,
		})
	}
	update := db.AssistantPageUpdate{ID: p.ID, Expected: expected, By: writer, At: time.Now()}
	apply := func(view, watch json.RawMessage) (json.RawMessage, json.RawMessage, error) {
		reading, err := patchReading(watch, in.Reading)
		if err != nil {
			return nil, nil, err
		}
		patched, _, err := patchPageViewItems(view, items)
		return patched, reading, err
	}
	row, replayed, err := st.PatchAssistantPage(ctx, update, apply, alertText, key, request)
	if err != nil {
		return "", PageWriteError(err)
	}
	if !replayed {
		if hasReading {
			c.PageReadingWritten(ctx, row)
		}
		c.pageWritten(row)
	}
	out := map[string]any{"id": row.ID, "version": row.Version, "updated_at": row.ContentAt}
	if hasReading {
		out["reading"] = true
	}
	if len(items) > 0 {
		out["patched"] = len(items)
	}
	return assistantwire.ToolJSON(out)
}

func (c *Component) appendReading(ctx context.Context, st PageStore, input db.NewAssistantPageReading) (string, error) {
	row, _, err := st.AddAssistantPageReading(ctx, input)
	if err != nil {
		return "", PageWriteError(err)
	}
	c.PageReadingWritten(ctx, row)
	c.pageWritten(row)
	return assistantwire.ToolJSON(map[string]any{"id": row.ID, "version": row.Version, "updated_at": row.ContentAt, "reading": true})
}

func patchReading(rawWatch, rawReading json.RawMessage) (json.RawMessage, error) {
	if !HasNonNullJSON(rawReading) {
		return nil, nil
	}
	if len(rawWatch) == 0 {
		return nil, errors.New("reading: this page has no watch")
	}
	watch, err := wire.ParsePageWatch(rawWatch)
	if err != nil {
		return nil, fmt.Errorf("watch: %w", err)
	}
	reading, err := wire.ParsePageReading(watch, rawReading)
	if err != nil {
		return nil, fmt.Errorf("invalid reading: %w", err)
	}
	return json.Marshal(reading)
}

func patchIdentity(in pageToolInput, writer db.AssistantPageWriter) ([]byte, []byte, error) {
	if in.IdempotencyKey == "" {
		return nil, nil, nil
	}
	raw, err := json.Marshal([]any{writer.Kind, writer.Machine, writer.Session, in.ExpectedVersion, in.Items, in.Reading, in.Note, in.AlertText})
	if err != nil {
		return nil, nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var fields []any
	if err := decoder.Decode(&fields); err != nil {
		return nil, nil, err
	}
	raw, err = json.Marshal(fields)
	if err != nil {
		return nil, nil, err
	}
	key := sha256.Sum256([]byte(in.IdempotencyKey))
	request := sha256.Sum256(raw)
	return key[:], request[:], nil
}

func HasNonNullJSON(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

func isExplicitNullJSON(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && bytes.Equal(trimmed, []byte("null"))
}

type pageItemLoc struct {
	page string // "" for root view, else detail page key in v.Pages
	sec  int
	item int
}

// patchPageViewItems replaces existing components in storedView (root view or detail pages) by key, requiring each
// replacement to match an existing component's key and type, with at most pagePatchItemsMost replacements, and
// holding the resulting view to the page floor (wire.ParseAgentPage).
func patchPageViewItems(storedView json.RawMessage, list []json.RawMessage) (json.RawMessage, int, error) {
	if len(list) == 0 {
		return nil, 0, nil
	}
	if len(list) > pagePatchItemsMost {
		return nil, 0, fmt.Errorf("items: at most %d components", pagePatchItemsMost)
	}
	trimmedView := bytes.TrimSpace(storedView)
	if len(trimmedView) == 0 || bytes.Equal(trimmedView, []byte("{}")) || bytes.Equal(trimmedView, []byte("null")) {
		return nil, 0, errors.New("items: this page has no view components to patch")
	}
	v, err := wire.ParseStoredAgentPage(trimmedView)
	if err != nil {
		return nil, 0, fmt.Errorf("stored view: %w", err)
	}
	locs := map[string][]pageItemLoc{}
	indexView := func(pageName string, view *wire.View) {
		for si, sec := range view.Sections {
			for ii, item := range sec.Items {
				if item.Key != "" {
					locs[item.Key] = append(locs[item.Key], pageItemLoc{page: pageName, sec: si, item: ii})
				}
			}
		}
	}
	indexView("", v)
	pageNames := make([]string, 0, len(v.Pages))
	for name := range v.Pages {
		pageNames = append(pageNames, name)
	}
	slices.Sort(pageNames)
	for _, name := range pageNames {
		dp := v.Pages[name]
		indexView(name, &dp)
	}

	seen := make(map[string]bool, len(list))
	for i, rawItem := range list {
		if err := wire.ValidateJSON("Component", rawItem); err != nil {
			return nil, 0, fmt.Errorf("items[%d]: %w", i, err)
		}
		var comp wire.Component
		if err := json.Unmarshal(rawItem, &comp); err != nil {
			return nil, 0, fmt.Errorf("items[%d]: %w", i, err)
		}
		replacement := wire.View{Sections: []wire.Section{{Items: []wire.Component{comp}}}}
		for _, action := range wire.Actions(&replacement) {
			if action.Open != "" {
				if err := wire.CheckAgentPageOpen(action.Open); err != nil {
					return nil, 0, fmt.Errorf("items[%d].action.%s.open: %w", i, action.ID, err)
				}
			}
		}
		if strings.TrimSpace(comp.Key) == "" {
			return nil, 0, fmt.Errorf("items[%d]: key is required", i)
		}
		if seen[comp.Key] {
			return nil, 0, fmt.Errorf("items[%d]: duplicate key %q", i, comp.Key)
		}
		seen[comp.Key] = true
		matches := locs[comp.Key]
		if len(matches) == 0 {
			return nil, 0, fmt.Errorf("items[%d]: unknown key %q; patch only replaces existing components", i, comp.Key)
		}
		for _, loc := range matches {
			var existing wire.Component
			if loc.page == "" {
				existing = v.Sections[loc.sec].Items[loc.item]
			} else {
				existing = v.Pages[loc.page].Sections[loc.sec].Items[loc.item]
			}
			if comp.Type != existing.Type {
				return nil, 0, fmt.Errorf("items[%d] (%s): type %q does not match stored type %q", i, comp.Key, comp.Type, existing.Type)
			}
			if loc.page == "" {
				v.Sections[loc.sec].Items[loc.item] = comp
			} else {
				dp := v.Pages[loc.page]
				dp.Sections[loc.sec].Items[loc.item] = comp
				v.Pages[loc.page] = dp
			}
		}
	}

	patched, err := json.Marshal(v)
	if err != nil {
		return nil, 0, err
	}
	checked, err := wire.ParseStoredAgentPage(patched)
	if err != nil {
		return nil, 0, fmt.Errorf("items: patched view failed page floor: %w", err)
	}
	canonical, err := json.Marshal(checked)
	if err != nil {
		return nil, 0, err
	}
	return canonical, len(list), nil
}
