//go:build unix

package tuisubmit

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/managerconf"
	"pgregory.net/rapid"
)

func TestRestartEarlierReadOrder(t *testing.T) {
	f := newInputFixture(t)
	now := time.Now()
	a := f.timedFor("first", "A", now.Add(time.Hour), now)
	f.queue(a, false)
	f.takeBack("A")
	f.want(f.recover(true), "cancelled A")
	f.reports("cancelled A")
	again := resend(t, a, now)
	if err := AcceptBridgeInput(f.journal, again, "second"); err != nil {
		t.Fatal(err)
	}
	f.queue(again, false)
	f.timedFor("third", "B", now.Add(time.Second), time.Time{})
	f.read("A")
	f.want(f.recover(true), "replay B, read A")
}

func TestRestartOrderProperty(t *testing.T) {
	root := t.TempDir()
	rapid.Check(t, func(rt *rapid.T) {
		dir, err := os.MkdirTemp(root, "")
		if err != nil {
			rt.Fatal(err)
		}
		path := filepath.Join(dir, "inputs.json")
		stamp := func() time.Time {
			return time.Unix(rapid.Int64Range(1, 10000).Draw(rt, "seconds"), 0)
		}
		in := tuiPendingInput{ID: "A", Sent: stamp()}
		for range rapid.IntRange(1, earlierKeep).Draw(rt, "attempts") {
			attempt := tuiPendingInput{Sent: stamp()}
			if rapid.Bool().Draw(rt, "has order") {
				attempt.Order = stamp()
			}
			in.Earlier = append(in.Earlier, attempt)
		}
		raw, err := json.Marshal([]tuiPendingInput{in})
		if err != nil {
			rt.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			rt.Fatal(err)
		}
		b := tuiPendingInput{Sent: stamp()}
		b.Order = nextInputOrder(path, "restart", b.Sent)
		for _, a := range append(in.Earlier, in) {
			if !b.orderTime().After(a.orderTime()) {
				rt.Fatalf("B order %v does not follow %v", b.orderTime(), a.orderTime())
			}
		}
	})
}

func TestHasInputsIgnoresArtifacts(t *testing.T) {
	f := newInputFixture(t)
	dir := acceptedDir(f.journal)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{".lock", ".input-123", "A.json.damaged"} {
		name := filepath.Join(dir, file)
		writeInputFixture(t, name, nil)
		if HasInputs(f.journal) {
			t.Errorf("%s triggered recovery", file)
		}
		if err := os.Remove(name); err != nil {
			t.Fatal(err)
		}
	}
	writeInputFixture(t, filepath.Join(dir, ".lock"), nil)
	f.accept("A")
	if !HasInputs(f.journal) {
		t.Fatal("missed accepted JSON")
	}
	ReleaseOwner(f.journal, "A")
	writeInputFixture(t, f.journal, []byte("[]"))
	if !HasInputs(f.journal) {
		t.Fatal("missed journal")
	}
}

func TestRepairAcceptanceSteps(t *testing.T) {
	for _, step := range []string{"missing slot", "missing slot with backup", "backup failure", "missing source", "previous damage", "resend", "published"} {
		t.Run(step, func(t *testing.T) {
			f := newInputFixture(t)
			a := f.accept("A")
			name := acceptedFile(f.journal, "A")
			tmp := filepath.Join(acceptedDir(f.journal), ".input-test")
			if err := os.Rename(name, tmp); err != nil {
				t.Fatal(err)
			}
			if step == "backup failure" {
				// A directory cannot be hard-linked, even by a privileged writer.
				if err := os.Mkdir(name, 0700); err != nil {
					t.Fatal(err)
				}
				var linkErr *os.LinkError
				if err := repairAccepted(f.journal, "A", tmp); !errors.As(err, &linkErr) || linkErr.Op != "link" {
					t.Fatalf("expected backup failure, got %v", err)
				}
				if info, err := os.Stat(name); err != nil || !info.IsDir() {
					t.Fatalf("lost original slot: %v", err)
				}
				return
			}
			writeInputFixture(t, name, []byte("{"))
			switch step {
			case "missing slot", "missing slot with backup":
				ReleaseOwner(f.journal, "A")
				if step == "missing slot with backup" {
					writeInputFixture(t, name+".damaged", []byte("old"))
				}
			case "missing source":
				if err := repairAccepted(f.journal, "A", tmp+"-missing"); !os.IsNotExist(err) {
					t.Fatalf("expected failed replacement, got %v", err)
				}
				for _, path := range []string{name, name + ".damaged"} {
					if raw, err := os.ReadFile(path); err != nil || string(raw) != "{" {
						t.Fatalf("lost damaged slot after rename failure: %q, %v", raw, err)
					}
				}
			case "previous damage":
				writeInputFixture(t, name+".damaged", []byte("old"))
			case "resend":
				if err := AcceptBridgeInput(f.journal, resend(t, a, time.Now()), "new"); err != nil {
					t.Fatal(err)
				}
			}
			if err := repairAccepted(f.journal, "A", tmp); err != nil {
				t.Fatal(err)
			}
			f.want(f.recover(true), "replay A")
			if step == "resend" {
				f.wantHeld("A", "second", "new")
				return
			}
			backup := name + ".damaged"
			if step == "missing slot" {
				if _, err := os.Stat(backup); !os.IsNotExist(err) {
					t.Fatalf("unexpected backup: %v", err)
				}
				return
			}
			if step == "previous damage" || step == "missing slot with backup" {
				if raw, err := os.ReadFile(backup); err != nil || string(raw) != "old" {
					t.Fatalf("overwrote previous damage: %q, %v", raw, err)
				}
				if step == "missing slot with backup" {
					return
				}
				backup += ".1"
			}
			if raw, err := os.ReadFile(backup); err != nil || string(raw) != "{" {
				t.Fatalf("lost damaged bytes: %q, %v", raw, err)
			}
		})
	}
}

func TestInterruptedRepairQuarantinesOnce(t *testing.T) {
	for _, suffix := range []string{".damaged", ".damaged.1"} {
		t.Run(suffix, func(t *testing.T) {
			f := newInputFixture(t)
			f.accept("A")
			name := acceptedFile(f.journal, "A")
			writeInputFixture(t, name, []byte("{"))
			if suffix == ".damaged.1" {
				writeInputFixture(t, name+".damaged", []byte("old"))
			}
			if err := os.Link(name, name+suffix); err != nil {
				t.Fatal(err)
			}
			j := f.open()
			if len(j.accepted()) != 0 || !j.Quarantined() {
				t.Fatal("expected one quarantine")
			}
			j.Close()
			if _, err := os.Stat(name); !os.IsNotExist(err) {
				t.Errorf("broken slot still present: %v", err)
			}
			if raw, err := os.ReadFile(name + suffix); err != nil || string(raw) != "{" {
				t.Fatalf("lost backup: %q, %v", raw, err)
			}
			if suffix == ".damaged.1" {
				if raw, err := os.ReadFile(name + ".damaged"); err != nil || string(raw) != "old" {
					t.Fatalf("overwrote previous damage: %q, %v", raw, err)
				}
			}
			next := f.open()
			if len(next.accepted()) != 0 || next.Quarantined() {
				t.Fatal("scanned damage again")
			}
		})
	}
}

func TestLateAcceptanceKeepsNewerAttempt(t *testing.T) {
	f := newInputFixture(t)
	old := f.accept("A")
	if err := AcceptBridgeInput(f.journal, resend(t, old, time.Now().Add(time.Hour)), "new"); err != nil {
		t.Fatal(err)
	}
	dir := acceptedDir(f.journal)
	name := acceptedFile(f.journal, "A")
	winner := filepath.Join(dir, ".winner")
	if err := os.Rename(name, winner); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	func() {
		unlock, err := managerconf.LockDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		go func() { done <- AcceptInput(f.journal, old) }()
		// Creating the temporary file proves the first read has finished.
		deadline := time.Now().Add(5 * time.Second)
		for {
			files, err := filepath.Glob(filepath.Join(dir, ".input-*"))
			if err != nil || time.Now().After(deadline) {
				t.Fatalf("old writer did not reach publication: %v", err)
			}
			if len(files) != 0 {
				break
			}
			runtime.Gosched()
		}
		if err := os.Rename(winner, name); err != nil {
			t.Fatal(err)
		}
	}()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	f.wantHeld("A", "second", "new")
}
