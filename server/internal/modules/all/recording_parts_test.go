//go:build !persona_without_recording && !persona_core_only

package all_test

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
	matwire "github.com/nwverse/persona/server/extensions/recording/materialalgo/wire"
	"github.com/nwverse/persona/server/extensions/recording/summarywriter"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// dayModel answers a recap's parts and its whole, each citing the first line it was given, and counts the answers paid
// for to each question. fails, when set, says how the next calls fail (nil: this one does not).
type dayModel struct {
	paid  map[string]int
	fails []error
}

var dayLine = regexp.MustCompile(`\[(\d+)\]`)

func (m *dayModel) CompleteJSON(_ context.Context, _, _, user string, _ int) ([]byte, error) {
	if len(m.fails) > 0 {
		err := m.fails[0]
		if m.fails = m.fails[1:]; err != nil {
			return nil, err
		}
	}
	m.paid[user]++
	line := "1"
	if at := dayLine.FindStringSubmatch(user); at != nil {
		line = at[1]
	}
	entry := fmt.Sprintf(`[{"from_line":%[1]s,"to_line":%[1]s,"kind":"meeting","title":"Review","points":[{"text":"The cap stays","line":%[1]s}]}]`, line)
	return []byte(`{"summary":"Reviewed the cap.","entries":` + entry + `,"timeline":` + entry + `,"actions":[]}`), nil
}

// Any run of rounds over an all-day recording, with new hours, calls that fail in any way at any hour, a folder that
// takes no writes, and restarts: no answer is paid for twice before the recap is stored, and once the trouble is over
// it is stored with everything said by then, or has failed for the tries that count.
func TestDayRecapPaysForEachPartOnceProperty(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("a read-only folder does not stop root")
	}
	failures := []error{nil, nil, summarywriter.ErrModelFailed, summarywriter.ErrModelTimeout, summarywriter.ErrModelNoObject}
	rapid.Check(t, func(rt *rapid.T) {
		start := time.Date(2026, 12, 1, 6, 0, 0, 0, time.UTC)
		now := start.Add(18 * time.Hour)
		clock := func() time.Time { return now }
		e, model := openCutoverEngine(t, t.TempDir()), &dayModel{paid: map[string]int{}}
		program := recordingProgram(t, e, model, clock)
		docs, summaries := program()
		hours, sent := 0, int64(0)
		send := func() {
			hours++
			sent++
			u := materialalgo.Upload{Revision: upload(sent), StartedAt: start, Device: "phone", Kind: materialalgo.KindDay, Language: "en-US",
				Day: "2026-12-01", TZ: "UTC", Part: 1, Coverage: &matwire.Coverage{To: float64(hours * 3600)}}
			for h := range hours {
				u.Segments = append(u.Segments, materialalgo.Segment{Start: float64(h * 3600), End: float64(h*3600 + 30), Text: fmt.Sprintf("Ada spoke about item %d of the plan", h)})
			}
			out, err := docs.PutRecording(t.Context(), docwriter.PutRecordingRequest{ID: cutoverReplayID, Upload: u, Duration: float64(hours * 3600), Complete: true})
			if err != nil || out.Status != docwriter.StatusStored {
				rt.Fatalf("upload %d: %v", sent, err)
			}
		}
		stored := func() *recordingwire.Recording {
			r, ok := e.Store.Recording(cutoverReplayID)
			if !ok {
				rt.Fatal("no recording")
			}
			return r
		}
		send()
		folder, full := e.Store.Path(kb.KindRecording, cutoverReplayID), false
		disk := func(isFull bool) {
			full = isFull
			mode := os.FileMode(0o700)
			if full {
				mode = 0o500
			}
			if err := os.Chmod(folder, mode); err != nil {
				rt.Fatal(err)
			}
		}
		defer disk(false)
		round := func() {
			version := stored().RecapVersion
			_, _ = summaries.WriteDayRecaps(t.Context(), 1)
			for question, times := range model.paid {
				if times > 1 {
					rt.Fatalf("paid %d times for one answer: %.80q", times, question)
				}
			}
			if stored().RecapVersion != version { // stored: from here on asking again is right
				model.paid = map[string]int{}
			}
		}
		for range rapid.IntRange(1, 20).Draw(rt, "steps") {
			now = now.Add(time.Duration(rapid.IntRange(1, 40).Draw(rt, "minutes")) * time.Minute)
			switch step := rapid.SampledFrom([]string{"round", "round", "round", "new hour", "disk full", "disk free", "restart"}).Draw(rt, "step"); step {
			case "round":
				model.fails = rapid.SliceOfN(rapid.SampledFrom(failures), 0, 6).Draw(rt, "calls")
				round()
				model.fails = nil
			case "new hour":
				if !full && hours < 12 {
					send()
				}
			case "disk full", "disk free":
				disk(step == "disk full")
			case "restart": // what was not stored is gone with the process
				docs, summaries = program()
				model.paid = map[string]int{}
			}
		}
		disk(false)
		for range 6 { // an hour given up counts against the recap at each of the next rounds
			now = now.Add(7 * time.Hour)
			round()
		}
		switch r := stored(); r.RecapState {
		case recordingwire.MinutesReady:
			if r.RecapText != r.TextRev {
				rt.Fatalf("in the end it read up to %d of %d", r.RecapText, r.TextRev)
			}
		case recordingwire.MinutesFailed: // three answers nothing could be read from, or four late ones
			if t := r.RecapDue; t == nil || t.Fails < 3 && t.Timeouts < 4 {
				rt.Fatalf("failed with %+v", t)
			}
		default:
			rt.Fatalf("in the end: %q", r.RecapState)
		}
	})
}
