package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

func pageTitle(page notionPage) string {
	for _, name := range []string{"title", "Name", "name"} {
		var prop struct {
			Title []richText `json:"title"`
		}
		if raw, ok := page.Properties[name]; ok && json.Unmarshal(raw, &prop) == nil {
			if title := plain(prop.Title); title != "" {
				return title
			}
		}
	}
	keys := make([]string, 0, len(page.Properties))
	for k := range page.Properties {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		var prop struct {
			Title []richText `json:"title"`
		}
		if json.Unmarshal(page.Properties[k], &prop) == nil {
			if title := plain(prop.Title); title != "" {
				return title
			}
		}
	}
	return "Untitled"
}

func plain(parts []richText) string {
	var b strings.Builder
	for _, part := range parts {
		b.WriteString(part.PlainText)
	}
	return b.String()
}

func blockText(b block) string {
	var text string
	switch b.Type {
	case "paragraph":
		text = plain(b.Paragraph.RichText)
	case "heading_1":
		text = "# " + plain(b.Heading1.RichText)
	case "heading_2":
		text = "## " + plain(b.Heading2.RichText)
	case "heading_3":
		text = "### " + plain(b.Heading3.RichText)
	case "bulleted_list_item":
		text = "- " + plain(b.Bulleted.RichText)
	case "numbered_list_item":
		text = "1. " + plain(b.Numbered.RichText)
	case "quote":
		text = "> " + plain(b.Quote.RichText)
	case "callout":
		text = plain(b.Callout.RichText)
	case "toggle":
		text = plain(b.Toggle.RichText)
	case "code":
		text = plain(b.Code.RichText)
	case "child_page":
		return "[Subpage: " + childTitle(b.ChildPage.Title) + "] ID: " + b.ID
	case "child_database": // named only: notion_read reads pages, and a database is not one
		return "[Database: " + childTitle(b.ChildDB.Title) + "]"
	case "to_do":
		text = "- [ ] " + plain(b.Todo.RichText)
		if b.Todo.Checked {
			text = "- [x] " + plain(b.Todo.RichText)
		}
	case "divider":
		return "---"
	default:
		return "[Notion " + b.Type + " block]"
	}
	return text
}

// childTitle is the one-line title of a subpage or an inline database. Either is an object of its own that is named
// in its parent's text instead of being inlined into it; a subpage is read on request by its ID.
func childTitle(title string) string {
	if title = strings.Join(strings.Fields(title), " "); title != "" {
		return title
	}
	return "Untitled"
}

// ownPage reports whether b is a page or database of its own rather than content of the page being read.
func ownPage(b block) bool { return b.Type == "child_page" || b.Type == "child_database" }

// blockPages is how many result pages (100 blocks each) one level is read for.
const blockPages = 4

const (
	maxBlockDepth    = 3
	maxBlockRequests = 64
	maxBlockLines    = 2000
	maxCursorBytes   = 256
)

// moreBlocks marks a level that has more blocks than were read, so a long page does not look complete.
const moreBlocks = "[More blocks follow that are not shown]"

type blockReadBudget struct {
	requests  int
	lines     int
	truncated bool
}

func (a *app) readBlocks(ctx context.Context, id string, depth int) ([]string, error) {
	cl, _, _ := a.snapshot()
	return readBlocksWithClient(ctx, cl, id, depth)
}

func readBlocksWithClient(ctx context.Context, cl *client, id string, depth int) ([]string, error) {
	if err := validNotionID(id); err != nil {
		return nil, err
	}
	budget := &blockReadBudget{}
	lines, err := readBlocksBounded(ctx, cl, id, depth, map[string]bool{}, budget)
	if err != nil {
		return nil, err
	}
	if budget.truncated && (len(lines) == 0 || lines[len(lines)-1] != moreBlocks) {
		lines = append(lines, moreBlocks)
	}
	return lines, nil
}

func readBlocksBounded(ctx context.Context, cl *client, id string, depth int, ancestors map[string]bool, budget *blockReadBudget) ([]string, error) {
	if depth > maxBlockDepth {
		return nil, nil
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if ancestors[id] {
		return nil, errors.New("Notion block hierarchy contains a cycle")
	}
	ancestors[id] = true
	defer delete(ancestors, id)

	var lines []string
	cursor, seen := "", map[string]bool{}
	for n := 1; ; n++ {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		if budget.requests >= maxBlockRequests || budget.lines >= maxBlockLines {
			budget.truncated = true
			break
		}
		budget.requests++
		page, err := cl.children(ctx, id, cursor)
		if err != nil {
			return nil, err
		}
		for _, b := range page.Results {
			if budget.lines >= maxBlockLines {
				budget.truncated = true
				break
			}
			lines = append(lines, blockText(b))
			budget.lines++
			if b.HasChildren && depth < maxBlockDepth && !ownPage(b) {
				if err := validNotionID(b.ID); err != nil {
					return nil, errors.New("Notion returned an invalid child block ID")
				}
				if ancestors[b.ID] {
					return nil, errors.New("Notion block hierarchy contains a cycle")
				}
				if budget.requests >= maxBlockRequests || budget.lines >= maxBlockLines {
					budget.truncated = true
					break
				}
				children, err := readBlocksBounded(ctx, cl, b.ID, depth+1, ancestors, budget)
				if err != nil {
					return nil, err
				}
				for _, child := range children {
					lines = append(lines, "  "+child)
				}
				if budget.truncated {
					break
				}
			}
		}
		if budget.truncated {
			break
		}
		if !page.HasMore || page.NextCursor == nil || *page.NextCursor == "" {
			break
		}
		if err := validCursor(*page.NextCursor); err != nil {
			return nil, errors.New("Notion returned an invalid pagination cursor")
		}
		if seen[*page.NextCursor] {
			return nil, errors.New("Notion repeated its pagination cursor")
		}
		if n == blockPages {
			lines = append(lines, moreBlocks)
			budget.lines++
			break
		}
		seen[*page.NextCursor], cursor = true, *page.NextCursor
	}
	return lines, nil
}

// markerMoreBlock marks a level that was cut by the block read budget. It is
// internal to the node tree and renders as moreBlocks in text output.
const markerMoreBlock = "_more_blocks_marker"

// blockNode is one read block with its nested children. It carries the block
// type and children structure that the flat line list loses, so the page view
// can render a faithful Markdown export from the same read.
type blockNode struct {
	Block    block
	Children []blockNode
}

// readBlockNodes reads one page's blocks into a bounded nested tree using the
// same request, line, depth, cycle and cursor guards as readBlocksWithClient.
func readBlockNodes(ctx context.Context, cl *client, id string, depth int) ([]blockNode, error) {
	if err := validNotionID(id); err != nil {
		return nil, err
	}
	budget := &blockReadBudget{}
	nodes, err := readNodesBounded(ctx, cl, id, depth, map[string]bool{}, budget)
	if err != nil {
		return nil, err
	}
	if budget.truncated && (len(nodes) == 0 || nodes[len(nodes)-1].Block.Type != markerMoreBlock) {
		nodes = append(nodes, blockNode{Block: block{Type: markerMoreBlock}})
	}
	return nodes, nil
}

func readNodesBounded(ctx context.Context, cl *client, id string, depth int, ancestors map[string]bool, budget *blockReadBudget) ([]blockNode, error) {
	if depth > maxBlockDepth {
		return nil, nil
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if ancestors[id] {
		return nil, errors.New("Notion block hierarchy contains a cycle")
	}
	ancestors[id] = true
	defer delete(ancestors, id)

	var nodes []blockNode
	cursor, seen := "", map[string]bool{}
	for n := 1; ; n++ {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		if budget.requests >= maxBlockRequests || budget.lines >= maxBlockLines {
			budget.truncated = true
			break
		}
		budget.requests++
		page, err := cl.children(ctx, id, cursor)
		if err != nil {
			return nil, err
		}
		for _, b := range page.Results {
			if budget.lines >= maxBlockLines {
				budget.truncated = true
				break
			}
			node := blockNode{Block: b}
			budget.lines++
			if b.HasChildren && depth < maxBlockDepth && !ownPage(b) {
				if err := validNotionID(b.ID); err != nil {
					return nil, errors.New("Notion returned an invalid child block ID")
				}
				if ancestors[b.ID] {
					return nil, errors.New("Notion block hierarchy contains a cycle")
				}
				if budget.requests >= maxBlockRequests || budget.lines >= maxBlockLines {
					budget.truncated = true
					nodes = append(nodes, node)
					break
				}
				children, err := readNodesBounded(ctx, cl, b.ID, depth+1, ancestors, budget)
				if err != nil {
					return nil, err
				}
				node.Children = children
				nodes = append(nodes, node)
				if budget.truncated {
					break
				}
				continue
			}
			nodes = append(nodes, node)
		}
		if budget.truncated {
			break
		}
		if !page.HasMore || page.NextCursor == nil || *page.NextCursor == "" {
			break
		}
		if err := validCursor(*page.NextCursor); err != nil {
			return nil, errors.New("Notion returned an invalid pagination cursor")
		}
		if seen[*page.NextCursor] {
			return nil, errors.New("Notion repeated its pagination cursor")
		}
		if n == blockPages {
			nodes = append(nodes, blockNode{Block: block{Type: markerMoreBlock}})
			budget.lines++
			break
		}
		seen[*page.NextCursor], cursor = true, *page.NextCursor
	}
	return nodes, nil
}

// linesFromNodes flattens a block tree into the same line list that
// readBlocksWithClient returns, indenting each nesting level by two spaces.
func linesFromNodes(nodes []blockNode) []string {
	var lines []string
	for _, node := range nodes {
		if node.Block.Type == markerMoreBlock {
			lines = append(lines, moreBlocks)
			continue
		}
		lines = append(lines, blockText(node.Block))
		for _, child := range linesFromNodes(node.Children) {
			lines = append(lines, "  "+child)
		}
	}
	return lines
}

// Writes send Notion's request objects, not the response types in model.go:
// Notion rejects response-only fields such as plain_text, and a block that
// carries any key besides object, type and the body named by type.

type textContentRequest struct {
	Content string `json:"content"`
}

type richTextRequest struct {
	Type string             `json:"type"`
	Text textContentRequest `json:"text"`
}

type richBlockRequest struct {
	RichText []richTextRequest `json:"rich_text"`
}

type todoBlockRequest struct {
	RichText []richTextRequest `json:"rich_text"`
	Checked  bool              `json:"checked"`
}

type blockRequest struct {
	Object    string            `json:"object"`
	Type      string            `json:"type"`
	Paragraph *richBlockRequest `json:"paragraph,omitempty"`
	Todo      *todoBlockRequest `json:"to_do,omitempty"`
}

// textItems returns a rich text request holding one text item.
func textItems(text string) []richTextRequest {
	return []richTextRequest{{Type: "text", Text: textContentRequest{Content: text}}}
}

func paragraphRequest(text string) blockRequest {
	return blockRequest{Object: "block", Type: "paragraph", Paragraph: &richBlockRequest{RichText: textItems(text)}}
}

func todoRequest(text string) blockRequest {
	return blockRequest{Object: "block", Type: "to_do", Todo: &todoBlockRequest{RichText: textItems(text), Checked: false}}
}

func isBiDiControl(r rune) bool {
	return r == 0x061C || r == 0x200E || r == 0x200F ||
		(r >= 0x202A && r <= 0x202E) ||
		(r >= 0x2066 && r <= 0x2069)
}

func validNotionID(id string) error {
	if len(id) == 0 || len(id) > 128 {
		return errors.New("Notion page ID is invalid")
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
			return errors.New("Notion page ID is invalid")
		}
	}
	return nil
}

func validCursor(cursor string) error {
	if len(cursor) == 0 || len(cursor) > maxCursorBytes || strings.TrimSpace(cursor) != cursor || !utf8.ValidString(cursor) {
		return errors.New("Notion pagination cursor is invalid")
	}
	for _, r := range cursor {
		if unicode.IsControl(r) || isBiDiControl(r) {
			return errors.New("Notion pagination cursor is invalid")
		}
	}
	return nil
}

func validQuery(query string) error {
	if !utf8.ValidString(query) || utf8.RuneCountInString(query) > 200 {
		return errors.New("search query is too long")
	}
	for _, r := range query {
		if unicode.IsControl(r) || isBiDiControl(r) {
			return errors.New("search query contains control characters")
		}
	}
	return nil
}

func validText(text string, max int, multiline bool) error {
	if !utf8.ValidString(text) {
		return errors.New("note is not valid UTF-8")
	}
	n := utf8.RuneCountInString(text)
	if n == 0 || strings.TrimSpace(text) == "" || n > max {
		return fmt.Errorf("note must be nonempty and at most %d characters", max)
	}
	for _, r := range text {
		if isBiDiControl(r) {
			return errors.New("note contains control characters")
		}
		if multiline {
			if unicode.IsControl(r) && r != '\n' && r != '\t' {
				return errors.New("note contains control characters")
			}
			continue
		}
		if unicode.IsControl(r) || r == '\n' || r == '\r' || r == '\t' || r == 0x2028 || r == 0x2029 {
			return errors.New("note contains control characters")
		}
	}
	return nil
}

func validNote(text string, max int) error {
	return validText(text, max, true)
}

func validTitle(text string, max int) error {
	return validText(text, max, false)
}
