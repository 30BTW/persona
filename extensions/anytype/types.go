package main

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	// maxTypeKeyRunes bounds type_key tool input and page type filter values.
	maxTypeKeyRunes = 64
	// maxTypeScanPages bounds how many 50-object pages anytype_types may read.
	maxTypeScanPages     = 5
	defaultTypeScanPages = 2
	typeScanPageSize     = 50
	maxTypeLimit         = 50
	defaultTypeLimit     = 20
	maxTypeOutputRunes   = 90000
	maxTypeOutputBytes   = 90000
	maxTypeDisplayRunes  = 200
)

// typeStat is one object type's count across the scanned objects. Name and Key
// are the deterministic canonical spellings chosen from the observed variants.
type typeStat struct {
	Name  string
	Key   string
	Count int
}

// typeScan is the bounded result of reading up to pages 50-object pages from
// one Anytype space through c.objects.
type typeScan struct {
	SpaceID string
	Objects []knowledgeObject
	Pages   int
	HasMore bool
}

// normalizeTypeFilter validates and cleans a caller-provided type key or page
// type filter. The raw value must fit maxTypeKeyRunes runes, and after cleaning
// and trimming it must be non-empty, still within maxTypeKeyRunes runes and
// contain at least one visible rune.
func normalizeTypeFilter(raw string) (string, bool) {
	if !utf8.ValidString(raw) || len([]rune(raw)) > maxTypeKeyRunes {
		return "", false
	}
	clean := strings.TrimSpace(cleanInlineText(raw))
	if clean == "" || len([]rune(clean)) > maxTypeKeyRunes || !hasVisibleRune(clean) {
		return "", false
	}
	return clean, true
}

// cleanTypeName normalizes a type key or type name returned by Anytype for
// matching and display.
func cleanTypeName(raw string) string {
	return strings.TrimSpace(cleanInlineText(raw))
}

// typeLabel formats a type name and key for display.
func typeLabel(name, key string) string {
	name, key = strings.TrimSpace(name), strings.TrimSpace(key)
	switch {
	case name != "" && key != "":
		return name + " (" + key + ")"
	case name != "":
		return name
	default:
		return key
	}
}

// typeContainsSecretOrMarker reports whether a type key, type name or filter
// value carries credentials or the redaction marker. Such values stay out of
// controls, state and action values so redaction cannot act as a side channel.
func typeContainsSecretOrMarker(s, token string) bool {
	if s == "" {
		return false
	}
	return hasRedactionMarker(s) || containsCredential(s, token)
}

// objectTypeLabel is the display label used to match the page type filter: the
// type name when present, otherwise the type key.
func objectTypeLabel(item knowledgeObject) string {
	if name := cleanTypeName(item.Type.Name); name != "" {
		return name
	}
	return cleanTypeName(item.Type.TypeKey)
}

// objectHasType reports whether item carries filter, matching the type label
// case-insensitively and exactly after cleaning.
func objectHasType(item knowledgeObject, filter string) bool {
	label := objectTypeLabel(item)
	return label != "" && canonicalFold(label) == canonicalFold(filter)
}

// scanTypeObjects reads up to pages pages of at most 50 objects from spaceID
// through the verified read-only c.objects endpoint, deduplicating object IDs
// across pages. The offset advances by the number of items actually returned,
// so a sparse page does not skip objects. It stops on the first empty page
// even when the server reports more.
func scanTypeObjects(ctx context.Context, c *client, spaceID string, pages int) (typeScan, error) {
	out := typeScan{SpaceID: spaceID}
	seen := map[string]bool{}
	offset := 0
	for page := 0; page < pages; page++ {
		batch, err := c.objects(ctx, spaceID, offset)
		if err != nil {
			return typeScan{}, err
		}
		out.Pages++
		if len(batch.Data) == 0 {
			out.HasMore = false
			break
		}
		for _, item := range batch.Data {
			if validObjectID(item.ID) != nil || seen[item.ID] {
				continue
			}
			seen[item.ID] = true
			out.Objects = append(out.Objects, item)
		}
		offset += len(batch.Data)
		out.HasMore = batch.Pagination.HasMore
		if !out.HasMore {
			break
		}
	}
	return out, nil
}

func sortedTypeStats(byKey map[string]*typeStat) []typeStat {
	out := make([]typeStat, 0, len(byKey))
	for _, st := range byKey {
		out = append(out, *st)
	}
	display := func(st typeStat) string {
		if st.Name != "" {
			return st.Name
		}
		return st.Key
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		li, lj := strings.ToLower(display(out[i])), strings.ToLower(display(out[j]))
		if li != lj {
			return li < lj
		}
		if di, dj := display(out[i]), display(out[j]); di != dj {
			return di < dj
		}
		return out[i].Key < out[j].Key
	})
	return out
}

// aggregateTypes counts each object's type once per object. Type keys and
// names are normalized and redacted before grouping; spellings that differ
// only by case group under the lexicographically smallest observed spelling.
// The result is sorted by count descending, lowercase label ascending and
// finally the exact label.
func aggregateTypes(objects []knowledgeObject, token string) []typeStat {
	byKey := map[string]*typeStat{}
	for _, item := range objects {
		key := redactInline(item.Type.TypeKey, token)
		name := redactInline(item.Type.Name, token)
		if key == "" && name == "" {
			continue
		}
		group := "name:" + canonicalFold(name)
		if key != "" {
			group = "key:" + canonicalFold(key)
		}
		st := byKey[group]
		if st == nil {
			st = &typeStat{}
			byKey[group] = st
		}
		if key != "" && (st.Key == "" || key < st.Key) {
			st.Key = key
		}
		if name != "" && (st.Name == "" || name < st.Name) {
			st.Name = name
		}
		st.Count++
	}
	return sortedTypeStats(byKey)
}

// aggregateFilterTypes counts only safe types for the list page quick filter:
// types carrying credentials or the redaction marker, invisible-only labels
// and labels beyond maxTypeKeyRunes are skipped so they never enter controls,
// state or action values.
func aggregateFilterTypes(objects []knowledgeObject, token string) []typeStat {
	byKey := map[string]*typeStat{}
	for _, item := range objects {
		key := cleanTypeName(item.Type.TypeKey)
		name := cleanTypeName(item.Type.Name)
		if key == "" && name == "" {
			continue
		}
		if typeContainsSecretOrMarker(key, token) || typeContainsSecretOrMarker(name, token) {
			continue
		}
		label := name
		if label == "" {
			label = key
		}
		if label == "" || !hasVisibleRune(label) || utf8.RuneCountInString(label) > maxTypeKeyRunes {
			continue
		}
		if redactSecrets(label, token) != label {
			continue
		}
		group := canonicalFold(label)
		st := byKey[group]
		if st == nil {
			st = &typeStat{Name: label}
			byKey[group] = st
		} else if label < st.Name {
			st.Name = label
		}
		st.Count++
	}
	return sortedTypeStats(byKey)
}

// filterObjectsByTypeKey keeps the objects whose type key matches typeKey
// exactly and case-insensitively after cleaning. A missing type key falls back
// to the type name so partial responses still filter predictably. Objects whose
// type key or type name carries credentials or the redaction marker are
// skipped so redaction cannot act as a side channel.
func filterObjectsByTypeKey(objects []knowledgeObject, typeKey string, tokens ...string) []knowledgeObject {
	token := ""
	if len(tokens) > 0 {
		token = tokens[0]
	}
	want := canonicalFold(typeKey)
	var out []knowledgeObject
	for _, item := range objects {
		rawKey := cleanTypeName(item.Type.TypeKey)
		rawName := cleanTypeName(item.Type.Name)
		if typeContainsSecretOrMarker(rawKey, token) || typeContainsSecretOrMarker(rawName, token) {
			continue
		}
		key := rawKey
		if key == "" {
			key = rawName
		}
		if key != "" && canonicalFold(key) == want {
			out = append(out, item)
		}
	}
	return out
}

func yesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

func writeTypeLimitHint(b *strings.Builder, prefix, noun string, shown, total, limit int) {
	if limit < maxTypeLimit {
		fmt.Fprintf(b, "%s %d of %d %s; raise limit to see more.\n", prefix, shown, total, noun)
		return
	}
	fmt.Fprintf(b, "%s %d of %d %s; narrow space_id or type_key to see more.\n", prefix, shown, total, noun)
}

// formatTypesSummary renders the deterministic type ranking for anytype_types.
func formatTypesSummary(scan typeScan, limit int, token string) string {
	types := aggregateTypes(scan.Objects, token)
	var b strings.Builder
	fmt.Fprintf(&b, "Anytype types | space: %s | pages scanned: %d | objects scanned: %d | more pages: %s\n",
		clipText(redactInline(scan.SpaceID, token), maxTypeDisplayRunes), scan.Pages, len(scan.Objects), yesNo(scan.HasMore))
	if len(types) == 0 {
		b.WriteString("No object types found in the scanned objects.\n")
		return b.String()
	}
	shown := types
	if len(shown) > limit {
		shown = shown[:limit]
	}
	for _, ts := range shown {
		fmt.Fprintf(&b, "- %s: %d objects\n", clipText(typeLabel(ts.Name, ts.Key), maxTypeDisplayRunes), ts.Count)
	}
	if len(types) > len(shown) {
		writeTypeLimitHint(&b, "Showing top", "types", len(shown), len(types), limit)
	}
	return b.String()
}

// formatTypeObjects renders the objects matching one type key for
// anytype_types.
func formatTypeObjects(scan typeScan, typeKey string, limit int, token string) string {
	matched := filterObjectsByTypeKey(scan.Objects, typeKey, token)
	displayType := clipText(redactInline(typeKey, token), maxTypeKeyRunes)
	var b strings.Builder
	fmt.Fprintf(&b, "Anytype type %q | space: %s | pages scanned: %d | objects scanned: %d | matched: %d | more pages: %s\n",
		displayType, clipText(redactInline(scan.SpaceID, token), maxTypeDisplayRunes), scan.Pages, len(scan.Objects), len(matched), yesNo(scan.HasMore))
	if len(matched) == 0 {
		fmt.Fprintf(&b, "No objects with type %q in the scanned objects.\n", displayType)
		return b.String()
	}
	shown := matched
	if len(shown) > limit {
		shown = shown[:limit]
	}
	for _, item := range shown {
		row := item
		if cleanTypeName(row.SpaceID) == "" {
			row.SpaceID = scan.SpaceID
		}
		b.WriteString(formatObject(row, false, token))
	}
	if len(matched) > len(shown) {
		writeTypeLimitHint(&b, "Showing first", "matched objects", len(shown), len(matched), limit)
	}
	return b.String()
}
