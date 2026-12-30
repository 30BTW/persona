//persona:layer contract
package recordwire

// AutomaticCompact is the pending auto-compaction attribution for one conversation: the transcript
// boundary after AfterSeq binds the record to a compact event. Boundaries keep their exact ID so later
// manual commands and historical pages remain truthful.
type AutomaticCompact struct {
	AfterSeq int    `json:"after_seq"`
	History  string `json:"history"`
	Boundary string `json:"boundary,omitempty"`
}
