package writers

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// daySpeakerUpload is a day recording with three long lines on the hour and coverage past that hour, so the recap
// lane notes it as one finished chunk.
func daySpeakerUpload() RecordingUpload {
	u := dayUpload(1, "我来负责补上回归测试", "经费你们自己安排就行", "新闻里说今天有雨")
	u.Duration = 120
	u.Segments[0].Start, u.Segments[0].End = 0, 35
	u.Segments[1].Start, u.Segments[1].End = 35, 70
	u.Segments[2].Start, u.Segments[2].End = 70, 110
	u.Coverage.To = 7200
	return u
}

func daySpeakerImport() SpeakerTurnsImportRequest {
	return SpeakerTurnsImportRequest{
		Run: "day-run-1", Engine: "generic-diarizer 1.0", Source: SpeakerSourceHub, Covered: []SpeakerSpan{{0, 120}},
		Turns: []RawSpeakerTurn{
			{Start: 0, End: 35, Cluster: "c1"},
			{Start: 35, End: 70, Cluster: "c2"},
			{Start: 70, End: 110, Cluster: "c3"},
		},
	}
}

// All-day recordings accept the same timeline and roster as hub-transcribed meetings even though their transcript
// mode is device, and an upload recomputes the stored stats instead of dropping the block.
func TestDayRecordingSpeakersImportEditAndRecompute(t *testing.T) {
	now := dayClock.Add(2 * time.Hour)
	e := dayEngine(t, nil, &now)
	u := daySpeakerUpload()
	mustPut(t, e, dayID, u, now)

	if _, err := e.ImportSpeakerTurns(dayID, daySpeakerImport(), now); err != nil {
		t.Fatalf("import into a device-transcribed day recording: %v", err)
	}
	d, err := e.Get(KindRecording, dayID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if d.Speakers == nil || d.Speakers.State != SpeakerStateReady || d.Speakers.Quality != SpeakerQualityOk || d.Speakers.Rev != 1 {
		t.Fatalf("day speakers after import: %+v", d.Speakers)
	}
	wantSpeakers := []SpeakerID{"s1", "s2", "s3"}
	if len(d.Segments) != 3 {
		t.Fatalf("day detail segments: %+v", d.Segments)
	}
	for i, want := range wantSpeakers {
		if d.Segments[i].Speaker != want || d.Segments[i].SpeakerUnsure {
			t.Errorf("segment %d speaker = %q unsure=%v, want %s sure", i, d.Segments[i].Speaker, d.Segments[i].SpeakerUnsure, want)
		}
	}

	// Mark s2 as the owner; the name is filled from the writing owner as for a meeting.
	if _, err := e.EditSpeakers(dayID, d.Speakers.Rev, []SpeakerEditOp{{Op: SpeakerOpName, ID: "s2", Me: true}}, ""); err != nil {
		t.Fatalf("edit day speakers: %v", err)
	}
	d, err = e.Get(KindRecording, dayID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Speakers.People) < 2 || !d.Speakers.People[1].Me || d.Speakers.People[1].Name == "" {
		t.Fatalf("owner mapping not stored: %+v", d.Speakers.People)
	}

	// A later upload of the same day keeps the roster and recomputes from device segments without hub_segments.json.
	u.Revision = 2
	u.Segments[0].Text = "我来负责补上回归测试，今天就做"
	mustPut(t, e, dayID, u, now.Add(time.Minute))
	d, err = e.Get(KindRecording, dayID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if d.Speakers == nil || d.Speakers.State != SpeakerStateReady || len(d.Speakers.Spans) != 3 {
		t.Fatalf("speakers lost after a day upload: %+v", d.Speakers)
	}
	if len(d.Segments) != 3 || d.Segments[0].Speaker != "s1" || d.Segments[1].Speaker != "s2" {
		t.Fatalf("day labels after recompute: %+v", d.Segments)
	}

	if _, err := e.EditSpeakers(dayID, d.Speakers.Rev, []SpeakerEditOp{{Op: SpeakerOpClear}}, ""); err != nil {
		t.Fatalf("clear day speakers: %v", err)
	}
	d, err = e.Get(KindRecording, dayID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if d.Speakers == nil || d.Speakers.State != SpeakerStateCleared || len(d.Speakers.Spans) != 0 {
		t.Fatalf("clear day speakers: %+v", d.Speakers)
	}
	for _, sg := range d.Segments {
		if sg.Speaker != "" || sg.SpeakerUnsure {
			t.Fatalf("cleared day transcript still labelled: %+v", sg)
		}
	}
}

// The extension RPC's generic source is accepted everywhere the existing speaker layer accepts timelines, and an
// unknown source remains invalid.
func TestExtensionSpeakerSourceAcceptedForDayAndHubMeeting(t *testing.T) {
	now := dayClock.Add(2 * time.Hour)
	day := dayEngine(t, nil, &now)
	mustPut(t, day, dayID, daySpeakerUpload(), now)
	dayReq := daySpeakerImport()
	dayReq.Run = "extension-day-run"
	dayReq.Source = recordingwire.SpeakerSourceExtension
	if changed, err := day.ImportSpeakerTurns(dayID, dayReq, now); err != nil || !changed {
		t.Fatalf("extension source on a day recording: changed=%v err=%v", changed, err)
	}
	d, err := day.Get(KindRecording, dayID, 0)
	if err != nil || d.Speakers == nil || d.Speakers.Source != recordingwire.SpeakerSourceExtension {
		t.Fatalf("day detail source: %+v %v", d.Speakers, err)
	}
	bad := dayReq
	bad.Run = "unknown-source-run"
	bad.Source = SpeakerSource("voiceprint")
	if _, err := day.ImportSpeakerTurns(dayID, bad, now); !errors.Is(err, ErrBadSpeakers) {
		t.Fatalf("unknown source: got %v, want ErrBadSpeakers", err)
	}

	meeting, _ := hubEngine(t, nil)
	meetingNow := time.Date(2026, 11, 20, 12, 0, 0, 0, goldenZone)
	setupHubSpeakersMeeting(t, meeting, recID, meetingNow)
	meetingReq := daySpeakerImport()
	meetingReq.Run = "extension-meeting-run"
	meetingReq.Source = recordingwire.SpeakerSourceExtension
	if changed, err := meeting.ImportSpeakerTurns(recID, meetingReq, meetingNow); err != nil || !changed {
		t.Fatalf("extension source on a hub meeting: changed=%v err=%v", changed, err)
	}
	md, err := meeting.Get(KindRecording, recID, 0)
	if err != nil || md.Speakers == nil || md.Speakers.Source != recordingwire.SpeakerSourceExtension {
		t.Fatalf("meeting detail source: %+v %v", md.Speakers, err)
	}
}

// Removing the hub-transcription exception for day recordings must not let other device recordings through.
func TestSpeakerTimelineStillRefusedForDeviceMeetings(t *testing.T) {
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, goldenZone)
	e := goldenEngine(t, nil)
	u := RecordingUpload{
		Revision: 1, StartedAt: now.Add(-time.Hour), Duration: 120, Language: "en-US", Device: "phone",
		Title: "Device meeting", Complete: true, Kind: RecordingMeeting,
		Segments: []RecordingSegment{{Start: 0, End: 35, Text: "A long enough first sentence for the transcript."}},
	}
	mustPut(t, e, recID, u, now)
	if _, err := e.ImportSpeakerTurns(recID, daySpeakerImport(), now); !errors.Is(err, ErrNotMeeting) {
		t.Fatalf("device meeting import: got %v, want ErrNotMeeting", err)
	}
	if _, err := e.EditSpeakers(recID, 0, []SpeakerEditOp{{Op: SpeakerOpClear}}, ""); !errors.Is(err, ErrNotMeeting) {
		t.Fatalf("device meeting edit: got %v, want ErrNotMeeting", err)
	}
}

// The day recap sees labels only when a chunk has them; the plain line format stays byte for byte unchanged.
func TestRenderDayLinesWithAndWithoutSpeakers(t *testing.T) {
	start := dayClock
	lines := []minutesLine{{N: 7, At: 60, Text: "keep the original text"}}
	if got, want := renderDayLines(lines, start, goldenZone), "[7] 08:01 keep the original text"; got != want {
		t.Fatalf("plain day line = %q, want %q", got, want)
	}
	lines[0].Speaker, lines[0].Unsure = "s2", true
	if got, want := renderDayLines(lines, start, goldenZone), "[7] 08:01 〔S2?〕 keep the original text"; got != want {
		t.Fatalf("labelled day line = %q, want %q", got, want)
	}
}

// The speaker-aware variants keep the existing output-language directive and render for every supported language.
func TestDayRecapSpeakerPromptLanguages(t *testing.T) {
	for _, tc := range []struct{ language, want string }{
		{"English", "都用English写"},
		{"日本語", "都用日本語写"},
		{"", "都用中文写"},
	} {
		owner := prompts.KBOwner{Owner: "Owner", Language: tc.language, Speakers: true, MeSpeaker: "S2"}
		for name, got := range map[string]string{
			"chunk": prompts.RenderKBDayRecap(owner),
			"merge": prompts.RenderKBDayRecapMerge(owner),
		} {
			if !strings.Contains(got, tc.want) || !strings.Contains(got, "〔S2〕是 Owner") {
				t.Errorf("%s/%s: language or owner mapping missing:\n%s", name, tc.language, got)
			}
		}
	}
}

// Stats and names do not change what the recap prompt sees, so they must not invalidate its notes; the me mapping,
// merges, quality and timeline do.
func TestSpeakerContextHashIgnoresStatsAndNames(t *testing.T) {
	m := &Meeting{Speakers: &MeetingSpeakers{
		State: SpeakerStateReady, Quality: SpeakerQualityOk,
		People: []SpeakerPerson{{ID: "s1"}}, Stats: map[SpeakerID]SpeakerStat{},
	}}
	turns := &SpeakerTurnsFile{Turns: []SpeakerTurn{{Start: 0, End: 10, Speaker: "s1"}}, Covered: []SpeakerSpan{{0, 10}}}
	before := speakerContextHash(m, turns)
	if before == "" {
		t.Fatal("a roster without a block must be the only empty hash")
	}
	m.Speakers.Stats["s1"] = SpeakerStat{Seconds: 10, Lines: 1}
	m.Speakers.People[0].Name = "Ada"
	if got := speakerContextHash(m, turns); got != before {
		t.Fatalf("stats or a plain name changed the speaker hash: %s -> %s", before, got)
	}
	m.Speakers.People[0].Me = true
	if got := speakerContextHash(m, turns); got == before {
		t.Fatal("the owner mapping did not change the speaker hash")
	}
}

// Speaker-aware chunk notes and the merge prompt carry the cited speaker ids; a changed speaker context makes notes
// from the previous context stale, while a recording with no timeline keeps the old prompt and input.
func TestDayRecapPassesSpeakersThroughChunksAndMerge(t *testing.T) {
	now := dayClock.Add(2 * time.Hour)
	f := &dayFake{}
	e := dayEngine(t, f, &now)
	mustPut(t, e, dayID, daySpeakerUpload(), now)

	if n := e.WriteDayRecaps(context.Background(), 1); n != 1 {
		t.Fatalf("first notes: worked on %d", n)
	}
	if len(f.notes) != 1 || strings.Contains(f.notes[0], "〔S") {
		t.Fatalf("no-speaker transcript changed: %q", f.notes)
	}
	if !strings.Contains(f.system[0], "没有说话人信息") || strings.Contains(f.system[0], "其他说话人之间") {
		t.Fatalf("no-speaker system prompt changed:\n%s", f.system[0])
	}

	if _, err := e.ImportSpeakerTurns(dayID, daySpeakerImport(), now); err != nil {
		t.Fatal(err)
	}
	d, err := e.Get(KindRecording, dayID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.EditSpeakers(dayID, d.Speakers.Rev, []SpeakerEditOp{{Op: SpeakerOpName, ID: "s2", Me: true}}, ""); err != nil {
		t.Fatal(err)
	}

	// The speaker context changed, so the already-noted hour is noted again with labels.
	if n := e.WriteDayRecaps(context.Background(), 1); n != 1 {
		t.Fatalf("speaker notes: worked on %d", n)
	}
	if len(f.notes) != 2 {
		t.Fatalf("notes calls = %d, want 2", len(f.notes))
	}
	for _, want := range []string{"〔S1〕", "〔S2〕", "〔S3〕"} {
		if !strings.Contains(f.notes[1], want) {
			t.Errorf("speaker transcript missing %s:\n%s", want, f.notes[1])
		}
	}
	lastSystem := f.system[len(f.system)-1]
	for _, want := range []string{"附带机器按声音分的匿名说话人编号", "〔S2〕是 示例用户", "其他说话人之间", "说话人待确认"} {
		if !strings.Contains(lastSystem, want) {
			t.Errorf("speaker system prompt missing %q:\n%s", want, lastSystem)
		}
	}

	if err := e.AskMinutes(dayID); err != nil {
		t.Fatal(err)
	}
	if n := e.WriteDayRecaps(context.Background(), 1); n != 1 {
		t.Fatalf("merge: worked on %d", n)
	}
	if len(f.merges) != 1 || !strings.Contains(f.merges[0], "〔S1〕") {
		t.Fatalf("merge input did not carry note speakers: %+v", f.merges)
	}
	mergeSystem := f.system[len(f.system)-1]
	for _, want := range []string{"〔S2〕是 示例用户", "待办严格按说话人归属", "说话人待确认"} {
		if !strings.Contains(mergeSystem, want) {
			t.Errorf("merge system prompt missing %q:\n%s", want, mergeSystem)
		}
	}
}
