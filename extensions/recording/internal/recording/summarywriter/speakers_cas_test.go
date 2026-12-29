package summarywriter_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// TestMinutesRetryWhenHubSpeakersArriveFromUnsupportedOrAbsentMeeting verifies
// that saveMinutes retries and attributes speakers when a meeting switches from
// phone mode (or absent meeting.json) to hub transcription with imported
// speakers between SpeakersForMinutes and Commit.
func TestMinutesRetryWhenHubSpeakersArriveFromUnsupportedOrAbsentMeeting(t *testing.T) {
	want := []storedPosition{{"s1", false}, {"s2", false}}

	var deviceSegs []map[string]any
	for i := range 5 {
		deviceSegs = append(deviceSegs, map[string]any{
			"start":  30 * i,
			"end":    30*i + 30,
			"text":   fmt.Sprintf("Ada and Bo on item %d", i+1),
			"source": "device",
		})
	}
	rawSegs, err := json.Marshal(deviceSegs)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name           string
		initialMeeting []byte // nil means meeting.json is absent
	}{
		{
			name:           "phone mode meeting upgrades to hub and imports speakers",
			initialMeeting: []byte(`{"transcription": {"mode": "phone", "state": "live"}, "revs": {"transcription": 1}}`),
		},
		{
			name:           "meeting without meeting.json upgrades to hub and imports speakers",
			initialMeeting: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newSpeakerMeeting(t, disputeAnswer("", ""))
			// Align device DocSegments with the 5x30s hub transcript and hears() turns so
			// cited lines 2-3 ([30,90]) map to cluster "a" (s1) and line 4 ([90,120]) maps to "b" (s2).
			m.st.domains[testRecID].parts[kbdoc.DocSegments] = rawSegs
			if tc.initialMeeting == nil {
				delete(m.st.domains[testRecID].parts, kbdoc.DocMeeting)
			} else {
				m.st.domains[testRecID].parts[kbdoc.DocMeeting] = tc.initialMeeting
			}

			m.st.before = func() {
				if err := m.docs.UpdateTranscription(m.Context(), testRecID, func(tr *docwriter.TranscriptionInfo) (bool, error) {
					tr.Mode = "hub"
					tr.State = "final"
					return true, nil
				}); err != nil {
					t.Fatalf("UpdateTranscription hub: %v", err)
				}
				m.hears("meanwhile", "a", "a", "a", "b", "b")
				m.edits(name("s1", "Ada"))
			}

			m.writes()
			m.holds(tc.name, [2]string{" (Ada)", " (Speaker 2)"}, want...)
			if raw := m.st.partBytes(testRecID, kbdoc.DocMinutes); !bytes.Contains(raw, []byte(`"span"`)) {
				t.Fatalf("saved minutes lost debate speaker span data:\n%s", raw)
			}
		})
	}
}
