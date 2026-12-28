package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func viewItemCount(v *wire.View) int {
	n := 0
	for _, sec := range v.Sections {
		n += len(sec.Items)
	}
	return n
}

func findSection(v *wire.View, title string) *wire.Section {
	for i := range v.Sections {
		if v.Sections[i].Title == title {
			return &v.Sections[i]
		}
	}
	return nil
}

func renderDetailForTest(t *testing.T, svc *service, locale string, uiVersion int) *wire.View {
	t.Helper()
	v, err := svc.renderUI(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: PageID, Locale: locale, UIVersion: uiVersion,
	}})
	if err != nil {
		t.Fatalf("renderUI(%s, v%d): %v", locale, uiVersion, err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("CheckView(%s, v%d): %v", locale, uiVersion, err)
	}
	if n := viewItemCount(v); n > 300 {
		t.Fatalf("view has %d components, limit 300", n)
	}
	return v
}

func setupViewSnapshotService(t *testing.T, now time.Time) (*service, Config, string) {
	t.Helper()
	root := t.TempDir()
	backupDir := filepath.Join(root, "secret-parent", "backups", "hub-data")
	raw := []byte(`{
		"snapshot": "2026-12-28T033000+0000",
		"week": "2026-W53",
		"started_at": "2026-12-28T03:30:00Z",
		"local_ok": true,
		"remote_ok": true,
		"error": null,
		"duration_sec": 12.5,
		"db": [{"db_name": "persona", "size_bytes": 2048, "toc_entries": 12}],
		"local_counts": {"db_daily": 2, "db_weekly": 1, "files_daily": 2, "total_disk": "1.2G"},
		"remote": {"duration_sec": 3.2, "remote_db_daily": 2, "remote_db_weekly": 1, "remote_files_daily": 2, "remote_total_du": "1.2G"}
	}`)
	base := time.Date(2026, 12, 27, 3, 30, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		name := base.AddDate(0, 0, i).Format(snapshotTimeLayout)
		dbDir := filepath.Join(backupDir, "db", "daily", name)
		mustMkdirAll(t, dbDir)
		mustWriteFile(t, filepath.Join(dbDir, "SHA256SUMS"), "sum")
		mustWriteFile(t, filepath.Join(dbDir, "persona.dump"), "PGDMP")
		filesDir := filepath.Join(backupDir, "files", "daily", name)
		mustMkdirAll(t, filesDir)
		mustWriteFile(t, filepath.Join(filesDir, "hub.json"), `{}`)
	}
	remote, err := ParseRemoteTarget("alice@backup.example.com", "backups/hub")
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		Mode:            ModeBuiltin,
		StatusFile:      filepath.Join(backupDir, "status.json"),
		LogFile:         filepath.Join(backupDir, "backup.log"),
		StaleAfterHours: 36,
		AlertOnDegraded: true,
		Builtin: BuiltinConfig{
			PersonaHome: "/home/alice/.persona",
			BackupDir:   backupDir,
			Remote:      remote,
		},
	}
	svc := newService(deps{
		now:       func() time.Time { return now },
		homeDir:   func() (string, error) { return "/home/alice", nil },
		readFile:  func(string, int64) ([]byte, error) { return raw, nil },
		readTail:  readTailLines,
		triggerer: &fakeRunner{result: TriggerResult{Outcome: TriggerStarted}},
		cmdExec:   &fakeCmdExec{},
	})
	svc.config.Store(&cfg)
	return svc, cfg, backupDir
}

func TestViewSnapshotsSectionMultilingualAndLowUIVersion(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	svc, _, backupDir := setupViewSnapshotService(t, now)
	jaSpace := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}]\s+[A-Za-z0-9{]|[A-Za-z0-9}]\s+[\p{Hiragana}\p{Katakana}\p{Han}]`)

	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		t.Run(locale, func(t *testing.T) {
			words := wordsFor(locale)
			for _, version := range []int{1, 10} {
				view := renderDetailForTest(t, svc, locale, version)
				sec := findSection(view, words.text("sec_snapshots"))
				if sec == nil {
					t.Fatalf("missing snapshot section %q (v%d)", words.text("sec_snapshots"), version)
				}
				rows := 0
				for _, item := range sec.Items {
					if item.Type == wire.ComponentRow {
						rows++
						if !snapDirPattern.MatchString(item.Title) && !weekDirPattern.MatchString(item.Title) {
							t.Fatalf("snapshot row title is not a sanitized basename: %q", item.Title)
						}
						if item.Badge == nil || strings.TrimSpace(item.Badge.Text) == "" {
							t.Fatalf("snapshot row missing latest/verified marker: %+v", item)
						}
					}
				}
				if rows != 6 {
					t.Fatalf("snapshot rows = %d, want 6", rows)
				}
				if version == 1 {
					if view.RefreshAfter != 0 {
						t.Fatalf("UIVersion 1 must not set RefreshAfter (since UI version 2), got %d", view.RefreshAfter)
					}
					for _, sec := range view.Sections {
						for _, item := range sec.Items {
							since, ok := wire.ComponentSince[item.Type]
							if !ok || since > 1 {
								t.Fatalf("UIVersion 1 uses component %q since version %d", item.Type, since)
							}
						}
					}
				}
				raw, _ := json.Marshal(view)
				text := string(raw)
				for _, leak := range []string{backupDir, "secret-parent", "/home/alice", "alice@backup.example.com", "backup.example.com"} {
					if strings.Contains(text, leak) {
						t.Errorf("view (v%d, %s) leaked %q", version, locale, leak)
					}
				}
				if locale == "ja" {
					for _, sec := range view.Sections {
						if loc := jaSpace.FindString(sec.Title); loc != "" {
							t.Errorf("ja section title has space between Japanese and Latin/digits: %q in %q", loc, sec.Title)
						}
						for _, item := range sec.Items {
							for _, field := range []string{item.Title, item.Subtitle, item.Label, item.Value, item.Detail, item.Text} {
								if loc := jaSpace.FindString(field); loc != "" {
									t.Errorf("ja component has space between Japanese and Latin/digits: %q in %q", loc, field)
								}
							}
							if item.Badge != nil {
								if loc := jaSpace.FindString(item.Badge.Text); loc != "" {
									t.Errorf("ja badge has space between Japanese and Latin/digits: %q in %q", loc, item.Badge.Text)
								}
							}
						}
					}
				}
			}
		})
	}

	// Summary card remains compact and has no snapshot section.
	card, err := svc.renderUI(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: OverviewID, Locale: "en", UIVersion: 1,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(card); err != nil {
		t.Fatalf("overview CheckView: %v", err)
	}
	if viewItemCount(card) > 12 || card.RefreshAfter != 0 {
		t.Fatalf("overview card not compact for UIVersion 1: items=%d refresh=%d", viewItemCount(card), card.RefreshAfter)
	}
}

func TestViewSnapshotsSectionGentleStates(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	words := wordsFor("en")
	checkMessage := func(t *testing.T, cfg Config, want string) {
		t.Helper()
		svc := newService(deps{
			now:       func() time.Time { return now },
			homeDir:   func() (string, error) { return "/home/tester", nil },
			readFile:  func(string, int64) ([]byte, error) { return nil, os.ErrNotExist },
			readTail:  readTailLines,
			triggerer: &fakeRunner{},
			cmdExec:   &fakeCmdExec{},
		})
		svc.config.Store(&cfg)
		view := renderDetailForTest(t, svc, "en", 1)
		sec := findSection(view, words.text("sec_snapshots"))
		if sec == nil || len(sec.Items) != 1 || sec.Items[0].Type != wire.ComponentText || sec.Items[0].Text != want {
			t.Fatalf("snapshot section = %+v, want single text %q", sec, want)
		}
	}

	t.Run("external_mode", func(t *testing.T) {
		checkMessage(t, Config{Mode: ModeExternal}, words.text("tool_snapshots_external"))
	})
	t.Run("unconfigured", func(t *testing.T) {
		checkMessage(t, Config{Mode: ModeBuiltin}, words.text("tool_snapshots_unconfigured"))
	})
	t.Run("empty_dir", func(t *testing.T) {
		dir := t.TempDir()
		checkMessage(t, Config{Mode: ModeBuiltin, Builtin: BuiltinConfig{BackupDir: dir}}, words.text("tool_snapshots_empty"))
	})
	t.Run("missing_dir", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "missing")
		checkMessage(t, Config{Mode: ModeBuiltin, Builtin: BuiltinConfig{BackupDir: dir}}, words.text("tool_snapshots_empty"))
	})
	t.Run("unreadable_root", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "file-root")
		mustWriteFile(t, root, "x")
		checkMessage(t, Config{Mode: ModeBuiltin, Builtin: BuiltinConfig{BackupDir: root}}, words.text("tool_snapshots_unreadable"))
	})
	t.Run("sandbox_blocked", func(t *testing.T) {
		if os.Getuid() == 0 {
			t.Skip("permission checks are bypassed as root")
		}
		dir := filepath.Join(t.TempDir(), "restricted")
		mustMkdirAll(t, dir)
		if err := os.Chmod(dir, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		checkMessage(t, Config{Mode: ModeBuiltin, Builtin: BuiltinConfig{BackupDir: dir}}, words.text("tool_snapshots_sandbox"))
	})
}

func TestViewComponentBudgetStaysWithinLimit(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	root := t.TempDir()
	backupDir := filepath.Join(root, "backups")
	mustMkdirAll(t, backupDir)
	base := time.Date(2026, 12, 1, 3, 30, 0, 0, time.UTC)
	for i := 0; i < 15; i++ {
		name := base.AddDate(0, 0, i).Format(snapshotTimeLayout)
		dbDir := filepath.Join(backupDir, "db", "daily", name)
		mustMkdirAll(t, dbDir)
		mustWriteFile(t, filepath.Join(dbDir, "SHA256SUMS"), "sum")
		mustWriteFile(t, filepath.Join(dbDir, "persona.dump"), "PGDMP")
	}

	// Build an operator-commands status with many failing commands to stress problem and command lists.
	var sb strings.Builder
	sb.WriteString("{")
	for i := 0; i < 120; i++ {
		if i > 0 {
			sb.WriteString(",")
		}
		fmt.Fprintf(&sb, `"job_%03d":{"last_result":"failed","last_failure":"2026-12-28T03:30:00Z","consecutive_failures":2,"last_error":"boom %d"}`, i, i)
	}
	sb.WriteString("}")
	statusPath := filepath.Join(backupDir, "status.json")
	mustWriteFile(t, statusPath, sb.String())

	cfg := Config{
		Mode:            ModeBuiltin,
		StatusFile:      statusPath,
		LogFile:         filepath.Join(backupDir, "backup.log"),
		StaleAfterHours: 36,
		LogTailLines:    5,
		AlertOnDegraded: true,
		Builtin:         BuiltinConfig{BackupDir: backupDir},
	}
	svc := newService(deps{
		now:       func() time.Time { return now },
		homeDir:   func() (string, error) { return root, nil },
		readFile:  readBoundedFile,
		readTail:  readTailLines,
		triggerer: &fakeRunner{},
		cmdExec:   &fakeCmdExec{},
	})
	svc.config.Store(&cfg)

	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		view := renderDetailForTest(t, svc, locale, 1)
		if n := viewItemCount(view); n > 300 {
			t.Fatalf("view (%s) has %d components", locale, n)
		}
		sec := findSection(view, wordsFor(locale).text("sec_snapshots"))
		if sec == nil {
			t.Fatalf("missing snapshot section (%s)", locale)
		}
		rows := 0
		for _, item := range sec.Items {
			if item.Type == wire.ComponentRow {
				rows++
			}
		}
		if rows > 10 {
			t.Fatalf("snapshot section rendered %d rows, max 10", rows)
		}
		if rows != 10 {
			t.Fatalf("snapshot section rendered %d rows, want bounded 10 of 15", rows)
		}
	}

	// Rendering a SnapshotList with more entries than the page bound still caps rows at 10.
	words := wordsFor("en")
	entries := make([]SnapshotEntry, 0, 20)
	for i := 0; i < 20; i++ {
		entries = append(entries, SnapshotEntry{
			ID:        base.AddDate(0, 0, i).Format(snapshotTimeLayout),
			Kind:      SnapshotKindDBDaily,
			CreatedAt: base.AddDate(0, 0, i),
			SizeBytes: int64(i * 1024),
			Verified:  i%2 == 0,
			Latest:    i == 19,
		})
	}
	sec := snapshotSection(words, SnapshotList{State: SnapshotStateOK, Entries: entries, Total: len(entries)}, Config{})
	rows := 0
	for _, item := range sec.Items {
		if item.Type == wire.ComponentRow {
			rows++
		}
	}
	if rows != 10 {
		t.Fatalf("snapshotSection rendered %d rows, want 10", rows)
	}
}
