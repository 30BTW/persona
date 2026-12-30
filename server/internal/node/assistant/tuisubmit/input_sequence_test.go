//go:build unix

package tuisubmit

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
)

func (f *inputFixture) timed(id string, local, hub time.Time) []byte {
	f.t.Helper()
	return f.timedFor("", id, local, hub)
}

func (f *inputFixture) timedFor(launch, id string, local, hub time.Time) []byte {
	f.t.Helper()
	raw, err := json.Marshal(map[string]any{
		"type": "user", "message": map[string]string{"role": "user", "content": id},
		"client_msg_id": id, "uuid": "token-" + id, "sent_at": local, "hub_input_at": hub,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	if err := AcceptBridgeInput(f.journal, raw, launch); err != nil {
		f.t.Fatal(err)
	}
	return raw
}

func TestRecoveryReceiptOrder(t *testing.T) {
	now := time.Now()
	later := now.Add(time.Second)
	var missing time.Time
	for _, tc := range []struct {
		name string
		hub  [3]time.Time
		want string
	}{
		{"all", [3]time.Time{now, later, later.Add(time.Second)}, "replay A, replay B, replay C"},
		{"none", [3]time.Time{}, "replay A, replay B, replay C"},
		{"mixed", [3]time.Time{later, missing, now}, "replay C, replay B, replay A"},
		{"equal", [3]time.Time{now, now, now}, "replay A, replay B, replay C"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newInputFixture(t)
			a := f.timed("A", later, tc.hub[0])
			b := f.timed("B", now, tc.hub[1])
			f.timed("C", now.Add(-time.Second), tc.hub[2])
			if err := AcceptInput(f.journal, b); err != nil {
				t.Fatal(err)
			}
			f.want(f.recover(true), tc.want)
			f.queue(a, false)
			f.want(f.recover(true), tc.want)
		})
	}
}

func TestLegacyRecoveryOrder(t *testing.T) {
	f := newInputFixture(t)
	if err := os.MkdirAll(acceptedDir(f.journal), 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, id := range []string{"B", "A"} {
		line := f.line(id, "token-"+id)
		raw, err := json.Marshal(map[string]any{"id": id, "token": "token-" + id, "sent": now, "line": json.RawMessage(line)})
		if err != nil {
			t.Fatal(err)
		}
		if err := writeTUIInputFile(acceptedFile(f.journal, id), raw); err != nil {
			t.Fatal(err)
		}
	}
	f.timed("C", now.Add(-time.Hour), time.Time{})
	f.want(f.recover(true), "replay A, replay B, replay C")
}

func TestBridgeInputBoundary(t *testing.T) {
	for _, step := range []time.Duration{-time.Hour, 0, time.Hour} {
		for _, mode := range []string{"interactive", "print"} {
			t.Run(step.String()+"/"+mode, func(t *testing.T) {
				f := newInputFixture(t)
				now := time.Now()
				f.timed("A", now, time.Time{})
				boundary := "new-bridge"
				b := f.timedFor(boundary, "B", now.Add(step), now.Add(-time.Hour))
				j, replay, out, err := PrepareBridgeInputs(t.Context(), f.journal, boundary, now)
				if err != nil {
					t.Fatal(err)
				}
				defer j.Close()
				if len(out) != 0 || len(replay) != 1 {
					t.Fatalf("replay=%q reports=%v", replay, out)
				}
				lines := make(chan []byte, 1)
				lines <- b
				close(lines)
				var typed string
				s := NewSubmitter(j, f.journal, InputPane{}).Typing("", func(_ context.Context, text string) error {
					typed += strings.Split(text, "\n")[0]
					return nil
				}, func() string { return "" }).Telling(io.Discard, func(reports []devicewire.ModelInputReport) {
					out = append(out, reports...)
				}, func(err error, n int) { t.Fatal(err, n) })
				if mode == "print" {
					var sink fallbackBuffer
					s.GiveUp(replay)
					s.ForwardFallback(t.Context(), &sink, nil, lines)
					if !bytes.Equal(sink.Bytes(), b) || len(out) != 1 || out[0].ClientMsgID != "A" || out[0].State != devicewire.ModelInputUnconfirmed {
						t.Fatalf("printed=%q reports=%v", sink.String(), out)
					}
				} else {
					s.Loop(t.Context(), replay, lines)
					f.want(typed, "AB")
					if len(out) != 0 {
						t.Fatal(out)
					}
				}
				for _, id := range []string{"A", "B"} {
					if _, held := readAccepted(f.journal, id); held {
						t.Fatalf("%s still accepted", id)
					}
				}
			})
		}
	}
}
