package assistantwire

import "time"

// The knowledge base at a glance (docs/assistant/knowledge.md "App API", hub feature kb_stats): how many entries
// each kind's list shows, how much room the data directory takes and how far the search index is.

// KBStatsRoute is GET /api/v1/kb/stats.
const KBStatsRoute = "GET /api/v1/kb/stats"

func init() { Routes = append(Routes, KBStatsRoute) }

// KBStats is GET /api/v1/kb/stats' body. Disk is omitted until the first background measurement completes.
type KBStats struct {
	Entries KBEntryCounts `json:"entries"`
	Disk    KBDiskUse     `json:"disk,omitzero"`
	Search  KBSearchIndex `json:"search_index"`
}

// KBEntryCounts is how many entries each kind's list shows (GET /api/v1/kb/{kind}: a person marked ignored, a
// document without a title or a deleted project is in none), and Total their sum. A recording is counted under
// Recordings whether or not an imported meeting is its too.
type KBEntryCounts struct {
	Projects   int `json:"projects"`
	Topics     int `json:"topics"`
	Chats      int `json:"chats"`
	People     int `json:"people"`
	Docs       int `json:"docs"`
	Meetings   int `json:"meetings"`
	Events     int `json:"events"`
	Recordings int `json:"recordings"`
	Total      int `json:"total"`
}

// KBDiskUse is the size of the files in the data directory (~/.persona/data), in bytes: Bytes without the search
// index (.search, a cache worked out from the files that can be removed at any time), IndexBytes the index's own.
// Notes directories outside it (kb.extra_dirs) and the history import's backups beside it are not counted. The
// manager walks the directory at most every few minutes; MeasuredAt is when.
type KBDiskUse struct {
	Bytes      int64     `json:"bytes"`
	IndexBytes int64     `json:"index_bytes"`
	MeasuredAt time.Time `json:"measured_at"`
}

// KBSearchIndex is the search index's state: Ready once its first build finished (a search reads only what changed
// since and what can hold its words), UpdatedAt when it last took in a change (absent while there is no index).
type KBSearchIndex struct {
	Ready     bool      `json:"ready"`
	UpdatedAt time.Time `json:"updated_at,omitzero"`
}
