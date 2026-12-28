package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"
)

var errExportArgs = errors.New("choose csv, tsv or markdown; an optional topic up to 120 characters; status all, due, weak, shaky, solid, new or drafts; include_schedule true or false; limit 1 to 200")

func exportDefinition() tool {
	return tool{Name: exportTool,
		Description: "Export the learner's Study cards or pending drafts as a read-only backup or migration table in CSV, TSV or Markdown. Choose status all, due, weak, shaky, solid, new or drafts; filter by exact knowledge point topic ignoring case; limit 1 to 200 (default 100). include_schedule adds mastery status, review count, lapse count and next review UTC date columns. Cells are guarded against spreadsheet formulas. Output is capped at 28 KiB and its header and footer state the format, filter, exported and matched counts and whether it was truncated. Only the exact # study_export header line, # end study_export footer line and their Markdown HTML comment counterparts (<!-- study_export ... --> and <!-- end study_export ... -->) are export metadata that may be removed; never delete other lines that start with # because card text may start with a Markdown heading. No writes, network calls or card changes.",
		InputSchema: obj(nil, map[string]any{
			"format":           map[string]any{"type": "string", "enum": []string{"csv", "tsv", "markdown"}, "description": "Export format. Defaults to csv."},
			"topic":            map[string]any{"type": "string", "maxLength": maxExportTopic, "description": "Optional exact knowledge point name, matched ignoring case. Control characters and BiDi marks are removed."},
			"status":           map[string]any{"type": "string", "enum": exportStatuses, "description": "Default all. due lists cards due now; weak, shaky and solid filter by mastery score; new means not studied yet; drafts exports pending drafts."},
			"include_schedule": map[string]any{"type": "boolean", "description": "Add status, reviews, lapses and due_utc columns. Defaults to false."},
			"limit":            map[string]any{"type": "integer", "minimum": 1, "maximum": maxExportLimit, "description": "Most cards to export, 1 to 200. Defaults to 100."},
		})}
}

//go:embed export_messages.json
var exportMessageData []byte

type exportCopy struct {
	Title         string `json:"title"`
	EntryTitle    string `json:"entry_title"`
	EntrySubtitle string `json:"entry_subtitle"`
	Format        string `json:"format"`
	Status        string `json:"status"`
	FormatCSV     string `json:"format_csv"`
	FormatTSV     string `json:"format_tsv"`
	FormatMD      string `json:"format_markdown"`
	StatusAll     string `json:"status_all"`
	StatusDue     string `json:"status_due"`
	StatusWeak    string `json:"status_weak"`
	StatusDrafts  string `json:"status_drafts"`
	Current       string `json:"current"`
	Count         string `json:"count"`
	PreviewHint   string `json:"preview_hint"`
	Truncated     string `json:"truncated"`
	TruncatedNone string `json:"truncated_none"`
	Empty         string `json:"empty"`
	EmptyDetail   string `json:"empty_detail"`
	Back          string `json:"back"`
}

var exportMessages = func() map[string]exportCopy {
	var messages map[string]exportCopy
	if err := json.Unmarshal(exportMessageData, &messages); err != nil {
		panic(err)
	}
	return messages
}()

func exportTextsFor(locale string) exportCopy {
	loc := strings.ToLower(strings.TrimSpace(locale))
	if loc == "" {
		return exportMessages["zh-Hans"]
	}
	base, _, _ := strings.Cut(loc, "-")
	if b, _, ok := strings.Cut(base, "_"); ok {
		base = b
	}
	switch base {
	case "zh":
		return exportMessages["zh-Hans"]
	case "en":
		return exportMessages["en"]
	case "ja":
		return exportMessages["ja"]
	}
	return exportMessages["en"]
}

func readExportQuery(raw json.RawMessage) (exportQuery, error) {
	q := exportQuery{format: "csv", status: "all", limit: defaultExportLimit}
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	fields, err := studyFields(raw, 4096, errExportArgs, "format", "topic", "status", "include_schedule", "limit")
	if err != nil {
		return exportQuery{}, err
	}
	for name, dest := range map[string]any{
		"format":           &q.format,
		"topic":            &q.topic,
		"status":           &q.status,
		"include_schedule": &q.includeSchedule,
		"limit":            &q.limit,
	} {
		if fields[name] != nil && json.Unmarshal(fields[name], dest) != nil {
			return exportQuery{}, errExportArgs
		}
	}
	if !validExportFormat(q.format) || !validExportStatus(q.status) || q.limit < 1 || q.limit > maxExportLimit {
		return exportQuery{}, errExportArgs
	}
	if fields["topic"] != nil {
		if utf8.RuneCountInString(q.topic) > maxExportTopic {
			return exportQuery{}, errExportArgs
		}
		q.topic = cleanExportTopic(q.topic)
		if q.topic == "" || strings.ContainsRune(q.topic, utf8.RuneError) {
			return exportQuery{}, errExportArgs
		}
	}
	return q, nil
}

// export handles study_export: it reads a snapshot under the lock and formats
// outside it. It never writes state, calls the hub or touches the network.
func (a *app) export(ctx context.Context, raw json.RawMessage) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	q, err := readExportQuery(raw)
	if err != nil {
		return "", err
	}
	a.mu.Lock()
	entries, total := collectExport(a.st, a.sched, a.now(), a.loc, a.cfg.NewPerDay, q)
	a.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if total == 0 {
		return exportEmptyText(q), nil
	}
	text, _, _ := buildExport(q, entries, total, maxExportBytes)
	return text, nil
}
