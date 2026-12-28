package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func newToolTestService(now time.Time, readFn func(path string, maxBytes int64) ([]byte, error)) *service {
	if readFn == nil {
		readFn = func(string, int64) ([]byte, error) { return nil, os.ErrNotExist }
	}
	return newService(deps{
		now:       func() time.Time { return now },
		homeDir:   func() (string, error) { return "/home/tester", nil },
		readFile:  readFn,
		readTail:  readTailLines,
		triggerer: &fakeRunner{result: TriggerResult{Outcome: TriggerStarted}},
		cmdExec:   &fakeCmdExec{},
	})
}

func statusErrorCode(t *testing.T, err error) string {
	t.Helper()
	var e *ext.Error
	if !errors.As(err, &e) {
		t.Fatalf("expected *ext.Error, got %T %v", err, err)
	}
	return e.Code
}

func TestConnectorToolsListDeclaresReadOnlyTools(t *testing.T) {
	svc := newToolTestService(time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC), nil)
	res, err := svc.connToolsList(context.Background(), wire.ConnectorParams{Contribution: ConnectorID})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tools) != 2 {
		t.Fatalf("expected 2 read tools, got %d", len(res.Tools))
	}
	wantNames := map[string]bool{ToolStatus: false, ToolSnapshots: false}
	for _, tool := range res.Tools {
		if _, ok := wantNames[tool.Name]; !ok {
			t.Fatalf("unexpected tool name %q", tool.Name)
		}
		wantNames[tool.Name] = true
		if !strings.HasPrefix(tool.Name, ConnectorID+"_") {
			t.Fatalf("tool %q must start with %s_", tool.Name, ConnectorID)
		}
		if strings.TrimSpace(tool.Description) == "" {
			t.Fatalf("tool %q has empty description", tool.Name)
		}
		var schema map[string]any
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Fatalf("tool %q input_schema invalid JSON: %v", tool.Name, err)
		}
		if schema["type"] != "object" || schema["additionalProperties"] != false {
			t.Fatalf("tool %q schema must be a closed object: %v", tool.Name, schema)
		}
		props, _ := schema["properties"].(map[string]any)
		switch tool.Name {
		case ToolStatus:
			prop, ok := props["include_problems"].(map[string]any)
			if !ok || prop["type"] != "boolean" || prop["default"] != true {
				t.Fatalf("status schema include_problems wrong: %v", props)
			}
		case ToolSnapshots:
			prop, ok := props["limit"].(map[string]any)
			if !ok || prop["type"] != "integer" || prop["minimum"] != float64(1) || prop["maximum"] != float64(50) || prop["default"] != float64(10) {
				t.Fatalf("snapshots schema limit wrong: %v", props)
			}
		}
	}
	for name, seen := range wantNames {
		if !seen {
			t.Fatalf("missing tool %q", name)
		}
	}

	handler := svc.connectorHandler()
	got, err := handler(context.Background(), "tools.list", json.RawMessage(`{"contribution":"hubbackup"}`))
	if err != nil {
		t.Fatalf("handler tools.list failed: %v", err)
	}
	if tools, ok := got.(wire.ConnectorTools); !ok || len(tools.Tools) != 2 {
		t.Fatalf("handler tools.list returned %#v", got)
	}
	if _, err := handler(context.Background(), "tools.list", json.RawMessage(`{"contribution":"other"}`)); statusErrorCode(t, err) != wire.ErrorCodeNoContribution {
		t.Fatalf("wrong contribution error = %v", err)
	}
	if _, err := handler(context.Background(), "tools.nope", json.RawMessage(`{"contribution":"hubbackup"}`)); statusErrorCode(t, err) != wire.ErrorCodeUnknownMethod {
		t.Fatalf("unknown method error = %v", err)
	}
}

func TestConnectorConformanceChecksReadTools(t *testing.T) {
	dir := t.TempDir()
	prog := programWithDeps(deps{
		now:       func() time.Time { return time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC) },
		homeDir:   func() (string, error) { return dir, nil },
		readFile:  readBoundedFile,
		readTail:  readTailLines,
		triggerer: &fakeRunner{result: TriggerResult{Outcome: TriggerStarted}},
		cmdExec:   &fakeCmdExec{},
	})
	exttest.CheckConnectors(t, manifest, exttest.Serve(t, prog))
}

func TestStatusToolHealthStates(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	t.Run("healthy_builtin", func(t *testing.T) {
		raw := []byte(`{
			"snapshot": "2026-12-28T033000+0800",
			"week": "2026-W53",
			"started_at": "2026-12-28T03:30:00+08:00",
			"local_ok": true,
			"remote_ok": true,
			"error": null,
			"duration_sec": 55.3,
			"db": [
				{"db_name": "persona", "size_bytes": 1922326, "toc_entries": 504},
				{"db_name": "persona_manager", "size_bytes": 217538668, "toc_entries": 1568}
			],
			"local_counts": {"db_daily": 2, "db_weekly": 1, "files_daily": 2, "total_disk": "7.2G"},
			"remote": {"duration_sec": 7.8, "remote_db_daily": "2", "remote_db_weekly": "1", "remote_files_daily": "2", "remote_total_du": "7.2G"}
		}`)
		remote, err := ParseRemoteTarget("backup-host", "backups/hub-data")
		if err != nil {
			t.Fatal(err)
		}
		cfg := Config{
			Mode:            ModeBuiltin,
			StatusFile:      "/home/tester/backups/hub-data/status.json",
			LogFile:         "/home/tester/backups/hub-data/backup.log",
			StaleAfterHours: 36,
			AlertOnDegraded: true,
			Builtin: BuiltinConfig{
				PersonaHome: "/home/tester/.persona",
				BackupDir:   "/home/tester/backups/hub-data",
				Remote:      remote,
			},
		}
		svc := newToolTestService(now, func(string, int64) ([]byte, error) { return raw, nil })
		svc.config.Store(&cfg)
		text := svc.toolStatusText(cfg, statusToolArgs{IncludeProblems: true})
		for _, want := range []string{
			"Persona Hub backup check",
			"Health: healthy (Healthy)",
			"Mode: builtin (built-in)",
			"2026-12-27T19:30:00Z (16h ago)",
			"36h limit · 19.5h remaining",
			"Database backup: ok · 2 database(s)",
			"- persona: 1.83 MiB · 504 TOC entries",
			"File snapshots: ok · DB daily 2 · weekly 1 · files 2 · disk 7.2G",
			"Off-site sync: configured · last result: ok",
			"Problems: none",
			"No action needed.",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("status output missing %q:\n%s", want, text)
			}
		}
		for _, leak := range []string{"/home/tester", "backup-host", "backups/hub-data"} {
			if strings.Contains(text, leak) {
				t.Errorf("status output leaked %q:\n%s", leak, text)
			}
		}
	})

	t.Run("stale", func(t *testing.T) {
		raw := []byte(`{"snapshot":"2026-12-20T033000+0800","started_at":"2026-12-20T03:30:00+08:00","local_ok":true,"remote_ok":true}`)
		cfg := Config{Mode: ModeBuiltin, StatusFile: "/home/tester/status.json", StaleAfterHours: 36, Builtin: BuiltinConfig{BackupDir: "/home/tester/backups"}}
		svc := newToolTestService(now, func(string, int64) ([]byte, error) { return raw, nil })
		text := svc.toolStatusText(cfg, statusToolArgs{IncludeProblems: true})
		for _, want := range []string{"Health: stale (Stale)", "36h limit · overdue by", "[stale_backup]", "Run a backup from the extension page"} {
			if !strings.Contains(text, want) {
				t.Errorf("stale output missing %q:\n%s", want, text)
			}
		}
	})

	t.Run("degraded_redacts_remote_and_paths", func(t *testing.T) {
		raw := []byte(`{
			"snapshot":"2026-12-28T033000+0800",
			"started_at":"2026-12-28T03:30:00+08:00",
			"local_ok":true,
			"remote_ok":false,
			"error":"remote_sync: ssh alice@backup.example.com:22 failed key /home/alice/.ssh/id_rsa password=topsecret"
		}`)
		remote, err := ParseRemoteTarget("alice@backup.example.com", "backups/hub")
		if err != nil {
			t.Fatal(err)
		}
		cfg := Config{
			Mode:            ModeBuiltin,
			StatusFile:      "/home/alice/backups/status.json",
			StaleAfterHours: 36,
			AlertOnDegraded: true,
			Builtin:         BuiltinConfig{BackupDir: "/home/alice/backups", Remote: remote},
		}
		svc := newToolTestService(now, func(string, int64) ([]byte, error) { return raw, nil })
		text := svc.toolStatusText(cfg, statusToolArgs{IncludeProblems: true})
		for _, want := range []string{
			"Health: degraded (Off-site degraded)",
			"Off-site sync: configured · last result: failed",
			"[remote_failed]",
			"Local backup succeeded but off-site sync failed",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("degraded output missing %q:\n%s", want, text)
			}
		}
		for _, leak := range []string{"alice", "backup.example.com", "/home/alice", "topsecret", "id_rsa"} {
			if strings.Contains(text, leak) {
				t.Errorf("degraded output leaked %q:\n%s", leak, text)
			}
		}
	})

	t.Run("failed_redacts_dsn_and_password", func(t *testing.T) {
		raw := []byte(`{
			"snapshot":"2026-12-28T110000+0000",
			"started_at":"2026-12-28T11:00:00Z",
			"last_success_at":"2026-12-27T11:00:00Z",
			"local_ok":false,
			"error":"pg_dump failed postgres://pguser:s3cr3t@127.0.0.1:5432/persona password=topsecret"
		}`)
		cfg := Config{Mode: ModeBuiltin, StatusFile: "/home/tester/status.json", StaleAfterHours: 36, Builtin: BuiltinConfig{BackupDir: "/home/tester/backups"}}
		svc := newToolTestService(now, func(string, int64) ([]byte, error) { return raw, nil })
		text := svc.toolStatusText(cfg, statusToolArgs{IncludeProblems: true})
		for _, want := range []string{"Health: failed (Failed)", "[local_failed]", "Open the extension page and check the redacted backup log"} {
			if !strings.Contains(text, want) {
				t.Errorf("failed output missing %q:\n%s", want, text)
			}
		}
		for _, leak := range []string{"pguser", "s3cr3t", "127.0.0.1", "topsecret"} {
			if strings.Contains(text, leak) {
				t.Errorf("failed output leaked %q:\n%s", leak, text)
			}
		}
	})

	t.Run("unconfigured_builtin", func(t *testing.T) {
		cfg := Config{Mode: ModeBuiltin, StatusFile: "/home/tester/backups/status.json", StaleAfterHours: 36, Builtin: BuiltinConfig{BackupDir: "/home/tester/backups"}}
		svc := newToolTestService(now, nil)
		text := svc.toolStatusText(cfg, statusToolArgs{IncludeProblems: true})
		for _, want := range []string{
			"Health: unconfigured (Not configured)",
			"Last success: Never",
			"36h limit · no successful backup yet",
			"[status_missing]",
			"Disable the extension sandbox for Hub Backup in extension settings",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("unconfigured output missing %q:\n%s", want, text)
			}
		}
		if strings.Contains(text, "/home/tester") {
			t.Errorf("unconfigured output leaked path:\n%s", text)
		}
	})

	t.Run("unconfigured_external", func(t *testing.T) {
		cfg := Config{Mode: ModeExternal, StatusFile: "/var/lib/persona/status.json", StaleAfterHours: 36}
		svc := newToolTestService(now, nil)
		text := svc.toolStatusText(cfg, statusToolArgs{IncludeProblems: true})
		for _, want := range []string{
			"Mode: external (external monitor)",
			"Point status_file in extension settings to the backup status.json, or switch to built-in mode.",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("external unconfigured output missing %q:\n%s", want, text)
			}
		}
		if strings.Contains(text, "/var/lib") {
			t.Errorf("external output leaked path:\n%s", text)
		}
	})

	t.Run("sandbox_permission_error", func(t *testing.T) {
		cfg := Config{Mode: ModeBuiltin, StatusFile: "/home/alice/.persona/status.json", StaleAfterHours: 36, Builtin: BuiltinConfig{BackupDir: "/home/alice/backups"}}
		readErr := &os.PathError{Op: "open", Path: "/home/alice/.persona/status.json", Err: os.ErrPermission}
		svc := newToolTestService(now, func(string, int64) ([]byte, error) { return nil, readErr })
		text := svc.toolStatusText(cfg, statusToolArgs{IncludeProblems: true})
		for _, want := range []string{
			"Health: failed (Failed)",
			"[permission_denied]",
			"Host access was denied. Disable the extension sandbox for Hub Backup in extension settings, then retry.",
			"Open the extension page and check the redacted backup log",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("sandbox output missing %q:\n%s", want, text)
			}
		}
		for _, leak := range []string{"/home/alice", "alice"} {
			if strings.Contains(text, leak) {
				t.Errorf("sandbox output leaked %q:\n%s", leak, text)
			}
		}
	})

	t.Run("external_operator_commands_healthy", func(t *testing.T) {
		raw := []byte(`{
			"run": {"last_result":"ok","last_success":"2026-12-28T10:00:00Z","last_end":"2026-12-28T10:01:00Z","last_seconds":58.2,"consecutive_failures":0},
			"copy-offsite": {"last_result":"ok","last_success":"2026-12-28T03:35:00Z","last_end":"2026-12-28T03:36:00Z","last_seconds":42.0,"consecutive_failures":0}
		}`)
		cfg := Config{Mode: ModeExternal, StatusFile: "/var/lib/persona/status.json", StaleAfterHours: 36}
		svc := newToolTestService(now, func(string, int64) ([]byte, error) { return raw, nil })
		text := svc.toolStatusText(cfg, statusToolArgs{IncludeProblems: true})
		for _, want := range []string{
			"Health: healthy (Healthy)",
			"Mode: external (external monitor)",
			"Database backup: ok",
			"Off-site sync: configured · last result: ok",
			"Problems: none",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("operator output missing %q:\n%s", want, text)
			}
		}
	})

	t.Run("failed_redacts_database_auth_usernames", func(t *testing.T) {
		raw := []byte(`{
			"snapshot":"2026-12-28T033000+0000",
			"started_at":"2026-12-28T03:30:00Z",
			"local_ok":false,
			"error":"FATAL: password authentication failed for user \"alice\"; role \"bob\" does not exist; user=carol"
		}`)
		cfg := Config{Mode: ModeBuiltin, StatusFile: "/home/tester/status.json", StaleAfterHours: 36, Builtin: BuiltinConfig{BackupDir: "/home/tester/backups"}}
		svc := newToolTestService(now, func(string, int64) ([]byte, error) { return raw, nil })
		text := svc.toolStatusText(cfg, statusToolArgs{IncludeProblems: true})
		for _, leak := range []string{"alice", "bob", "carol"} {
			if strings.Contains(text, leak) {
				t.Errorf("status output leaked username %q:\n%s", leak, text)
			}
		}
		for _, want := range []string{`for user "[REDACTED]"`, `role "[REDACTED]" does not exist`, `user=[REDACTED]`} {
			if !strings.Contains(text, want) {
				t.Errorf("status output missing redacted phrase %q:\n%s", want, text)
			}
		}
	})

	t.Run("external_redacts_pure_word_resolve_hostname", func(t *testing.T) {
		raw := []byte(`{
			"snapshot":"2026-12-28T033000+0000",
			"started_at":"2026-12-28T03:30:00Z",
			"local_ok":false,
			"error":"ssh: Could not resolve hostname backup: Name or service not known"
		}`)
		cfg := Config{Mode: ModeExternal, StatusFile: "/var/lib/persona/status.json", StaleAfterHours: 36}
		svc := newToolTestService(now, func(string, int64) ([]byte, error) { return raw, nil })
		text := svc.toolStatusText(cfg, statusToolArgs{IncludeProblems: true})
		if strings.Contains(text, "hostname backup") || strings.Contains(text, "backup: Name or service") {
			t.Errorf("status output leaked pure-word host alias:\n%s", text)
		}
		if !strings.Contains(text, "Could not resolve hostname [REDACTED_HOST]: Name or service not known") {
			t.Errorf("status output missing redacted hostname phrase:\n%s", text)
		}
	})

	t.Run("external_mode_redacts_bare_hosts_ips_and_ports", func(t *testing.T) {
		raw := []byte(`{
			"snapshot":"2026-12-28T033000+0000",
			"started_at":"2026-12-28T03:30:00Z",
			"local_ok":false,
			"error":"ssh: connect to host backup-host timed out; failed to connect to backup.example.com; dial tcp 2001:db8::1:5432 failed; port 22 refused; host myalias denied"
		}`)
		cfg := Config{Mode: ModeExternal, StatusFile: "/var/lib/persona/status.json", StaleAfterHours: 36}
		svc := newToolTestService(now, func(string, int64) ([]byte, error) { return raw, nil })
		text := svc.toolStatusText(cfg, statusToolArgs{IncludeProblems: true})
		for _, leak := range []string{"backup-host", "backup.example.com", "2001:db8::1", "port 22", "myalias"} {
			if strings.Contains(text, leak) {
				t.Errorf("external status output leaked %q:\n%s", leak, text)
			}
		}
	})

	t.Run("include_problems_false_omits_problem_sections", func(t *testing.T) {
		raw := []byte(`{"snapshot":"2026-12-20T033000+0800","started_at":"2026-12-20T03:30:00+08:00","local_ok":true,"remote_ok":true}`)
		cfg := Config{Mode: ModeBuiltin, StatusFile: "/home/tester/status.json", StaleAfterHours: 36, Builtin: BuiltinConfig{BackupDir: "/home/tester/backups"}}
		svc := newToolTestService(now, func(string, int64) ([]byte, error) { return raw, nil })
		text := svc.toolStatusText(cfg, statusToolArgs{IncludeProblems: false})
		if strings.Contains(text, "Problems:") || strings.Contains(text, "Guidance:") || strings.Contains(text, "stale_backup") {
			t.Fatalf("include_problems=false leaked problem sections:\n%s", text)
		}
		if !strings.Contains(text, "Health: stale (Stale)") {
			t.Fatalf("include_problems=false dropped core status:\n%s", text)
		}
	})

	t.Run("database_list_bounded", func(t *testing.T) {
		var dbs []string
		for i := 0; i < 14; i++ {
			dbs = append(dbs, `{"db_name":"db_`+strings.Repeat("x", 1)+`","size_bytes":10,"toc_entries":5}`)
		}
		raw := []byte(`{"snapshot":"2026-12-28T033000+0800","started_at":"2026-12-28T03:30:00+08:00","local_ok":true,"remote_ok":true,"db":[` + strings.Join(dbs, ",") + `]}`)
		cfg := Config{Mode: ModeBuiltin, StatusFile: "/home/tester/status.json", StaleAfterHours: 36, Builtin: BuiltinConfig{BackupDir: "/home/tester/backups"}}
		svc := newToolTestService(now, func(string, int64) ([]byte, error) { return raw, nil })
		text := svc.toolStatusText(cfg, statusToolArgs{IncludeProblems: true})
		if !strings.Contains(text, "… and 4 more") {
			t.Fatalf("expected database list truncation note:\n%s", text)
		}
	})
}

func TestStatusToolArgumentValidation(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	raw := []byte(`{"snapshot":"2026-12-28T033000+0800","started_at":"2026-12-28T03:30:00+08:00","local_ok":true,"remote_ok":true}`)
	cfg := Config{Mode: ModeBuiltin, StatusFile: "/home/tester/status.json", StaleAfterHours: 36, Builtin: BuiltinConfig{BackupDir: "/home/tester/backups"}}
	svc := newToolTestService(now, func(string, int64) ([]byte, error) { return raw, nil })
	svc.config.Store(&cfg)

	validArgs := []json.RawMessage{
		nil,
		json.RawMessage(`{}`),
		json.RawMessage(`null`),
		json.RawMessage(`{"include_problems":true}`),
		json.RawMessage(`{"include_problems":false}`),
	}
	for _, args := range validArgs {
		res, err := svc.connToolsCall(context.Background(), wire.ConnectorCallParams{Contribution: ConnectorID, Name: ToolStatus, Args: args})
		if err != nil {
			t.Errorf("valid args %s rejected: %v", string(args), err)
			continue
		}
		if strings.TrimSpace(res.Text) == "" {
			t.Errorf("valid args %s produced empty text", string(args))
		}
	}

	invalidArgs := []string{
		`{"include_problems":"true"}`,
		`{"include_problems":1}`,
		`{"include_problems":null}`,
		`{"include_problems":[]}`,
		`{"include_problems":{}}`,
		`{"unknown":true}`,
		`{"include_problems":true,"extra":1}`,
		`[]`,
		`"text"`,
		`123`,
		`true`,
		`{"include_problems":true}{"x":1}`,
		`{"unknown":"/home/alice/secret"}`,
		`{"include_problems":true,"include_problems":false}`,
		`{"include_problems":false,"include_problems":true}`,
		`{"include_problems":true,` + strings.Repeat(" ", maxToolArgsBytes+10) + `}`,
	}
	for _, args := range invalidArgs {
		_, err := svc.connToolsCall(context.Background(), wire.ConnectorCallParams{Contribution: ConnectorID, Name: ToolStatus, Args: json.RawMessage(args)})
		if err == nil {
			t.Errorf("invalid args %q accepted", args)
			continue
		}
		if code := statusErrorCode(t, err); code != "invalid_params" {
			t.Errorf("invalid args %q code = %q, want invalid_params", args, code)
		}
		if strings.Contains(err.Error(), "/home/alice") {
			t.Errorf("invalid args error echoed path: %v", err)
		}
	}

	badUTF8 := json.RawMessage([]byte{'{', '"', 'x', '"', ':', '"', 0xff, '"', '}'})
	if _, err := decodeStrictArgs(badUTF8); err == nil || !strings.Contains(err.Error(), "UTF-8") {
		t.Fatalf("decodeStrictArgs invalid UTF-8 error = %v", err)
	}
	if _, err := svc.connToolsCall(context.Background(), wire.ConnectorCallParams{
		Contribution: ConnectorID, Name: ToolStatus, Args: badUTF8,
	}); err == nil || statusErrorCode(t, err) != "invalid_params" {
		t.Fatalf("invalid UTF-8 status args error = %v", err)
	}
	if _, err := svc.connToolsCall(context.Background(), wire.ConnectorCallParams{
		Contribution: ConnectorID, Name: ToolSnapshots, Args: badUTF8,
	}); err == nil || statusErrorCode(t, err) != "invalid_params" {
		t.Fatalf("invalid UTF-8 snapshots args error = %v", err)
	}

	_, err := svc.connToolsCall(context.Background(), wire.ConnectorCallParams{Contribution: ConnectorID, Name: "hubbackup_nope"})
	if err == nil || statusErrorCode(t, err) != wire.ErrorCodeUnknownMethod {
		t.Fatalf("unknown tool error = %v", err)
	}

	handler := svc.connectorHandler()
	_, err = handler(context.Background(), "tools.call", json.RawMessage(`{"contribution":"other","name":"hubbackup_status"}`))
	if err == nil || statusErrorCode(t, err) != wire.ErrorCodeNoContribution {
		t.Fatalf("wrong contribution error = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := svc.connToolsList(ctx, wire.ConnectorParams{Contribution: ConnectorID}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled tools.list error = %v", err)
	}
	if _, err := svc.connToolsCall(ctx, wire.ConnectorCallParams{Contribution: ConnectorID, Name: ToolStatus}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled tools.call error = %v", err)
	}
}

func TestSnapshotsToolOutputAndValidation(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	backupDir := filepath.Join(t.TempDir(), "secret-parent", "backups", "hub-data")
	daily := filepath.Join(backupDir, "db", "daily")
	older := "2026-12-27T033000+0000"
	newer := "2026-12-28T033000+0000"
	mustMkdirAll(t, filepath.Join(daily, older))
	mustMkdirAll(t, filepath.Join(daily, newer))
	mustWriteFile(t, filepath.Join(daily, newer, "SHA256SUMS"), "sum")
	mustWriteFile(t, filepath.Join(daily, newer, "persona.dump"), "PGDMP")
	cfg := Config{Mode: ModeBuiltin, StatusFile: filepath.Join(backupDir, "status.json"), StaleAfterHours: 36, Builtin: BuiltinConfig{BackupDir: backupDir}}
	svc := newToolTestService(now, nil)
	svc.config.Store(&cfg)

	res, err := svc.connToolsCall(context.Background(), wire.ConnectorCallParams{Contribution: ConnectorID, Name: ToolSnapshots})
	if err != nil {
		t.Fatal(err)
	}
	text := res.Text
	for _, want := range []string{
		"Recent Hub backup snapshots",
		"Showing 2 of 2 snapshot(s)",
		"- " + newer + " · DB daily · 2026-12-28T03:30:00Z · 8 B · latest · verified",
		"- " + older + " · DB daily · 2026-12-27T03:30:00Z · 0 B · unverified",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("snapshots output missing %q:\n%s", want, text)
		}
	}
	for _, leak := range []string{backupDir, "secret-parent", "hub-data", filepath.Dir(backupDir)} {
		if strings.Contains(text, leak) {
			t.Errorf("snapshots output leaked path %q:\n%s", leak, text)
		}
	}

	one, err := svc.connToolsCall(context.Background(), wire.ConnectorCallParams{
		Contribution: ConnectorID, Name: ToolSnapshots, Args: json.RawMessage(`{"limit":1}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(one.Text, "Showing 1 of 2 snapshot(s)") || strings.Contains(one.Text, older) {
		t.Fatalf("limit=1 output wrong:\n%s", one.Text)
	}
	for _, args := range []string{`{"limit":1}`, `{"limit":50}`} {
		if _, err := svc.connToolsCall(context.Background(), wire.ConnectorCallParams{
			Contribution: ConnectorID, Name: ToolSnapshots, Args: json.RawMessage(args),
		}); err != nil {
			t.Errorf("valid snapshots args %s rejected: %v", args, err)
		}
	}
	invalidArgs := []string{
		`{"limit":0}`,
		`{"limit":51}`,
		`{"limit":-1}`,
		`{"limit":1.5}`,
		`{"limit":"10"}`,
		`{"limit":true}`,
		`{"limit":null}`,
		`{"limit":[]}`,
		`{"limit":{}}`,
		`{"unknown":1}`,
		`{"limit":10,"extra":true}`,
		`{"limit":999,"limit":1}`,
		`{"limit":1,"limit":2}`,
		`[]`,
		`{"limit":10} extra`,
	}
	for _, args := range invalidArgs {
		_, err := svc.connToolsCall(context.Background(), wire.ConnectorCallParams{
			Contribution: ConnectorID, Name: ToolSnapshots, Args: json.RawMessage(args),
		})
		if err == nil {
			t.Errorf("invalid snapshots args %s accepted", args)
			continue
		}
		if code := statusErrorCode(t, err); code != "invalid_params" {
			t.Errorf("invalid snapshots args %s code = %q", args, code)
		}
	}

	t.Run("gentle_states", func(t *testing.T) {
		external := newToolTestService(now, nil)
		extCfg := Config{Mode: ModeExternal}
		external.config.Store(&extCfg)
		res, err := external.connToolsCall(context.Background(), wire.ConnectorCallParams{Contribution: ConnectorID, Name: ToolSnapshots})
		if err != nil || res.Text != "Snapshot listing is available in built-in mode only." {
			t.Fatalf("external state = %q err=%v", res.Text, err)
		}

		unconfigured := newToolTestService(now, nil)
		emptyCfg := Config{Mode: ModeBuiltin}
		unconfigured.config.Store(&emptyCfg)
		res, err = unconfigured.connToolsCall(context.Background(), wire.ConnectorCallParams{Contribution: ConnectorID, Name: ToolSnapshots})
		if err != nil || res.Text != "Backup directory is not configured, so local snapshots cannot be listed." {
			t.Fatalf("unconfigured state = %q err=%v", res.Text, err)
		}

		missing := newToolTestService(now, nil)
		missingCfg := Config{Mode: ModeBuiltin, Builtin: BuiltinConfig{BackupDir: filepath.Join(t.TempDir(), "missing")}}
		missing.config.Store(&missingCfg)
		res, err = missing.connToolsCall(context.Background(), wire.ConnectorCallParams{Contribution: ConnectorID, Name: ToolSnapshots})
		if err != nil || res.Text != "No backup snapshots found yet." {
			t.Fatalf("missing state = %q err=%v", res.Text, err)
		}

		unreadable := newToolTestService(now, nil)
		fileRoot := filepath.Join(t.TempDir(), "not-a-dir")
		mustWriteFile(t, fileRoot, "x")
		unreadableCfg := Config{Mode: ModeBuiltin, Builtin: BuiltinConfig{BackupDir: fileRoot}}
		unreadable.config.Store(&unreadableCfg)
		res, err = unreadable.connToolsCall(context.Background(), wire.ConnectorCallParams{Contribution: ConnectorID, Name: ToolSnapshots})
		if err != nil || res.Text != "The local backup directory could not be read. Check its permissions in extension settings." {
			t.Fatalf("unreadable state = %q err=%v", res.Text, err)
		}
		if strings.Contains(res.Text, fileRoot) {
			t.Fatalf("unreadable message leaked path: %q", res.Text)
		}
	})
}

func TestToolTimestampsUseUTCAcrossLocalZones(t *testing.T) {
	oldLocal := time.Local
	time.Local = time.FixedZone("UTC+8", 8*3600)
	t.Cleanup(func() { time.Local = oldLocal })

	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	raw := []byte(`{"snapshot":"2026-12-28T033000+0800","started_at":"2026-12-28T03:30:00+08:00","local_ok":true,"remote_ok":true}`)
	backupDir := filepath.Join(t.TempDir(), "backups")
	mustMkdirAll(t, filepath.Join(backupDir, "db", "daily", "2026-12-28T033000+0800"))
	cfg := Config{Mode: ModeBuiltin, StatusFile: filepath.Join(backupDir, "status.json"), StaleAfterHours: 36, Builtin: BuiltinConfig{BackupDir: backupDir}}
	svc := newToolTestService(now, func(string, int64) ([]byte, error) { return raw, nil })
	svc.config.Store(&cfg)

	statusText := svc.toolStatusText(cfg, statusToolArgs{IncludeProblems: true})
	if !strings.Contains(statusText, "2026-12-27T19:30:00Z") {
		t.Fatalf("status output not UTC ISO:\n%s", statusText)
	}
	if strings.Contains(statusText, "+08:00") {
		t.Fatalf("status output leaked local offset:\n%s", statusText)
	}
	snapText := svc.toolSnapshotsText(cfg, 10)
	if !strings.Contains(snapText, "2026-12-27T19:30:00Z") || strings.Contains(snapText, "+08:00") {
		t.Fatalf("snapshot output not UTC ISO:\n%s", snapText)
	}
}

func TestConnectorToolsConcurrentAccess(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	backupDir := filepath.Join(t.TempDir(), "backups")
	mustMkdirAll(t, filepath.Join(backupDir, "db", "daily", "2026-12-28T033000+0000"))
	mustMkdirAll(t, filepath.Join(backupDir, "files", "daily", "2026-12-28T033000+0000"))
	mustWriteFile(t, filepath.Join(backupDir, "files", "daily", "2026-12-28T033000+0000", "hub.json"), `{}`)
	raw := []byte(`{"snapshot":"2026-12-28T033000+0000","started_at":"2026-12-28T03:30:00Z","local_ok":true,"remote_ok":true}`)
	cfg := Config{Mode: ModeBuiltin, StatusFile: filepath.Join(backupDir, "status.json"), LogFile: filepath.Join(backupDir, "backup.log"), StaleAfterHours: 36, Builtin: BuiltinConfig{BackupDir: backupDir}}
	svc := newToolTestService(now, func(string, int64) ([]byte, error) { return raw, nil })
	svc.config.Store(&cfg)

	const workers = 8
	const iterations = 12
	locales := []string{"en", "zh-Hans", "ja"}
	errs := make(chan error, workers*iterations)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				locale := locales[(worker+i)%len(locales)]
				svc.setLocale(locale)
				if res, err := svc.connToolsList(context.Background(), wire.ConnectorParams{Contribution: ConnectorID}); err != nil || len(res.Tools) != 2 {
					errs <- err
					continue
				}
				if res, err := svc.connToolsCall(context.Background(), wire.ConnectorCallParams{
					Contribution: ConnectorID, Name: ToolStatus, Args: json.RawMessage(`{"include_problems":true}`),
				}); err != nil || strings.TrimSpace(res.Text) == "" || strings.Contains(res.Text, backupDir) {
					errs <- errors.New("status tool concurrent failure")
					continue
				}
				if res, err := svc.connToolsCall(context.Background(), wire.ConnectorCallParams{
					Contribution: ConnectorID, Name: ToolSnapshots, Args: json.RawMessage(`{"limit":5}`),
				}); err != nil || strings.TrimSpace(res.Text) == "" || strings.Contains(res.Text, backupDir) {
					errs <- errors.New("snapshots tool concurrent failure")
					continue
				}
				if _, err := svc.connStatus(context.Background(), wire.ConnectorParams{Contribution: ConnectorID}); err != nil {
					errs <- err
					continue
				}
				view, err := svc.renderUI(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
					Contribution: PageID, Locale: locale, UIVersion: 1,
				}})
				if err != nil || view == nil {
					errs <- errors.New("renderUI concurrent failure")
					continue
				}
				b, _ := json.Marshal(view)
				if strings.Contains(string(b), backupDir) {
					errs <- errors.New("view leaked backup dir")
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestManifestDeclaresAssistantToolsAndSkill(t *testing.T) {
	var m struct {
		Version     string `json:"version"`
		Description string `json:"description"`
		Contributes struct {
			Connectors []struct {
				ID           string   `json:"id"`
				Capabilities []string `json:"capabilities"`
				AgentTools   []string `json:"agent_tools"`
			} `json:"connectors"`
			Skills []struct {
				ID  string `json:"id"`
				Dir string `json:"dir"`
			} `json:"skills"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(authorManifest, &m); err != nil {
		t.Fatal(err)
	}
	if m.Version != "0.3.0" || version != "0.3.0" {
		t.Fatalf("version manifest=%q embedded=%q, want 0.3.0", m.Version, version)
	}
	if !strings.Contains(m.Description, "脱敏") || !strings.Contains(m.Description, "hubbackup_status") {
		t.Fatalf("description should mention read-only tools and redaction: %q", m.Description)
	}
	if len(m.Contributes.Connectors) != 1 {
		t.Fatalf("expected 1 connector, got %d", len(m.Contributes.Connectors))
	}
	conn := m.Contributes.Connectors[0]
	caps := strings.Join(conn.Capabilities, ",")
	for _, want := range []string{"status", "inbox", "fallback", "tools"} {
		if !strings.Contains(caps, want) {
			t.Fatalf("capabilities %q missing %q", caps, want)
		}
	}
	if len(conn.AgentTools) != 1 || conn.AgentTools[0] != "hubbackup_*" {
		t.Fatalf("agent_tools = %v, want [hubbackup_*]", conn.AgentTools)
	}
	if len(m.Contributes.Skills) != 1 || m.Contributes.Skills[0].ID != "hub-backup" || m.Contributes.Skills[0].Dir != "skills/hub-backup" {
		t.Fatalf("skills contribution wrong: %+v", m.Contributes.Skills)
	}
	skill, err := os.ReadFile(filepath.Join("skills", "hub-backup", "SKILL.md"))
	if err != nil {
		t.Fatalf("SKILL.md missing: %v", err)
	}
	skillText := string(skill)
	for _, want := range []string{"name: hub-backup", "hubbackup_status", "hubbackup_snapshots", "Never print or ask for host absolute paths"} {
		if !strings.Contains(skillText, want) {
			t.Errorf("SKILL.md missing %q", want)
		}
	}
}

func TestLocaleCatalogsCoverAllLanguagesAndJapaneseSpacing(t *testing.T) {
	en := messages["en"]
	zh := messages["zh-Hans"]
	ja := messages["ja"]
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		if len(messages[lang]) == 0 {
			t.Fatalf("missing locale %q", lang)
		}
	}
	for key, val := range en {
		if strings.TrimSpace(val) == "" {
			t.Errorf("en[%q] is empty", key)
		}
		if strings.TrimSpace(zh[key]) == "" {
			t.Errorf("zh-Hans[%q] missing or empty", key)
		}
		if strings.TrimSpace(ja[key]) == "" {
			t.Errorf("ja[%q] missing or empty", key)
		}
	}
	for key := range zh {
		if _, ok := en[key]; !ok {
			t.Errorf("zh-Hans has extra key %q", key)
		}
	}
	for key := range ja {
		if _, ok := en[key]; !ok {
			t.Errorf("ja has extra key %q", key)
		}
	}
	// docs/protocol/i18n.md: no spaces between Japanese and English letters, digits or placeholders.
	jaSpace := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}]\s+[A-Za-z0-9{]|[A-Za-z0-9}]\s+[\p{Hiragana}\p{Katakana}\p{Han}]`)
	for key, val := range ja {
		if loc := jaSpace.FindString(val); loc != "" {
			t.Errorf("ja[%q] has a space between Japanese and Latin/digits: %q in %q", key, loc, val)
		}
	}
	for _, key := range []string{
		"tool_status_title", "tool_field_health", "tool_field_mode", "tool_field_last_run",
		"tool_field_last_success", "tool_field_stale_threshold", "tool_field_db_backup",
		"tool_field_file_snapshots", "tool_field_remote", "tool_field_problems",
		"tool_field_guidance", "tool_hint_sandbox", "tool_snapshots_title",
		"tool_snapshots_summary", "tool_snapshots_empty", "tool_marker_latest",
		"tool_marker_verified", "tool_marker_unverified", "sec_snapshots", "list_sep",
	} {
		if _, ok := en[key]; !ok {
			t.Errorf("expected new locale key %q in en", key)
		}
		if _, ok := zh[key]; !ok {
			t.Errorf("expected new locale key %q in zh-Hans", key)
		}
		if _, ok := ja[key]; !ok {
			t.Errorf("expected new locale key %q in ja", key)
		}
	}
}

func TestToolOutputsJapaneseSpacing(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	backupDir := filepath.Join(t.TempDir(), "backups")
	daily := filepath.Join(backupDir, "db", "daily", "2026-12-28T033000+0000")
	mustMkdirAll(t, daily)
	mustWriteFile(t, filepath.Join(daily, "SHA256SUMS"), "sum")
	mustWriteFile(t, filepath.Join(daily, "persona.dump"), "PGDMP")
	raw := []byte(`{
		"snapshot":"2026-12-28T033000+0000",
		"started_at":"2026-12-28T03:30:00Z",
		"local_ok":true,
		"remote_ok":true,
		"db":[{"db_name":"persona","size_bytes":2048,"toc_entries":12}],
		"local_counts":{"db_daily":1,"db_weekly":0,"files_daily":1,"total_disk":"1.2G"},
		"remote":{"duration_sec":1.5,"remote_db_daily":1,"remote_db_weekly":0,"remote_files_daily":1,"remote_total_du":"1.2G"}
	}`)
	remote, err := ParseRemoteTarget("backup-host", "backups/hub")
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		Mode:            ModeBuiltin,
		StatusFile:      filepath.Join(backupDir, "status.json"),
		StaleAfterHours: 36,
		AlertOnDegraded: true,
		Builtin:         BuiltinConfig{BackupDir: backupDir, Remote: remote},
	}
	svc := newToolTestService(now, func(string, int64) ([]byte, error) { return raw, nil })
	svc.config.Store(&cfg)
	svc.setLocale("ja")

	jaSpace := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}][ \t]+[A-Za-z0-9{]|[A-Za-z0-9}][ \t]+[\p{Hiragana}\p{Katakana}\p{Han}]`)
	statusText := svc.toolStatusText(cfg, statusToolArgs{IncludeProblems: true})
	if loc := jaSpace.FindString(statusText); loc != "" {
		t.Fatalf("ja status output has space between Japanese and Latin/digits: %q in:\n%s", loc, statusText)
	}
	snapText := svc.toolSnapshotsText(cfg, 10)
	if loc := jaSpace.FindString(snapText); loc != "" {
		t.Fatalf("ja snapshots output has space between Japanese and Latin/digits: %q in:\n%s", loc, snapText)
	}
}

func TestSnapshotsToolAndViewReportScanCapWhenNoEntries(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	backupDir := filepath.Join(t.TempDir(), "backups")
	mustMkdirAll(t, backupDir)
	for i := 0; i < maxSnapshotScanEntries+5; i++ {
		mustWriteFile(t, filepath.Join(backupDir, fmt.Sprintf("junk-%03d", i)), "x")
	}
	cfg := Config{
		Mode:            ModeBuiltin,
		StatusFile:      filepath.Join(backupDir, "status.json"),
		StaleAfterHours: 36,
		Builtin:         BuiltinConfig{BackupDir: backupDir},
	}
	svc := newToolTestService(now, nil)
	svc.config.Store(&cfg)

	list := scanSnapshots(cfg, 10)
	if list.State != SnapshotStateOK || len(list.Entries) != 0 || !list.ScanTruncated {
		t.Fatalf("precondition failed: state=%s entries=%d truncated=%v", list.State, len(list.Entries), list.ScanTruncated)
	}

	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		t.Run(locale, func(t *testing.T) {
			words := wordsFor(locale)
			want := words.format("tool_snapshots_scan_capped", "{n}", strconv.Itoa(maxSnapshotScanEntries))
			empty := words.text("tool_snapshots_empty")
			svc.setLocale(locale)
			toolText := svc.toolSnapshotsText(cfg, 10)
			if toolText != want {
				t.Fatalf("tool text = %q, want scan cap notice %q", toolText, want)
			}
			if strings.Contains(toolText, empty) {
				t.Fatalf("tool text falsely reported empty snapshots: %q", toolText)
			}
			if strings.Contains(toolText, backupDir) {
				t.Fatalf("tool text leaked backup dir: %q", toolText)
			}

			view := renderDetailForTest(t, svc, locale, 1)
			sec := findSection(view, words.text("sec_snapshots"))
			if sec == nil || len(sec.Items) != 1 || sec.Items[0].Type != wire.ComponentText {
				t.Fatalf("snapshot section = %+v, want single text", sec)
			}
			if sec.Items[0].Text != want {
				t.Fatalf("view snapshot text = %q, want %q", sec.Items[0].Text, want)
			}
			if strings.Contains(sec.Items[0].Text, empty) {
				t.Fatalf("view falsely reported empty snapshots: %q", sec.Items[0].Text)
			}
			raw, _ := json.Marshal(view)
			if strings.Contains(string(raw), backupDir) {
				t.Fatalf("view leaked backup dir")
			}
		})
	}
}
