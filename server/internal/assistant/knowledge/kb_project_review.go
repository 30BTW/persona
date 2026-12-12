package knowledge

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kbwire"
)

// WriteProjectReview writes a project's review/freshness metadata for kb_list and kb_get. Compact mode keeps it on
// the list row and drops the source details that only a full entity view shows.
func WriteProjectReview(b *strings.Builder, lang i18n.Lang, mode string, freshness *kbwire.ProjectFreshness, sources []kbwire.ProjectSource, compact bool) {
	if mode == "" && freshness == nil && len(sources) == 0 {
		return
	}
	if compact {
		summary := &kbwire.ProjectFreshness{}
		if freshness != nil {
			summary.NeedsReview, summary.TimelineEnd = freshness.NeedsReview, freshness.TimelineEnd
			summary.TimelineHash = freshness.TimelineHash
			summary.Fields = make(map[string]kbwire.ProjectFieldFreshness, len(freshness.Fields))
			for name, field := range freshness.Fields {
				if field.Cutoff != nil {
					cutoff := *field.Cutoff
					cutoff.Sources = nil
					field.Cutoff = &cutoff
				}
				summary.Fields[name] = field
			}
			freshness = summary
		}
		var linked []kbwire.ProjectSource
		for _, source := range sources {
			if source.URL != "" || source.DeliveryState != "" {
				source.Refs = nil
				linked = append(linked, source)
			}
		}
		sources = linked
		if mode == "" && freshness == nil && len(sources) == 0 {
			return
		}
		b.WriteString(" · ")
	}
	if freshness != nil && freshness.NeedsReview {
		b.WriteString(i18n.T(lang, "assistant-kb_tools.needs_review"))
		b.WriteByte(' ')
	}
	raw, _ := json.Marshal(struct {
		Mode      string                   `json:"project_mode,omitempty"`
		Freshness *kbwire.ProjectFreshness `json:"freshness,omitempty"`
		Sources   []kbwire.ProjectSource   `json:"sources,omitempty"`
	}{mode, freshness, sources})
	b.Write(raw)
}
