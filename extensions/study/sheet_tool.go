package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

const (
	sheetPreviewTool = "study_preview_table"
	sheetSaveAction  = "study_save_table_drafts"
)

func sheetPreviewDefinition() tool {
	return tool{Name: sheetPreviewTool,
		Description: "Check a learner-supplied CSV or TSV table of questions and answers without saving any cards. Supply the actual text, never a path. Use front and back headers, or supply explicit column positions. Set header=false only for headerless data. The first data record is row 1. Report rejected and conflicting rows in the learner's language. A preview is temporary. Save selected ready rows only after the learner agrees.",
		InputSchema: obj([]string{"title", "format", "table"}, map[string]any{
			"columns":  sheetColumnSchema(),
			"header":   map[string]any{"type": "boolean", "description": "Defaults to true. Set false with an explicit mapping to keep the first row as data."},
			"title":    map[string]any{"type": "string", "minLength": 1, "maxLength": maxTopic, "description": "Short source label and fallback topic for blank topic cells"},
			"format":   map[string]any{"type": "string", "enum": []string{"csv", "tsv"}},
			"table":    map[string]any{"type": "string", "minLength": 1, "maxLength": maxSheetBytes, "description": "Up to 100 data rows and 64 KiB in UTF-8, including the header. Preserve quoted fields."},
			"language": map[string]any{"type": "string", "enum": []string{"en", "zh-Hans", "ja"}, "description": "Language of the approval summary and receipt. Defaults to English."},
		})}
}

func sheetSaveDefinition() tool {
	return tool{Name: sheetSaveAction,
		Description: "Add only the explicitly selected ready data rows from study_preview_table to pending drafts. Use the returned preview once, within 15 minutes. Do not send the original text again. The learner still chooses what to keep in Study.",
		InputSchema: obj([]string{"preview", "rows"}, map[string]any{
			"preview": map[string]any{"type": "string", "pattern": "^[a-f0-9]{32}$", "description": "Exact preview identifier from the table check"},
			"rows": map[string]any{"type": "array", "minItems": 1, "maxItems": maxSheetRows, "uniqueItems": true,
				"items": map[string]any{"type": "integer", "minimum": 1, "maximum": maxSheetRows}, "description": "Ready record numbers, never physical line numbers"},
		})}
}

//go:embed sheet_messages.json
var sheetMessageData []byte

type sheetCopy struct {
	Columns    string `json:"columns"`
	Topic      string `json:"topic"`
	SkipHeader string `json:"skip_header"`
	DataFirst  string `json:"data_first"`
	Approval   string `json:"approval"`
	Saved      string `json:"saved"`
}

var sheetMessages = func() map[string]sheetCopy {
	var messages map[string]sheetCopy
	if err := json.Unmarshal(sheetMessageData, &messages); err != nil {
		panic(err)
	}
	return messages
}()

// Selection numbers are sorted and unique. Consecutive ranges keep an
// exact approval summary short enough to read on a phone.
func sheetApproval(batch sheetBatch, rows []int) string {
	var ranges []string
	for i := 0; i < len(rows); {
		end := i
		for end+1 < len(rows) && rows[end+1] == rows[end]+1 {
			end++
		}
		label := strconv.Itoa(rows[i])
		if i != end {
			label += "–" + strconv.Itoa(rows[end])
		}
		ranges = append(ranges, label)
		i = end + 1
	}
	labels := sheetMessages[batch.language]
	summary := fmt.Sprintf(labels.Approval, len(rows), batch.source.Title, strings.Join(ranges, ", "))
	layout := batch.layout
	if !layout.Mapped {
		return summary
	}
	parts := []string{summary, fmt.Sprintf(labels.Columns, layout.Front, layout.Back)}
	if layout.Topic != 0 {
		parts = append(parts, fmt.Sprintf(labels.Topic, layout.Topic))
	}
	if layout.Header {
		parts = append(parts, labels.SkipHeader)
	} else {
		parts = append(parts, labels.DataFirst)
	}
	return strings.Join(parts, " ")
}

func sheetSaved(batch sheetBatch) string {
	return fmt.Sprintf(sheetMessages[batch.language].Saved, len(batch.cards))
}
