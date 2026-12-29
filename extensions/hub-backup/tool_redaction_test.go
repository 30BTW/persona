package main

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func TestRedactToolTextScrubsHostPathsSSHTargetsAndSecrets(t *testing.T) {
	cases := []struct {
		name     string
		input    string
		leaks    []string
		preserve []string
		markers  []string
	}{
		{
			name:     "unix_absolute_path",
			input:    `open /home/alice/backups/hub-data/status.json: permission denied`,
			leaks:    []string{"/home/alice", "alice", "hub-data"},
			preserve: []string{"permission denied"},
			markers:  []string{"[REDACTED_PATH]"},
		},
		{
			name:     "unix_home_relative_path",
			input:    `read ~/.persona/hub.json: failed`,
			leaks:    []string{"~/.persona", ".persona/hub.json"},
			preserve: []string{"failed"},
			markers:  []string{"[REDACTED_PATH]"},
		},
		{
			name:     "windows_drive_path",
			input:    `path C:\Users\alice\backups\hub-data\status.json: unreadable`,
			leaks:    []string{`C:\Users\alice`, "alice", "Users", "hub-data"},
			preserve: []string{"unreadable"},
			markers:  []string{"[REDACTED_PATH]"},
		},
		{
			name:    "windows_escaped_backslash_path",
			input:   `json C:\\Users\\alice\\backups\\hub-data\\status.json`,
			leaks:   []string{"Users", "alice", "hub-data"},
			markers: []string{"[REDACTED_PATH]"},
		},
		{
			name:     "windows_forward_slash_path",
			input:    `D:/Backups/hub-data/status.json: failed`,
			leaks:    []string{"D:/Backups", "Backups/hub-data"},
			preserve: []string{"failed"},
			markers:  []string{"[REDACTED_PATH]"},
		},
		{
			name:     "windows_unc_path",
			input:    `\\fileserver\backups\hub-data: failed`,
			leaks:    []string{"fileserver", "backups", "hub-data"},
			preserve: []string{"failed"},
			markers:  []string{"[REDACTED_PATH]"},
		},
		{
			name:    "windows_escaped_unc_path",
			input:   `\\\\fileserver\\backups\\hub-data failed`,
			leaks:   []string{"fileserver", "hub-data"},
			markers: []string{"[REDACTED_PATH]"},
		},
		{
			name:     "ssh_user_at_host",
			input:    `ssh alice@backup.example.com -p 22 failed`,
			leaks:    []string{"alice@backup.example.com", "alice", "backup.example.com"},
			preserve: []string{"failed"},
			markers:  []string{"[REDACTED_SSH]"},
		},
		{
			name:     "ssh_host_home_path",
			input:    `rsync backup.example.com:~/backups/hub-data/: failed`,
			leaks:    []string{"backup.example.com", "backups", "hub-data"},
			preserve: []string{"failed"},
			markers:  []string{"[REDACTED_SSH]"},
		},
		{
			name:    "scp_relative_path",
			input:   `scp backup.example.com:backups/hub-data/ failed`,
			leaks:   []string{"backup.example.com", "backups/hub-data"},
			markers: []string{"[REDACTED_SSH]"},
		},
		{
			name:     "host_port",
			input:    `dial backup.example.com:22 failed`,
			leaks:    []string{"backup.example.com"},
			preserve: []string{"failed"},
			markers:  []string{"[REDACTED_HOST]"},
		},
		{
			name:     "ipv4_and_port",
			input:    `dial 198.51.100.23:5432 failed`,
			leaks:    []string{"198.51.100.23"},
			preserve: []string{"failed"},
			markers:  []string{"[REDACTED_HOST]"},
		},
		{
			name:    "ipv6_bracket_and_port",
			input:   `dial [2001:db8::1]:5432 failed`,
			leaks:   []string{"2001:db8::1"},
			markers: []string{"[REDACTED_HOST]"},
		},
		{
			name:    "database_dsn",
			input:   `postgres://pguser:s3cr3tPass@127.0.0.1:5432/persona?sslmode=disable`,
			leaks:   []string{"pguser", "s3cr3tPass", "127.0.0.1", "sslmode"},
			markers: []string{"[REDACTED_URL]"},
		},
		{
			name:    "auth_header_password_and_token",
			input:   `Authorization: Bearer abc.def.ghi password=topsecret token=jd_0123456789abcdef`,
			leaks:   []string{"abc.def.ghi", "topsecret", "jd_0123456789abcdef"},
			markers: []string{"[REDACTED]"},
		},
		{
			name:    "ssh_user_at_host_with_home_path",
			input:   `rsync alice@backup.example.com:~/backups/hub failed`,
			leaks:   []string{"alice", "backup.example.com", "backups/hub"},
			markers: []string{"[REDACTED_SSH]"},
		},
		{
			name:    "ssh_user_at_host_with_abs_path",
			input:   `rsync alice@backup.example.com:/srv/backups/hub failed`,
			leaks:   []string{"alice", "backup.example.com", "/srv/backups"},
			markers: []string{"[REDACTED_SSH]"},
		},
		{
			name:    "ssh_user_at_host_with_rel_path",
			input:   `rsync alice@backup.example.com:backups/hub failed`,
			leaks:   []string{"alice", "backup.example.com", "backups/hub"},
			markers: []string{"[REDACTED_SSH]"},
		},
		{
			name:    "path_after_redacted_marker",
			input:   `ssh alice@backup.example.com/home/alice/backups failed`,
			leaks:   []string{"alice", "backup.example.com", "/home/alice", "backups"},
			markers: []string{"[REDACTED_PATH]"},
		},
		{
			name:    "lowercase_final_segment_with_space",
			input:   `open /home/alice/my backups failed`,
			leaks:   []string{"my backups", "backups"},
			markers: []string{"[REDACTED_PATH]"},
		},
		{
			name:    "bare_host_after_connect_phrase",
			input:   `ssh: connect to host backup-host timed out`,
			leaks:   []string{"backup-host"},
			markers: []string{"[REDACTED_HOST]"},
		},
		{
			name:    "bare_host_alias_after_host_error_phrase",
			input:   `ssh: connect to host myalias timed out`,
			leaks:   []string{"myalias"},
			markers: []string{"[REDACTED_HOST]"},
		},
		{
			name:    "bare_fqdn_in_error",
			input:   `failed to connect to backup.example.com`,
			leaks:   []string{"backup.example.com"},
			markers: []string{"[REDACTED_HOST]"},
		},
		{
			name:    "bare_ipv6_and_port",
			input:   `dial tcp 2001:db8::1:5432 failed on port 22`,
			leaks:   []string{"2001:db8::1", "port 22"},
			markers: []string{"[REDACTED_HOST]"},
		},
		{
			name:     "ssh_user_at_bracketed_ipv6",
			input:    `ssh alice@[2001:db8::1]:22 failed`,
			leaks:    []string{"alice", "2001:db8::1"},
			preserve: []string{"failed"},
			markers:  []string{"[REDACTED_SSH]"},
		},
		{
			name:    "bracketed_ssh_user_at_host",
			input:   `target [alice@backup.example.com] failed`,
			leaks:   []string{"alice@backup.example.com", "backup.example.com"},
			markers: []string{"[REDACTED_SSH]"},
		},
		{
			name:     "unix_path_with_spaces",
			input:    `open /Users/bob/Library/Application Support/hub-data/status.json: permission denied`,
			leaks:    []string{"Application Support", "hub-data", "/Users/bob"},
			preserve: []string{"permission denied"},
			markers:  []string{"[REDACTED_PATH]"},
		},
		{
			name:    "windows_path_with_spaces",
			input:   `open C:\Program Files\Persona\status.json: failed`,
			leaks:   []string{"Program Files", "Persona", `C:\Program`},
			markers: []string{"[REDACTED_PATH]"},
		},
		{
			name:    "windows_escaped_path_with_spaces",
			input:   `json C:\\Program Files\\Persona\\status.json failed`,
			leaks:   []string{"Program Files", "Persona"},
			markers: []string{"[REDACTED_PATH]"},
		},
		{
			name:    "ssh_target_with_spaced_path",
			input:   `rsync backup.example.com:~/My Backups/hub-data/: failed`,
			leaks:   []string{"backup.example.com", "My Backups", "hub-data"},
			markers: []string{"[REDACTED_SSH]"},
		},
		{
			name:     "unix_final_segment_with_space",
			input:    `open /Users/bob/My Documents: failed`,
			leaks:    []string{"My Documents", "/Users/bob"},
			preserve: []string{"failed"},
			markers:  []string{"[REDACTED_PATH]"},
		},
		{
			name:     "windows_final_segment_with_space",
			input:    `open C:\Users\alice\My Documents: failed`,
			leaks:    []string{"My Documents", "alice"},
			preserve: []string{"failed"},
			markers:  []string{"[REDACTED_PATH]"},
		},
		{
			name:    "pem_block",
			input:   "-----BEGIN PRIVATE KEY-----\nMIIBVQIBADANBgkqhkiG9w0BAQEFAASC\n-----END PRIVATE KEY-----",
			leaks:   []string{"MIIBVQIBADAN"},
			markers: []string{"[REDACTED_PEM]"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := RedactToolText(tc.input)
			for _, leak := range tc.leaks {
				if strings.Contains(got, leak) {
					t.Errorf("RedactToolText leaked %q in %q", leak, got)
				}
			}
			for _, keep := range tc.preserve {
				if !strings.Contains(got, keep) {
					t.Errorf("RedactToolText dropped %q in %q", keep, got)
				}
			}
			for _, marker := range tc.markers {
				if !strings.Contains(got, marker) {
					t.Errorf("RedactToolText missing marker %q in %q", marker, got)
				}
			}
		})
	}
}

func TestRedactToolTextKeepsTimestampsAndMetricsReadable(t *testing.T) {
	for _, safe := range []string{
		"status ok at 2026-12-28T03:30:00Z limit 36h",
		"2026-12-28T03:30:00Z (2h ago) · 12.30 MiB",
		"DB daily 14 · weekly 4 · files 14 · disk 7.2G",
		"error: permission denied",
	} {
		if got := RedactToolText(safe); got != safe {
			t.Errorf("RedactToolText(%q) = %q, want unchanged", safe, got)
		}
	}
}

func TestRedactToolTextForConfigScrubsConfiguredTargets(t *testing.T) {
	cfg, err := ParseConfig([]byte(`{
		"execution_mode": "builtin",
		"persona_home": "/srv/alice/.persona",
		"backup_dir": "/srv/alice/backups/hub-data",
		"remote_host": "alice@backup.example.com",
		"remote_dir": "backups/hub-mirror"
	}`), "/srv/alice")
	if err != nil {
		t.Fatal(err)
	}
	input := strings.Join([]string{
		`open /srv/alice/backups/hub-data/status.json: permission denied`,
		`ssh alice@backup.example.com:~/backups/hub-mirror failed`,
		`rsync backup.example.com:backups/hub-mirror/ failed`,
		`C:\Users\alice\backups\hub-data\status.json`,
		`postgres://pguser:s3cr3tPass@127.0.0.1:5432/persona`,
		`password=topsecret token=jd_0123456789abcdef`,
	}, " | ")
	got := RedactToolTextForConfig(input, cfg)
	for _, leak := range []string{
		"/srv/alice", "alice", "backup.example.com", "hub-mirror",
		`C:\Users`, "pguser", "s3cr3tPass", "127.0.0.1", "topsecret", "jd_0123456789abcdef",
	} {
		if strings.Contains(got, leak) {
			t.Errorf("RedactToolTextForConfig leaked %q in %q", leak, got)
		}
	}
	if !strings.Contains(got, "[REDACTED_PATH]") || !strings.Contains(got, "[REDACTED_URL]") {
		t.Fatalf("expected redaction markers, got %q", got)
	}
}

func TestRedactToolTextForConfigScrubsBareRemoteAlias(t *testing.T) {
	remote, err := ParseRemoteTarget("backup-host", "backups/hub")
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		Mode: ModeBuiltin,
		Builtin: BuiltinConfig{
			BackupDir:   "/home/tester/backups/hub-data",
			PersonaHome: "/home/tester/.persona",
			Remote:      remote,
		},
	}
	got := RedactToolTextForConfig("ssh: connect to host backup-host timed out while syncing backups/hub", cfg)
	if strings.Contains(got, "backup-host") || strings.Contains(got, "backups/hub") {
		t.Fatalf("configured remote alias leaked: %q", got)
	}
	if !strings.Contains(got, "timed out") {
		t.Fatalf("benign detail lost: %q", got)
	}
}

func TestRedactToolTextIsIdempotent(t *testing.T) {
	inputs := []string{
		`password=topsecret token=jd_0123456789abcdef`,
		`ssh alice@backup.example.com:22 key /home/alice/.ssh/id_rsa`,
		`postgres://pguser:s3cr3t@127.0.0.1:5432/persona`,
		`C:\\Users\\alice\\backups\\hub-data\\status.json`,
		`\\fileserver\backups\hub-data`,
		`Authorization: Bearer abc.def.ghi`,
	}
	for _, input := range inputs {
		once := RedactToolText(input)
		twice := RedactToolText(once)
		if twice != once {
			t.Errorf("RedactToolText is not idempotent for %q:\nonce:  %q\ntwice: %q", input, once, twice)
		}
	}
}

func TestToolOutputsKeepFixedCopyWhenConfigSharesCommonWords(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	remote, err := ParseRemoteTarget("backup@mybox.lan", "backups")
	if err != nil {
		t.Fatal(err)
	}
	backupDir := filepath.Join(t.TempDir(), "backups")
	mustMkdirAll(t, filepath.Join(backupDir, "db", "daily", "2026-12-28T033000+0000"))
	raw := []byte(`{
		"snapshot":"2026-12-28T033000+0000",
		"started_at":"2026-12-28T03:30:00Z",
		"local_ok":false,
		"error":"ssh backup@mybox.lan:backups/hub failed on /home/tester/backups/status.json"
	}`)
	cfg := Config{
		Mode:            ModeBuiltin,
		StatusFile:      filepath.Join(backupDir, "status.json"),
		LogFile:         filepath.Join(backupDir, "backup.log"),
		StaleAfterHours: 36,
		AlertOnDegraded: true,
		Builtin:         BuiltinConfig{BackupDir: backupDir, Remote: remote},
	}
	svc := newToolTestService(now, func(string, int64) ([]byte, error) { return raw, nil })
	svc.config.Store(&cfg)

	statusText := svc.toolStatusText(cfg, statusToolArgs{IncludeProblems: true})
	for _, keep := range []string{
		"Persona Hub backup check",
		"Database backup:",
		"File snapshots:",
		"Problems:",
		"Guidance:",
	} {
		if !strings.Contains(statusText, keep) {
			t.Errorf("status output lost fixed copy %q:\n%s", keep, statusText)
		}
	}
	for _, leak := range []string{"backup@mybox.lan", "mybox.lan", "backups/hub", "/home/tester", backupDir} {
		if strings.Contains(statusText, leak) {
			t.Errorf("status output leaked %q:\n%s", leak, statusText)
		}
	}

	snapText := svc.toolSnapshotsText(cfg, 10)
	if !strings.Contains(snapText, "Recent Hub backup snapshots") {
		t.Errorf("snapshots output lost fixed title:\n%s", snapText)
	}
	if strings.Contains(snapText, backupDir) || strings.Contains(snapText, "backup@mybox.lan") {
		t.Errorf("snapshots output leaked config target:\n%s", snapText)
	}

	view, err := svc.renderUI(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: PageID, Locale: "en", UIVersion: 1,
	}})
	if err != nil {
		t.Fatal(err)
	}
	viewJSON, _ := json.Marshal(view)
	for _, keep := range []string{"Hub Backup", "Recent backup snapshots", "Local backup"} {
		if !strings.Contains(string(viewJSON), keep) {
			t.Errorf("view lost fixed copy %q", keep)
		}
	}
	for _, leak := range []string{"backup@mybox.lan", "mybox.lan", "backups/hub", backupDir} {
		if strings.Contains(string(viewJSON), leak) {
			t.Errorf("view leaked %q", leak)
		}
	}

	// Counts labels stay intact even when the configured remote user/dir matches label words.
	countsRemote, err := ParseRemoteTarget("daily@mybox.lan", "weekly")
	if err != nil {
		t.Fatal(err)
	}
	countsRaw := []byte(`{
		"snapshot":"2026-12-28T033000+0000",
		"started_at":"2026-12-28T03:30:00Z",
		"local_ok":true,
		"remote_ok":true,
		"local_counts":{"db_daily":2,"db_weekly":1,"files_daily":2,"total_disk":"ssh daily@mybox.lan:weekly/hub"},
		"remote":{"duration_sec":1.5,"remote_db_daily":2,"remote_db_weekly":1,"remote_files_daily":2,"remote_total_du":"ssh daily@mybox.lan:weekly/hub"}
	}`)
	countsCfg := cfg
	countsCfg.Builtin.Remote = countsRemote
	countsSvc := newToolTestService(now, func(string, int64) ([]byte, error) { return countsRaw, nil })
	countsSvc.config.Store(&countsCfg)
	countsText := countsSvc.toolStatusText(countsCfg, statusToolArgs{IncludeProblems: true})
	for _, keep := range []string{"DB daily 2", "weekly 1", "files 2"} {
		if !strings.Contains(countsText, keep) {
			t.Errorf("counts output lost fixed label %q:\n%s", keep, countsText)
		}
	}
	for _, leak := range []string{"daily@mybox.lan", "mybox.lan", "weekly/hub"} {
		if strings.Contains(countsText, leak) {
			t.Errorf("counts output leaked %q:\n%s", leak, countsText)
		}
	}
}

func TestRedactToolTextScrubsDatabaseAuthUsernames(t *testing.T) {
	cases := []struct {
		name     string
		input    string
		leaks    []string
		preserve []string
	}{
		{
			name:     "pg_fatal_for_user_quoted",
			input:    `FATAL: password authentication failed for user "alice"`,
			leaks:    []string{"alice"},
			preserve: []string{`password authentication failed for user `, `[REDACTED]`},
		},
		{
			name:     "role_quoted_does_not_exist",
			input:    `role "alice" does not exist`,
			leaks:    []string{"alice"},
			preserve: []string{`role `, `does not exist`, `[REDACTED]`},
		},
		{
			name:     "for_user_single_quote",
			input:    `for user 'alice'`,
			leaks:    []string{"alice"},
			preserve: []string{`for user `, `[REDACTED]`},
		},
		{
			name:     "for_user_bare",
			input:    `for user alice`,
			leaks:    []string{"alice"},
			preserve: []string{`for user `, `[REDACTED]`},
		},
		{
			name:     "role_bare_does_not_exist",
			input:    `role alice does not exist`,
			leaks:    []string{"alice"},
			preserve: []string{`role `, `does not exist`, `[REDACTED]`},
		},
		{
			name:     "user_assignment",
			input:    `user=alice`,
			leaks:    []string{"alice"},
			preserve: []string{`user=`, `[REDACTED]`},
		},
		{
			name:     "username_assignment",
			input:    `username=alice`,
			leaks:    []string{"alice"},
			preserve: []string{`username=`, `[REDACTED]`},
		},
		{
			name:     "pguser_assignment",
			input:    `PGUSER=alice`,
			leaks:    []string{"alice"},
			preserve: []string{`PGUSER=`, `[REDACTED]`},
		},
		{
			name:     "quoted_user_assignment",
			input:    `user="alice"`,
			leaks:    []string{"alice"},
			preserve: []string{`user="`, `[REDACTED]`},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := RedactToolText(tc.input)
			for _, leak := range tc.leaks {
				if strings.Contains(got, leak) {
					t.Errorf("RedactToolText leaked %q in %q", leak, got)
				}
			}
			for _, keep := range tc.preserve {
				if !strings.Contains(got, keep) {
					t.Errorf("RedactToolText dropped %q in %q", keep, got)
				}
			}
			if again := RedactToolText(got); again != got {
				t.Errorf("RedactToolText is not idempotent for %q: once=%q twice=%q", tc.input, got, again)
			}
		})
	}
}

func TestRedactToolTextScrubsPureWordResolveHostnameAliases(t *testing.T) {
	cases := []struct {
		name     string
		input    string
		leaks    []string
		preserve []string
	}{
		{
			name:     "resolve_hostname_colon",
			input:    `ssh: Could not resolve hostname backup: Name or service not known`,
			leaks:    []string{"hostname backup", "backup:"},
			preserve: []string{`Could not resolve hostname `, `Name or service not known`, `[REDACTED_HOST]`},
		},
		{
			name:     "host_colon",
			input:    `ssh: connect to host backup: Connection refused`,
			leaks:    []string{"host backup"},
			preserve: []string{`connect to host `, `Connection refused`, `[REDACTED_HOST]`},
		},
		{
			name:     "host_quoted",
			input:    `ssh: connect to host "backup" failed`,
			leaks:    []string{`"backup"`},
			preserve: []string{`host "`, `[REDACTED_HOST]`},
		},
		{
			name:     "hostname_eol",
			input:    `ssh: Could not resolve hostname backup`,
			leaks:    []string{"hostname backup"},
			preserve: []string{`Could not resolve hostname `, `[REDACTED_HOST]`},
		},
		{
			name:     "host_punctuation",
			input:    `connect to host backup, then failed`,
			leaks:    []string{"host backup"},
			preserve: []string{`[REDACTED_HOST]`, `then failed`},
		},
		{
			name:     "host_error_phrase",
			input:    `connect to host backup timed out`,
			leaks:    []string{"host backup"},
			preserve: []string{`[REDACTED_HOST]`, `timed out`},
		},
		{
			name:     "resolve_host_eol",
			input:    `resolve host backup`,
			leaks:    []string{"host backup"},
			preserve: []string{`resolve host `, `[REDACTED_HOST]`},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := RedactToolText(tc.input)
			for _, leak := range tc.leaks {
				if strings.Contains(got, leak) {
					t.Errorf("RedactToolText leaked %q in %q", leak, got)
				}
			}
			for _, keep := range tc.preserve {
				if !strings.Contains(got, keep) {
					t.Errorf("RedactToolText dropped %q in %q", keep, got)
				}
			}
			if again := RedactToolText(got); again != got {
				t.Errorf("RedactToolText is not idempotent for %q: once=%q twice=%q", tc.input, got, again)
			}
		})
	}
}

func TestRedactToolTextLeavesFixedCopyIntact(t *testing.T) {
	for _, fixed := range []string{
		wordsFor("en").text("tool_hint_sandbox"),
		wordsFor("en").text("tool_hint_degraded"),
		wordsFor("en").text("tool_hint_failed"),
		wordsFor("en").text("tool_status_title"),
		wordsFor("en").text("tool_snapshots_title"),
		"Host access was denied. Disable the extension sandbox for Hub Backup in extension settings, then retry.",
		"Persona Hub backup check",
		"Recent Hub backup snapshots",
	} {
		if got := RedactToolText(fixed); got != fixed {
			t.Errorf("RedactToolText altered fixed copy:\n in: %q\nout: %q", fixed, got)
		}
	}
}

func TestRedactToolTextScrubsOpenSSHHostPortPhrase(t *testing.T) {
	input := `ssh: connect to host backup port 2222: Connection refused`
	want := `ssh: connect to host [REDACTED_HOST] port [REDACTED_PORT]: Connection refused`
	got := RedactToolText(input)
	if got != want {
		t.Fatalf("RedactToolText(%q) = %q, want %q", input, got, want)
	}
	for _, leak := range []string{"host backup", "backup port", "2222"} {
		if strings.Contains(got, leak) {
			t.Errorf("RedactToolText leaked %q in %q", leak, got)
		}
	}
	for _, keep := range []string{`connect to host `, `port `, `: Connection refused`} {
		if !strings.Contains(got, keep) {
			t.Errorf("RedactToolText dropped %q in %q", keep, got)
		}
	}
	if again := RedactToolText(got); again != got {
		t.Fatalf("RedactToolText is not idempotent: once=%q twice=%q", got, again)
	}
}

func TestRedactToolTextScrubsLibpqHostAndPortErrors(t *testing.T) {
	cases := []struct {
		name     string
		input    string
		want     string
		leaks    []string
		preserve []string
	}{
		{
			name:     "pg_hba_quoted_user_without_for",
			input:    `FATAL: no pg_hba.conf entry for host "198.51.100.23", user "alice", database "persona", SSL off`,
			want:     `FATAL: no pg_hba.conf entry for host "[REDACTED_HOST]", user "[REDACTED]", database "persona", SSL off`,
			leaks:    []string{"alice", "198.51.100.23"},
			preserve: []string{`user "[REDACTED]"`, `database "persona"`, `SSL off`},
		},
		{
			name:     "pg_hba_single_quoted_user_without_for",
			input:    `FATAL: no pg_hba.conf entry for host "198.51.100.23", user 'alice', database "persona"`,
			want:     `FATAL: no pg_hba.conf entry for host "[REDACTED_HOST]", user '[REDACTED]', database "persona"`,
			leaks:    []string{"alice"},
			preserve: []string{`user '[REDACTED]'`, `database "persona"`},
		},
		{
			name:     "translate_host_name_quoted",
			input:    `could not translate host name "backup" to address: Name or service not known`,
			want:     `could not translate host name "[REDACTED_HOST]" to address: Name or service not known`,
			leaks:    []string{`"backup"`, "host name \"backup\""},
			preserve: []string{`host name "[REDACTED_HOST]"`, `to address: Name or service not known`},
		},
		{
			name:     "translate_host_name_bare",
			input:    `could not translate host name backup to address`,
			want:     `could not translate host name [REDACTED_HOST] to address`,
			leaks:    []string{"host name backup"},
			preserve: []string{`host name [REDACTED_HOST]`, `to address`},
		},
		{
			name:     "server_at_quoted_with_port",
			input:    `connection to server at "backup", port 5432 failed: Connection refused`,
			want:     `connection to server at "[REDACTED_HOST]", port [REDACTED_PORT] failed: Connection refused`,
			leaks:    []string{`"backup"`, "5432"},
			preserve: []string{`server at "[REDACTED_HOST]"`, `, port [REDACTED_PORT]`, `failed: Connection refused`},
		},
		{
			name:     "server_at_bare_with_port",
			input:    `connection to server at backup, port 5432 failed: Connection refused`,
			want:     `connection to server at [REDACTED_HOST], port [REDACTED_PORT] failed: Connection refused`,
			leaks:    []string{"server at backup", "5432"},
			preserve: []string{`server at [REDACTED_HOST]`, `, port [REDACTED_PORT]`, `failed: Connection refused`},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := RedactToolText(tc.input)
			if got != tc.want {
				t.Fatalf("RedactToolText(%q) = %q, want %q", tc.input, got, tc.want)
			}
			for _, leak := range tc.leaks {
				if strings.Contains(got, leak) {
					t.Errorf("RedactToolText leaked %q in %q", leak, got)
				}
			}
			for _, keep := range tc.preserve {
				if !strings.Contains(got, keep) {
					t.Errorf("RedactToolText dropped %q in %q", keep, got)
				}
			}
			if again := RedactToolText(got); again != got {
				t.Fatalf("RedactToolText is not idempotent: once=%q twice=%q", got, again)
			}
		})
	}
}

func TestRedactToolTextHandlesIPv6BeforeHostAliasRules(t *testing.T) {
	cases := []struct {
		name     string
		input    string
		want     string
		leaks    []string
		preserve []string
	}{
		{
			name:     "server_at_bare_ipv6_with_port",
			input:    `connection to server at fe80::1, port 5432 failed: Connection refused`,
			want:     `connection to server at [REDACTED_HOST], port [REDACTED_PORT] failed: Connection refused`,
			leaks:    []string{"fe80", "::1", "5432"},
			preserve: []string{`server at [REDACTED_HOST]`, `, port [REDACTED_PORT]`, `failed: Connection refused`},
		},
		{
			name:     "server_at_full_ipv6_with_port",
			input:    `connection to server at 2001:db8:85a3::8a2e:370:7334, port 5432 failed`,
			want:     `connection to server at [REDACTED_HOST], port [REDACTED_PORT] failed`,
			leaks:    []string{"2001", "db8", "85a3", "8a2e", "370", "7334", "5432"},
			preserve: []string{`server at [REDACTED_HOST]`, `, port [REDACTED_PORT]`},
		},
		{
			name:     "translate_host_name_bare_ipv6",
			input:    `could not translate host name 2001:db8::1 to address`,
			want:     `could not translate host name [REDACTED_HOST] to address`,
			leaks:    []string{"2001", "db8", "::1"},
			preserve: []string{`host name [REDACTED_HOST]`, `to address`},
		},
		{
			name:     "connect_to_host_ipv6_port",
			input:    `connect to host fe80::1 port 22: Connection refused`,
			want:     `connect to host [REDACTED_HOST] port [REDACTED_PORT]: Connection refused`,
			leaks:    []string{"fe80", "::1", "port 22"},
			preserve: []string{`connect to host [REDACTED_HOST]`, ` port [REDACTED_PORT]: Connection refused`},
		},
		{
			name:     "server_at_bracketed_quoted_ipv6_with_port",
			input:    `connection to server at "[2001:db8::1]", port 5432 failed`,
			want:     `connection to server at "[REDACTED_HOST]", port [REDACTED_PORT] failed`,
			leaks:    []string{"2001", "db8", "::1", "5432"},
			preserve: []string{`server at "[REDACTED_HOST]"`, `, port [REDACTED_PORT]`},
		},
		{
			name:     "already_redacted_server_marker_still_redacts_port",
			input:    `connection to server at [REDACTED_HOST], port 5432 failed`,
			want:     `connection to server at [REDACTED_HOST], port [REDACTED_PORT] failed`,
			leaks:    []string{"5432"},
			preserve: []string{`server at [REDACTED_HOST]`, `, port [REDACTED_PORT]`},
		},
		{
			name:     "already_redacted_quoted_server_marker_still_redacts_port",
			input:    `connection to server at "[REDACTED_HOST]", port 5432 failed`,
			want:     `connection to server at "[REDACTED_HOST]", port [REDACTED_PORT] failed`,
			leaks:    []string{"5432"},
			preserve: []string{`server at "[REDACTED_HOST]"`, `, port [REDACTED_PORT]`},
		},
		{
			name:     "already_redacted_host_marker_still_redacts_port",
			input:    `connect to host [REDACTED_HOST] port 22: Connection refused`,
			want:     `connect to host [REDACTED_HOST] port [REDACTED_PORT]: Connection refused`,
			leaks:    []string{"port 22"},
			preserve: []string{`connect to host [REDACTED_HOST]`, ` port [REDACTED_PORT]: Connection refused`},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := RedactToolText(tc.input)
			if got != tc.want {
				t.Fatalf("RedactToolText(%q) = %q, want %q", tc.input, got, tc.want)
			}
			for _, leak := range tc.leaks {
				if strings.Contains(got, leak) {
					t.Errorf("RedactToolText leaked %q in %q", leak, got)
				}
			}
			for _, keep := range tc.preserve {
				if !strings.Contains(got, keep) {
					t.Errorf("RedactToolText dropped %q in %q", keep, got)
				}
			}
			if again := RedactToolText(got); again != got {
				t.Fatalf("RedactToolText is not idempotent: once=%q twice=%q", got, again)
			}
		})
	}

	for _, ts := range []string{
		`2026-12-29T07:50:00Z`,
		`backup finished at 2026-12-29T07:50:00Z ok`,
		`elapsed 12:34:56`,
	} {
		if got := RedactToolText(ts); got != ts {
			t.Errorf("RedactToolText altered timestamp text %q to %q", ts, got)
		}
	}
}

func TestRedactToolTextBareIPv6BoundariesAndAdjacentLiterals(t *testing.T) {
	// Adjacent IPv6 literals and zone IDs are fully redacted in one pass and stay idempotent.
	for _, tc := range []struct {
		name     string
		input    string
		want     string
		leaks    []string
		preserve []string
	}{
		{
			name:     "adjacent_ipv6_literals_single_pass",
			input:    `fe80::1,2001:db8::1`,
			want:     `[REDACTED_HOST],[REDACTED_HOST]`,
			leaks:    []string{"fe80", "2001", "db8", "::1"},
			preserve: []string{`,`},
		},
		{
			name:     "ipv6_with_zone_id",
			input:    `fe80::1%eth0`,
			want:     `[REDACTED_HOST]`,
			leaks:    []string{"fe80", "eth0"},
			preserve: []string{},
		},
		{
			name:     "ipv6_zone_id_with_adjacent_literal",
			input:    `fe80::1%eth0,2001:db8::1`,
			want:     `[REDACTED_HOST],[REDACTED_HOST]`,
			leaks:    []string{"fe80", "eth0", "2001", "db8", "::1"},
			preserve: []string{`,`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := RedactToolText(tc.input)
			if got != tc.want {
				t.Fatalf("RedactToolText(%q) = %q, want %q", tc.input, got, tc.want)
			}
			for _, leak := range tc.leaks {
				if strings.Contains(got, leak) {
					t.Errorf("RedactToolText leaked %q in %q", leak, got)
				}
			}
			for _, keep := range tc.preserve {
				if !strings.Contains(got, keep) {
					t.Errorf("RedactToolText dropped %q in %q", keep, got)
				}
			}
			if again := RedactToolText(got); again != got {
				t.Fatalf("RedactToolText is not idempotent: once=%q twice=%q", got, again)
			}
		})
	}

	// Non-hex letters and C++/SQL scopes must not be mistaken for IPv6 boundaries.
	for _, fixed := range []string{
		`failed:: check`,
		`error:: failed`,
		`std::bad`,
		`cast(x::int)`,
		`std::vector<int> v`,
	} {
		if got := RedactToolText(fixed); got != fixed {
			t.Errorf("RedactToolText altered non-IPv6 text %q to %q", fixed, got)
		}
	}
}

func TestRedactToolTextNetipIPv6EdgeCases(t *testing.T) {
	cases := []struct {
		name     string
		input    string
		want     string
		leaks    []string
		preserve []string
	}{
		{
			name:     "trailing_single_colon_diagnostic",
			input:    `64 bytes from 2001:db8::1: icmp_seq=1`,
			want:     `64 bytes from [REDACTED_HOST]: icmp_seq=1`,
			leaks:    []string{"2001", "db8", "::1"},
			preserve: []string{`[REDACTED_HOST]:`, `icmp_seq=1`},
		},
		{
			name:     "leading_single_colon_label",
			input:    `host:2001:db8::1`,
			want:     `host:[REDACTED_HOST]`,
			leaks:    []string{"2001", "db8", "::1"},
			preserve: []string{`host:`},
		},
		{
			name:     "leading_label_and_trailing_colon",
			input:    `host:2001:db8::1:`,
			want:     `host:[REDACTED_HOST]:`,
			leaks:    []string{"2001", "db8", "::1"},
			preserve: []string{`host:`, `:`},
		},
		{
			name:     "compressed_ipv6_five_digit_port",
			input:    `2001:db8::1:54321`,
			want:     `[REDACTED_HOST]`,
			leaks:    []string{"2001", "db8", "::1", "54321"},
			preserve: []string{},
		},
		{
			name:     "compressed_ipv6_max_port",
			input:    `2001:db8::1:65535`,
			want:     `[REDACTED_HOST]`,
			leaks:    []string{"2001", "db8", "::1", "65535"},
			preserve: []string{},
		},
		{
			name:     "nat64_ipv4_embedded_ipv6",
			input:    `64:ff9b:0:0:0:0:192.0.2.1`,
			want:     `[REDACTED_HOST]`,
			leaks:    []string{"64", "ff9b", "192.0.2.1"},
			preserve: []string{},
		},
		{
			name:     "ipv4_mapped_ipv6",
			input:    `::ffff:192.0.2.1`,
			want:     `[REDACTED_HOST]`,
			leaks:    []string{"ffff", "192.0.2.1"},
			preserve: []string{},
		},
		{
			name:     "label_with_ipv6_and_port",
			input:    `peer:2001:db8::1:54321`,
			want:     `peer:[REDACTED_HOST]`,
			leaks:    []string{"2001", "db8", "::1", "54321"},
			preserve: []string{`peer:`},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := RedactToolText(tc.input)
			if got != tc.want {
				t.Fatalf("RedactToolText(%q) = %q, want %q", tc.input, got, tc.want)
			}
			for _, leak := range tc.leaks {
				if strings.Contains(got, leak) {
					t.Errorf("RedactToolText leaked %q in %q", leak, got)
				}
			}
			for _, keep := range tc.preserve {
				if !strings.Contains(got, keep) {
					t.Errorf("RedactToolText dropped %q in %q", keep, got)
				}
			}
			if again := RedactToolText(got); again != got {
				t.Fatalf("RedactToolText is not idempotent: once=%q twice=%q", got, again)
			}
		})
	}

	for _, fixed := range []string{
		`failed:: check`,
		`error:: failed`,
		`std::bad`,
		`cast(x::int)`,
		`std::vector<int> v`,
		`2026-12-29T07:50:00Z`,
		`elapsed 12:34:56`,
	} {
		if got := RedactToolText(fixed); got != fixed {
			t.Errorf("RedactToolText altered non-IPv6 text %q to %q", fixed, got)
		}
	}
}

func TestRedactToolTextIPv6PunctuationBracketAndPrefixEdges(t *testing.T) {
	cases := []struct {
		name     string
		input    string
		want     string
		leaks    []string
		preserve []string
	}{
		{
			name:     "trailing_period_ipv6",
			input:    `Failed to connect to 2001:db8::1.`,
			want:     `Failed to connect to [REDACTED_HOST].`,
			leaks:    []string{"2001", "db8", "::1"},
			preserve: []string{`[REDACTED_HOST].`, `Failed to connect to `},
		},
		{
			name:     "trailing_bang_ipv6",
			input:    `Cannot reach fe80::1!`,
			want:     `Cannot reach [REDACTED_HOST]!`,
			leaks:    []string{"fe80", "::1"},
			preserve: []string{`[REDACTED_HOST]!`},
		},
		{
			name:     "trailing_question_nat64",
			input:    `connect to 64:ff9b:0:0:0:0:192.0.2.1?`,
			want:     `connect to [REDACTED_HOST]?`,
			leaks:    []string{"64", "ff9b", "192.0.2.1"},
			preserve: []string{`[REDACTED_HOST]?`},
		},
		{
			name:     "trailing_period_ipv6_port",
			input:    `2001:db8::1:54321.`,
			want:     `[REDACTED_HOST].`,
			leaks:    []string{"2001", "db8", "::1", "54321"},
			preserve: []string{`[REDACTED_HOST].`},
		},
		{
			name:     "trailing_punctuation_and_colon",
			input:    `connect to 2001:db8::1.:`,
			want:     `connect to [REDACTED_HOST].:`,
			leaks:    []string{"2001", "db8", "::1"},
			preserve: []string{`[REDACTED_HOST].:`},
		},
		{
			name:     "bracketed_zone_with_port",
			input:    `[fe80::1%eth0]:54321`,
			want:     `[REDACTED_HOST]`,
			leaks:    []string{"fe80", "eth0", "54321"},
			preserve: []string{},
		},
		{
			name:     "bracketed_ipv4_mapped_with_port",
			input:    `[::ffff:192.0.2.1]:54321`,
			want:     `[REDACTED_HOST]`,
			leaks:    []string{"ffff", "192.0.2.1", "54321"},
			preserve: []string{},
		},
		{
			name:     "bracketed_nat64_with_port",
			input:    `[64:ff9b:0:0:0:0:192.0.2.1]:54321`,
			want:     `[REDACTED_HOST]`,
			leaks:    []string{"64", "ff9b", "192.0.2.1", "54321"},
			preserve: []string{},
		},
		{
			name:     "bracketed_zone_without_port",
			input:    `connect to [fe80::1%eth0] now`,
			want:     `connect to [REDACTED_HOST] now`,
			leaks:    []string{"fe80", "eth0"},
			preserve: []string{`connect to `, ` now`},
		},
		{
			name:     "multi_label_prefix",
			input:    `error:host:2001:db8::1`,
			want:     `error:host:[REDACTED_HOST]`,
			leaks:    []string{"2001", "db8", "::1"},
			preserve: []string{`error:host:`},
		},
		{
			name:     "multi_label_prefix_with_period",
			input:    `error:host:2001:db8::1.`,
			want:     `error:host:[REDACTED_HOST].`,
			leaks:    []string{"2001", "db8", "::1"},
			preserve: []string{`error:host:`, `[REDACTED_HOST].`},
		},
		{
			name:     "three_label_prefix",
			input:    `x:y:z:2001:db8::1`,
			want:     `x:y:z:[REDACTED_HOST]`,
			leaks:    []string{"2001", "db8", "::1"},
			preserve: []string{`x:y:z:`},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := RedactToolText(tc.input)
			if got != tc.want {
				t.Fatalf("RedactToolText(%q) = %q, want %q", tc.input, got, tc.want)
			}
			for _, leak := range tc.leaks {
				if strings.Contains(got, leak) {
					t.Errorf("RedactToolText leaked %q in %q", leak, got)
				}
			}
			for _, keep := range tc.preserve {
				if !strings.Contains(got, keep) {
					t.Errorf("RedactToolText dropped %q in %q", keep, got)
				}
			}
			if again := RedactToolText(got); again != got {
				t.Fatalf("RedactToolText is not idempotent: once=%q twice=%q", got, again)
			}
		})
	}

	for _, fixed := range []string{
		`failed:: check`,
		`error:: failed`,
		`std::bad`,
		`cast(x::int)`,
		`2026-12-29T07:50:00Z`,
	} {
		if got := RedactToolText(fixed); got != fixed {
			t.Errorf("RedactToolText altered non-IPv6 text %q to %q", fixed, got)
		}
	}
}

func TestRedactToolTextIPv6DelimiterWhitelistAndPortOverflow(t *testing.T) {
	cases := []struct {
		name     string
		input    string
		want     string
		leaks    []string
		preserve []string
	}{
		{
			name:     "backtick_wrapped_ipv6",
			input:    "`2001:db8::1`",
			want:     "`[REDACTED_HOST]`",
			leaks:    []string{"2001", "db8", "::1"},
			preserve: []string{"`[REDACTED_HOST]`"},
		},
		{
			name:     "markdown_star_wrapped_ipv6",
			input:    `**2001:db8::1**`,
			want:     `**[REDACTED_HOST]**`,
			leaks:    []string{"2001", "db8", "::1"},
			preserve: []string{`**[REDACTED_HOST]**`},
		},
		{
			name:     "tilde_wrapped_ipv6",
			input:    `~fe80::1~`,
			want:     `~[REDACTED_HOST]~`,
			leaks:    []string{"fe80", "::1"},
			preserve: []string{`~[REDACTED_HOST]~`},
		},
		{
			name:     "backtick_wrapped_ipv6_with_period",
			input:    "`2001:db8::1.`",
			want:     "`[REDACTED_HOST].`",
			leaks:    []string{"2001", "db8", "::1"},
			preserve: []string{"`[REDACTED_HOST].`"},
		},
		{
			name:     "full_ipv6_port_overflow_70000",
			input:    `2001:db8:0:0:0:0:0:1:70000`,
			want:     `[REDACTED_HOST]:70000`,
			leaks:    []string{"2001", "db8", "0:0:0:0"},
			preserve: []string{`[REDACTED_HOST]:70000`},
		},
		{
			name:     "compressed_ipv6_port_zero",
			input:    `2001:db8::1:0`,
			want:     `[REDACTED_HOST]`,
			leaks:    []string{"2001", "db8", "::1"},
			preserve: []string{`[REDACTED_HOST]`},
		},
		{
			name:     "compressed_ipv6_port_overflow_99999",
			input:    `2001:db8::1:99999`,
			want:     `[REDACTED_HOST]:99999`,
			leaks:    []string{"2001", "db8", "::1"},
			preserve: []string{`[REDACTED_HOST]:99999`},
		},
		{
			name:     "compressed_ipv6_port_overflow_123456",
			input:    `2001:db8::1:123456`,
			want:     `[REDACTED_HOST]:123456`,
			leaks:    []string{"2001", "db8", "::1"},
			preserve: []string{`[REDACTED_HOST]:123456`},
		},
		{
			name:     "label_prefix_with_port_overflow",
			input:    `error:host:2001:db8::1:70000`,
			want:     `error:host:[REDACTED_HOST]:70000`,
			leaks:    []string{"2001", "db8", "::1"},
			preserve: []string{`error:host:[REDACTED_HOST]:70000`},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := RedactToolText(tc.input)
			if got != tc.want {
				t.Fatalf("RedactToolText(%q) = %q, want %q", tc.input, got, tc.want)
			}
			for _, leak := range tc.leaks {
				if strings.Contains(got, leak) {
					t.Errorf("RedactToolText leaked %q in %q", leak, got)
				}
			}
			for _, keep := range tc.preserve {
				if !strings.Contains(got, keep) {
					t.Errorf("RedactToolText dropped %q in %q", keep, got)
				}
			}
			if again := RedactToolText(got); again != got {
				t.Fatalf("RedactToolText is not idempotent: once=%q twice=%q", got, again)
			}
		})
	}
}

func TestRedactToolTextIPv6DoubleColonTerminatedWithPort(t *testing.T) {
	cases := []struct {
		name     string
		input    string
		want     string
		leaks    []string
		preserve []string
	}{
		{
			name:     "double_colon_terminated_valid_port",
			input:    `2001:db8:::443`,
			want:     `[REDACTED_HOST]`,
			leaks:    []string{"2001", "db8", "443"},
			preserve: []string{`[REDACTED_HOST]`},
		},
		{
			name:     "double_colon_terminated_overflow_port",
			input:    `2001:db8:::70000`,
			want:     `[REDACTED_HOST]:70000`,
			leaks:    []string{"2001", "db8"},
			preserve: []string{`[REDACTED_HOST]:70000`},
		},
		{
			name:     "double_colon_terminated_zero_port",
			input:    `2001:db8:::0`,
			want:     `[REDACTED_HOST]:0`,
			leaks:    []string{"2001", "db8"},
			preserve: []string{`[REDACTED_HOST]:0`},
		},
		{
			name:     "fe80_double_colon_terminated_with_port",
			input:    `fe80:::22`,
			want:     `[REDACTED_HOST]`,
			leaks:    []string{"fe80", "22"},
			preserve: []string{`[REDACTED_HOST]`},
		},
		{
			name:     "label_prefix_double_colon_terminated_overflow_port",
			input:    `error:host:2001:db8:::70000`,
			want:     `error:host:[REDACTED_HOST]:70000`,
			leaks:    []string{"2001", "db8"},
			preserve: []string{`error:host:[REDACTED_HOST]:70000`},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := RedactToolText(tc.input)
			if got != tc.want {
				t.Fatalf("RedactToolText(%q) = %q, want %q", tc.input, got, tc.want)
			}
			for _, leak := range tc.leaks {
				if strings.Contains(got, leak) {
					t.Errorf("RedactToolText leaked %q in %q", leak, got)
				}
			}
			for _, keep := range tc.preserve {
				if !strings.Contains(got, keep) {
					t.Errorf("RedactToolText dropped %q in %q", keep, got)
				}
			}
			if again := RedactToolText(got); again != got {
				t.Fatalf("RedactToolText is not idempotent: once=%q twice=%q", got, again)
			}
		})
	}
}

func TestConnectorInboxStatusScheduleAndToastRedactSensitiveDetails(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	root := t.TempDir()
	backupDir := filepath.Join(root, "secret-backup-dir")
	personaHome := filepath.Join(root, "secret-persona-home")
	remote, err := ParseRemoteTarget("alice@backup-box.internal", "backups/hub-secret")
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
			PersonaHome: personaHome,
			BackupDir:   backupDir,
			Remote:      remote,
		},
	}

	raw := []byte(fmt.Sprintf(`{
		"snapshot":"2026-12-29T033000+0000",
		"started_at":"2026-12-29T03:30:00Z",
		"local_ok":false,
		"remote_ok":false,
		"error":"open %s/hub.json failed; ssh alice@[fe80::1%%eth0]:22; FATAL: password authentication failed for user \"pgalice\" on 2001:db8::1:5432; connect to host backup-box.internal port 2222; backups/hub-secret"
	}`, personaHome))

	leaks := []string{
		personaHome, backupDir, "secret-backup-dir", "secret-persona-home",
		"alice", "pgalice", "backup-box.internal", "hub-secret",
		"fe80::1", "eth0", "2001:db8::1", "5432", "2222",
	}

	svc := newService(deps{
		now:       func() time.Time { return now },
		homeDir:   func() (string, error) { return root, nil },
		readFile:  func(string, int64) ([]byte, error) { return raw, nil },
		readTail:  readTailLines,
		triggerer: &fakeRunner{result: TriggerResult{Outcome: TriggerFailed, Detail: "systemctl failed for /home/alice/unit on 198.51.100.10:22"}},
		cmdExec:   &fakeCmdExec{},
	})
	svc.config.Store(&cfg)

	st, err := svc.connStatus(context.Background(), wire.ConnectorParams{Contribution: ConnectorID})
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range leaks {
		if strings.Contains(st.Account, leak) {
			t.Errorf("connStatus.Account leaked %q in %q", leak, st.Account)
		}
	}

	collected, err := svc.connInboxCollect(context.Background(), wire.ConnectorParams{Contribution: ConnectorID})
	if err != nil || len(collected.Things) != 1 {
		t.Fatalf("connInboxCollect got %d things err=%v", len(collected.Things), err)
	}
	thing := collected.Things[0]
	for name, val := range map[string]string{
		"Preview": thing.Preview,
		"Context": thing.Context,
		"Why":     thing.Why,
	} {
		for _, leak := range leaks {
			if strings.Contains(val, leak) {
				t.Errorf("connInboxCollect.%s leaked %q in %q", name, leak, val)
			}
		}
	}

	actionRes, err := svc.handleAction(context.Background(), &ext.UIRequest{
		UIParams: wire.UIParams{Contribution: PageID, Action: ActionRunBackup, Locale: "en"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{personaHome, backupDir, "secret-persona-home", "secret-backup-dir"} {
		if strings.Contains(actionRes.Toast, leak) {
			t.Errorf("handleAction builtin toast leaked %q in %q", leak, actionRes.Toast)
		}
	}

	extCfg, err := ParseConfig(json.RawMessage(`{"execution_mode":"external","systemd_unit":"persona-backup.service"}`), root)
	if err != nil {
		t.Fatal(err)
	}
	svc.config.Store(&extCfg)
	extAct, err := svc.handleAction(context.Background(), &ext.UIRequest{
		UIParams: wire.UIParams{Contribution: PageID, Action: ActionRunBackup, Locale: "en"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"/home/alice", "198.51.100.10"} {
		if strings.Contains(extAct.Toast, leak) {
			t.Errorf("handleAction external toast leaked %q in %q", leak, extAct.Toast)
		}
	}
	_, schedErr := svc.handleSchedule(context.Background(), nil, wire.ScheduleRunParams{Contribution: ScheduleIDDaily})
	if schedErr == nil {
		t.Fatal("expected external schedule error")
	}
	for _, leak := range []string{"/home/alice", "198.51.100.10"} {
		if strings.Contains(schedErr.Error(), leak) {
			t.Errorf("handleSchedule external error leaked %q in %q", leak, schedErr.Error())
		}
	}
}

func TestRedactToolTextSSHIPv6ZonesMappedAndBracketedPaths(t *testing.T) {
	cases := []struct {
		name     string
		input    string
		want     string
		leaks    []string
		preserve []string
	}{
		{
			name:     "ssh_user_at_bracketed_ipv6_zone_port",
			input:    `ssh alice@[fe80::1%eth0]:22 failed`,
			want:     `ssh [REDACTED_SSH] failed`,
			leaks:    []string{"alice", "fe80", "eth0", "22"},
			preserve: []string{"ssh ", " failed"},
		},
		{
			name:     "ssh_user_at_bracketed_ipv4_mapped_ipv6",
			input:    `ssh alice@[::ffff:192.0.2.1]:2222 failed`,
			want:     `ssh [REDACTED_SSH] failed`,
			leaks:    []string{"alice", "ffff", "192.0.2.1", "2222"},
			preserve: []string{"ssh ", " failed"},
		},
		{
			name:     "ssh_user_at_bare_loopback_ipv6",
			input:    `ssh alice@::1 failed`,
			want:     `ssh [REDACTED_SSH] failed`,
			leaks:    []string{"alice", "::1"},
			preserve: []string{"ssh ", " failed"},
		},
		{
			name:     "rsync_bracketed_ipv6_relative_path",
			input:    `rsync [2001:db8::1]:backups/hub-data/: failed`,
			want:     `rsync [REDACTED_SSH]: failed`,
			leaks:    []string{"2001", "db8", "backups/hub-data"},
			preserve: []string{"rsync ", ": failed"},
		},
		{
			name:     "rsync_bracketed_ipv6_zone_home_path",
			input:    `rsync [fe80::1%eth0]:~/backups/hub-data/: failed`,
			want:     `rsync [REDACTED_SSH]: failed`,
			leaks:    []string{"fe80", "eth0", "backups/hub-data"},
			preserve: []string{"rsync ", ": failed"},
		},
		{
			name:     "non_ipv6_bracket_not_false_matched",
			input:    `item [42]:ok/done`,
			want:     `item [42]:ok/done`,
			preserve: []string{`[42]:ok/done`},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := RedactToolText(tc.input)
			if got != tc.want {
				t.Fatalf("RedactToolText(%q) = %q, want %q", tc.input, got, tc.want)
			}
			for _, leak := range tc.leaks {
				if strings.Contains(got, leak) {
					t.Errorf("leaked %q in %q", leak, got)
				}
			}
			for _, keep := range tc.preserve {
				if !strings.Contains(got, keep) {
					t.Errorf("dropped %q in %q", keep, got)
				}
			}
			if again := RedactToolText(got); again != got {
				t.Fatalf("not idempotent: once=%q twice=%q", got, again)
			}
		})
	}

	remote, err := ParseRemoteTarget("backup", "mirror/hub")
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Mode: ModeBuiltin, Builtin: BuiltinConfig{Remote: remote}}
	msg := `hub-backup kept 3 backups; target backup:22 and backup,backup failed`
	got := RedactToolTextForConfig(msg, cfg)
	for _, keep := range []string{"hub-backup", "3 backups"} {
		if !strings.Contains(got, keep) {
			t.Errorf("pure-word remote_host mangled %q in %q", keep, got)
		}
	}
	if strings.Contains(got, "backup:22") || strings.Contains(got, "backup,backup") {
		t.Errorf("pure-word remote_host leaked in %q", got)
	}
	if again := RedactToolTextForConfig(got, cfg); again != got {
		t.Fatalf("RedactToolTextForConfig not idempotent: once=%q twice=%q", got, again)
	}
}

func TestPropertyRedactSSHIPv6TargetsNeverLeakAndStayIdempotent(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		user := rapid.StringMatching(`[a-z][a-z0-9]{3,7}`).Draw(rt, "user")
		zone := rapid.StringMatching(`[a-z]{2,4}[0-9]`).Draw(rt, "zone")
		segA := rapid.StringMatching(`[a-z]{4,7}`).Draw(rt, "segA")
		segB := rapid.StringMatching(`[a-z]{4,7}`).Draw(rt, "segB")
		port := rapid.IntRange(1, 65535).Draw(rt, "port")
		h1 := rapid.IntRange(0x1000, 0x9999).Draw(rt, "h1")
		addr := fmt.Sprintf("fe80::%x%%%s", h1, zone)

		s1 := fmt.Sprintf("ssh %s@[%s]:%d failed", user, addr, port)
		got1 := RedactToolText(s1)
		for _, leak := range []string{user, zone, fmt.Sprintf("%x", h1)} {
			if strings.Contains(got1, leak) {
				rt.Fatalf("leaked %q from %q -> %q", leak, s1, got1)
			}
		}
		if RedactToolText(got1) != got1 {
			rt.Fatalf("not idempotent: %q", got1)
		}

		s2 := fmt.Sprintf("rsync [%s]:%s/%s/ failed", addr, segA, segB)
		got2 := RedactToolText(s2)
		for _, leak := range []string{zone, segA, segB, fmt.Sprintf("%x", h1)} {
			if strings.Contains(got2, leak) {
				rt.Fatalf("leaked %q from %q -> %q", leak, s2, got2)
			}
		}
		if RedactToolText(got2) != got2 {
			rt.Fatalf("not idempotent: %q", got2)
		}
	})
}

func TestRedactToolTextForConfigRedactedTokenHostAndUserAvoidsLoopAndDoubleWrapping(t *testing.T) {
	t.Run("replaceHostToken_single_pass_adjacent_overlap_and_marker_skip", func(t *testing.T) {
		cases := []struct {
			name  string
			input string
			host  string
			want  string
		}{
			{
				name:  "adjacent_slash_with_port",
				input: "mybox/mybox:22",
				host:  "mybox",
				want:  "[REDACTED_SSH]/[REDACTED_SSH]",
			},
			{
				name:  "adjacent_comma_and_ports",
				input: "mybox:22,mybox:443/mybox",
				host:  "mybox",
				want:  "[REDACTED_SSH],[REDACTED_SSH]/[REDACTED_SSH]",
			},
			{
				name:  "host_equals_REDACTED_SSH_skips_existing_marker",
				input: "target REDACTED_SSH and [REDACTED_SSH] and REDACTED_SSH/REDACTED_SSH:22",
				host:  "REDACTED_SSH",
				want:  "target [REDACTED_SSH] and [REDACTED_SSH] and [REDACTED_SSH]/[REDACTED_SSH]",
			},
			{
				name:  "host_equals_REDACTED_skips_all_markers",
				input: "[REDACTED] [REDACTED_SSH] [REDACTED_HOST] REDACTED/REDACTED:22",
				host:  "REDACTED",
				want:  "[REDACTED] [REDACTED_SSH] [REDACTED_HOST] [REDACTED_SSH]/[REDACTED_SSH]",
			},
			{
				name:  "pure_word_does_not_mangle_compound_words",
				input: "hub-backup kept 3 backups; backup/backup:22 failed",
				host:  "backup",
				want:  "hub-backup kept 3 backups; [REDACTED_SSH]/[REDACTED_SSH] failed",
			},
			{
				name:  "six_digit_suffix_keeps_non_port_tail",
				input: "mybox:123456 and mybox:22abc",
				host:  "mybox",
				want:  "[REDACTED_SSH]:123456 and [REDACTED_SSH]:22abc",
			},
			{
				name:  "untrusted_bracketed_prose_not_skipped_as_marker",
				input: "[REDACTED host=REDACTED_SSH]",
				host:  "REDACTED_SSH",
				want:  "[REDACTED host=[REDACTED_SSH]]",
			},
			{
				name:  "forged_uppercase_marker_not_skipped",
				input: "[REDACTED_VAULT] [REDACTED_SSH]",
				host:  "REDACTED_VAULT",
				want:  "[[REDACTED_SSH]] [REDACTED_SSH]",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got := replaceHostToken(tc.input, tc.host, "[REDACTED_SSH]")
				if got != tc.want {
					t.Fatalf("replaceHostToken(%q, %q) = %q, want %q", tc.input, tc.host, got, tc.want)
				}
				if again := replaceHostToken(got, tc.host, "[REDACTED_SSH]"); again != got {
					t.Fatalf("replaceHostToken not idempotent: once=%q twice=%q", got, again)
				}
			})
		}
	})

	t.Run("replaceLiteralSkippingMarkers_exact_whitelist_only", func(t *testing.T) {
		allKnown := strings.Join(emittedRedactionMarkers[:], " ")
		input := allKnown + " [REDACTED_VAULT] [REDACTED_SECRET_01]"
		got := replaceLiteralSkippingMarkers(input, "VAULT", "[REDACTED_SSH]")
		want := allKnown + " [REDACTED_[REDACTED_SSH]] [REDACTED_SECRET_01]"
		if got != want {
			t.Fatalf("replaceLiteralSkippingMarkers = %q, want %q", got, want)
		}
		if again := replaceLiteralSkippingMarkers(got, "VAULT", "[REDACTED_SSH]"); again != got {
			t.Fatalf("replaceLiteralSkippingMarkers not idempotent: once=%q twice=%q", got, again)
		}
		// Exact whitelisted markers stay untouched even when secret equals a marker stem.
		for _, stem := range []string{"REDACTED", "REDACTED_HOST", "REDACTED_PATH", "REDACTED_PEM", "REDACTED_PORT", "REDACTED_SSH", "REDACTED_URL"} {
			if out := replaceLiteralSkippingMarkers(allKnown, stem, "[REDACTED_SSH]"); out != allKnown {
				t.Fatalf("replaceLiteralSkippingMarkers modified whitelisted markers for stem %q: got %q", stem, out)
			}
		}
	})

	t.Run("forged_uppercase_markers_are_not_skipped", func(t *testing.T) {
		allKnown := strings.Join(emittedRedactionMarkers[:], " ")
		cases := []struct {
			name       string
			remoteHost string
			remoteDir  string
			input      string
			forbid     []string
			preserve   []string
		}{
			{
				name:       "remote_dir_VAULT_inside_forged_REDACTED_VAULT",
				remoteHost: "mybox",
				remoteDir:  "VAULT",
				input:      allKnown + " forged=[REDACTED_VAULT] path=VAULT/data",
				forbid:     []string{"VAULT"},
				preserve:   emittedRedactionMarkers[:],
			},
			{
				name:       "remote_dir_with_digits_inside_forged_marker",
				remoteHost: "mybox",
				remoteDir:  "SECRET_01",
				input:      allKnown + " forged=[REDACTED_SECRET_01]",
				forbid:     []string{"SECRET_01"},
				preserve:   emittedRedactionMarkers[:],
			},
			{
				name:       "remote_host_equals_REDACTED_VAULT_inside_forged_marker",
				remoteHost: "REDACTED_VAULT",
				remoteDir:  "backups/hub",
				input:      allKnown + " target=[REDACTED_VAULT] and REDACTED_VAULT:22",
				forbid:     []string{"REDACTED_VAULT"},
				preserve:   emittedRedactionMarkers[:],
			},
			{
				name:       "remote_user_equals_REDACTED_VAULT_inside_forged_marker",
				remoteHost: "REDACTED_VAULT@mybox",
				remoteDir:  "backups/hub",
				input:      allKnown + " actor=[REDACTED_VAULT] host=mybox",
				forbid:     []string{"REDACTED_VAULT", "mybox"},
				preserve:   emittedRedactionMarkers[:],
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				remote, err := ParseRemoteTarget(tc.remoteHost, tc.remoteDir)
				if err != nil {
					t.Fatalf("ParseRemoteTarget(%q, %q): %v", tc.remoteHost, tc.remoteDir, err)
				}
				cfg := Config{Mode: ModeBuiltin, Builtin: BuiltinConfig{Remote: remote}}
				once := RedactToolTextForConfig(tc.input, cfg)
				for _, bad := range tc.forbid {
					if strings.Contains(once, bad) {
						t.Errorf("RedactToolTextForConfig leaked %q in %q", bad, once)
					}
				}
				for _, keep := range tc.preserve {
					if !strings.Contains(once, keep) {
						t.Errorf("RedactToolTextForConfig altered whitelisted marker %q in %q", keep, once)
					}
				}
				if twice := RedactToolTextForConfig(once, cfg); twice != once {
					t.Fatalf("RedactToolTextForConfig not idempotent:\n once=%q\ntwice=%q", once, twice)
				}
			})
		}
	})

	t.Run("replaceWordToken_skips_existing_markers", func(t *testing.T) {
		got := replaceWordToken("user REDACTED_SSH saw [REDACTED_SSH] and REDACTED_SSH/REDACTED_SSH", "REDACTED_SSH", "[REDACTED_SSH]")
		want := "user [REDACTED_SSH] saw [REDACTED_SSH] and [REDACTED_SSH]/[REDACTED_SSH]"
		if got != want {
			t.Fatalf("replaceWordToken = %q, want %q", got, want)
		}
		if again := replaceWordToken(got, "REDACTED_SSH", "[REDACTED_SSH]"); again != got {
			t.Fatalf("replaceWordToken not idempotent: once=%q twice=%q", got, again)
		}
	})

	t.Run("config_with_marker_named_host_user_and_dir", func(t *testing.T) {
		cases := []struct {
			name       string
			remoteHost string
			remoteDir  string
			input      string
			forbid     []string
		}{
			{
				name:       "host_is_REDACTED_SSH",
				remoteHost: "REDACTED_SSH",
				remoteDir:  "backups/hub",
				input:      "connect to REDACTED_SSH failed; [REDACTED_SSH]; pair REDACTED_SSH/REDACTED_SSH:22",
				forbid:     []string{"[[REDACTED", "REDACTED_SSH]]", "REDACTED_SSH:22", "backups/hub"},
			},
			{
				name:       "user_is_REDACTED_SSH",
				remoteHost: "REDACTED_SSH@mybox",
				remoteDir:  "backups/hub",
				input:      "ssh REDACTED_SSH@mybox:22 failed for REDACTED_SSH on mybox/mybox:22 with [REDACTED_SSH]",
				forbid:     []string{"[[REDACTED", "REDACTED_SSH]]", "mybox", "backups/hub"},
			},
			{
				name:       "both_user_and_host_are_REDACTED_SSH",
				remoteHost: "REDACTED_SSH@REDACTED_SSH",
				remoteDir:  "REDACTED_SSH",
				input:      "ssh REDACTED_SSH@REDACTED_SSH:22 failed; [REDACTED_SSH] and REDACTED_SSH/REDACTED_SSH:22",
				forbid:     []string{"[[REDACTED", "REDACTED_SSH]]", "REDACTED_SSH:22"},
			},
			{
				name:       "host_is_REDACTED_HOST_and_adjacent_overlap",
				remoteHost: "alice@REDACTED_HOST",
				remoteDir:  "REDACTED_HOST",
				input:      "target REDACTED_HOST/REDACTED_HOST:22 user alice [REDACTED_HOST] [REDACTED_SSH]",
				forbid:     []string{"[[REDACTED", "REDACTED_HOST]]", "REDACTED_SSH]]", "alice"},
			},
			{
				name:       "ordinary_host_adjacent_overlap",
				remoteHost: "ops@vault",
				remoteDir:  "mirror/hub",
				input:      "sync vault/vault:22 and vault/vault via ops failed (mirror/hub)",
				forbid:     []string{"vault", "ops", "mirror/hub", "[[REDACTED"},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				remote, err := ParseRemoteTarget(tc.remoteHost, tc.remoteDir)
				if err != nil {
					t.Fatalf("ParseRemoteTarget(%q, %q): %v", tc.remoteHost, tc.remoteDir, err)
				}
				cfg := Config{
					Mode:    ModeBuiltin,
					Builtin: BuiltinConfig{Remote: remote},
				}
				once := RedactToolTextForConfig(tc.input, cfg)
				for _, bad := range tc.forbid {
					if strings.Contains(once, bad) {
						t.Errorf("RedactToolTextForConfig produced forbidden %q in %q", bad, once)
					}
				}
				twice := RedactToolTextForConfig(once, cfg)
				if twice != once {
					t.Fatalf("RedactToolTextForConfig not idempotent:\n once=%q\ntwice=%q", once, twice)
				}
				thrice := RedactToolTextForConfig(twice, cfg)
				if thrice != twice {
					t.Fatalf("RedactToolTextForConfig drifted on 3rd pass:\n twice=%q\nthrice=%q", twice, thrice)
				}
			})
		}
	})
}

func TestPropertyRedactToolTextForConfigBoundedAndIdempotent(t *testing.T) {
	markerLike := []string{"REDACTED_SSH", "REDACTED_HOST", "REDACTED_PATH", "REDACTED", "backup", "vault01"}
	delims := []string{"/", ",", " ", ";", "(", ")", ":"}
	rapid.Check(t, func(rt *rapid.T) {
		hostPart := rapid.SampledFrom(markerLike).Draw(rt, "host")
		useUser := rapid.Bool().Draw(rt, "useUser")
		rawHost := hostPart
		if useUser {
			userPart := rapid.SampledFrom(markerLike).Draw(rt, "user")
			rawHost = userPart + "@" + hostPart
		}
		dirPart := rapid.SampledFrom([]string{"REDACTED_SSH", "REDACTED_HOST", "backups/hub", "mirror"}).Draw(rt, "dir")
		remote, err := ParseRemoteTarget(rawHost, dirPart)
		if err != nil {
			rt.Fatalf("ParseRemoteTarget(%q, %q): %v", rawHost, dirPart, err)
		}
		cfg := Config{Mode: ModeBuiltin, Builtin: BuiltinConfig{Remote: remote}}

		d1 := rapid.SampledFrom(delims).Draw(rt, "d1")
		d2 := rapid.SampledFrom(delims).Draw(rt, "d2")
		port := rapid.IntRange(1, 65535).Draw(rt, "port")
		input := fmt.Sprintf("err %s%s%s:%d %s [REDACTED_SSH] [REDACTED_HOST] [REDACTED] %s",
			hostPart, d1, hostPart, port, rawHost, dirPart+d2+"end")

		once := RedactToolTextForConfig(input, cfg)
		if strings.Contains(once, "[[REDACTED") || strings.Contains(once, "REDACTED_SSH]]") || strings.Contains(once, "REDACTED_HOST]]") {
			rt.Fatalf("double-wrapped marker for host=%q dir=%q: %q -> %q", rawHost, dirPart, input, once)
		}
		// Replacement expansion must stay linearly bounded relative to input length.
		if len(once) > len(input)*8+64 {
			rt.Fatalf("unexpected output growth: in=%d out=%d (%q)", len(input), len(once), once)
		}
		twice := RedactToolTextForConfig(once, cfg)
		if twice != once {
			rt.Fatalf("not idempotent for host=%q dir=%q:\n   in=%q\n once=%q\ntwice=%q", rawHost, dirPart, input, once, twice)
		}
	})
}
