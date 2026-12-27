package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxSheetBytes = 64 << 10
	maxSheetRows  = 100
)

var (
	errSheetInput     = errors.New("provide a title, csv or tsv format and up to 64 KiB of table text")
	errSheetColumns   = errors.New("use front and back headers with an optional topic column")
	errSheetParse     = errors.New("check quoting and supply between 1 and 100 data records")
	errSheetSelection = errors.New("select distinct ready row numbers from the same preview")
)

type sheetInput struct {
	layout          sheetLayout
	title, language string
	rows            []sheetRow
	cards           map[int]cardText
}

type sheetRow struct {
	Row         int    `json:"row"`
	Line        int    `json:"line"`
	Status      string `json:"status"`
	DuplicateOf int    `json:"duplicate_of,omitempty"`
}

type sheetSelection struct {
	Preview string `json:"preview"`
	Rows    []int  `json:"rows"`
}

func readSheetSelection(raw json.RawMessage) (sheetSelection, error) {
	m, err := studyFields(raw, 2<<10, errSheetSelection)
	var in sheetSelection
	if err != nil || len(m) != 2 || json.Unmarshal(m["preview"], &in.Preview) != nil || len(in.Preview) != 32 ||
		json.Unmarshal(m["rows"], &in.Rows) != nil || len(in.Rows) == 0 || len(in.Rows) > maxSheetRows {
		return sheetSelection{}, errSheetSelection
	}
	if _, err := hex.DecodeString(in.Preview); err != nil || strings.ToLower(in.Preview) != in.Preview {
		return sheetSelection{}, errSheetSelection
	}
	slices.Sort(in.Rows)
	for i, n := range in.Rows {
		if n < 1 || n > maxSheetRows || i > 0 && in.Rows[i-1] == n {
			return sheetSelection{}, errSheetSelection
		}
	}
	return in, nil
}

func parseSheetInput(raw json.RawMessage) (sheetInput, error) {
	m, err := studyFields(raw, maxSheetWireBytes, errSheetInput, "title", "table", "format", "language", "header", "columns")
	if err != nil {
		return sheetInput{}, err
	}
	in := sheetInput{language: "en", cards: map[int]cardText{}}
	in.layout, err = readSheetLayout(m["columns"], m["header"])
	if err != nil {
		return sheetInput{}, err
	}
	var table, format string
	for k, v := range m {
		var dst *string
		switch k {
		case "title":
			dst = &in.title
		case "table":
			dst = &table
		case "format":
			dst = &format
		case "columns", "header":
			continue
		case "language":
			dst = &in.language
		default:
			return sheetInput{}, errSheetInput
		}
		if json.Unmarshal(v, dst) != nil {
			return sheetInput{}, errSheetInput
		}
	}
	in.title = strings.TrimSpace(in.title)
	if in.title == "" || utf8.RuneCountInString(in.title) > maxTopic ||
		strings.IndexFunc(in.title, func(r rune) bool {
			return unicode.IsControl(r) || unicode.In(r, unicode.Bidi_Control, unicode.Zl, unicode.Zp)
		}) >= 0 ||
		(format != "csv" && format != "tsv") || len(table) == 0 || len(table) > maxSheetBytes ||
		(in.language != "en" && in.language != "zh-Hans" && in.language != "ja") {
		return sheetInput{}, errSheetInput
	}
	if err := in.readRecords(table, format); err != nil {
		return sheetInput{}, err
	}
	return in, nil
}

func sheetCardStatus(c cardText) string {
	switch {
	case c.Front == "":
		return "missing_front"
	case c.Back == "":
		return "missing_back"
	case utf8.RuneCountInString(c.Front) > maxFront:
		return "front_too_long"
	case utf8.RuneCountInString(c.Back) > maxBack:
		return "back_too_long"
	case utf8.RuneCountInString(c.Topic) > maxTopic:
		return "topic_too_long"
	}
	for _, field := range []string{c.Front, c.Back, c.Topic} {
		for _, r := range field {
			if unicode.IsControl(r) && r != '\t' && r != '\n' {
				return "unsupported_control"
			}
		}
	}
	return "ready"
}

func effectiveSheetTopic(c cardText, title string) string {
	if c.Topic != "" {
		return normalize(c.Topic)
	}
	return normalize(title)
}

func sameSheetAnswer(a, b cardText, title string) bool {
	return a.Back == b.Back && effectiveSheetTopic(a, title) == effectiveSheetTopic(b, title)
}

// A disagreement invalidates the entire question group, including the
// first occurrence. Picking the first answer would silently discard edits.
func (in *sheetInput) groupQuestions() {
	type group struct {
		first    int
		conflict bool
	}
	byFront := map[string]group{}
	for i := range in.rows {
		n := i + 1
		c, ok := in.cards[n]
		if !ok {
			continue
		}
		key := normalize(c.Front)
		g := byFront[key]
		if g.first == 0 {
			g.first = n
		} else if !sameSheetAnswer(c, in.cards[g.first], in.title) {
			g.conflict = true
		}
		byFront[key] = g
	}
	for n, c := range in.cards {
		g := byFront[normalize(c.Front)]
		switch {
		case g.conflict:
			in.rows[n-1].Status = "conflict"
		case n != g.first:
			in.rows[n-1].Status = "duplicate"
			in.rows[n-1].DuplicateOf = g.first
		default:
			continue
		}
		delete(in.cards, n)
	}
}
