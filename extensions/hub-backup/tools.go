//persona:layer library
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	ToolStatus    = "hubbackup_status"
	ToolSnapshots = "hubbackup_snapshots"

	defaultSnapshotLimit    = 10
	maxSnapshotLimit        = 50
	maxToolArgsBytes        = 4096
	maxStatusProblemsShown  = 20
	maxStatusDatabasesShown = 10
	maxToolDetailRunes      = 240
)

func hubbackupTools() []wire.ConnectorTool {
	statusSchema, _ := json.Marshal(map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"properties": map[string]any{
			"include_problems": map[string]any{
				"type":        "boolean",
				"default":     true,
				"description": "Include redacted problem details and remediation hints (default true).",
			},
		},
	})
	snapshotsSchema, _ := json.Marshal(map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"properties": map[string]any{
			"limit": map[string]any{
				"type":        "integer",
				"minimum":     1,
				"maximum":     maxSnapshotLimit,
				"default":     defaultSnapshotLimit,
				"description": "Maximum number of snapshots to return, from 1 to 50 (default 10).",
			},
		},
	})
	return []wire.ConnectorTool{
		{
			Name: ToolStatus,
			Description: "Read-only Persona Hub backup health check. Returns execution mode, overall health " +
				"(healthy, stale, degraded, failed, unconfigured), last run and last success time in UTC with relative age, " +
				"stale-threshold margin, database backup status, file snapshot status, off-site sync configuration and " +
				"latest result, and redacted problems with remediation hints. Host paths, SSH hosts, usernames, ports, " +
				"DSNs and tokens are never returned. Optional include_problems (boolean, default true).",
			InputSchema: statusSchema,
		},
		{
			Name: ToolSnapshots,
			Description: "List recent local Persona Hub backup snapshots from the configured backup directory, newest " +
				"first, read-only. Each entry has a sanitized basename id, kind (db_daily, db_weekly, files_daily, " +
				"snapshot), creation time in UTC, bounded size, and latest/verified markers. Symlinks are never followed " +
				"and host paths are never returned. Optional limit (integer 1 to 50, default 10).",
			InputSchema: snapshotsSchema,
		},
	}
}

func (s *service) connToolsList(ctx context.Context, _ wire.ConnectorParams) (wire.ConnectorTools, error) {
	if err := ctx.Err(); err != nil {
		return wire.ConnectorTools{}, err
	}
	return wire.ConnectorTools{Tools: hubbackupTools()}, nil
}

func (s *service) connToolsCall(ctx context.Context, p wire.ConnectorCallParams) (wire.ConnectorCallResult, error) {
	if err := ctx.Err(); err != nil {
		return wire.ConnectorCallResult{}, err
	}
	switch p.Name {
	case ToolStatus:
		opts, err := parseStatusToolArgs(p.Args)
		if err != nil {
			return wire.ConnectorCallResult{}, invalidToolParams(err)
		}
		text := s.toolStatusText(s.currentConfig(), opts)
		if err := ctx.Err(); err != nil {
			return wire.ConnectorCallResult{}, err
		}
		return wire.ConnectorCallResult{Text: text}, nil
	case ToolSnapshots:
		opts, err := parseSnapshotsToolArgs(p.Args)
		if err != nil {
			return wire.ConnectorCallResult{}, invalidToolParams(err)
		}
		text := s.toolSnapshotsText(s.currentConfig(), opts.Limit)
		if err := ctx.Err(); err != nil {
			return wire.ConnectorCallResult{}, err
		}
		return wire.ConnectorCallResult{Text: text}, nil
	default:
		return wire.ConnectorCallResult{}, &ext.Error{
			Code:    wire.ErrorCodeUnknownMethod,
			Message: "unknown tool",
		}
	}
}

func invalidToolParams(err error) error {
	return &ext.Error{Code: "invalid_params", Message: err.Error()}
}

type statusToolArgs struct {
	IncludeProblems bool
}

type snapshotsToolArgs struct {
	Limit int
}

func decodeStrictArgs(raw json.RawMessage) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return map[string]json.RawMessage{}, nil
	}
	if len(trimmed) > maxToolArgsBytes {
		return nil, errors.New("invalid arguments: payload is too large")
	}
	if !utf8.Valid(trimmed) {
		return nil, errors.New("invalid arguments: invalid UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil {
		return nil, errors.New("invalid arguments: expected a JSON object")
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, errors.New("invalid arguments: expected a JSON object")
	}
	obj := make(map[string]json.RawMessage)
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, errors.New("invalid arguments: malformed JSON object")
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, errors.New("invalid arguments: malformed JSON object")
		}
		if _, dup := obj[key]; dup {
			return nil, errors.New("invalid arguments: duplicate parameter")
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, errors.New("invalid arguments: malformed JSON value")
		}
		obj[key] = value
	}
	endTok, err := dec.Token()
	if err != nil {
		return nil, errors.New("invalid arguments: malformed JSON object")
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return nil, errors.New("invalid arguments: malformed JSON object")
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, errors.New("invalid arguments: trailing data after JSON object")
	}
	return obj, nil
}

func parseStrictBool(raw json.RawMessage, name string) (bool, error) {
	t := bytes.TrimSpace(raw)
	switch string(t) {
	case "true":
		return true, nil
	case "false":
		return false, nil
	default:
		return false, fmt.Errorf("%s must be a boolean", name)
	}
}

func parseStrictInt(raw json.RawMessage, name string) (int, error) {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || len(t) > 18 {
		return 0, fmt.Errorf("%s must be an integer", name)
	}
	for i, b := range t {
		if i == 0 && b == '-' {
			continue
		}
		if b < '0' || b > '9' {
			return 0, fmt.Errorf("%s must be an integer", name)
		}
	}
	n, err := strconv.Atoi(string(t))
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer", name)
	}
	return n, nil
}

func parseStatusToolArgs(raw json.RawMessage) (statusToolArgs, error) {
	obj, err := decodeStrictArgs(raw)
	if err != nil {
		return statusToolArgs{}, err
	}
	opts := statusToolArgs{IncludeProblems: true}
	for key, value := range obj {
		switch key {
		case "include_problems":
			b, err := parseStrictBool(value, "include_problems")
			if err != nil {
				return statusToolArgs{}, err
			}
			opts.IncludeProblems = b
		default:
			return statusToolArgs{}, errors.New("invalid arguments: unknown parameter")
		}
	}
	return opts, nil
}

func parseSnapshotsToolArgs(raw json.RawMessage) (snapshotsToolArgs, error) {
	obj, err := decodeStrictArgs(raw)
	if err != nil {
		return snapshotsToolArgs{}, err
	}
	opts := snapshotsToolArgs{Limit: defaultSnapshotLimit}
	for key, value := range obj {
		switch key {
		case "limit":
			n, err := parseStrictInt(value, "limit")
			if err != nil {
				return snapshotsToolArgs{}, err
			}
			if n < 1 || n > maxSnapshotLimit {
				return snapshotsToolArgs{}, errors.New("limit must be between 1 and 50")
			}
			opts.Limit = n
		default:
			return snapshotsToolArgs{}, errors.New("invalid arguments: unknown parameter")
		}
	}
	return opts, nil
}

func (s *service) toolStatusText(cfg Config, opts statusToolArgs) string {
	report := s.evaluate(cfg)
	words := wordsFor(s.currentLocale())
	sep := words.text("list_sep")

	var b strings.Builder
	b.WriteString(words.text("tool_status_title"))
	b.WriteByte('\n')
	writeField := func(labelKey, value string) {
		fmt.Fprintf(&b, "%s: %s\n", words.text(labelKey), value)
	}

	writeField("tool_field_health", fmt.Sprintf("%s (%s)", string(report.Health), healthLabel(words, report.Health)))
	switch cfg.Mode {
	case ModeExternal:
		writeField("tool_field_mode", words.text("tool_mode_external"))
	default:
		writeField("tool_field_mode", words.text("tool_mode_builtin"))
	}
	writeField("tool_field_last_run", formatToolTime(words, report.LastRun, report.EvaluatedAt, "tool_never_run"))
	writeField("tool_field_last_success", formatToolTime(words, report.LastSuccess, report.EvaluatedAt, "never"))
	writeField("tool_field_stale_threshold", formatStaleMargin(words, report, cfg.StaleAfterHours))

	dbStatus := toolReplicationStatus(words, report.LocalState)
	if len(report.Databases) > 0 {
		dbStatus += sep + words.format("tool_db_count", "{n}", strconv.Itoa(len(report.Databases)))
	}
	writeField("tool_field_db_backup", dbStatus)
	for i, d := range report.Databases {
		if i >= maxStatusDatabasesShown {
			fmt.Fprintf(&b, "- %s\n", words.format("tool_items_more", "{n}", strconv.Itoa(len(report.Databases)-i)))
			break
		}
		name := truncateRunes(RedactToolTextForConfig(d.Name, cfg), 64)
		detail := words.format(
			"db_row_detail",
			"{size}", formatBytes(d.SizeBytes),
			"{toc}", strconv.Itoa(d.TOCEntries),
		)
		fmt.Fprintf(&b, "- %s: %s\n", name, detail)
	}

	fsStatus := toolReplicationStatus(words, report.LocalState)
	if report.LocalCounts != nil {
		fsStatus += sep + formatCountsSanitized(words, *report.LocalCounts, cfg)
	}
	writeField("tool_field_file_snapshots", fsStatus)

	if report.SnapshotID != "" {
		writeField("tool_field_snapshot", truncateRunes(RedactToolTextForConfig(report.SnapshotID, cfg), 80))
	}
	if report.DurationSec > 0 {
		writeField("tool_field_duration", formatDuration(report.DurationSec))
	}

	remoteConfigured := (cfg.Mode == ModeBuiltin && cfg.Builtin.Remote.Enabled()) ||
		report.RemoteState != ReplicationNotConfigured || reportHasCommand(report.Commands, "copy-offsite")
	remote := words.text("tool_remote_not_configured")
	if remoteConfigured {
		switch report.RemoteState {
		case ReplicationOK:
			remote = words.text("tool_remote_ok")
		case ReplicationFailed:
			remote = words.text("tool_remote_failed")
		default:
			remote = words.text("tool_remote_pending")
		}
		if report.RemoteCounts != nil {
			remote += sep + formatCountsSanitized(words, *report.RemoteCounts, cfg)
		}
		if report.RemoteSec > 0 {
			remote += sep + formatDuration(report.RemoteSec)
		}
	}
	writeField("tool_field_remote", remote)

	if opts.IncludeProblems {
		if len(report.Problems) == 0 {
			writeField("tool_field_problems", words.text("tool_problems_none"))
		} else {
			b.WriteString(words.text("tool_field_problems"))
			b.WriteString(":\n")
			for i, p := range report.Problems {
				if i >= maxStatusProblemsShown {
					fmt.Fprintf(&b, "- %s\n", words.format("tool_items_more", "{n}", strconv.Itoa(len(report.Problems)-i)))
					break
				}
				detail := redactToolDetail(p.Detail, cfg)
				if p.Command != "" {
					cmd := truncateRunes(RedactToolTextForConfig(p.Command, cfg), 64)
					fmt.Fprintf(&b, "- [%s] %s: %s\n", string(p.Code), cmd, detail)
				} else {
					fmt.Fprintf(&b, "- [%s] %s\n", string(p.Code), detail)
				}
			}
		}
		hints := statusHints(words, report, cfg)
		if len(hints) > 0 {
			b.WriteString(words.text("tool_field_guidance"))
			b.WriteString(":\n")
			for _, h := range hints {
				fmt.Fprintf(&b, "- %s\n", h)
			}
		}
	}

	return strings.TrimSpace(b.String())
}

func statusHints(words copyTable, report BackupReport, cfg Config) []string {
	var hints []string
	add := func(s string) {
		if s != "" && !slices.Contains(hints, s) {
			hints = append(hints, s)
		}
	}
	if report.SandboxHint {
		add(words.text("tool_hint_sandbox"))
	}
	switch report.Health {
	case HealthUnconfigured:
		if cfg.Mode == ModeExternal {
			add(words.text("tool_hint_unconfigured_external"))
		} else {
			add(words.text("tool_hint_unconfigured_builtin"))
		}
	case HealthFailed:
		add(words.text("tool_hint_failed"))
	case HealthStale:
		add(words.text("tool_hint_stale"))
	case HealthDegraded:
		add(words.text("tool_hint_degraded"))
	case HealthHealthy:
		add(words.text("tool_hint_healthy"))
	}
	return hints
}

func reportHasCommand(cmds []CommandSummary, name string) bool {
	for _, c := range cmds {
		if c.Name == name {
			return true
		}
	}
	return false
}

func toolReplicationStatus(words copyTable, state ReplicationState) string {
	switch state {
	case ReplicationOK:
		return words.text("tool_status_ok")
	case ReplicationFailed:
		return words.text("tool_status_failed")
	default:
		return words.text("tool_status_not_recorded")
	}
}

func formatToolTime(words copyTable, ts *time.Time, now time.Time, neverKey string) string {
	if ts == nil {
		return words.text(neverKey)
	}
	return ts.UTC().Format(time.RFC3339) + " (" + formatAge(words, ts, now) + ")"
}

func formatStaleMargin(words copyTable, report BackupReport, limitHours int) string {
	limit := strconv.Itoa(limitHours)
	if report.LastSuccess == nil {
		return words.format("tool_stale_unknown", "{limit}", limit)
	}
	age := report.EvaluatedAt.Sub(*report.LastSuccess).Hours()
	if age < 0 {
		age = 0
	}
	remaining := float64(limitHours) - age
	if remaining >= 0 {
		return words.format(
			"tool_stale_ok",
			"{limit}", limit,
			"{remaining}", strconv.FormatFloat(remaining, 'f', 1, 64),
		)
	}
	return words.format(
		"tool_stale_overdue",
		"{limit}", limit,
		"{overdue}", strconv.FormatFloat(-remaining, 'f', 1, 64),
	)
}

func redactToolDetail(s string, cfg Config) string {
	return truncateRunes(RedactToolTextForConfig(s, cfg), maxToolDetailRunes)
}

func formatCountsSanitized(words copyTable, c SnapshotCounts, cfg Config) string {
	c.TotalDisk = RedactToolTextForConfig(c.TotalDisk, cfg)
	return formatCounts(words, c)
}

func (s *service) toolSnapshotsText(cfg Config, limit int) string {
	words := wordsFor(s.currentLocale())
	sep := words.text("list_sep")
	list := scanSnapshots(cfg, limit)
	if list.State != SnapshotStateOK {
		return words.text(snapshotStateMessageKey(list.State))
	}
	if len(list.Entries) == 0 {
		if list.ScanTruncated {
			return words.format("tool_snapshots_scan_capped", "{n}", strconv.Itoa(maxSnapshotScanEntries))
		}
		return words.text("tool_snapshots_empty")
	}
	var b strings.Builder
	b.WriteString(words.text("tool_snapshots_title"))
	b.WriteByte('\n')
	b.WriteString(words.format(
		"tool_snapshots_summary",
		"{shown}", strconv.Itoa(len(list.Entries)),
		"{total}", strconv.Itoa(list.Total),
	))
	b.WriteByte('\n')
	for _, e := range list.Entries {
		fmt.Fprintf(&b, "- %s%s%s%s%s%s%s%s%s\n",
			truncateRunes(RedactToolTextForConfig(e.ID, cfg), 80), sep,
			snapshotKindLabel(words, e.Kind), sep,
			e.CreatedAt.UTC().Format(time.RFC3339), sep,
			snapshotSizeText(words, e), sep,
			snapshotMarkersText(words, e),
		)
	}
	if list.ScanTruncated {
		b.WriteString(words.format("tool_snapshots_scan_capped", "{n}", strconv.Itoa(maxSnapshotScanEntries)))
		b.WriteByte('\n')
	}
	return strings.TrimSpace(b.String())
}

func snapshotStateMessageKey(state SnapshotListState) string {
	switch state {
	case SnapshotStateExternal:
		return "tool_snapshots_external"
	case SnapshotStateNotConfigured:
		return "tool_snapshots_unconfigured"
	case SnapshotStateSandboxBlocked:
		return "tool_snapshots_sandbox"
	case SnapshotStateUnreadable:
		return "tool_snapshots_unreadable"
	default:
		return "tool_snapshots_empty"
	}
}

func snapshotKindLabel(words copyTable, kind SnapshotKind) string {
	switch kind {
	case SnapshotKindDBDaily:
		return words.text("snap_kind_db_daily")
	case SnapshotKindDBWeekly:
		return words.text("snap_kind_db_weekly")
	case SnapshotKindFilesDaily:
		return words.text("snap_kind_files_daily")
	default:
		return words.text("snap_kind_root")
	}
}

func snapshotSizeText(words copyTable, e SnapshotEntry) string {
	size := formatBytes(e.SizeBytes)
	if e.SizePartial {
		return words.format("tool_size_at_least", "{size}", size)
	}
	return size
}

func snapshotMarkersText(words copyTable, e SnapshotEntry) string {
	sep := words.text("list_sep")
	parts := make([]string, 0, 2)
	if e.Latest {
		parts = append(parts, words.text("tool_marker_latest"))
	}
	if e.Verified {
		parts = append(parts, words.text("tool_marker_verified"))
	} else {
		parts = append(parts, words.text("tool_marker_unverified"))
	}
	return strings.Join(parts, sep)
}
