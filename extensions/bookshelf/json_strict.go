package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"unicode/utf8"
)

// maxStoreJSONDepth bounds nesting while scanning progress.json.
const maxStoreJSONDepth = 32

var errStoreJSON = errors.New("invalid progress file")

// progressFields are the exact JSON keys Progress accepts. A case- or
// Unicode-folded spelling is rejected instead of silently binding to a field.
var progressFields = map[string]struct{}{
	"title": {}, "rel": {}, "chapter": {}, "offset": {}, "page": {},
	"chapter_title": {}, "percent": {}, "updated": {}, "bookmarks": {},
}

// bookmarkFields are the exact JSON keys a Bookmark accepts, for the same reason.
var bookmarkFields = map[string]struct{}{"chapter": {}, "offset": {}}

type jsonFrame struct {
	isObject  bool
	expectKey bool
	seen      map[string]struct{}
}

// checkStoreStructure verifies that raw is one bounded JSON object: valid
// UTF-8, no more than maxBytes bytes, no nesting past maxStoreJSONDepth, no
// duplicate key at any depth and no trailing token after the object. Keys are
// compared exactly, so the books map stays case-sensitive for book ids.
func checkStoreStructure(raw []byte, maxBytes int) error {
	if len(raw) == 0 || len(raw) > maxBytes || !utf8.Valid(raw) {
		return errStoreJSON
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	var frames []jsonFrame
	started := false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			if !started || len(frames) != 0 {
				return errStoreJSON
			}
			return nil
		}
		if err != nil {
			return errStoreJSON
		}
		if !started {
			d, ok := tok.(json.Delim)
			if !ok || d != '{' {
				return errStoreJSON
			}
			started = true
			frames = append(frames, jsonFrame{isObject: true, expectKey: true, seen: map[string]struct{}{}})
			continue
		}
		// The root object already closed: any further token (object, array or
		// scalar) is trailing data and must be rejected without indexing an
		// empty frame stack.
		if len(frames) == 0 {
			return errStoreJSON
		}

		if d, ok := tok.(json.Delim); ok {
			switch d {
			case '{':
				if len(frames) >= maxStoreJSONDepth {
					return errStoreJSON
				}
				if top := &frames[len(frames)-1]; top.isObject {
					top.expectKey = false // the new object is this key's value
				}
				frames = append(frames, jsonFrame{isObject: true, expectKey: true, seen: map[string]struct{}{}})
			case '[':
				if len(frames) >= maxStoreJSONDepth {
					return errStoreJSON
				}
				if top := &frames[len(frames)-1]; top.isObject {
					top.expectKey = false
				}
				frames = append(frames, jsonFrame{})
			case '}':
				// expectKey false means a key was just seen and its value is
				// still missing; closing then is invalid JSON.
				if len(frames) == 0 || !frames[len(frames)-1].isObject || !frames[len(frames)-1].expectKey {
					return errStoreJSON
				}
				frames = frames[:len(frames)-1]
				if len(frames) > 0 && frames[len(frames)-1].isObject {
					frames[len(frames)-1].expectKey = true
				}
			case ']':
				if len(frames) == 0 || frames[len(frames)-1].isObject {
					return errStoreJSON
				}
				frames = frames[:len(frames)-1]
				if len(frames) > 0 && frames[len(frames)-1].isObject {
					frames[len(frames)-1].expectKey = true
				}
			}
			continue
		}

		// Scalar token: a key when the object expects one, otherwise a value.
		if len(frames) == 0 || !frames[len(frames)-1].isObject {
			continue
		}
		top := &frames[len(frames)-1]
		if top.expectKey {
			key, ok := tok.(string)
			if !ok {
				return errStoreJSON
			}
			if _, dup := top.seen[key]; dup {
				return errStoreJSON
			}
			top.seen[key] = struct{}{}
			top.expectKey = false
		} else {
			top.expectKey = true
		}
	}
}

// decodeStoreFile strictly decodes progress.json into the two maps. It rejects
// unknown or folded top-level/progress fields and empty book ids; the books map
// keys (book ids) remain case-sensitive.
func decodeStoreFile(raw []byte, maxBytes int, books map[string]Progress, prefs map[string]int) error {
	if err := checkStoreStructure(raw, maxBytes); err != nil {
		return err
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(raw, &root); err != nil {
		return errStoreJSON
	}
	for key := range root {
		if key != "books" && key != "prefs" {
			return errStoreJSON
		}
	}
	if rawBooks, ok := root["books"]; ok {
		if isJSONNull(rawBooks) {
			return errStoreJSON
		}
		var entries map[string]json.RawMessage
		if err := json.Unmarshal(rawBooks, &entries); err != nil {
			return errStoreJSON
		}
		totalBookmarksInFile := 0
		for id, rawProgress := range entries {
			if id == "" || isJSONNull(rawProgress) {
				return errStoreJSON
			}
			if err := checkProgressKeys(rawProgress); err != nil {
				return err
			}
			var p Progress
			dec := json.NewDecoder(bytes.NewReader(rawProgress))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&p); err != nil {
				return errStoreJSON
			}
			if p.Chapter < 0 || p.Offset < 0 || p.Page < 0 || !validPercent(p.Percent) {
				return errStoreJSON
			}
			bookmarks, err := decodeBookmarks(rawProgress)
			if err != nil {
				return err
			}
			totalBookmarksInFile += len(bookmarks)
			if totalBookmarksInFile > maxBookmarksTotal {
				return errTooManyBookmarksTotal
			}
			books[id] = Progress{
				Title:        cleanTitle(p.Title),
				Rel:          p.Rel,
				Chapter:      p.Chapter,
				Offset:       p.Offset,
				Page:         p.Page,
				ChapterTitle: cleanTitle(p.ChapterTitle),
				Percent:      p.Percent,
				Updated:      p.Updated,
				Bookmarks:    bookmarks,
			}
		}
	}
	if rawPrefs, ok := root["prefs"]; ok {
		if isJSONNull(rawPrefs) {
			return errStoreJSON
		}
		var values map[string]int
		if err := json.Unmarshal(rawPrefs, &values); err != nil {
			return errStoreJSON
		}
		for name, v := range values {
			if name == "" {
				return errStoreJSON
			}
			prefs[name] = v
		}
	}
	return nil
}

// decodeBookmarks strictly reads a progress object's optional "bookmarks" field: an array of {chapter, offset}
// objects with no unknown or folded keys, non-negative positions, no duplicate place and at most
// maxBookmarksPerBook entries. Absent or empty means nil, matching the omitempty writer.
func decodeBookmarks(rawProgress json.RawMessage) ([]Bookmark, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(rawProgress, &obj); err != nil {
		return nil, errStoreJSON
	}
	raw, ok := obj["bookmarks"]
	if !ok {
		return nil, nil
	}
	if isJSONNull(raw) {
		return nil, errStoreJSON
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, errStoreJSON
	}
	if len(entries) == 0 {
		return nil, nil
	}
	if len(entries) > maxBookmarksPerBook {
		return nil, errTooManyBookmarksPerBook
	}
	out := make([]Bookmark, 0, len(entries))
	seen := make(map[Bookmark]struct{}, len(entries))
	for _, entry := range entries {
		if isJSONNull(entry) {
			return nil, errStoreJSON
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(entry, &fields); err != nil {
			return nil, errStoreJSON
		}
		_, hasChapter := fields["chapter"]
		_, hasOffset := fields["offset"]
		if !hasChapter || !hasOffset {
			return nil, errStoreJSON
		}
		for key, val := range fields {
			if _, ok := bookmarkFields[key]; !ok || isJSONNull(val) {
				return nil, errStoreJSON
			}
		}
		var bm Bookmark
		dec := json.NewDecoder(bytes.NewReader(entry))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&bm); err != nil {
			return nil, errStoreJSON
		}
		if bm.Chapter < 0 || bm.Offset < 0 {
			return nil, errStoreJSON
		}
		if _, dup := seen[bm]; dup {
			return nil, errStoreJSON
		}
		seen[bm] = struct{}{}
		out = append(out, bm)
	}
	return out, nil
}

// isJSONNull reports whether raw is exactly the JSON null token.
func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// validPercent reports whether r is a finite number in the closed unit interval.
func validPercent(r float64) bool {
	return !math.IsNaN(r) && !math.IsInf(r, 0) && r >= 0 && r <= 1
}

// checkProgressKeys rejects any Progress object key outside the exact field
// set, including case- or Unicode-folded spellings.
func checkProgressKeys(raw json.RawMessage) error {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		return errStoreJSON
	}
	for key := range keys {
		if _, ok := progressFields[key]; !ok {
			return errStoreJSON
		}
	}
	return nil
}
