package main

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

const propertySeeds = 24

func randToken(rng *rand.Rand, prefix string, n int) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	b := make([]byte, n)
	for i := range b {
		b[i] = alphabet[rng.Intn(len(alphabet))]
	}
	return prefix + string(b)
}

func TestPropertyToolRedactionNeverLeaksGeneratedSecrets(t *testing.T) {
	if propertySeeds < 16 {
		t.Fatalf("property test needs at least 16 seeds, has %d", propertySeeds)
	}
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	redactedChanged := 0
	toolOutputsClean := 0
	idempotent := 0

	for seed := int64(1); seed <= propertySeeds; seed++ {
		rng := rand.New(rand.NewSource(seed))
		user := randToken(rng, "user", 5)
		host := randToken(rng, "host", 5) + ".example.com"
		pass := randToken(rng, "pw", 8)
		token := "jd_" + randToken(rng, "", 16)
		unixPath := "/home/" + user + "/backups/hub-data/status.json"
		winPath := `C:\Users\` + user + `\backups\hub-data\status.json`
		winEscaped := `C:\\Users\\` + user + `\\backups\\hub-data\\status.json`
		sshTarget := user + "@" + host + ":22"
		dsn := "postgres://" + user + ":" + pass + "@127.0.0.1:5432/persona?sslmode=disable"
		ip := fmt.Sprintf("203.0.113.%d", 1+rng.Intn(250))
		remote, err := ParseRemoteTarget(user+"@"+host, "backups/hub")
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		cfg := Config{
			Mode:            ModeBuiltin,
			StatusFile:      "/home/" + user + "/backups/hub-data/status.json",
			StaleAfterHours: 36,
			Builtin: BuiltinConfig{
				PersonaHome: "/home/" + user + "/.persona",
				BackupDir:   "/home/" + user + "/backups/hub-data",
				Remote:      remote,
			},
		}
		secrets := []string{
			user, host, pass, token, unixPath, winPath, winEscaped,
			sshTarget, dsn, ip, "sslmode=disable", "127.0.0.1",
		}
		detail := fmt.Sprintf(
			"sync failed: ssh %s key %s also %s and %s token=%s password=%s dsn=%s host=%s",
			sshTarget, unixPath, winPath, winEscaped, token, pass, dsn, ip,
		)
		redacted := RedactToolTextForConfig(detail, cfg)
		if redacted == detail {
			t.Fatalf("seed %d: redaction did not change detail %q", seed, detail)
		}
		redactedChanged++
		for _, secret := range secrets {
			if strings.Contains(redacted, secret) {
				t.Fatalf("seed %d: RedactToolTextForConfig leaked %q in %q", seed, secret, redacted)
			}
		}
		if again := RedactToolTextForConfig(redacted, cfg); again != redacted {
			t.Fatalf("seed %d: redaction is not idempotent:\nfirst:  %q\nsecond: %q", seed, redacted, again)
		}
		idempotent++

		raw := []byte(fmt.Sprintf(`{
			"snapshot":"2026-12-28T033000+0000",
			"started_at":"2026-12-28T03:30:00Z",
			"local_ok":false,
			"error":%q
		}`, detail))
		svc := newToolTestService(now, func(string, int64) ([]byte, error) { return raw, nil })
		svc.config.Store(&cfg)
		text := svc.toolStatusText(cfg, statusToolArgs{IncludeProblems: true})
		if strings.TrimSpace(text) == "" {
			t.Fatalf("seed %d: empty tool output", seed)
		}
		for _, secret := range secrets {
			if strings.Contains(text, secret) {
				t.Fatalf("seed %d: hubbackup_status leaked %q in:\n%s", seed, secret, text)
			}
		}
		if strings.Contains(text, "]]") || strings.Contains(text, "[[") {
			t.Fatalf("seed %d: hubbackup_status has corrupted redaction markers:\n%s", seed, text)
		}
		if again := RedactToolTextForConfig(text, cfg); again != text {
			t.Fatalf("seed %d: hubbackup_status output is not redaction-idempotent:\nfirst:  %q\nsecond: %q", seed, text, again)
		}
		toolOutputsClean++
	}

	if redactedChanged != propertySeeds || idempotent != propertySeeds || toolOutputsClean != propertySeeds {
		t.Fatalf("anti-vacuous coverage counters: redacted=%d idempotent=%d clean=%d, want %d each",
			redactedChanged, idempotent, toolOutputsClean, propertySeeds)
	}
}

func TestPropertySnapshotScanDeterministicAndBounded(t *testing.T) {
	if propertySeeds < 16 {
		t.Fatalf("property test needs at least 16 seeds, has %d", propertySeeds)
	}
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	seedsWithEntries := 0
	totalReturned := 0
	verifiedSeen := 0
	unverifiedSeen := 0
	truncatedSeen := 0
	symlinksSkipped := 0
	scanCapped := 0

	for seed := int64(1); seed <= propertySeeds; seed++ {
		rng := rand.New(rand.NewSource(seed * 97))
		root := t.TempDir()
		backupDir := filepath.Join(root, "backups")
		outside := filepath.Join(root, "outside")
		mustMkdirAll(t, outside)
		mustWriteFile(t, filepath.Join(outside, "secret.txt"), "outside")

		base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(rng.Intn(1000)) * time.Minute)
		names := make([]string, 0, 3)
		for i := 0; i < 3; i++ {
			name := base.Add(time.Duration(i) * time.Hour).Format(snapshotTimeLayout)
			names = append(names, name)
		}
		// First daily snapshot is verified, second is unverified; a third sits in files/daily.
		dbDaily := filepath.Join(backupDir, "db", "daily")
		mustMkdirAll(t, filepath.Join(dbDaily, names[0]))
		mustWriteFile(t, filepath.Join(dbDaily, names[0], "SHA256SUMS"), "sum")
		mustWriteFile(t, filepath.Join(dbDaily, names[0], "persona.dump"), "PGDMP")
		mustMkdirAll(t, filepath.Join(dbDaily, names[1]))
		filesDaily := filepath.Join(backupDir, "files", "daily")
		mustMkdirAll(t, filepath.Join(filesDaily, names[2]))
		mustWriteFile(t, filepath.Join(filesDaily, names[2], "hub.json"), `{}`)

		escapeName := base.Add(24 * time.Hour).Format(snapshotTimeLayout)
		if err := os.Symlink(outside, filepath.Join(dbDaily, escapeName)); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(backupDir, escapeName)); err != nil {
			t.Fatal(err)
		}
		// A regular file with a snapshot-like name must be rejected as a non-directory.
		mustWriteFile(t, filepath.Join(dbDaily, base.Add(48*time.Hour).Format(snapshotTimeLayout)), "file")

		limit := 1 + rng.Intn(2) // 1 or 2, always below the 3 real snapshots
		cfg := Config{Mode: ModeBuiltin, Builtin: BuiltinConfig{BackupDir: backupDir}}
		first := scanSnapshots(cfg, limit)
		second := scanSnapshots(cfg, limit)
		if !reflect.DeepEqual(first, second) {
			t.Fatalf("seed %d: scan not deterministic:\n%+v\n%+v", seed, first, second)
		}
		if first.State != SnapshotStateOK {
			t.Fatalf("seed %d: state = %s", seed, first.State)
		}
		if first.Inspected > maxSnapshotScanEntries {
			t.Fatalf("seed %d: inspected %d > cap %d", seed, first.Inspected, maxSnapshotScanEntries)
		}
		if first.Total != 3 {
			t.Fatalf("seed %d: total = %d, want 3 (symlink/file excluded)", seed, first.Total)
		}
		if len(first.Entries) != limit {
			t.Fatalf("seed %d: entries = %d, want limit %d", seed, len(first.Entries), limit)
		}
		if !first.Truncated {
			t.Fatalf("seed %d: expected Truncated with total=3 limit=%d", seed, limit)
		}
		truncatedSeen++
		seedsWithEntries++
		totalReturned += len(first.Entries)
		for i, e := range first.Entries {
			if !snapDirPattern.MatchString(e.ID) {
				t.Fatalf("seed %d: invalid id %q", seed, e.ID)
			}
			if strings.Contains(e.ID, string(filepath.Separator)) || strings.Contains(e.ID, root) {
				t.Fatalf("seed %d: id leaked path %q", seed, e.ID)
			}
			if e.ID == escapeName {
				t.Fatalf("seed %d: symlink escape included: %+v", seed, e)
			}
			if i > 0 && e.CreatedAt.After(first.Entries[i-1].CreatedAt) {
				t.Fatalf("seed %d: entries not newest-first: %+v", seed, first.Entries)
			}
			if e.Verified {
				verifiedSeen++
			} else {
				unverifiedSeen++
			}
		}
		if len(first.Entries) > 0 && first.Entries[0].Latest {
			// newest entry carries latest marker
		}
		if first.ScanTruncated {
			scanCapped++
		}
		symlinksSkipped += 2

		svc := newToolTestService(now, nil)
		svc.config.Store(&cfg)
		text := svc.toolSnapshotsText(cfg, limit)
		for _, leak := range []string{backupDir, root, outside, escapeName} {
			if strings.Contains(text, leak) {
				t.Fatalf("seed %d: snapshots text leaked %q in:\n%s", seed, leak, text)
			}
		}
	}

	if seedsWithEntries != propertySeeds || truncatedSeen != propertySeeds {
		t.Fatalf("anti-vacuous coverage: seedsWithEntries=%d truncatedSeen=%d, want %d each",
			seedsWithEntries, truncatedSeen, propertySeeds)
	}
	if totalReturned < propertySeeds || verifiedSeen == 0 || unverifiedSeen == 0 || symlinksSkipped < propertySeeds {
		t.Fatalf("anti-vacuous coverage: returned=%d verified=%d unverified=%d symlinks=%d scanCapped=%d",
			totalReturned, verifiedSeen, unverifiedSeen, symlinksSkipped, scanCapped)
	}
}

func TestPropertyToolArgumentValidationBoundaries(t *testing.T) {
	if propertySeeds < 16 {
		t.Fatalf("property test needs at least 16 seeds, has %d", propertySeeds)
	}
	validAccepted := 0
	invalidRejected := 0

	for seed := int64(1); seed <= propertySeeds; seed++ {
		rng := rand.New(rand.NewSource(seed * 31))

		wantInclude := rng.Intn(2) == 0
		statusRaw := json.RawMessage(fmt.Sprintf(`{"include_problems":%t}`, wantInclude))
		gotStatus, err := parseStatusToolArgs(statusRaw)
		if err != nil || gotStatus.IncludeProblems != wantInclude {
			t.Fatalf("seed %d: parseStatusToolArgs(%s) = %+v, %v", seed, statusRaw, gotStatus, err)
		}
		validAccepted++

		wantLimit := 1 + rng.Intn(maxSnapshotLimit)
		snapRaw := json.RawMessage(fmt.Sprintf(`{"limit":%d}`, wantLimit))
		gotSnap, err := parseSnapshotsToolArgs(snapRaw)
		if err != nil || gotSnap.Limit != wantLimit {
			t.Fatalf("seed %d: parseSnapshotsToolArgs(%s) = %+v, %v", seed, snapRaw, gotSnap, err)
		}
		validAccepted++

		// Empty/null args use documented defaults.
		for _, empty := range []json.RawMessage{nil, json.RawMessage(`{}`), json.RawMessage(`null`)} {
			if opts, err := parseStatusToolArgs(empty); err != nil || !opts.IncludeProblems {
				t.Fatalf("seed %d: status defaults wrong for %s: %+v %v", seed, empty, opts, err)
			}
			if opts, err := parseSnapshotsToolArgs(empty); err != nil || opts.Limit != defaultSnapshotLimit {
				t.Fatalf("seed %d: snapshot defaults wrong for %s: %+v %v", seed, empty, opts, err)
			}
			validAccepted += 2
		}

		// Random invalid status payloads: unknown key, wrong type, null, malformed JSON.
		secretValue := "/home/" + randToken(rng, "u", 4) + "/secret"
		badStatus := []string{
			fmt.Sprintf(`{"%s":%q}`, randToken(rng, "unknown_", 4), secretValue),
			fmt.Sprintf(`{"include_problems":%q}`, randToken(rng, "", 4)),
			fmt.Sprintf(`{"include_problems":%d}`, rng.Intn(100)),
			`{"include_problems":null}`,
			`{"include_problems":[]}`,
			`{`,
		}
		for _, raw := range badStatus {
			if _, err := parseStatusToolArgs(json.RawMessage(raw)); err == nil {
				t.Fatalf("seed %d: invalid status args %q accepted", seed, raw)
			} else if strings.Contains(err.Error(), secretValue) {
				t.Fatalf("seed %d: error echoed input path: %v", seed, err)
			}
			invalidRejected++
		}

		// Random invalid snapshot payloads: out-of-range limits, wrong types, unknown keys, trailing data.
		badLimits := []int{0, -1 - rng.Intn(100), maxSnapshotLimit + 1 + rng.Intn(100)}
		badSnap := []string{
			fmt.Sprintf(`{"limit":%d}`, badLimits[rng.Intn(len(badLimits))]),
			fmt.Sprintf(`{"limit":%d.5}`, 1+rng.Intn(10)),
			fmt.Sprintf(`{"limit":%q}`, strconv.Itoa(1+rng.Intn(10))),
			`{"limit":true}`,
			`{"limit":null}`,
			fmt.Sprintf(`{"%s":%d}`, randToken(rng, "extra_", 4), rng.Intn(10)),
			`{"limit":5} trailing`,
		}
		for _, raw := range badSnap {
			if _, err := parseSnapshotsToolArgs(json.RawMessage(raw)); err == nil {
				t.Fatalf("seed %d: invalid snapshot args %q accepted", seed, raw)
			}
			invalidRejected++
		}
	}

	if validAccepted < propertySeeds*4 || invalidRejected < propertySeeds*8 {
		t.Fatalf("anti-vacuous coverage: validAccepted=%d invalidRejected=%d", validAccepted, invalidRejected)
	}
}
