package history

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/speaker"
	"github.com/nwverse/persona/sdk/go/wire"
)

// KBSourceAdapter adapts the curator's kbsrc.Source (the extension's six kb.* RPC surface
// over the Hub connection, or the synthetic Fixture in tests/dry runs) to the history
// package's clean KBReader interface. The discovery layer depends only on KBReader, so it
// stays testable with an in-memory fake and never imports the Hub SDK wire types directly.
type KBSourceAdapter struct {
	Src kbsrc.Source
}

// NewKBSourceAdapter wraps a kbsrc.Source.
func NewKBSourceAdapter(src kbsrc.Source) *KBSourceAdapter {
	return &KBSourceAdapter{Src: src}
}

// ListChats performs one logical chats listing. kbsrc.Hub.List pages with limit 200 until
// the cursor is exhausted; the adapter maps the wire entries to history DTOs.
func (a *KBSourceAdapter) ListChats(ctx context.Context) ([]KBChat, error) {
	entries, err := a.Src.List(ctx, "chats")
	if err != nil {
		return nil, err
	}
	out := make([]KBChat, 0, len(entries))
	for _, e := range entries {
		out = append(out, KBChat{ID: e.ID, Source: e.Source, Updated: e.Updated})
	}
	return out, nil
}

// GetChatMeta reads one chat detail and decodes the meta.json fields the lane needs. The
// cumulative message count is not part of kbsrc.Meta, so it is decoded from the raw meta
// JSON alongside the shared DecodeMeta projection (source/last_at).
func (a *KBSourceAdapter) GetChatMeta(ctx context.Context, chatID string) (KBMeta, error) {
	lookupID := strings.TrimPrefix(chatID, "chats/")
	detail, err := a.Src.Get(ctx, "chats", lookupID)
	if err != nil {
		if errors.Is(err, kbsrc.ErrNotFound) {
			return KBMeta{}, ErrKBChatNotFound
		}
		return KBMeta{}, err
	}
	meta := kbsrc.DecodeMeta(detail)
	var counts struct {
		Messages int64 `json:"messages"`
	}
	_ = json.Unmarshal(detail.Meta, &counts)
	id := meta.ID
	if id == "" {
		id = detail.ID
	}
	return KBMeta{
		ID:       id,
		Name:     meta.Name,
		Kind:     meta.Kind,
		Source:   meta.Source,
		SourceID: meta.SourceID,
		Space:    meta.Space,
		People:   append([]string(nil), meta.People...),
		Projects: append([]string(nil), meta.Projects...),
		Tags:     append([]string(nil), meta.Tags...),
		Messages: counts.Messages,
		LastAt:   meta.LastAt,
	}, nil
}

// GetOwner implements SpeakerContextReader.
func (a *KBSourceAdapter) GetOwner(ctx context.Context) (wire.KBOwner, error) {
	if a == nil || a.Src == nil {
		return wire.KBOwner{}, nil
	}
	return a.Src.Owner(ctx)
}

// ListPeople implements SpeakerContextReader, returning person id -> display name.
func (a *KBSourceAdapter) ListPeople(ctx context.Context) (map[string]string, error) {
	if a == nil || a.Src == nil {
		return nil, nil
	}
	entries, err := a.Src.List(ctx, "people")
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(entries))
	for _, e := range entries {
		out[e.ID] = e.Name
	}
	return out, nil
}

// GetPerson implements SpeakerContextReader, decoding name, aliases and source handles
// with the same projection as curate.members.
func (a *KBSourceAdapter) GetPerson(ctx context.Context, personID string) (speaker.Person, error) {
	if a == nil || a.Src == nil {
		return speaker.Person{ID: personID}, nil
	}
	d, err := a.Src.Get(ctx, "people", personID)
	if err != nil {
		return speaker.Person{ID: personID}, err
	}
	m := kbsrc.DecodeMeta(d)
	p := speaker.Person{
		ID:      personID,
		Name:    m.Name,
		Aliases: append([]string(nil), m.Aliases...),
	}
	var extra struct {
		SourceID string   `json:"source_id"`
		Handles  []string `json:"handles"`
	}
	_ = json.Unmarshal(d.Meta, &extra)
	if extra.SourceID != "" {
		p.Handles = append(p.Handles, strings.ToLower(extra.SourceID))
	}
	for _, h := range extra.Handles {
		p.Handles = append(p.Handles, strings.ToLower(h))
	}
	return p, nil
}

// GetProjectName implements SpeakerContextReader.
func (a *KBSourceAdapter) GetProjectName(ctx context.Context, projectID string) (string, error) {
	if a == nil || a.Src == nil {
		return "", nil
	}
	d, err := a.Src.Get(ctx, "projects", projectID)
	if err != nil {
		return "", err
	}
	return kbsrc.DecodeMeta(d).Name, nil
}

// ReadDay reads one day and maps the wire messages/prev chain to history DTOs.
func (a *KBSourceAdapter) ReadDay(ctx context.Context, chatID, day string) (KBDay, error) {
	result, err := a.Src.Day(ctx, chatID, day)
	if err != nil {
		if errors.Is(err, kbsrc.ErrNotFound) {
			return KBDay{}, ErrDayNotFound
		}
		return KBDay{}, err
	}
	messages := make([]KBMessage, 0, len(result.Messages))
	for _, m := range result.Messages {
		messages = append(messages, KBMessage{
			N:               m.N,
			Text:            m.Text,
			AutomatedAuthor: m.AuthorType == wire.KBAuthorTypeBot || m.AuthorType == wire.KBAuthorTypeApp,
		})
	}
	return KBDay{Day: result.Day, Prev: result.Prev, Next: result.Next, Messages: messages}, nil
}
