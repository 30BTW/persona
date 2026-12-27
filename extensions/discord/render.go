package main

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var discordMarkup = regexp.MustCompile(`<@!?(\d+)>|<@&(\d+)>|<#(\d+)>|<a?:(\w+):\d+>|<t:(-?\d+)(?::[tTdDfFR])?>|</([\w -]+):\d+>`)

const (
	maxRenderAttachments = 50
	maxRenderStickers    = 20
	maxRenderEmbeds      = 20
	maxRenderSnapshots   = 10
	maxComponentNodes    = 4096
	maxComponentRunes    = 2001
)

// Message types (https://discord.com/developers/docs/resources/message#message-object-message-types).
const (
	msgDefault        = 0
	msgThreadCreated  = 18
	msgReply          = 19
	msgSlashCommand   = 20
	msgThreadStarter  = 21
	msgContextCommand = 23
)

// render is a message as the knowledge base and the tools show it, and its type (TEXT, IMAGE, FILE, CARD or
// SYSTEM); "" leaves it out (system messages nobody needs, an empty message). Mentions read as names, custom emoji
// as :name:, Discord's timestamps as times in the user's zone; a reply starts with what it answers, a forward with
// what it forwards. tx are the words of its notes (the archive's are the user's language, the tools' English); d
// may be nil (channel names unknown).
func (c *conn) render(ctx context.Context, tx *texts, s *session, d *discovery, guildID snowflake, m message) (string, string) {
	switch {
	case m.Type == msgDefault, m.Type == msgReply, m.Type == msgSlashCommand, m.Type == msgContextCommand, m.Type == msgThreadStarter:
	case m.Type == msgThreadCreated:
		return fmt.Sprintf(tx.threadStarted, clip(oneLine(m.Content), 100)), "SYSTEM"
	default:
		return "", ""
	}
	var parts []string
	if r := m.ReferencedMessage; r != nil && m.Type == msgReply {
		said, _ := c.body(ctx, tx, s, d, guildID, *r)
		parts = append(parts, fmt.Sprintf(tx.replyTo, clip(oneLine(r.Author.name()), 80), clip(oneLine(said), 80)))
	}
	text, kind := c.body(ctx, tx, s, d, guildID, m)
	for i, snap := range m.MessageSnapshots {
		if i >= maxRenderSnapshots {
			break
		}
		if fwd, _ := c.body(ctx, tx, s, d, guildID, snap.Message); fwd != "" {
			text = strings.TrimSpace(text + "\n" + tx.forwarded + fwd)
		}
	}
	if text == "" {
		return "", ""
	}
	return strings.Join(append(parts, text), "\n"), kind
}

// body is what one message says: its text, then its attachments, stickers, poll and embeds as short notes.
func (c *conn) body(ctx context.Context, tx *texts, s *session, d *discovery, guildID snowflake, m message) (string, string) {
	var lines []string
	if t := strings.TrimSpace(c.resolve(ctx, s, d, guildID, m)); t != "" {
		lines = append(lines, t)
	}
	images := 0
	for i, a := range m.Attachments {
		if i < maxRenderAttachments {
			lines = append(lines, fmt.Sprintf(tx.attachment, clip(oneLine(a.Filename), 200)))
		}
		if strings.HasPrefix(a.ContentType, "image/") {
			images++
		}
	}
	for i, st := range m.StickerItems {
		if i >= maxRenderStickers {
			break
		}
		lines = append(lines, fmt.Sprintf(tx.sticker, clip(oneLine(st.Name), 100)))
	}
	if m.Poll != nil {
		lines = append(lines, fmt.Sprintf(tx.poll, clip(oneLine(m.Poll.Question.Text), 300)))
	}
	embeds := 0
	for i, e := range m.Embeds {
		if i >= maxRenderEmbeds {
			break
		}
		if e.URL != "" && strings.Contains(m.Content, e.URL) {
			continue // a link's preview: the link is in the text already
		}
		title := clip(oneLine(strings.TrimSpace(e.Title)), 200)
		u := clip(oneLine(strings.TrimSpace(e.URL)), 500)
		var note []string
		switch {
		case title != "" && u != "":
			note = append(note, fmt.Sprintf(tx.embed, title+" "+u))
		case title != "":
			note = append(note, fmt.Sprintf(tx.embed, title))
		case u != "":
			note = append(note, fmt.Sprintf(tx.embed, u))
		}
		if desc := strings.TrimSpace(e.Description); desc != "" {
			note = append(note, clip(desc, 500))
		}
		for i, f := range e.Fields {
			if i == 10 {
				break
			}
			if line := strings.TrimSpace(clip(oneLine(f.Name), 100) + ": " + clip(oneLine(f.Value), 200)); line != ":" {
				note = append(note, line)
			}
		}
		if len(note) > 0 {
			lines = append(lines, note...)
			embeds++
		}
	}
	// Components V2: a message (usually a bot's) whose text is in its components' text displays.
	if shown := componentText(m.Components); shown != "" {
		lines = append(lines, clip(shown, 2000))
		embeds++
	}
	kind := "TEXT"
	if strings.TrimSpace(m.Content) == "" {
		switch {
		case len(m.Attachments) > 0 && images == len(m.Attachments):
			kind = "IMAGE"
		case len(m.Attachments) > 0:
			kind = "FILE"
		case embeds > 0:
			kind = "CARD"
		}
	}
	return strings.Join(lines, "\n"), kind
}

// componentText is the text of the text displays (type 10) anywhere in a message's components, a line each.
func componentText(components []json.RawMessage) string {
	const maxDepth = 32
	var lines []string
	nodes := 0
	runes := 0
	var walk func(v any, depth int)
	walk = func(v any, depth int) {
		if depth > maxDepth || nodes >= maxComponentNodes || runes >= maxComponentRunes {
			return
		}
		nodes++
		switch x := v.(type) {
		case map[string]any:
			if t, _ := x["type"].(float64); t == 10 {
				if s, _ := x["content"].(string); strings.TrimSpace(s) != "" {
					trimmed := strings.TrimSpace(s)
					rem := maxComponentRunes - runes
					if len(lines) > 0 {
						rem--
					}
					if rem <= 0 {
						return
					}
					if utf8.RuneCountInString(trimmed) > rem {
						r := []rune(trimmed)
						trimmed = string(r[:rem])
					}
					if len(lines) > 0 {
						runes++
					}
					runes += utf8.RuneCountInString(trimmed)
					lines = append(lines, trimmed)
				}
			}
			keys := make([]string, 0, len(x))
			for k := range x {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			for _, k := range keys {
				if nodes >= maxComponentNodes || runes >= maxComponentRunes {
					return
				}
				walk(x[k], depth+1)
			}
		case []any:
			for _, child := range x {
				if nodes >= maxComponentNodes || runes >= maxComponentRunes {
					return
				}
				walk(child, depth+1)
			}
		}
	}
	for _, raw := range components {
		if nodes >= maxComponentNodes || runes >= maxComponentRunes {
			break
		}
		var v any
		if json.Unmarshal(raw, &v) == nil {
			walk(v, 0)
		}
	}
	return strings.Join(lines, "\n")
}

// resolve is a message's text with Discord's markup for mentions, emoji and times made readable in one pass,
// so replacement text such as display or channel names is never re-scanned as markup.
func (c *conn) resolve(ctx context.Context, s *session, d *discovery, guildID snowflake, m message) string {
	if m.Content == "" {
		return ""
	}
	return discordMarkup.ReplaceAllStringFunc(m.Content, func(tag string) string {
		sub := discordMarkup.FindStringSubmatch(tag)
		switch {
		case sub[1] != "":
			id, _ := parseSnowflake(sub[1])
			for _, u := range m.Mentions {
				if u.ID == id {
					return "@" + u.name()
				}
			}
			return "@?"
		case sub[2] != "":
			id, _ := parseSnowflake(sub[2])
			if s != nil && guildID != 0 {
				name, err := s.roleName(ctx, guildID, id)
				if err != nil {
					c.refused(s, err)
				}
				if name != "" {
					return "@" + name
				}
			}
			return "@?"
		case sub[3] != "":
			id, _ := parseSnowflake(sub[3])
			if d != nil {
				if name := d.names[id]; name != "" {
					return "#" + name
				}
			}
			for _, mc := range m.MentionChannels {
				if mc.ID == id {
					return "#" + mc.Name
				}
			}
			return "#?"
		case sub[4] != "":
			return ":" + sub[4] + ":"
		case sub[5] != "":
			sec, err := strconv.ParseInt(sub[5], 10, 64)
			if err != nil {
				return tag
			}
			return time.Unix(sec, 0).In(c.location()).Format("2006-01-02 15:04")
		case sub[6] != "":
			return "/" + sub[6]
		default:
			return tag
		}
	})
}

// oneLine joins s's lines with spaces.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// clip is s cut to at most n runes, with … when cut.
func clip(s string, n int) string {
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
