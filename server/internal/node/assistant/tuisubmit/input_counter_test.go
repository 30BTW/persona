//go:build unix

package tuisubmit

import (
	"encoding/json"
	"os"
	"testing"
	"time"
)

func TestInputCounterFailureKeepsIdentity(t *testing.T) {
	for _, fault := range []string{"bad", "permission", "locked"} {
		t.Run(fault, func(t *testing.T) {
			f := newInputFixture(t)
			j := f.open()
			now := time.Now()
			a := f.timed("A", now, now)
			if _, send, err := j.StageLine(a, "", InputPane{}, false); err != nil || !send {
				t.Fatalf("first send=%v err=%v", send, err)
			}
			name := f.journal + ".seq"
			switch fault {
			case "bad":
				if err := os.WriteFile(name, []byte("bad"), 0600); err != nil {
					t.Fatal(err)
				}
			case "permission":
				if err := os.WriteFile(name, []byte("1"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(name, 0); err != nil {
					t.Fatal(err)
				}
			case "locked":
				lock, err := lockTUIInputs(t.Context(), name+".lock")
				if err != nil {
					t.Fatal(err)
				}
				defer lock.Close()
			}
			retry := f.line("A", "second")
			if err := AcceptInput(f.journal, retry); err != nil {
				t.Fatalf("node would lose tracking on retry: %v", err)
			}
			if held, ok := readAccepted(f.journal, "A"); !ok || held.Token != "second" {
				t.Fatal("missing retry identity")
			}
			if _, send, err := j.StageLine(retry, "", InputPane{}, false); err != nil || send {
				t.Fatalf("duplicate send=%v err=%v", send, err)
			}
		})
	}
}

func TestInputCounterLossCannotHideAccepted(t *testing.T) {
	for _, fault := range []string{"missing", "low"} {
		t.Run(fault, func(t *testing.T) {
			f := newInputFixture(t)
			f.accept("X")
			ReleaseOwner(f.journal, "X")
			f.accept("A")
			name := f.journal + ".seq"
			if fault == "low" {
				if err := os.WriteFile(name, []byte("1"), 0600); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Remove(name); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			for range 2 {
				j, lines, out, err := PrepareBridgeInputs(t.Context(), f.journal, "replacement", time.Now())
				if err != nil {
					t.Fatal(err)
				}
				j.Close()
				if len(lines) != 1 || len(out) != 0 {
					t.Errorf("want A, got replay=%q reports=%v", lines, out)
				} else if in, _ := ownedInput(lines[0]); in.ID != "A" {
					t.Errorf("replayed %q", in.ID)
				}
			}
		})
	}
}

func TestInputOrderAcrossRollback(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name string
		a, b time.Time
	}{
		{"missing", time.Time{}, time.Time{}},
		{"equal", now, now},
		{"mixed", now, time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newInputFixture(t)
			f.timed("A", now, tc.a)
			// A downgraded writer knows only the original accepted record fields.
			sent := now.Add(time.Second)
			line, err := json.Marshal(map[string]any{"client_msg_id": "B", "uuid": "token-B", "sent_at": sent, "hub_input_at": tc.b})
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(map[string]any{"id": "B", "token": "token-B", "sent": sent, "hub_input_at": tc.b, "line": json.RawMessage(line)})
			if err != nil {
				t.Fatal(err)
			}
			if err := writeTUIInputFile(acceptedFile(f.journal, "B"), raw); err != nil {
				t.Fatal(err)
			}
			f.want(f.recover(true), "replay A, replay B")
			f.timed("C", now.Add(2*time.Second), time.Time{})
			f.want(f.recover(true), "replay A, replay B, replay C")
		})
	}
}

func TestInputAttemptAcrossLaunches(t *testing.T) {
	for _, mode := range []string{"old writer", "same token", "new token"} {
		t.Run(mode, func(t *testing.T) {
			f := newInputFixture(t)
			now := time.Now()
			a := f.timedFor("old", "A", now.Add(time.Hour), now)
			switch mode {
			case "old writer":
				// The previous bridge still holds the journal at launch.
				old := f.open()
				defer time.AfterFunc(60*time.Millisecond, func() { old.Close() }).Stop()
			case "same token":
				if err := AcceptBridgeInput(f.journal, a, "new"); err != nil {
					t.Fatal(err)
				}
			case "new token":
				retry := f.line("A", "second")
				var fields map[string]any
				if err := json.Unmarshal(retry, &fields); err != nil {
					t.Fatal(err)
				}
				fields["hub_input_at"] = now
				retry, err := json.Marshal(fields)
				if err != nil {
					t.Fatal(err)
				}
				if err := AcceptBridgeInput(f.journal, retry, "new"); err != nil {
					t.Fatal(err)
				}
				ReleaseInput(f.journal, a)
				a = retry
			}
			j, replay, out, err := PrepareBridgeInputs(t.Context(), f.journal, "new", now)
			if err != nil {
				t.Fatal(err)
			}
			defer j.Close()
			recoverOld := mode == "old writer"
			want := 0
			if recoverOld {
				want = 1
			}
			if len(out) != 0 || len(replay) != want {
				t.Fatalf("replay=%q reports=%v", replay, out)
			}
			if recoverOld {
				a = replay[0]
			}
			if _, send, err := j.StageLine(a, "", InputPane{}, recoverOld); err != nil || !send {
				t.Fatalf("first send=%v err=%v", send, err)
			}
			if _, send, err := j.StageLine(a, "", InputPane{}, false); err != nil || send {
				t.Fatalf("duplicate send=%v err=%v", send, err)
			}
		})
	}
}

func TestInputOrderAfterClockRestart(t *testing.T) {
	f := newInputFixture(t)
	now := time.Now()
	f.timedFor("one", "A", now, time.Time{})
	f.timedFor("one", "B", now.Add(-time.Hour), time.Time{})
	f.timedFor("two", "C", now.Add(-2*time.Hour), time.Time{})
	f.want(f.recover(true), "replay A, replay B, replay C")
	c, ok := readAccepted(f.journal, "C")
	if !ok || !c.Sent.Equal(now.Add(-2*time.Hour)) {
		t.Fatal("ordering changed the local send time")
	}
}
