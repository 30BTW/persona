package assistantwire

import "time"

// KBRecentRoute is GET /api/v1/kb/recent.
const KBRecentRoute = "GET /api/v1/kb/recent"

func init() { Routes = append(Routes, KBRecentRoute) }

// KBRecentItem is one recently updated knowledge base entry returned by GET /api/v1/kb/recent.
type KBRecentItem struct {
	Kind    KBEntityKind `json:"kind"`
	ID      KBEntityID   `json:"id"`
	Name    string       `json:"name"`
	Updated time.Time    `json:"updated"`
}

// KBRecentResponse is GET /api/v1/kb/recent's body.
type KBRecentResponse struct {
	Count int            `json:"count"`
	Items []KBRecentItem `json:"items"`
}
