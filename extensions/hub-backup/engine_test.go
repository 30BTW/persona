package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func TestEngineReleaseBeforeCompletion(t *testing.T) {
	root := t.TempDir()
	home := setupFixturePersonaHome(t, root)
	dir := filepath.Join(root, "backups")
	cfg, err := ParseConfig(json.RawMessage(fmt.Sprintf(`{"execution_mode":"builtin","persona_home":%q,"backup_dir":%q}`, home, dir)), root)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var tick atomic.Int64
	e := newBackupEngine(
		makeFakeBackupExecutor(t, false, 0),
		func() time.Time { return base.Add(time.Duration(tick.Add(1)) * time.Second) },
		func() (string, error) { return root, nil },
	)
	idle := make(chan error, 1)
	done, imm := e.Start(context.Background(), cfg, TriggerKindScheduled, func(phase BackupPhase, o *EngineOutcome) {
		if phase != PhaseIdle {
			return
		}
		if s := e.Snapshot(); s.Running || s.Phase != PhaseIdle || o == nil {
			idle <- fmt.Errorf("idle callback saw snapshot %+v and outcome %v", s, o)
			return
		}
		f, err := os.OpenFile(filepath.Join(dir, ".backup.lock"), os.O_RDWR, 0)
		if err == nil {
			err = lockFileExclusive(f)
			f.Close()
		}
		idle <- err
	})
	if imm != nil {
		t.Fatal(imm)
	}
	first := <-done
	next, imm := e.Start(context.Background(), cfg, TriggerKindScheduled, nil)
	if imm != nil {
		t.Fatal(imm)
	}
	second := <-next
	if err := <-idle; err != nil {
		t.Fatal(err)
	}
	if first.Code != EngineOutcomeOK || second.Code != EngineOutcomeOK {
		t.Fatalf("runs: %+v, %+v", first, second)
	}
}

func TestBackupFilesChronologicalLinkDest(t *testing.T) {
	for _, pair := range [][2]string{
		{"2026-11-01T013000-0400", "2026-11-01T011500-0500"},
		{"2026-11-02T010000+0200", "2026-11-01T220000-0500"},
		{"2026-11-01T010000+0000", "2026-11-01T030000+0200"},
	} {
		root := t.TempDir()
		b := BuiltinConfig{PersonaHome: setupFixturePersonaHome(t, root), BackupDir: filepath.Join(root, "backup")}
		daily := filepath.Join(b.BackupDir, "files", "daily")
		for _, name := range pair {
			if err := os.MkdirAll(filepath.Join(daily, name), 0700); err != nil {
				t.Fatal(err)
			}
		}
		fake := makeFakeBackupExecutor(t, false, 0)
		e := newBackupEngine(fake, nil, nil)
		_, _, _, err := e.backupFiles(context.Background(), b, resolvedTools{Rsync: "rsync"}, "2026-12-01T000000+0000", func(string, ...any) {})
		if err != nil {
			t.Fatal(err)
		}
		args := fake.recorded()[0].Args
		i := slices.Index(args, "--link-dest")
		if i < 0 || i+1 >= len(args) || args[i+1] != filepath.Join(daily, pair[1]) {
			t.Errorf("want link-dest %s, got %v", pair[1], args)
		}
	}
}

func TestPruneDirsMixedOffsets(t *testing.T) {
	rng := rand.New(rand.NewSource(46031))
	for trial := 0; trial < 64; trial++ {
		parent := t.TempDir()
		names := make([]string, 2+rng.Intn(9))
		instant := time.Date(2026, 11, 1, 4, 0, 0, 0, time.UTC)
		for i := range names {
			instant = instant.Add(time.Duration(1+rng.Intn(90)) * time.Minute)
			offset := []int{-5, -4, 0, 2, 9}[rng.Intn(5)]
			names[i] = instant.In(time.FixedZone("", offset*3600)).Format(snapshotTimeLayout)
			if err := os.Mkdir(filepath.Join(parent, names[i]), 0700); err != nil {
				t.Fatal(err)
			}
		}
		keep := rng.Intn(len(names) + 2)
		protected := names[rng.Intn(len(names))]
		switch trial % 4 {
		case 0:
			protected = names[0]
			keep = 1
		case 1:
			keep = 0
		case 2:
			protected = ""
		}
		// Reserve a slot for the protected snapshot, then fill from newest to oldest.
		retained := map[string]bool{}
		if keep > 0 && protected != "" {
			retained[protected] = true
		}
		for i := len(names) - 1; i >= 0 && len(retained) < keep; i-- {
			retained[names[i]] = true
		}
		var wantRemoved, wantLeft []string
		for _, name := range names {
			if retained[name] {
				wantLeft = append(wantLeft, filepath.Join(parent, name))
			} else {
				wantRemoved = append(wantRemoved, name)
			}
		}
		removed := pruneDirs(parent, snapDirPattern, keep, protected)
		left := listValidDirs(parent, snapDirPattern)
		if !slices.Equal(removed, wantRemoved) || !slices.Equal(left, wantLeft) {
			t.Fatalf("trial %d keep %d protect %q: removed %v, want %v; left %v, want %v", trial, keep, protected, removed, wantRemoved, left, wantLeft)
		}
	}
}

func parseTestDSN(path, dsn string) (pgConfig, error) {
	data, err := json.Marshal(map[string]string{"database_url": dsn})
	if err != nil {
		return pgConfig{}, err
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		return pgConfig{}, err
	}
	return parsePGConfig(path)
}

func TestPGConfigQueryAndTLS(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.json")
	pg, err := parseTestDSN(path, "postgresql:///persona/?host=+%2Ftmp+&port=+65535+&user=reader&password=p%2Bq&sslmode=+verify-full+&sslrootcert=+ca.pem+&sslcert=+client.pem+&sslkey=+client.key+")
	if err != nil {
		t.Fatal(err)
	}
	if pg.Host != "/tmp" || pg.Port != 65535 || pg.User != "reader" || pg.Password != "p+q" || pg.PrimaryDB != "persona" {
		t.Fatalf("unexpected query config: %+v", pg)
	}
	env := pgEnv(pg)
	want := []string{"PGCONNECT_TIMEOUT=10", "PGPASSWORD=p+q", "PGSSLMODE=verify-full", "PGSSLROOTCERT=ca.pem", "PGSSLCERT=client.pem", "PGSSLKEY=client.key"}
	slices.Sort(env)
	slices.Sort(want)
	if !slices.Equal(env, want) {
		t.Fatalf("env %v, want %v", env, want)
	}
	for _, tc := range []struct {
		dsn, host, user, pass string
		port                  int
	}{
		{"postgres://reader:@db.example.com:1/persona?host=ignored&port=bad&user=ignored&password=ignored", "db.example.com", "reader", "", 1},
		{"postgres://reader@/persona/?password=query", "127.0.0.1", "reader", "query", defaultPGPort},
		{"postgres://:value@/persona?user=reader&password=ignored", "127.0.0.1", "reader", "value", defaultPGPort},
	} {
		pg, err := parseTestDSN(path, tc.dsn)
		if err != nil || pg.Host != tc.host || pg.User != tc.user || pg.Password != tc.pass || pg.Port != tc.port || (tc.pass == "" && len(pgEnv(pg)) != 1) {
			t.Errorf("%s: %+v %v", tc.dsn, pg, err)
		}
	}
	for _, mode := range []string{"disable", "allow", "prefer", "require", "verify-ca", "verify-full"} {
		pg, err := parseTestDSN(path, "postgres://reader@/persona?sslmode="+mode)
		if err != nil || !slices.Contains(pgEnv(pg), "PGSSLMODE="+mode) {
			t.Errorf("mode %s: %v", mode, err)
		}
	}
}

func TestPGConfigInvalidValues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.json")
	invalid := []string{
		"postgres://reader@/a/b",
		"postgres://reader@///persona",
		"postgres://-reader@/persona",
		"postgres://reader@-host/persona",
		"postgres://reader:p%00@/persona",
		"postgres://read%0Aer@/persona",
		"postgres:///persona?user=-reader",
		"postgres:///persona?user=+-reader",
		"postgres:///persona?user=+++",
	}
	for _, q := range []string{"host=+-host", "port=0", "port=65536", "port=-1", "port=bad", "sslmode=unknown"} {
		invalid = append(invalid, "postgres://reader@/persona?"+q)
	}
	for _, key := range []string{"host", "user", "password", "sslmode", "sslrootcert", "sslcert", "sslkey"} {
		for _, bad := range []string{"\x00", "\r", "\n"} {
			q := url.Values{"user": {"reader"}}
			q.Set(key, "require"+bad)
			invalid = append(invalid, "postgres:///persona?"+q.Encode())
		}
	}
	for _, dsn := range invalid {
		if _, err := parseTestDSN(path, dsn); err == nil {
			t.Errorf("accepted %q", dsn)
		}
	}
}

func TestListValidDirsSkipsInvalidCalendarDateAndPruneClampsNegativeKeep(t *testing.T) {
	parent := t.TempDir()
	validOld := "2026-11-01T013000-0400"
	validNew := "2026-11-01T011500-0500"
	invalidCal := "2026-99-99T000000+0000"
	for _, name := range []string{validOld, validNew, invalidCal} {
		if err := os.Mkdir(filepath.Join(parent, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	got := listValidDirs(parent, snapDirPattern)
	want := []string{filepath.Join(parent, validOld), filepath.Join(parent, validNew)}
	if !slices.Equal(got, want) {
		t.Fatalf("listValidDirs = %v, want %v", got, want)
	}
	removed := pruneDirs(parent, snapDirPattern, -3, validNew)
	if !slices.Equal(removed, []string{validOld, validNew}) {
		t.Fatalf("pruneDirs(keep=-3) removed %v, want both valid dirs", removed)
	}
}

func TestPGConfigQueryRoundTripRandomized(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.json")
	rng := rand.New(rand.NewSource(46031))
	alphabet := "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789 +%&=/"
	modes := []string{"disable", "allow", "prefer", "require", "verify-ca", "verify-full"}
	for trial := 0; trial < 64; trial++ {
		port := 1 + rng.Intn(65535)
		passLen := 1 + rng.Intn(24)
		passBuf := make([]byte, passLen)
		for i := range passBuf {
			passBuf[i] = alphabet[rng.Intn(len(alphabet))]
		}
		password := string(passBuf)
		mode := modes[rng.Intn(len(modes))]
		q := url.Values{
			"user":     {"reader"},
			"port":     {strconv.Itoa(port)},
			"password": {password},
			"sslmode":  {mode},
		}
		pg, err := parseTestDSN(path, "postgres:///persona/?"+q.Encode())
		if err != nil {
			t.Fatalf("trial %d: parse failed: %v", trial, err)
		}
		env := pgEnv(pg)
		if pg.Port != port || pg.Password != password || pg.SSLMode != mode ||
			!slices.Contains(env, "PGPASSWORD="+password) ||
			!slices.Contains(env, "PGSSLMODE="+mode) {
			t.Fatalf("trial %d: mismatch pg=%+v env=%v", trial, pg, env)
		}
	}
}

func TestNotifyStateChangePreventsStaleBusyZeroClobberingNextRun(t *testing.T) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	defer inW.Close()

	svc := newService(deps{
		now:       func() time.Time { return time.Date(2026, 12, 29, 3, 30, 0, 0, time.UTC) },
		homeDir:   func() (string, error) { return t.TempDir(), nil },
		readFile:  readBoundedFile,
		readTail:  readTailLines,
		triggerer: &fakeRunner{},
		cmdExec:   &fakeCmdExec{},
	})

	hubReady := make(chan *ext.Hub, 1)
	prog := ext.Program{
		ID:       ExtensionID,
		Version:  version,
		Manifest: manifest,
		Init: func(ctx context.Context, _ *ext.Init, hub *ext.Hub) (map[string]any, error) {
			svc.lifeMu.Lock()
			svc.lifeCtx = ctx
			svc.hub = hub
			svc.lifeMu.Unlock()
			hubReady <- hub
			return nil, nil
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- ext.Serve(ctx, inR, outW, prog)
		_ = outW.Close()
	}()

	var (
		busyMu     sync.Mutex
		busyEvents []int
		busyCh     = make(chan int, 32)
		initDone   = make(chan struct{})
	)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		sc := bufio.NewScanner(outR)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			var msg struct {
				ID     string          `json:"id"`
				Event  string          `json:"event"`
				Params json.RawMessage `json:"params"`
			}
			if err := json.Unmarshal(sc.Bytes(), &msg); err != nil {
				continue
			}
			if msg.ID == "1" {
				close(initDone)
				continue
			}
			if msg.Event == "host.busy" {
				var p struct {
					Sessions int `json:"sessions"`
				}
				if err := json.Unmarshal(msg.Params, &p); err == nil {
					busyMu.Lock()
					busyEvents = append(busyEvents, p.Sessions)
					busyMu.Unlock()
					busyCh <- p.Sessions
				}
			}
		}
	}()

	initParams, err := json.Marshal(wire.InitializeParams{
		Protocol: ext.Protocol,
		Hub:      wire.HubInfo{Locale: "en"},
	})
	if err != nil {
		t.Fatal(err)
	}
	initReq := fmt.Sprintf(`{"id":"1","method":%q,"params":%s}`+"\n", wire.MethodInitialize, initParams)
	if _, err := io.WriteString(inW, initReq); err != nil {
		t.Fatal(err)
	}
	select {
	case <-initDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for initialize response")
	}
	var hub *ext.Hub
	select {
	case hub = <-hubReady:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for hub from Init")
	}

	// Run 1 enters PhasePreflight -> Busy(1).
	svc.notifyStateChange(hub, PhasePreflight, nil)
	if got := <-busyCh; got != 1 {
		t.Fatalf("first busy event = %d, want 1", got)
	}

	// Run 2 starts and enters PhasePreflight BEFORE Run 1's PhaseIdle fires.
	svc.notifyStateChange(hub, PhasePreflight, nil)
	if got := <-busyCh; got != 1 {
		t.Fatalf("second busy event = %d, want 1", got)
	}

	// Run 1's delayed PhaseIdle arrives while Run 2 is still active: must NOT drop Busy to 0.
	run1Out := EngineOutcome{Code: EngineOutcomeOK}
	svc.notifyStateChange(hub, PhaseIdle, &run1Out)

	// Run 2 finishes: busyCount reaches 0 and Busy(0) must be emitted.
	run2Out := EngineOutcome{Code: EngineOutcomeOK}
	svc.notifyStateChange(hub, PhaseIdle, &run2Out)
	if got := <-busyCh; got != 0 {
		t.Fatalf("final busy event = %d, want 0", got)
	}

	cancel()
	_ = inW.Close()
	<-serveDone
	<-readDone

	busyMu.Lock()
	defer busyMu.Unlock()
	want := []int{1, 1, 0}
	if !slices.Equal(busyEvents, want) {
		t.Fatalf("host.busy sequence = %v, want %v (stale run1 must not emit 0 while run2 is active)", busyEvents, want)
	}
}

func TestEngineStartPreflightOnChangePanicReleasesLock(t *testing.T) {
	root := t.TempDir()
	home := setupFixturePersonaHome(t, root)
	dir := filepath.Join(root, "backups")
	cfg, err := ParseConfig(json.RawMessage(fmt.Sprintf(`{"execution_mode":"builtin","persona_home":%q,"backup_dir":%q}`, home, dir)), root)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 29, 3, 30, 0, 0, time.UTC)
	e := newBackupEngine(makeFakeBackupExecutor(t, false, 0), func() time.Time { return now }, func() (string, error) { return root, nil })

	panicked := false
	func() {
		defer func() {
			if recover() != nil {
				panicked = true
			}
		}()
		e.Start(context.Background(), cfg, TriggerKindManual, func(phase BackupPhase, _ *EngineOutcome) {
			if phase == PhasePreflight {
				panic("observer callback panic")
			}
		})
	}()
	if !panicked {
		t.Fatal("expected onChange panic to propagate")
	}
	if snap := e.Snapshot(); snap.Running || snap.Phase != PhaseIdle {
		t.Fatalf("engine remained wedged after preflight callback panic: %+v", snap)
	}
	done, imm := e.Start(context.Background(), cfg, TriggerKindManual, nil)
	if imm != nil || done == nil {
		t.Fatalf("subsequent Start failed after preflight callback panic: imm=%+v", imm)
	}
	if out := <-done; out.Code != EngineOutcomeOK {
		t.Fatalf("subsequent backup failed: %+v", out)
	}
}

func TestEngineStartPanicPersistsFailureStatusAndLogPreservingPriorSuccess(t *testing.T) {
	root := t.TempDir()
	home := setupFixturePersonaHome(t, root)
	dir := filepath.Join(root, "backups")
	mustMkdirAll(t, dir)

	priorSuccess := "2026-12-28T03:30:00Z"
	mustWriteFile(t, filepath.Join(dir, "status.json"), fmt.Sprintf(`{
		"snapshot": "2026-12-28T033000+0000",
		"week": "2026-W53",
		"started_at": %q,
		"local_ok": true,
		"error": null
	}`, priorSuccess))

	cfg, err := ParseConfig(json.RawMessage(fmt.Sprintf(`{
		"execution_mode":"builtin",
		"persona_home":%q,
		"backup_dir":%q,
		"remote_host":"alice@backup.example.com",
		"remote_dir":"backups/hub"
	}`, home, dir)), root)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 29, 3, 30, 0, 0, time.UTC)
	svc := newService(deps{
		now:       func() time.Time { return now },
		homeDir:   func() (string, error) { return root, nil },
		readFile:  readBoundedFile,
		readTail:  readTailLines,
		triggerer: &fakeRunner{},
		cmdExec:   panicExec{base: makeFakeBackupExecutor(t, false, 0)},
	})
	svc.config.Store(&cfg)

	done, imm := svc.engine.Start(context.Background(), cfg, TriggerKindManual, nil)
	if imm != nil || done == nil {
		t.Fatalf("unexpected start error: %+v", imm)
	}
	out := <-done
	if out.Code != EngineOutcomeFailed {
		t.Fatalf("outcome = %+v, want failed", out)
	}
	if out.SnapshotID != now.Format(snapshotTimeLayout) {
		t.Fatalf("panic outcome missing SnapshotID: %+v", out)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "status.json"))
	if err != nil {
		t.Fatalf("read status.json: %v", err)
	}
	if strings.Contains(string(raw), "p@ss!9") || strings.Contains(string(raw), "s3cr3tPGPass") {
		t.Fatalf("status.json leaked secret: %s", string(raw))
	}
	rep := EvaluateStatus(raw, nil, cfg, now.Add(time.Minute))
	if rep.Health != HealthFailed || rep.LocalState != ReplicationFailed {
		t.Fatalf("expected HealthFailed after panic, got health=%s local=%s", rep.Health, rep.LocalState)
	}
	if rep.LastSuccess == nil || rep.LastSuccess.UTC().Format(time.RFC3339) != priorSuccess {
		t.Fatalf("prior LastSuccess lost after panic: got %v, want %s", rep.LastSuccess, priorSuccess)
	}

	logRaw, err := os.ReadFile(filepath.Join(dir, "backup.log"))
	if err != nil {
		t.Fatalf("read backup.log: %v", err)
	}
	if !strings.Contains(string(logRaw), "backup panicked") {
		t.Fatalf("backup.log missing panic entry: %s", string(logRaw))
	}
	if strings.Contains(string(logRaw), "p@ss!9") || strings.Contains(string(logRaw), "s3cr3tPGPass") {
		t.Fatalf("backup.log leaked secret: %s", string(logRaw))
	}

	collected, err := svc.connInboxCollect(context.Background(), wire.ConnectorParams{Contribution: ConnectorID})
	if err != nil || len(collected.Things) != 1 {
		t.Fatalf("expected 1 inbox alert after panic, got %d err=%v", len(collected.Things), err)
	}
	thing := collected.Things[0]
	for _, field := range []string{thing.Preview, thing.Context, thing.Why} {
		for _, leak := range []string{"p@ss!9", "s3cr3tPGPass", "db.local", dir, home} {
			if strings.Contains(field, leak) {
				t.Errorf("inbox field leaked %q in %q", leak, field)
			}
		}
	}
}

func TestEngineScrubsRawPGPasswordFromCommandStderr(t *testing.T) {
	root := t.TempDir()
	home := setupFixturePersonaHome(t, root)
	dir := filepath.Join(root, "backups")
	cfg, err := ParseConfig(json.RawMessage(fmt.Sprintf(`{"execution_mode":"builtin","persona_home":%q,"backup_dir":%q}`, home, dir)), root)
	if err != nil {
		t.Fatal(err)
	}
	base := makeFakeBackupExecutor(t, false, 0)
	failing := &fakeCmdExec{
		handler: func(ctx context.Context, spec CommandSpec) CommandResult {
			if filepath.Base(spec.Name) == "pg_dump" {
				return CommandResult{
					ExitCode: 1,
					Stderr:   "pg_dump: raw crash mentioning s3cr3tPGPass directly on 2001:db8::1:5432",
					Err:      errors.New("exit 1"),
				}
			}
			return base.Run(ctx, spec)
		},
	}
	now := time.Date(2026, 12, 29, 3, 30, 0, 0, time.UTC)
	svc := newService(deps{
		now:       func() time.Time { return now },
		homeDir:   func() (string, error) { return root, nil },
		readFile:  readBoundedFile,
		readTail:  readTailLines,
		triggerer: &fakeRunner{},
		cmdExec:   failing,
	})
	svc.config.Store(&cfg)

	_, err = svc.handleSchedule(context.Background(), nil, wire.ScheduleRunParams{Contribution: ScheduleIDDaily})
	if err == nil {
		t.Fatal("expected schedule error when pg_dump fails")
	}
	for _, leak := range []string{"s3cr3tPGPass", "2001:db8::1", "5432", dir, home} {
		if strings.Contains(err.Error(), leak) {
			t.Errorf("schedule error leaked %q: %v", leak, err)
		}
	}
	for _, name := range []string{"status.json", "backup.log"} {
		raw, rerr := os.ReadFile(filepath.Join(dir, name))
		if rerr != nil {
			t.Fatalf("read %s: %v", name, rerr)
		}
		if strings.Contains(string(raw), "s3cr3tPGPass") {
			t.Errorf("%s leaked raw PG password: %s", name, string(raw))
		}
	}
}

func TestEnsureDisjointDirsRejectsSymlinkAliasingAndDanglingSymlinks(t *testing.T) {
	root := t.TempDir()
	personaHome := filepath.Join(root, ".persona")
	mustMkdirAll(t, personaHome)

	linkSame := filepath.Join(root, "link-same")
	if err := os.Symlink(personaHome, linkSame); err != nil {
		t.Fatal(err)
	}
	if err := ensureDisjointDirs(personaHome, linkSame); err == nil {
		t.Fatal("expected symlink equal to persona_home to be rejected")
	}
	if err := ensureDisjointDirs(personaHome, filepath.Join(linkSame, "backups", "nested")); err == nil {
		t.Fatal("expected nested path under symlink to persona_home to be rejected")
	}

	dangling := filepath.Join(root, "dangling-backup")
	if err := os.Symlink(filepath.Join(personaHome, "future-backups"), dangling); err != nil {
		t.Fatal(err)
	}
	if err := ensureDisjointDirs(personaHome, dangling); err == nil {
		t.Fatal("expected dangling symlink targeting inside persona_home to be rejected")
	}

	relDir := filepath.Join(root, "sub")
	mustMkdirAll(t, relDir)
	relLink := filepath.Join(relDir, "rel-link")
	if err := os.Symlink(filepath.Join("..", ".persona"), relLink); err != nil {
		t.Fatal(err)
	}
	if err := ensureDisjointDirs(personaHome, filepath.Join(relLink, "out")); err == nil {
		t.Fatal("expected relative symlink aliasing persona_home to be rejected")
	}

	backupDir := filepath.Join(root, "real-backups")
	mustMkdirAll(t, filepath.Join(backupDir, "inner-persona"))
	personaAlias := filepath.Join(root, "persona-alias")
	if err := os.Symlink(filepath.Join(backupDir, "inner-persona"), personaAlias); err != nil {
		t.Fatal(err)
	}
	if err := ensureDisjointDirs(personaAlias, backupDir); err == nil {
		t.Fatal("expected persona_home symlinked inside backup_dir to be rejected")
	}

	loopA := filepath.Join(root, "loopA")
	loopB := filepath.Join(root, "loopB")
	if err := os.Symlink(loopB, loopA); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(loopA, loopB); err != nil {
		t.Fatal(err)
	}
	_ = ensureDisjointDirs(personaHome, loopA)

	other := filepath.Join(root, "disjoint-backups")
	if err := ensureDisjointDirs(personaHome, other); err != nil {
		t.Fatalf("expected disjoint dirs to succeed, got %v", err)
	}
}

func TestEngineRejectsSymlinkBackupRootLockSubdirsAndProtectsExternalFiles(t *testing.T) {
	now := time.Date(2026, 12, 29, 3, 30, 0, 0, time.UTC)

	t.Run("symlink_backup_dir_rejected", func(t *testing.T) {
		root := t.TempDir()
		home := setupFixturePersonaHome(t, root)
		outside := filepath.Join(root, "outside")
		mustMkdirAll(t, outside)
		linkBackup := filepath.Join(root, "backup-link")
		if err := os.Symlink(outside, linkBackup); err != nil {
			t.Fatal(err)
		}
		cfg := Config{
			Mode: ModeBuiltin,
			Builtin: BuiltinConfig{
				PersonaHome:    home,
				BackupDir:      linkBackup,
				KeepDailyDB:    2,
				KeepWeeklyDB:   1,
				KeepDailyFiles: 2,
			},
		}
		e := newBackupEngine(makeFakeBackupExecutor(t, false, 0), func() time.Time { return now }, func() (string, error) { return root, nil })
		done, imm := e.Start(context.Background(), cfg, TriggerKindManual, nil)
		if done != nil || imm == nil || imm.Code != EngineOutcomePreflightFailed {
			t.Fatalf("expected preflight failure for symlink backup_dir, got done=%v imm=%+v", done, imm)
		}
		if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
			t.Fatalf("outside directory was modified through symlink backup_dir: entries=%v err=%v", entries, err)
		}
	})

	t.Run("symlink_lock_file_rejected", func(t *testing.T) {
		root := t.TempDir()
		home := setupFixturePersonaHome(t, root)
		backupDir := filepath.Join(root, "backups")
		mustMkdirAll(t, backupDir)
		outsideFile := filepath.Join(root, "outside-sentinel.txt")
		mustWriteFile(t, outsideFile, "untouched")
		if err := os.Symlink(outsideFile, filepath.Join(backupDir, ".backup.lock")); err != nil {
			t.Fatal(err)
		}
		cfg := Config{
			Mode: ModeBuiltin,
			Builtin: BuiltinConfig{
				PersonaHome:    home,
				BackupDir:      backupDir,
				KeepDailyDB:    2,
				KeepWeeklyDB:   1,
				KeepDailyFiles: 2,
			},
		}
		e := newBackupEngine(makeFakeBackupExecutor(t, false, 0), func() time.Time { return now }, func() (string, error) { return root, nil })
		done, imm := e.Start(context.Background(), cfg, TriggerKindManual, nil)
		if done != nil || imm == nil || imm.Code != EngineOutcomePreflightFailed {
			t.Fatalf("expected preflight failure for symlink .backup.lock, got done=%v imm=%+v", done, imm)
		}
	})

	t.Run("symlink_db_subdir_rejected_without_deleting_outside_staging", func(t *testing.T) {
		root := t.TempDir()
		home := setupFixturePersonaHome(t, root)
		backupDir := filepath.Join(root, "backups")
		mustMkdirAll(t, backupDir)
		outside := filepath.Join(root, "outside-db")
		outsideVictim := filepath.Join(outside, "daily", ".staging-keep-me")
		mustMkdirAll(t, outsideVictim)
		mustWriteFile(t, filepath.Join(outsideVictim, "important.txt"), "do-not-delete")
		if err := os.Symlink(outside, filepath.Join(backupDir, "db")); err != nil {
			t.Fatal(err)
		}

		cfg := Config{
			Mode: ModeBuiltin,
			Builtin: BuiltinConfig{
				PersonaHome:    home,
				BackupDir:      backupDir,
				KeepDailyDB:    2,
				KeepWeeklyDB:   1,
				KeepDailyFiles: 2,
			},
		}
		e := newBackupEngine(makeFakeBackupExecutor(t, false, 0), func() time.Time { return now }, func() (string, error) { return root, nil })
		done, imm := e.Start(context.Background(), cfg, TriggerKindManual, nil)
		if imm != nil || done == nil {
			t.Fatalf("unexpected preflight error: %+v", imm)
		}
		out := <-done
		if out.Code != EngineOutcomeFailed {
			t.Fatalf("expected failure for symlinked db dir, got %+v", out)
		}
		if _, err := os.Stat(filepath.Join(outsideVictim, "important.txt")); err != nil {
			t.Fatalf("cleanupStaging deleted file through symlinked db dir: %v", err)
		}
	})

	t.Run("symlink_log_status_and_restore_do_not_clobber_outside_targets", func(t *testing.T) {
		root := t.TempDir()
		backupDir := filepath.Join(root, "backups")
		mustMkdirAll(t, backupDir)

		outsideLog := filepath.Join(root, "outside.log")
		outsideStatus := filepath.Join(root, "outside.status")
		outsideRestore := filepath.Join(root, "outside.restore")
		mustWriteFile(t, outsideLog, "orig-log")
		mustWriteFile(t, outsideStatus, "orig-status")
		mustWriteFile(t, outsideRestore, "orig-restore")

		logLink := filepath.Join(backupDir, "backup.log")
		statusLink := filepath.Join(backupDir, "status.json")
		restoreLink := filepath.Join(backupDir, "RESTORE.md")
		if err := os.Symlink(outsideLog, logLink); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsideStatus, statusLink); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsideRestore, restoreLink); err != nil {
			t.Fatal(err)
		}

		appendLogLine(logLink, "should-not-append\n")
		trimLogIfOversized(logLink)
		if err := ensureRestoreDoc(restoreLink); err == nil {
			t.Fatal("expected ensureRestoreDoc to reject symlink target")
		}
		e := newBackupEngine(makeFakeBackupExecutor(t, false, 0), func() time.Time { return now }, func() (string, error) { return root, nil })
		if err := e.writeStatus(context.Background(), statusLink, snapshotStatusPayload{Snapshot: "x", LocalOK: true}, BuiltinConfig{}, resolvedTools{}); err != nil {
			t.Fatalf("writeStatus failed: %v", err)
		}

		for path, want := range map[string]string{
			outsideLog:     "orig-log",
			outsideStatus:  "orig-status",
			outsideRestore: "orig-restore",
		} {
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != want {
				t.Errorf("outside target %s was overwritten: got %q, want %q", path, string(got), want)
			}
		}
	})
}

func TestListValidDirsAndPruneDirsValidateISOWeeks(t *testing.T) {
	parent := t.TempDir()
	valid := []string{"2026-W50", "2026-W51", "2026-W52", "2026-W53"}
	invalid := []string{"2025-W53", "2026-W00", "2026-W54", "2026-W99"}
	for _, name := range append(slices.Clone(valid), invalid...) {
		mustMkdirAll(t, filepath.Join(parent, name))
	}

	got := listValidDirs(parent, weekDirPattern)
	want := make([]string, len(valid))
	for i, w := range valid {
		want[i] = filepath.Join(parent, w)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("listValidDirs(weekDirPattern) = %v, want %v", got, want)
	}

	removed := pruneDirs(parent, weekDirPattern, 2, "2026-W53")
	wantRemoved := []string{"2026-W50", "2026-W51"}
	if !slices.Equal(removed, wantRemoved) {
		t.Fatalf("pruneDirs removed %v, want %v", removed, wantRemoved)
	}
	left := listValidDirs(parent, weekDirPattern)
	wantLeft := []string{filepath.Join(parent, "2026-W52"), filepath.Join(parent, "2026-W53")}
	if !slices.Equal(left, wantLeft) {
		t.Fatalf("left valid weeks = %v, want %v", left, wantLeft)
	}
	if _, err := os.Stat(filepath.Join(parent, "2026-W99")); err != nil {
		t.Fatalf("invalid week dir should not have been touched: %v", err)
	}
}

func TestRemoteScriptsChronologicalDSTSortingCollisionGuardAndSymlinkRejection(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}

	t.Run("dst_mixed_offsets_prep_and_prune_and_counts", func(t *testing.T) {
		root := t.TempDir()
		dbDaily := filepath.Join(root, "backups", "db", "daily")
		dbWeekly := filepath.Join(root, "backups", "db", "weekly")
		filesDaily := filepath.Join(root, "backups", "files", "daily")
		for _, d := range []string{dbDaily, dbWeekly, filesDaily} {
			mustMkdirAll(t, d)
		}

		older := "2026-11-01T013000-0400"
		newer := "2026-11-01T011500-0500"
		newest := "2026-11-01T014500-0500"
		invalidCal := "2026-99-99T000000+0000"
		invalidWeek := "2026-W99"

		for _, name := range []string{older, newer, invalidCal} {
			mustMkdirAll(t, filepath.Join(filesDaily, name))
			mustMkdirAll(t, filepath.Join(dbDaily, name))
		}
		mustMkdirAll(t, filepath.Join(dbDaily, newest))
		mustMkdirAll(t, filepath.Join(dbWeekly, "2026-W44"))
		mustMkdirAll(t, filepath.Join(dbWeekly, invalidWeek))

		prepCmd := exec.Command("bash", "-se", "--", "backups")
		prepCmd.Env = append(os.Environ(), "HOME="+root)
		prepCmd.Stdin = strings.NewReader(remotePrepScript)
		prepOut, err := prepCmd.CombinedOutput()
		if err != nil {
			t.Fatalf("remotePrepScript failed: %v\n%s", err, prepOut)
		}
		if !strings.Contains(string(prepOut), "PREV_REMOTE_FILES="+newer+"\n") {
			t.Fatalf("remotePrepScript picked wrong PREV_REMOTE_FILES:\n%s", string(prepOut))
		}

		staging := filepath.Join(filesDaily, ".staging-"+newest)
		mustMkdirAll(t, staging)
		mustWriteFile(t, filepath.Join(staging, "hub.json"), `{}`)

		pruneCmd := exec.Command("bash", "-se", "--", "backups", newest, "2026-W44", "2", "4", "2")
		pruneCmd.Env = append(os.Environ(), "HOME="+root)
		pruneCmd.Stdin = strings.NewReader(remotePromoteFilesAndPruneScript)
		pruneOut, err := pruneCmd.CombinedOutput()
		if err != nil {
			t.Fatalf("remotePromoteFilesAndPruneScript failed: %v\n%s", err, pruneOut)
		}
		wantLeft := []string{filepath.Join(filesDaily, newer), filepath.Join(filesDaily, newest)}
		if got := listValidDirs(filesDaily, snapDirPattern); !slices.Equal(got, wantLeft) {
			t.Fatalf("remote files/daily left = %v, want %v (older %s must be pruned)", got, wantLeft, older)
		}
		wantDBLeft := []string{filepath.Join(dbDaily, newer), filepath.Join(dbDaily, newest)}
		if got := listValidDirs(dbDaily, snapDirPattern); !slices.Equal(got, wantDBLeft) {
			t.Fatalf("remote db/daily left = %v, want %v", got, wantDBLeft)
		}
		outStr := string(pruneOut)
		for _, wantLine := range []string{"REMOTE_DB_DAILY=2", "REMOTE_DB_WEEKLY=1", "REMOTE_FILES_DAILY=2"} {
			if !strings.Contains(outStr, wantLine) {
				t.Errorf("remote counts output missing %q:\n%s", wantLine, outStr)
			}
		}
	})

	t.Run("collision_guard_prevents_nesting_staging_into_existing_snapshot", func(t *testing.T) {
		root := t.TempDir()
		ts := "2026-12-29T033000+0000"
		filesDaily := filepath.Join(root, "backups", "files", "daily")
		mustMkdirAll(t, filepath.Join(filesDaily, ts))
		mustWriteFile(t, filepath.Join(filesDaily, ts, "hub.json"), `{"v":1}`)
		staging := filepath.Join(filesDaily, ".staging-"+ts)
		mustMkdirAll(t, staging)
		mustWriteFile(t, filepath.Join(staging, "hub.json"), `{"v":2}`)

		cmd := exec.Command("bash", "-se", "--", "backups", ts, "2026-W53", "2", "1", "2")
		cmd.Env = append(os.Environ(), "HOME="+root)
		cmd.Stdin = strings.NewReader(remotePromoteFilesAndPruneScript)
		if out, err := cmd.CombinedOutput(); err == nil {
			t.Fatalf("expected collision guard to fail when daily/%s exists:\n%s", ts, out)
		}
		if _, err := os.Stat(filepath.Join(filesDaily, ts, ".staging-"+ts)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("staging directory was nested inside existing snapshot: err=%v", err)
		}
	})

	t.Run("symlink_remote_dir_rejected", func(t *testing.T) {
		root := t.TempDir()
		outside := filepath.Join(root, "outside")
		mustMkdirAll(t, outside)
		if err := os.Symlink(outside, filepath.Join(root, "backups")); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", "-se", "--", "backups/hub")
		cmd.Env = append(os.Environ(), "HOME="+root)
		cmd.Stdin = strings.NewReader(remotePrepScript)
		if out, err := cmd.CombinedOutput(); err == nil {
			t.Fatalf("expected remotePrepScript to reject symlinked remote_dir:\n%s", out)
		}
	})

	t.Run("awk_utc_sort_matches_go_time_parse_randomized", func(t *testing.T) {
		rng := rand.New(rand.NewSource(20261229))
		offsets := []int{-11, -5, -4, 0, 2, 5, 8, 9, 12}
		type item struct {
			name string
			at   time.Time
		}
		items := make([]item, 0, 64)
		for i := 0; i < 64; i++ {
			year := 1975 + rng.Intn(65)
			month := time.Month(1 + rng.Intn(12))
			day := 1 + rng.Intn(28)
			hour := rng.Intn(24)
			min := rng.Intn(60)
			sec := rng.Intn(60)
			off := offsets[rng.Intn(len(offsets))]
			ts := time.Date(year, month, day, hour, min, sec, 0, time.FixedZone("", off*3600))
			items = append(items, item{name: ts.Format(snapshotTimeLayout), at: ts})
		}
		var input strings.Builder
		for _, it := range items {
			input.WriteString(it.name)
			input.WriteByte('\n')
		}
		input.WriteString("2026-02-29T120000+0000\n")
		input.WriteString("2026-99-99T000000+0000\n")

		cmd := exec.Command("bash", "-se", "-c", remoteSortSnapsUTC+"\nsort_snaps_utc")
		cmd.Stdin = strings.NewReader(input.String())
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("sort_snaps_utc failed: %v\n%s", err, out)
		}
		got := strings.Fields(string(out))

		slices.SortFunc(items, func(a, b item) int {
			if c := a.at.Compare(b.at); c != 0 {
				return c
			}
			return strings.Compare(a.name, b.name)
		})
		want := make([]string, len(items))
		for i, it := range items {
			want[i] = it.name
		}
		if !slices.Equal(got, want) {
			t.Fatalf("sort_snaps_utc mismatch:\ngot:  %v\nwant: %v", got, want)
		}
	})
}

func TestConcurrentScheduleAndManualTriggersSerializeCleanly(t *testing.T) {
	root := t.TempDir()
	home := setupFixturePersonaHome(t, root)
	dir := filepath.Join(root, "backups")
	cfg, err := ParseConfig(json.RawMessage(fmt.Sprintf(`{"execution_mode":"builtin","persona_home":%q,"backup_dir":%q}`, home, dir)), root)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 29, 3, 30, 0, 0, time.UTC)
	var tick atomic.Int64
	svc := newService(deps{
		now:       func() time.Time { return base.Add(time.Duration(tick.Add(1)) * time.Second) },
		homeDir:   func() (string, error) { return root, nil },
		readFile:  readBoundedFile,
		readTail:  readTailLines,
		triggerer: &fakeRunner{},
		cmdExec:   makeFakeBackupExecutor(t, false, 15*time.Millisecond),
	})
	svc.config.Store(&cfg)

	const workers = 6
	var wg sync.WaitGroup
	var started atomic.Int64
	var rejected atomic.Int64
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			trigger := TriggerKindManual
			if id%2 == 0 {
				trigger = TriggerKindScheduled
			}
			done, imm := svc.engine.Start(context.Background(), cfg, trigger, func(phase BackupPhase, out *EngineOutcome) {
				svc.notifyStateChange(nil, phase, out)
			})
			if imm != nil {
				if imm.Code == EngineOutcomeAlreadyRunning {
					rejected.Add(1)
				} else {
					t.Errorf("worker %d unexpected immediate outcome: %+v", id, imm)
				}
				return
			}
			started.Add(1)
			out := <-done
			if out.Code != EngineOutcomeOK {
				t.Errorf("worker %d run failed: %+v", id, out)
			}
		}(i)
	}
	wg.Wait()

	if started.Load() < 1 || started.Load()+rejected.Load() != workers {
		t.Fatalf("unexpected concurrent outcomes: started=%d rejected=%d total=%d", started.Load(), rejected.Load(), workers)
	}
	svc.notifyMu.Lock()
	bc := svc.busyCount
	svc.notifyMu.Unlock()
	if bc != 0 {
		t.Fatalf("busyCount leaked after concurrent runs: got %d, want 0", bc)
	}
}

// busyEventSink synchronously decodes JSONL frames emitted by ext.Hub on the Serve output writer,
// allowing deterministic state-machine and property verification without sleeps or pipe polling.
type busyEventSink struct {
	mu           sync.Mutex
	buf          bytes.Buffer
	initDone     chan struct{}
	initClosed   bool
	busyEvents   []int
	invalidates  int
	inboxChanges int
}

func newBusyEventSink() *busyEventSink {
	return &busyEventSink{initDone: make(chan struct{})}
}

func (w *busyEventSink) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Write(p)
	for {
		data := w.buf.Bytes()
		idx := bytes.IndexByte(data, '\n')
		if idx < 0 {
			break
		}
		line := append([]byte(nil), data[:idx]...)
		w.buf.Next(idx + 1)
		var msg struct {
			ID     string          `json:"id"`
			Event  string          `json:"event"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(line, &msg) != nil {
			continue
		}
		if msg.ID == "1" && !w.initClosed {
			w.initClosed = true
			close(w.initDone)
		}
		switch msg.Event {
		case "host.busy":
			var params struct {
				Sessions int `json:"sessions"`
			}
			if json.Unmarshal(msg.Params, &params) == nil {
				w.busyEvents = append(w.busyEvents, params.Sessions)
			}
		case "ui.invalidate":
			w.invalidates++
		case "connector.changed":
			w.inboxChanges++
		}
	}
	return len(p), nil
}

func (w *busyEventSink) reset() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.busyEvents = nil
	w.invalidates = 0
	w.inboxChanges = 0
}

func (w *busyEventSink) snapshot() (busy []int, invalidates, inboxChanges int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.busyEvents), w.invalidates, w.inboxChanges
}

func startTestBusyHub(t *testing.T) (*ext.Hub, *busyEventSink, func()) {
	t.Helper()
	inR, inW := io.Pipe()
	sink := newBusyEventSink()
	hubReady := make(chan *ext.Hub, 1)

	ctx, cancel := context.WithCancel(context.Background())
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		_ = ext.Serve(ctx, inR, sink, ext.Program{
			ID:      ExtensionID,
			Version: version,
			Init: func(_ context.Context, _ *ext.Init, h *ext.Hub) (map[string]any, error) {
				hubReady <- h
				return nil, nil
			},
		})
	}()

	initParams, err := json.Marshal(wire.InitializeParams{
		Protocol: ext.Protocol,
		Hub:      wire.HubInfo{Locale: "en"},
	})
	if err != nil {
		t.Fatal(err)
	}
	initReq := fmt.Sprintf(`{"id":"1","method":%q,"params":%s}`+"\n", wire.MethodInitialize, initParams)
	if _, err := io.WriteString(inW, initReq); err != nil {
		t.Fatal(err)
	}
	select {
	case <-sink.initDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for initialize response")
	}
	var hub *ext.Hub
	select {
	case hub = <-hubReady:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for hub from Init")
	}
	cleanup := func() {
		cancel()
		_ = inW.Close()
		<-serveDone
	}
	return hub, sink, cleanup
}

// TestRapidBusyLeaseOrderingStateMachine verifies the host.busy reference-counting and
// preflight/completion ordering protocol (REVIEW.md:56-60) against a reference model across
// randomized interleavings of acquire/preflight, concurrent rejection, intermediate phases,
// release-before-completion overlap, out-of-order/delayed completions (ok/failed/panic),
// and spurious completions when idle.
func TestRapidBusyLeaseOrderingStateMachine(t *testing.T) {
	hub, sink, cleanup := startTestBusyHub(t)
	defer cleanup()

	midPhases := []BackupPhase{PhasePostgres, PhaseFiles, PhaseRemote, PhasePrune}
	outcomes := []EngineOutcome{
		{Code: EngineOutcomeOK},
		{Code: EngineOutcomeFailed, Detail: "command failed"},
		{Code: EngineOutcomeFailed, Detail: "backup panic: simulated"},
	}

	rapid.Check(t, func(rt *rapid.T) {
		sink.reset()
		svc := newService(defaultDeps())

		// Reference model state.
		nextRunID := 1
		activeRun := 0                  // 0 means lock is free; >0 means lock held by that runID
		pending := map[int]bool{}       // runs that entered PhasePreflight and have not yet delivered PhaseIdle
		pendingOrder := make([]int, 0)  // deterministic slice of pending keys for random selection
		released := map[int]bool{}      // runs that executed release() and can deliver PhaseIdle in any order
		refBusyCount := 0
		hostBusy := 0
		prevBusyLen := 0

		checkInvariants := func(step string, expectTransition string) {
			svc.notifyMu.Lock()
			gotCount := svc.busyCount
			svc.notifyMu.Unlock()
			if gotCount < 0 {
				rt.Fatalf("%s: negative busyCount=%d", step, gotCount)
			}
			if gotCount != refBusyCount {
				rt.Fatalf("%s: busyCount=%d, want reference=%d (active=%d pending=%v)", step, gotCount, refBusyCount, activeRun, pendingOrder)
			}
			if refBusyCount != len(pending) {
				rt.Fatalf("%s: model bug refBusyCount=%d != len(pending)=%d", step, refBusyCount, len(pending))
			}

			events, _, _ := sink.snapshot()
			newEvents := events[prevBusyLen:]
			prevBusyLen = len(events)

			switch expectTransition {
			case "none":
				if len(newEvents) != 0 {
					rt.Fatalf("%s: unexpected host.busy events %v (refBusyCount=%d)", step, newEvents, refBusyCount)
				}
			case "busy":
				if !slices.Equal(newEvents, []int{1}) {
					rt.Fatalf("%s: expected host.busy=[1], got %v (refBusyCount=%d)", step, newEvents, refBusyCount)
				}
				hostBusy = 1
			case "idle":
				if !slices.Equal(newEvents, []int{0}) {
					rt.Fatalf("%s: expected host.busy=[0] on 1->0 transition, got %v", step, newEvents)
				}
				hostBusy = 0
			default:
				rt.Fatalf("unknown expectation %q", expectTransition)
			}

			// Core safety invariant: host must be busy iff at least one lease is live;
			// no premature busy=0 while refBusyCount > 0, and no leaked busy=1 when refBusyCount == 0.
			if refBusyCount > 0 && hostBusy != 1 {
				rt.Fatalf("%s: premature release: hostBusy=%d while refBusyCount=%d", step, hostBusy, refBusyCount)
			}
			if refBusyCount == 0 && hostBusy != 0 {
				rt.Fatalf("%s: busy lease leaked: hostBusy=%d while refBusyCount=0", step, hostBusy)
			}
		}

		deliverRunCompletion := func(step string, runID int, out EngineOutcome) {
			wasOne := refBusyCount == 1
			delete(pending, runID)
			delete(released, runID)
			idx := slices.Index(pendingOrder, runID)
			if idx >= 0 {
				pendingOrder = slices.Delete(pendingOrder, idx, idx+1)
			}
			refBusyCount--

			o := out
			svc.notifyStateChange(hub, PhaseIdle, &o)
			if wasOne {
				checkInvariants(step, "idle")
			} else {
				checkInvariants(step, "none")
			}
		}

		steps := rapid.IntRange(1, 40).Draw(rt, "steps")
		for i := 0; i < steps; i++ {
			action := rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("act_%d", i))
			switch action {
			case 0: // Acquire lock + PhasePreflight (or rejected if lock already held)
				if activeRun != 0 {
					// Lock held: Start returns EngineOutcomeAlreadyRunning without PhasePreflight.
					checkInvariants(fmt.Sprintf("step%d_reject_busy", i), "none")
					continue
				}
				// Also model preflight failure / preflight-callback panic before busyCount increments.
				if rapid.Bool().Draw(rt, fmt.Sprintf("preflight_fail_%d", i)) {
					checkInvariants(fmt.Sprintf("step%d_preflight_fail", i), "none")
					continue
				}
				id := nextRunID
				nextRunID++
				activeRun = id
				pending[id] = true
				pendingOrder = append(pendingOrder, id)
				refBusyCount++

				svc.notifyStateChange(hub, PhasePreflight, nil)
				checkInvariants(fmt.Sprintf("step%d_preflight_run%d", i, id), "busy")

			case 1: // Intermediate progress phase for active run
				if activeRun == 0 {
					continue
				}
				p := rapid.SampledFrom(midPhases).Draw(rt, fmt.Sprintf("phase_%d", i))
				svc.notifyStateChange(hub, p, nil)
				checkInvariants(fmt.Sprintf("step%d_phase_%s", i, p), "none")

			case 2: // Release lock (normal, error, or recovered execute panic) BEFORE completion callback fires
				if activeRun == 0 {
					continue
				}
				released[activeRun] = true
				activeRun = 0
				checkInvariants(fmt.Sprintf("step%d_release", i), "none")

			case 3: // Deliver completion for any released run (including stale/out-of-order run!)
				candidates := make([]int, 0, len(pendingOrder))
				for _, id := range pendingOrder {
					if released[id] {
						candidates = append(candidates, id)
					}
				}
				if len(candidates) == 0 {
					continue
				}
				pick := rapid.SampledFrom(candidates).Draw(rt, fmt.Sprintf("complete_run_%d", i))
				out := rapid.SampledFrom(outcomes).Draw(rt, fmt.Sprintf("outcome_%d", i))
				deliverRunCompletion(fmt.Sprintf("step%d_complete_run%d", i, pick), pick, out)

			case 4: // Spurious completion when idle (must not underflow or emit spurious Busy(0))
				if refBusyCount != 0 {
					continue
				}
				out := rapid.SampledFrom(outcomes).Draw(rt, fmt.Sprintf("spurious_%d", i))
				svc.notifyStateChange(hub, PhaseIdle, &out)
				checkInvariants(fmt.Sprintf("step%d_spurious_idle", i), "none")

			case 5: // Active run finishes and immediately delivers completion in order
				if activeRun == 0 {
					continue
				}
				id := activeRun
				activeRun = 0
				released[id] = true
				out := rapid.SampledFrom(outcomes).Draw(rt, fmt.Sprintf("fast_out_%d", i))
				deliverRunCompletion(fmt.Sprintf("step%d_fast_complete_run%d", i, id), id, out)
			}
		}

		// Drain: release active run and deliver all remaining pending completions in random order.
		if activeRun != 0 {
			released[activeRun] = true
			activeRun = 0
		}
		for len(pendingOrder) > 0 {
			pick := rapid.SampledFrom(pendingOrder).Draw(rt, fmt.Sprintf("drain_%d", len(pendingOrder)))
			deliverRunCompletion(fmt.Sprintf("drain_run%d", pick), pick, EngineOutcome{Code: EngineOutcomeOK})
		}

		svc.notifyMu.Lock()
		finalCount := svc.busyCount
		svc.notifyMu.Unlock()
		if finalCount != 0 || hostBusy != 0 {
			rt.Fatalf("post-drain leak: busyCount=%d hostBusy=%d", finalCount, hostBusy)
		}
	})
}

// TestSeededEngineBusyLeaseInterleavingModel drives the real BackupEngine.Start, file lock,
// preflight, execute (ok/fail/panic), preflight-callback panic, and delayed out-of-order
// PhaseIdle completions across multiple fixed seeds, asserting every host.busy transition
// against the reference lease model.
func TestSeededEngineBusyLeaseInterleavingModel(t *testing.T) {
	hub, sink, cleanup := startTestBusyHub(t)
	defer cleanup()

	seeds := []int64{20261229, 49271, 998244353}
	for _, seed := range seeds {
		t.Run(fmt.Sprintf("seed_%d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewSource(seed))
			sink.reset()

			root := t.TempDir()
			home := setupFixturePersonaHome(t, root)
			dir := filepath.Join(root, "backups")
			cfg, err := ParseConfig(json.RawMessage(fmt.Sprintf(`{"execution_mode":"builtin","persona_home":%q,"backup_dir":%q}`, home, dir)), root)
			if err != nil {
				t.Fatal(err)
			}
			badCfg := cfg
			badCfg.Mode = ModeExternal

			baseExec := makeFakeBackupExecutor(t, false, 0)
			var execMode atomic.Int32 // 0=ok, 1=fail, 2=panic
			dynExec := &fakeCmdExec{
				handler: func(ctx context.Context, spec CommandSpec) CommandResult {
					if filepath.Base(spec.Name) == "pg_dump" {
						switch execMode.Load() {
						case 1:
							return CommandResult{ExitCode: 1, Stderr: "pg_dump simulated error", Err: errors.New("exit 1")}
						case 2:
							panic("seeded simulated execute panic")
						}
					}
					return baseExec.Run(ctx, spec)
				},
			}

			baseTime := time.Date(2026, 12, 29, 3, 30, 0, 0, time.UTC)
			var tick atomic.Int64
			svc := newService(deps{
				now:       func() time.Time { return baseTime.Add(time.Duration(tick.Add(1)) * time.Second) },
				homeDir:   func() (string, error) { return root, nil },
				readFile:  readBoundedFile,
				readTail:  readTailLines,
				triggerer: &fakeRunner{},
				cmdExec:   dynExec,
			})
			svc.config.Store(&cfg)

			type delayedRun struct {
				id       int
				gate     chan struct{}
				finished chan struct{}
				doneCh   <-chan EngineOutcome
			}
			var delayed []*delayedRun
			refBusy := 0
			hostBusy := 0
			prevEvents := 0

			verifyModel := func(label string, wantEvent string) {
				t.Helper()
				svc.notifyMu.Lock()
				got := svc.busyCount
				svc.notifyMu.Unlock()
				if got < 0 || got != refBusy {
					t.Fatalf("%s: busyCount=%d, want %d", label, got, refBusy)
				}
				events, _, _ := sink.snapshot()
				delta := events[prevEvents:]
				prevEvents = len(events)
				switch wantEvent {
				case "none":
					if len(delta) != 0 {
						t.Fatalf("%s: unexpected host.busy=%v (refBusy=%d)", label, delta, refBusy)
					}
				case "busy":
					if !slices.Equal(delta, []int{1}) {
						t.Fatalf("%s: got host.busy=%v, want [1]", label, delta)
					}
					hostBusy = 1
				case "idle":
					if !slices.Equal(delta, []int{0}) {
						t.Fatalf("%s: got host.busy=%v, want [0]", label, delta)
					}
					hostBusy = 0
				}
				if refBusy > 0 && hostBusy != 1 {
					t.Fatalf("%s: premature release: hostBusy=%d refBusy=%d", label, hostBusy, refBusy)
				}
				if refBusy == 0 && hostBusy != 0 {
					t.Fatalf("%s: leaked busy: hostBusy=%d refBusy=0", label, hostBusy)
				}
			}

			releaseOneDelayed := func(label string, idx int) {
				t.Helper()
				dr := delayed[idx]
				delayed = slices.Delete(delayed, idx, idx+1)
				wasOne := refBusy == 1
				refBusy--
				close(dr.gate)
				select {
				case <-dr.finished:
				case <-time.After(5 * time.Second):
					t.Fatalf("%s: timed out waiting for delayed completion run %d", label, dr.id)
				}
				select {
				case <-dr.doneCh:
				case <-time.After(5 * time.Second):
					t.Fatalf("%s: timed out waiting for engine done channel run %d", label, dr.id)
				}
				if wasOne {
					verifyModel(label, "idle")
				} else {
					verifyModel(label, "none")
				}
			}

			const totalSteps = 18
			for step := 0; step < totalSteps; step++ {
				op := rng.Intn(5)
				switch op {
				case 0: // Start a real run with a gated PhaseIdle callback (can stay delayed across future runs)
					execMode.Store(int32(rng.Intn(3))) // ok, fail, or execute panic
					gate := make(chan struct{})
					idleReached := make(chan struct{})
					idleDone := make(chan struct{})
					doneCh, imm := svc.engine.Start(context.Background(), cfg, TriggerKindManual, func(phase BackupPhase, out *EngineOutcome) {
						if out != nil {
							close(idleReached)
							<-gate
							svc.notifyStateChange(hub, phase, out)
							close(idleDone)
							return
						}
						svc.notifyStateChange(hub, phase, nil)
					})
					if imm != nil || doneCh == nil {
						t.Fatalf("step %d: Start failed unexpectedly: %+v", step, imm)
					}
					refBusy++
					verifyModel(fmt.Sprintf("step%d_start", step), "busy")

					// Wait until the engine has finished execute() and released .backup.lock,
					// right before PhaseIdle notifies hub.
					select {
					case <-idleReached:
					case <-time.After(5 * time.Second):
						t.Fatalf("step %d: timed out waiting for run to reach PhaseIdle", step)
					}
					if snap := svc.engine.Snapshot(); snap.Running {
						t.Fatalf("step %d: engine snapshot still running after reaching PhaseIdle", step)
					}
					delayed = append(delayed, &delayedRun{
						id:       step,
						gate:     gate,
						finished: idleDone,
						doneCh:   doneCh,
					})
					// Sometimes immediately complete in order; otherwise leave delayed so next runs overlap it.
					if rng.Intn(3) == 0 {
						releaseOneDelayed(fmt.Sprintf("step%d_immediate_complete", step), len(delayed)-1)
					}

				case 1: // Release a random delayed completion (tests out-of-order / stale completion)
					if len(delayed) == 0 {
						continue
					}
					idx := rng.Intn(len(delayed))
					releaseOneDelayed(fmt.Sprintf("step%d_delayed_complete", step), idx)

				case 2: // Preflight failure (invalid mode) must not touch busyCount or emit host.busy
					doneCh, imm := svc.engine.Start(context.Background(), badCfg, TriggerKindScheduled, func(phase BackupPhase, out *EngineOutcome) {
						svc.notifyStateChange(hub, phase, out)
					})
					if doneCh != nil || imm == nil {
						t.Fatalf("step %d: expected preflight failure for external mode", step)
					}
					verifyModel(fmt.Sprintf("step%d_preflight_fail", step), "none")

				case 3: // Preflight callback panic before notifyStateChange must release lock and keep busyCount intact
					panicked := false
					func() {
						defer func() {
							if recover() != nil {
								panicked = true
							}
						}()
						svc.engine.Start(context.Background(), cfg, TriggerKindManual, func(phase BackupPhase, _ *EngineOutcome) {
							if phase == PhasePreflight {
								panic("seeded preflight callback panic")
							}
						})
					}()
					if !panicked {
						t.Fatalf("step %d: expected preflight callback panic to propagate", step)
					}
					if snap := svc.engine.Snapshot(); snap.Running || snap.Phase != PhaseIdle {
						t.Fatalf("step %d: engine wedged after preflight callback panic: %+v", step, snap)
					}
					verifyModel(fmt.Sprintf("step%d_preflight_panic", step), "none")

				case 4: // Spurious idle callback when completely idle must not underflow or emit Busy(0)
					if refBusy != 0 {
						continue
					}
					spurious := EngineOutcome{Code: EngineOutcomeOK}
					svc.notifyStateChange(hub, PhaseIdle, &spurious)
					verifyModel(fmt.Sprintf("step%d_spurious_idle", step), "none")
				}
			}

			// Drain all delayed completions in seeded random order.
			for len(delayed) > 0 {
				idx := rng.Intn(len(delayed))
				releaseOneDelayed(fmt.Sprintf("drain_%d", len(delayed)), idx)
			}

			// Final sanity run proves no lock or busyCount leak survived the interleaved sequence.
			execMode.Store(0)
			doneCh, imm := svc.engine.Start(context.Background(), cfg, TriggerKindManual, func(phase BackupPhase, out *EngineOutcome) {
				svc.notifyStateChange(hub, phase, out)
			})
			if imm != nil || doneCh == nil {
				t.Fatalf("final sanity Start failed: %+v", imm)
			}
			if out := <-doneCh; out.Code != EngineOutcomeOK {
				t.Fatalf("final sanity run failed: %+v", out)
			}
			if snap := svc.engine.Snapshot(); snap.Running || snap.Phase != PhaseIdle {
				t.Fatalf("final snapshot not idle: %+v", snap)
			}
			svc.notifyMu.Lock()
			finalBusy := svc.busyCount
			svc.notifyMu.Unlock()
			if finalBusy != 0 {
				t.Fatalf("final busyCount=%d, want 0", finalBusy)
			}
			events, _, _ := sink.snapshot()
			if len(events) == 0 || events[len(events)-1] != 0 {
				t.Fatalf("final host.busy sequence did not settle at 0: %v", events)
			}
		})
	}
}
