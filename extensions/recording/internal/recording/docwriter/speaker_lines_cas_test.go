package docwriter_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/materialalgo"
	"github.com/nwverse/persona/sdk/go/kbdoc"
	"pgregory.net/rapid"
)

func seedRecordingLines(t *testing.T, ctx context.Context, svc *docwriter.Service, id string, kind string, lines []speakerSeedLine) {
	t.Helper()
	var u materialalgo.Upload
	if kind == materialalgo.KindDay {
		u = dayUpload(shanghai(t))
	} else {
		u = meetingUpload()
	}
	u.Segments = nil
	for _, l := range lines {
		u.Segments = append(u.Segments, materialalgo.Segment{Start: l.Start, End: l.End, Text: l.Text})
	}
	if _, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{
		ID: docwriter.RecordID(id), Upload: u, Duration: 120, Complete: true,
	}); err != nil {
		t.Fatalf("PutRecording(%s): %v", kind, err)
	}
}

func assertConflictErr(t interface {
	Helper()
	Fatalf(string, ...any)
}, err error, contextMsg string) {
	t.Helper()
	var docErr *kbdoc.Error
	if !errors.As(err, &docErr) || docErr.Code != kbdoc.CodeConflict {
		t.Fatalf("%s: got err=%v, want kbdoc conflict", contextMsg, err)
	}
}

func TestSpeakersForMinutesReturnsMeetingCASWhenUnsupportedOrAbsent(t *testing.T) {
	ctx := context.Background()

	t.Run("phone meeting transitions to hub and imports speakers", func(t *testing.T) {
		st, svc := newMemService(t)
		seedRecordingLines(t, ctx, svc, hubSpeakerID, materialalgo.KindMeeting, standardSpeakerLines())
		if err := svc.UpdateTranscription(ctx, hubSpeakerID, func(tr *docwriter.TranscriptionInfo) (bool, error) {
			tr.Mode = "phone"
			tr.State = "live"
			return true, nil
		}); err != nil {
			t.Fatalf("seed phone transcription: %v", err)
		}

		sp, unchanged, err := svc.SpeakersForMinutes(ctx, did(hubSpeakerID))
		if err != nil {
			t.Fatalf("SpeakersForMinutes: %v", err)
		}
		if sp.Possible() {
			t.Fatal("phone meeting reported speakers possible before hub transition")
		}
		if len(unchanged) != 1 || unchanged[0].Kind != kbdoc.DocMeeting {
			t.Fatalf("unchanged = %+v, want single DocMeeting CAS part", unchanged)
		}

		// Concurrently switch to hub mode and import speakers (DocMeeting-only writes,
		// leaving DocMeta revision untouched).
		metaRevBefore := st.revision(did(hubSpeakerID))
		if err := svc.UpdateTranscription(ctx, hubSpeakerID, func(tr *docwriter.TranscriptionInfo) (bool, error) {
			tr.Mode = "hub"
			tr.State = "final"
			return true, nil
		}); err != nil {
			t.Fatalf("UpdateTranscription hub: %v", err)
		}
		if changed, err := svc.ImportSpeakerTurns(ctx, hubSpeakerID, standardImport("run-hub")); err != nil || !changed {
			t.Fatalf("ImportSpeakerTurns: changed=%v err=%v", changed, err)
		}
		if st.revision(did(hubSpeakerID)) != metaRevBefore {
			t.Fatalf("DocMeta revision moved from %d to %d during meeting-only writes", metaRevBefore, st.revision(did(hubSpeakerID)))
		}

		_, err = st.Commit(ctx, kbdoc.Commit{
			DomainID:     did(hubSpeakerID),
			BaseRevision: metaRevBefore,
			Docs:         append(unchanged, kbdoc.DocPart{Kind: kbdoc.DocMeta, Content: st.metaBytes(did(hubSpeakerID))}),
		})
		assertConflictErr(t, err, "stale phone-mode minutes commit after hub speaker import")
	})

	t.Run("meeting without meeting.json transitions to hub and imports speakers", func(t *testing.T) {
		st, svc := newMemService(t)
		seedRecordingLines(t, ctx, svc, hubSpeakerID, materialalgo.KindMeeting, standardSpeakerLines())

		sp, unchanged, err := svc.SpeakersForMinutes(ctx, did(hubSpeakerID))
		if err != nil {
			t.Fatalf("SpeakersForMinutes: %v", err)
		}
		if sp.Possible() {
			t.Fatal("meeting without meeting.json reported speakers possible")
		}
		if len(unchanged) != 1 || unchanged[0].Kind != kbdoc.DocMeeting || unchanged[0].Revision != 0 {
			t.Fatalf("unchanged = %+v, want DocMeeting CAS part at revision 0", unchanged)
		}

		metaRevBefore := st.revision(did(hubSpeakerID))
		if err := svc.UpdateTranscription(ctx, hubSpeakerID, func(tr *docwriter.TranscriptionInfo) (bool, error) {
			tr.Mode = "hub"
			tr.State = "final"
			return true, nil
		}); err != nil {
			t.Fatalf("UpdateTranscription hub: %v", err)
		}
		if changed, err := svc.ImportSpeakerTurns(ctx, hubSpeakerID, standardImport("run-from-absent")); err != nil || !changed {
			t.Fatalf("ImportSpeakerTurns: changed=%v err=%v", changed, err)
		}

		_, err = st.Commit(ctx, kbdoc.Commit{
			DomainID:     did(hubSpeakerID),
			BaseRevision: metaRevBefore,
			Docs:         append(unchanged, kbdoc.DocPart{Kind: kbdoc.DocMeta, Content: st.metaBytes(did(hubSpeakerID))}),
		})
		assertConflictErr(t, err, "stale absent-meeting minutes commit after hub speaker import")
	})

	t.Run("day recording without meeting.json rejects commit after concurrent speaker import", func(t *testing.T) {
		st, svc := newMemService(t)
		seedRecordingLines(t, ctx, svc, hubSpeakerID, materialalgo.KindDay, standardSpeakerLines())

		sp, unchanged, err := svc.SpeakersForMinutes(ctx, did(hubSpeakerID))
		if err != nil {
			t.Fatalf("SpeakersForMinutes: %v", err)
		}
		if !sp.Possible() {
			t.Fatal("day recording reported speakers not possible")
		}
		if len(unchanged) != 1 || unchanged[0].Kind != kbdoc.DocMeeting || unchanged[0].Revision != 0 {
			t.Fatalf("unchanged = %+v, want DocMeeting CAS part at revision 0", unchanged)
		}

		metaRevBefore := st.revision(did(hubSpeakerID))
		if changed, err := svc.ImportSpeakerTurns(ctx, hubSpeakerID, standardImport("run-day")); err != nil || !changed {
			t.Fatalf("ImportSpeakerTurns day: changed=%v err=%v", changed, err)
		}

		_, err = st.Commit(ctx, kbdoc.Commit{
			DomainID:     did(hubSpeakerID),
			BaseRevision: metaRevBefore,
			Docs:         append(unchanged, kbdoc.DocPart{Kind: kbdoc.DocMeta, Content: st.metaBytes(did(hubSpeakerID))}),
		})
		assertConflictErr(t, err, "stale day-recording commit after concurrent speaker import")
	})
}

func TestSpeakersForMinutesCASGuardsConcurrentMeetingTransitionsProperty(t *testing.T) {
	ctx := context.Background()

	initialShapes := []string{"meeting_absent", "meeting_phone", "meeting_hub", "day_absent", "day_with_speakers"}
	mutations := []string{"none", "enable_hub", "hub_and_import", "private_or_rename"}

	rapid.Check(t, func(rt *rapid.T) {
		shape := rapid.SampledFrom(initialShapes).Draw(rt, "initial_shape")
		mut := rapid.SampledFrom(mutations).Draw(rt, "concurrent_mutation")

		st, svc := newMemService(t)
		kind := materialalgo.KindMeeting
		if shape == "day_absent" || shape == "day_with_speakers" {
			kind = materialalgo.KindDay
		}
		seedRecordingLines(t, ctx, svc, hubSpeakerID, kind, standardSpeakerLines())

		switch shape {
		case "meeting_phone":
			if err := svc.UpdateTranscription(ctx, hubSpeakerID, func(tr *docwriter.TranscriptionInfo) (bool, error) {
				tr.Mode = "phone"
				tr.State = "live"
				return true, nil
			}); err != nil {
				rt.Fatalf("seed phone: %v", err)
			}
		case "meeting_hub":
			if err := svc.UpdateTranscription(ctx, hubSpeakerID, func(tr *docwriter.TranscriptionInfo) (bool, error) {
				tr.Mode = "hub"
				tr.State = "final"
				return true, nil
			}); err != nil {
				rt.Fatalf("seed hub: %v", err)
			}
		case "day_with_speakers":
			if changed, err := svc.ImportSpeakerTurns(ctx, hubSpeakerID, standardImport("run-seed-day")); err != nil || !changed {
				rt.Fatalf("seed day speakers: changed=%v err=%v", changed, err)
			}
		}

		metaRev := st.revision(did(hubSpeakerID))
		_, unchanged, err := svc.SpeakersForMinutes(ctx, did(hubSpeakerID))
		if err != nil {
			rt.Fatalf("SpeakersForMinutes: %v", err)
		}
		if len(unchanged) != 1 || unchanged[0].Kind != kbdoc.DocMeeting {
			rt.Fatalf("shape=%s: unchanged=%+v, want single DocMeeting CAS part", shape, unchanged)
		}

		meetingChanged := false
		switch mut {
		case "enable_hub":
			if shape != "meeting_hub" {
				if err := svc.UpdateTranscription(ctx, hubSpeakerID, func(tr *docwriter.TranscriptionInfo) (bool, error) {
					tr.Mode = "hub"
					tr.State = "final"
					return true, nil
				}); err != nil {
					rt.Fatalf("enable_hub: %v", err)
				}
				meetingChanged = true
			}
		case "hub_and_import":
			if kind == materialalgo.KindMeeting && shape != "meeting_hub" {
				if err := svc.UpdateTranscription(ctx, hubSpeakerID, func(tr *docwriter.TranscriptionInfo) (bool, error) {
					tr.Mode = "hub"
					tr.State = "final"
					return true, nil
				}); err != nil {
					rt.Fatalf("enable_hub before import: %v", err)
				}
			}
			if changed, err := svc.ImportSpeakerTurns(ctx, hubSpeakerID, standardImport("run-prop")); err != nil || !changed {
				rt.Fatalf("ImportSpeakerTurns: changed=%v err=%v", changed, err)
			}
			meetingChanged = true
		case "private_or_rename":
			if kind == materialalgo.KindMeeting {
				changed, err := svc.SetPrivate(ctx, hubSpeakerID, true)
				if err != nil {
					rt.Fatalf("SetPrivate: %v", err)
				}
				meetingChanged = changed
			} else if shape == "day_with_speakers" {
				state, err := svc.ReadRecordingState(ctx, hubSpeakerID)
				if err != nil {
					rt.Fatalf("ReadRecordingState: %v", err)
				}
				out, err := svc.EditSpeakers(ctx, hubSpeakerID, docwriter.SpeakerEditRequest{
					Rev: state.Revs["speakers"],
					Ops: []docwriter.SpeakerEditOp{{Op: "name", ID: "s1", Name: "Ada"}},
				}, "")
				if err != nil {
					rt.Fatalf("EditSpeakers: %v", err)
				}
				meetingChanged = out.Changed
			} else {
				if changed, err := svc.ImportSpeakerTurns(ctx, hubSpeakerID, standardImport("run-day-prop")); err != nil || !changed {
					rt.Fatalf("ImportSpeakerTurns day: changed=%v err=%v", changed, err)
				}
				meetingChanged = true
			}
		}

		// Ensure the meeting-only mutations did not touch DocMeta so the commit
		// relies strictly on the DocMeeting CAS part from SpeakersForMinutes.
		if st.revision(did(hubSpeakerID)) != metaRev {
			rt.Fatalf("DocMeta rev changed unexpectedly: %d -> %d", metaRev, st.revision(did(hubSpeakerID)))
		}
		rawMeta, _ := json.Marshal(metaOf(t, st, hubSpeakerID))
		_, commitErr := st.Commit(ctx, kbdoc.Commit{
			DomainID:     did(hubSpeakerID),
			BaseRevision: metaRev,
			Docs:         append(unchanged, kbdoc.DocPart{Kind: kbdoc.DocMeta, Content: rawMeta}),
		})

		if meetingChanged {
			assertConflictErr(rt, commitErr, "commit must conflict after concurrent meeting mutation")
		} else if commitErr != nil {
			rt.Fatalf("uncontested commit failed (shape=%s mut=%s): %v", shape, mut, commitErr)
		}
	})
}
