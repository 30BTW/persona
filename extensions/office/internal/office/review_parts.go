package office

import (
	"cmp"
	"slices"
	"strings"
)

type wordStory struct {
	file, kind, root string
	order            int
}

func standardWordPart(file string) (wordStory, bool) {
	if file == "word/document.xml" {
		return wordStory{file, "document", "document", 0}, true
	}
	if !strings.HasPrefix(file, "word/") || !strings.HasSuffix(file, ".xml") {
		return wordStory{}, false
	}
	name := strings.TrimSuffix(strings.TrimPrefix(file, "word/"), ".xml")
	if strings.HasPrefix(name, "header") || strings.HasPrefix(name, "footer") {
		name = strings.TrimRight(name, "0123456789")
	}
	story, ok := wordKinds[name]
	story.file = file
	return story, ok
}

// Standard member names catch retained but unreferenced content too.
// Follow both directory sources for producers using other member names.
func (s *wordScan) stories() error {
	if s.files["word/document.xml"] == nil {
		return errWordReview
	}
	selected := map[string]wordStory{}
	for name := range s.files {
		if story, ok := standardWordPart(name); ok {
			selected[name] = story
		}
	}
	for _, rels := range []bool{false, true} {
		if err := s.discover(selected, rels); err != nil {
			return err
		}
	}
	if len(selected) > 256 {
		return errCheckLimitExceeded
	}
	var parts []wordStory
	for _, story := range selected {
		parts = append(parts, story)
	}
	slices.SortFunc(parts, func(a, b wordStory) int {
		return cmp.Or(cmp.Compare(a.order, b.order), cmp.Compare(a.file, b.file))
	})
	counts := map[string]int{}
	for _, p := range parts {
		counts[p.kind]++
		if (p.kind == "settings" || p.kind == "comments") && counts[p.kind] > 1 {
			return errWordReview
		}
		if err := s.readPart(p.file, p.root, p.kind, counts[p.kind]); err != nil {
			return err
		}
	}
	s.report.Parts = counts
	return nil
}
