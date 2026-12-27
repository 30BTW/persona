package kb

import (
	"encoding/json"
	"fmt"
	"slices"
)

type chatMetadataFields []string

// The combined meta.json is the compatibility format. Each pipeline writer
// replaces only its fields. Manual edits can lock generated or source values.
// Ingest increments pending and can reopen covered_until for a late line.
// Compression acknowledges that work against a snapshot under chatMu.
var archiveChatFields = chatMetadataFields{
	"id", "source", "source_id", "connector", "kind", "name", "people", "created",
	"cursor", "last_at", "messages", "mine", "history_mode", "rule", "oldest", "backfill_done",
	"state", "state_at", "source_url", "reaction_refs", "pending", "covered_until",
}

var compressionChatFields = chatMetadataFields{
	"summary_origin", "one_line", "importance", "relevance", "tags", "tagged_at", "tag_rev", "projects",
	"compressed_at", "compress_failures", "compress_retry_at", "compress_fail_reason", "compress_backoff_rev",
	"compress_more", "compress_until", "compress_raced", "pending", "covered_until",
}

// compose keeps the combined snapshot readable by older managers. Unowned
// fields, including owner locks and metadata a newer manager added, stay on disk.
func (fields chatMetadataFields) compose(incoming, current map[string]json.RawMessage) {
	for key := range incoming {
		if !slices.Contains(fields, key) {
			delete(incoming, key)
		}
	}
	for key, value := range current {
		if !slices.Contains(fields, key) {
			incoming[key] = value
		}
	}
}

// readChat is the compatibility reader for source metadata, owner edits and
// compression output stored together in both old and current snapshots.
func (s *Store) readChat(id string, strict bool) (*Chat, bool, error) {
	read := s.readMeta
	if strict {
		if s == nil || SafeID(id) == "" {
			return nil, false, fmt.Errorf("invalid chat id %q", id)
		}
		read = s.readMetaStrict
	}
	var c Chat
	ok, err := read(s.entityPath(KindChat, id), &c)
	if !ok || err != nil {
		return nil, false, err
	}
	c.Persisted = true
	c.CommunicationStyle = SanitizeCommunicationStyle(c.CommunicationStyle)
	return &c, true, nil
}

func (s *Store) putArchivedChat(c *Chat) error {
	return s.putEntityOverlay(KindChat, c.ID, c, &c.Tagging, false, archiveChatFields.compose)
}

func (s *Store) putChatCompression(c *Chat) error {
	return s.putEntityOverlay(KindChat, c.ID, c, &c.Tagging, false, compressionChatFields.compose)
}
