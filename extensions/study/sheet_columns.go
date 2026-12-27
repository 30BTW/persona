package main

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

const (
	maxSheetColumns = 32
	// A single ASCII byte such as '<' can occupy six bytes as a JSON
	// escape. Keep bounded room for the title, schema keys and options.
	// The data limit remains the length of the decoded UTF-8 table.
	maxSheetWireBytes = 6*maxSheetBytes + (8 << 10)
)

var errSheetMapping = errors.New("select distinct front and back column numbers and optionally a topic, all within the exported table")

type sheetLayout struct {
	Header bool `json:"header"`
	Mapped bool `json:"mapped"`
	Width  int  `json:"width"`
	Front  int  `json:"front"`
	Back   int  `json:"back"`
	Topic  int  `json:"topic,omitempty"`
}

func sheetColumnSchema() map[string]any {
	position := func(description string) map[string]any {
		return map[string]any{"type": "integer", "minimum": 1, "maximum": maxSheetColumns, "description": description}
	}
	columns := obj([]string{"front", "back"}, map[string]any{
		"front": position("One-based question column"),
		"back":  position("One-based answer column"),
		"topic": position("Optional one-based topic column"),
	})
	columns["description"] = "Map an export by column position. Use distinct positions and omit unrelated columns. With no mapping, use exactly the front and back headers and optional topic."
	return columns
}

func readSheetLayout(mapping, header json.RawMessage) (sheetLayout, error) {
	out := sheetLayout{Header: true}
	if header != nil && json.Unmarshal(header, &out.Header) != nil {
		return sheetLayout{}, errSheetMapping
	}
	if mapping == nil {
		if !out.Header {
			return sheetLayout{}, errSheetMapping
		}
		return out, nil
	}
	fields, err := studyFields(mapping, 1024, errSheetMapping)
	if err != nil {
		return sheetLayout{}, err
	}
	seen := map[int]bool{}
	for key, value := range fields {
		var n int
		if json.Unmarshal(value, &n) != nil || n < 1 || n > maxSheetColumns || seen[n] {
			return sheetLayout{}, errSheetMapping
		}
		seen[n] = true
		switch key {
		case "front":
			out.Front = n
		case "back":
			out.Back = n
		case "topic":
			out.Topic = n
		default:
			return sheetLayout{}, errSheetMapping
		}
	}
	if out.Front == 0 || out.Back == 0 {
		return sheetLayout{}, errSheetMapping
	}
	out.Mapped = true
	return out, nil
}

// The first record sets the required width even for headerless input.
// Without explicit positions, keep the original strict named-column mode.
func (layout *sheetLayout) bind(first []string) error {
	layout.Width = len(first)
	if layout.Mapped {
		if layout.Width > maxSheetColumns || max(layout.Front, layout.Back, layout.Topic) > layout.Width {
			return errSheetMapping
		}
		return nil
	}
	if layout.Width < 2 || layout.Width > 3 {
		return errSheetColumns
	}
	for i, name := range first {
		var position *int
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "front":
			position = &layout.Front
		case "back":
			position = &layout.Back
		case "topic":
			position = &layout.Topic
		default:
			return errSheetColumns
		}
		if *position != 0 {
			return errSheetColumns
		}
		*position = i + 1
	}
	if layout.Front == 0 || layout.Back == 0 {
		return errSheetColumns
	}
	return nil
}

func (layout sheetLayout) card(record []string) cardText {
	// encoding/csv can back all fields with the same string. Retaining a
	// short question must not retain unrelated private columns in the cache.
	text := func(column int) string {
		if column == 0 {
			return ""
		}
		return strings.Clone(strings.TrimSpace(record[column-1]))
	}
	return cardText{Front: text(layout.Front), Back: text(layout.Back),
		Topic: strings.Join(strings.Fields(text(layout.Topic)), " ")}
}

func (in *sheetInput) readRecords(table, format string) error {
	r := csv.NewReader(strings.NewReader(strings.TrimPrefix(table, "\ufeff")))
	if format == "tsv" {
		r.Comma = '\t'
	}
	r.FieldsPerRecord = -1
	r.ReuseRecord = true
	first := true
	for {
		record, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || len(in.rows) >= maxSheetRows {
			return errSheetParse
		}
		if first {
			first = false
			if err := in.layout.bind(record); err != nil {
				return err
			}
			if in.layout.Header {
				continue
			}
		}
		line, _ := r.FieldPos(0)
		row := sheetRow{Row: len(in.rows) + 1, Line: line, Status: "wrong_columns"}
		if len(record) == in.layout.Width {
			card := in.layout.card(record)
			row.Status = sheetCardStatus(card)
			if row.Status == "ready" {
				in.cards[row.Row] = card
			}
		}
		in.rows = append(in.rows, row)
	}
	if len(in.rows) == 0 {
		return errSheetParse
	}
	in.groupQuestions()
	return nil
}
