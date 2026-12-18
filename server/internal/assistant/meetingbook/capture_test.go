package meetingbook

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionapp"
	"github.com/nwverse/persona/server/internal/meetingsessionwire"
	"github.com/nwverse/persona/server/internal/recordinghost"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// fakeCapture is a scripted recordinghost.Capture. It embeds the interface so untested methods stay out of the way;
// the seven projected hooks plus Artifacts are overridden.
type fakeCapture struct {
	recordinghost.Capture
	mu sync.Mutex

	putOut recordingwire.RecordingPut
	putErr error
	puts   []fakePutCall

	stopState recordingwire.CaptureStopState
	stopErr   error
	stops     []string

	attErr error
	att    []fakeAttCall

	appendNext int
	appendErr  error
	appends    []fakeAppendCall

	artifact      recordingwire.Artifact
	artifactAdded bool
	artifactErr   error
	artifactIDs   []string

	active    []recordingwire.ActiveCapture
	activeErr error
	kinds     []recordingwire.CaptureKind

	snap    recordingwire.CaptureLiveSnapshot
	snapErr error
	snapIDs []string

	artifacts []recordingwire.Artifact
}

type fakePutCall struct {
	id string
	u  recordingwire.RecordingUpload
}
type fakeAttCall struct {
	id         string
	attendance string
}
type fakeAppendCall struct {
	id   string
	from int
	n    int
}

func (f *fakeCapture) Put(_ context.Context, id string, u recordingwire.RecordingUpload) (recordingwire.RecordingPut, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.puts = append(f.puts, fakePutCall{id: id, u: u})
	return f.putOut, f.putErr
}

func (f *fakeCapture) Stop(_ context.Context, id string) (recordingwire.CaptureStopState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops = append(f.stops, id)
	return f.stopState, f.stopErr
}

func (f *fakeCapture) SetAttendance(_ context.Context, id, attendance string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.att = append(f.att, fakeAttCall{id: id, attendance: attendance})
	return f.attErr
}

func (f *fakeCapture) AppendLive(_ context.Context, id string, from int, segs []recordingwire.LiveSegment) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.appends = append(f.appends, fakeAppendCall{id: id, from: from, n: len(segs)})
	return f.appendNext, f.appendErr
}

func (f *fakeCapture) UpsertArtifact(_ context.Context, id string, _ recordingwire.ArtifactUpsert) (recordingwire.Artifact, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.artifactIDs = append(f.artifactIDs, id)
	return f.artifact, f.artifactAdded, f.artifactErr
}

func (f *fakeCapture) ActiveCaptures(_ context.Context, kind recordingwire.CaptureKind) ([]recordingwire.ActiveCapture, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kinds = append(f.kinds, kind)
	return f.active, f.activeErr
}

func (f *fakeCapture) LiveSnapshot(_ context.Context, id string) (recordingwire.CaptureLiveSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.snapIDs = append(f.snapIDs, id)
	return f.snap, f.snapErr
}

func (f *fakeCapture) Artifacts(_ context.Context, _ string) ([]recordingwire.Artifact, error) {
	return f.artifacts, nil
}

func newProjectorPair(t *testing.T, inner recordinghost.Capture) (recordinghost.Capture, *meetingsessionapp.Service) {
	t.Helper()
	svc := meetingsessionapp.NewService(nil)
	cap := ProjectCapture(inner, func() *meetingsessionapp.Service { return svc })
	if cap == nil {
		t.Fatal("ProjectCapture returned nil for a non-nil inner")
	}
	return cap, svc
}

func TestProjectCaptureNilContracts(t *testing.T) {
	t.Parallel()
	if got := ProjectCapture(nil, func() *meetingsessionapp.Service { return meetingsessionapp.NewService(nil) }); got != nil {
		t.Fatalf("nil inner must return nil, got %T", got)
	}
	inner := &fakeCapture{}
	if got := ProjectCapture(inner, nil); got == nil || got != recordinghost.Capture(inner) {
		t.Fatal("nil sessionFn must return the inner capture unchanged")
	}
}

func TestProjectCapturePutProjectsIdentityAttendanceAndEnd(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// Active capture-bearing upload with the role on the room upload (the in-process Lark path).
	fake := &fakeCapture{}
	cap, svc := newProjectorPair(t, fake)
	u := recordingwire.RecordingUpload{
		Title: "Standup",
		Room:  &recordingwire.RoomUpload{Attendance: recordingwire.AttendanceListener},
		Capture: &recordingwire.MeetingCapture{
			Kind:      recordingwire.CaptureKindLark,
			MeetingID: recordingwire.CaptureMeetingID("meeting-9"),
		},
	}
	if _, err := cap.Put(ctx, "rec-1", u); err != nil {
		t.Fatal(err)
	}
	got, ok := svc.CaptureOf("rec-1")
	if !ok {
		t.Fatal("Put must upsert the projection")
	}
	if got.Source != meetingsessionwire.CaptureSource("lark") || got.ExternalID != meetingsessionwire.CaptureExternalID("meeting-9") {
		t.Fatalf("source/external = %q/%q", got.Source, got.ExternalID)
	}
	if got.Title != "Standup" || got.Attendance != meetingsessionwire.AttendanceListener {
		t.Fatalf("title/attendance = %q/%q", got.Title, got.Attendance)
	}

	// A top-level attendance role is read too.
	if _, err := cap.Put(ctx, "rec-2", recordingwire.RecordingUpload{
		Attendance: recordingwire.AttendanceParticipant,
		Capture:    &recordingwire.MeetingCapture{Kind: recordingwire.CaptureKindLark},
	}); err != nil {
		t.Fatal(err)
	}
	if got, ok := svc.CaptureOf("rec-2"); !ok || got.Attendance != meetingsessionwire.AttendanceParticipant {
		t.Fatalf("top-level attendance not projected: %+v ok=%v", got, ok)
	}

	// A partial upload without Capture metadata still merges into an existing projection.
	if _, err := cap.Put(ctx, "rec-1", recordingwire.RecordingUpload{Title: "Renamed"}); err != nil {
		t.Fatal(err)
	}
	got, _ = svc.CaptureOf("rec-1")
	if got.Title != "Renamed" || got.Source != "lark" || got.Attendance != meetingsessionwire.AttendanceListener {
		t.Fatalf("partial upload must preserve identity/role while refreshing title: %+v", got)
	}

	// A partial upload for an unknown domain is ignored rather than creating a sparse projection.
	if _, err := cap.Put(ctx, "rec-unknown", recordingwire.RecordingUpload{Title: "x"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := svc.CaptureOf("rec-unknown"); ok {
		t.Fatal("capture-less upload for an unknown domain must not create a projection")
	}

	// Terminal uploads end the projection.
	end := time.Now()
	if _, err := cap.Put(ctx, "rec-1", recordingwire.RecordingUpload{Complete: true}); err != nil {
		t.Fatal(err)
	}
	if _, ok := svc.CaptureOf("rec-1"); ok {
		t.Fatal("Complete upload must remove the projection")
	}
	if _, err := cap.Put(ctx, "rec-2", recordingwire.RecordingUpload{EndedAt: &end}); err != nil {
		t.Fatal(err)
	}
	if _, ok := svc.CaptureOf("rec-2"); ok {
		t.Fatal("EndedAt upload must remove the projection")
	}
}

func TestProjectCapturePutErrorDoesNotProject(t *testing.T) {
	t.Parallel()
	fake := &fakeCapture{putErr: errors.New("readonly")}
	cap, svc := newProjectorPair(t, fake)
	if _, err := cap.Put(context.Background(), "rec-err", recordingwire.RecordingUpload{
		Capture: &recordingwire.MeetingCapture{Kind: recordingwire.CaptureKindLark},
	}); err == nil {
		t.Fatal("Put error must propagate")
	}
	if _, ok := svc.CaptureOf("rec-err"); ok {
		t.Fatal("failed Put must not project")
	}
}

func TestProjectCaptureStopStates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	fake := &fakeCapture{stopState: recordingwire.CaptureStopStopping}
	cap, svc := newProjectorPair(t, fake)
	svc.ProjectCaptureUpsert(meetingsessionwire.CaptureProjection{DomainID: "rec-stop", State: meetingsessionwire.CaptureStateActive})
	state, err := cap.Stop(ctx, "rec-stop")
	if err != nil || state != recordingwire.CaptureStopStopping {
		t.Fatalf("Stop = %q, %v", state, err)
	}
	if _, ok := svc.CaptureOf("rec-stop"); !ok {
		t.Fatal("stopping must keep the projection active until the terminal upload/snapshot")
	}

	fake.stopState = recordingwire.CaptureStopEnded
	if _, err := cap.Stop(ctx, "rec-stop"); err != nil {
		t.Fatal(err)
	}
	if _, ok := svc.CaptureOf("rec-stop"); ok {
		t.Fatal("ended stop must remove the projection")
	}

	fake.stopErr = errors.New("missing")
	if _, err := cap.Stop(ctx, "rec-stop"); err == nil {
		t.Fatal("Stop error must propagate")
	}
}

func TestProjectCaptureSetAttendance(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeCapture{}
	cap, svc := newProjectorPair(t, fake)

	if err := cap.SetAttendance(ctx, "rec-a", "participant"); err != nil {
		t.Fatal(err)
	}
	got, ok := svc.CaptureOf("rec-a")
	if !ok || got.Attendance != meetingsessionwire.AttendanceParticipant {
		t.Fatalf("attendance not projected: %+v ok=%v", got, ok)
	}

	// An unparseable role (off/notes) is passed through but not projected.
	if err := cap.SetAttendance(ctx, "rec-a", "off"); err != nil {
		t.Fatal(err)
	}
	got, _ = svc.CaptureOf("rec-a")
	if got.Attendance != meetingsessionwire.AttendanceParticipant {
		t.Fatalf("off must not overwrite the role, got %q", got.Attendance)
	}

	fake.attErr = errors.New("denied")
	if err := cap.SetAttendance(ctx, "rec-a", "listener"); err == nil {
		t.Fatal("SetAttendance error must propagate")
	}
	got, _ = svc.CaptureOf("rec-a")
	if got.Attendance != meetingsessionwire.AttendanceParticipant {
		t.Fatal("failed SetAttendance must not project")
	}
}

func TestProjectCaptureAppendLive(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeCapture{appendNext: 14}
	cap, svc := newProjectorPair(t, fake)

	next, err := cap.AppendLive(ctx, "rec-live", 0, []recordingwire.LiveSegment{{}})
	if err != nil || next != 14 {
		t.Fatalf("AppendLive = %d, %v", next, err)
	}
	got, ok := svc.CaptureOf("rec-live")
	if !ok || got.LiveLineCount != 14 {
		t.Fatalf("live count not projected: %+v ok=%v", got, ok)
	}

	fake.appendErr = errors.New("readonly")
	if _, err := cap.AppendLive(ctx, "rec-live", 14, nil); err == nil {
		t.Fatal("AppendLive error must propagate")
	}
	got, _ = svc.CaptureOf("rec-live")
	if got.LiveLineCount != 14 {
		t.Fatal("failed AppendLive must not move the count")
	}
}

func TestProjectCaptureUpsertArtifact(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeCapture{artifactAdded: true}
	cap, svc := newProjectorPair(t, fake)

	if _, added, err := cap.UpsertArtifact(ctx, "rec-art", recordingwire.ArtifactUpsert{}); err != nil || !added {
		t.Fatalf("UpsertArtifact added=%v err=%v", added, err)
	}
	got, _ := svc.CaptureOf("rec-art")
	if got.ArtifactCount != 1 {
		t.Fatalf("artifact count = %d, want 1", got.ArtifactCount)
	}

	fake.artifactAdded = false
	if _, added, err := cap.UpsertArtifact(ctx, "rec-art", recordingwire.ArtifactUpsert{}); err != nil || added {
		t.Fatalf("UpsertArtifact = added=%v err=%v", added, err)
	}
	got, _ = svc.CaptureOf("rec-art")
	if got.ArtifactCount != 1 {
		t.Fatalf("non-material upsert must not increment, count=%d", got.ArtifactCount)
	}

	fake.artifactErr = errors.New("boom")
	if _, _, err := cap.UpsertArtifact(ctx, "rec-art", recordingwire.ArtifactUpsert{}); err == nil {
		t.Fatal("UpsertArtifact error must propagate")
	}
}

func TestProjectCaptureActiveCapturesSync(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeCapture{active: []recordingwire.ActiveCapture{
		{
			ID:         "rec-1",
			Title:      "Live one",
			Attendance: "participant",
			Capture:    recordingwire.MeetingCapture{Kind: recordingwire.CaptureKindLark, MeetingID: "ext-1"},
		},
		{ID: "rec-2", Capture: recordingwire.MeetingCapture{Kind: recordingwire.CaptureKindLark}},
	}}
	cap, svc := newProjectorPair(t, fake)

	// A stale Lark entry and an other-source entry exist before the authoritative sync.
	svc.ProjectCaptureUpsert(meetingsessionwire.CaptureProjection{DomainID: "rec-old", Source: "lark", Title: "Old"})
	svc.ProjectCaptureUpsert(meetingsessionwire.CaptureProjection{DomainID: "rec-web", Source: "web"})

	active, err := cap.ActiveCaptures(ctx, recordingwire.CaptureKindLark)
	if err != nil || len(active) != 2 {
		t.Fatalf("ActiveCaptures = %d, %v", len(active), err)
	}
	if fake.kinds[0] != recordingwire.CaptureKindLark {
		t.Fatal("kind must pass through unchanged")
	}
	if _, ok := svc.CaptureOf("rec-old"); ok {
		t.Fatal("stale lark entry must be synced away")
	}
	if _, ok := svc.CaptureOf("rec-web"); !ok {
		t.Fatal("other-source entry must survive a lark-scoped sync")
	}
	got, ok := svc.CaptureOf("rec-1")
	if !ok || got.Source != "lark" || got.ExternalID != "ext-1" || got.Title != "Live one" ||
		got.Attendance != meetingsessionwire.AttendanceParticipant {
		t.Fatalf("active capture not projected: %+v ok=%v", got, ok)
	}

	// An error from the inner port must not sync.
	fake.activeErr = errors.New("kb down")
	if _, err := cap.ActiveCaptures(ctx, ""); err == nil {
		t.Fatal("ActiveCaptures error must propagate")
	}
}

func TestProjectCaptureLiveSnapshot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ended := time.Now()

	// Active snapshot with real counts.
	fake := &fakeCapture{snap: recordingwire.CaptureLiveSnapshot{
		Topics:     []recordingwire.LiveTopic{{}},
		Highlights: []recordingwire.LiveHighlight{{}, {}},
		Artifacts:  []recordingwire.Artifact{{}},
	}}
	cap, svc := newProjectorPair(t, fake)
	snap, err := cap.LiveSnapshot(ctx, "rec-snap")
	if err != nil || len(snap.Topics) != 1 {
		t.Fatalf("LiveSnapshot = %+v, %v", snap, err)
	}
	got, ok := svc.CaptureOf("rec-snap")
	if !ok {
		t.Fatal("snapshot must project counts")
	}
	if got.TopicCount != 1 || got.HighlightCount != 2 || got.ArtifactCount != 1 {
		t.Fatalf("counts = %+v", got)
	}

	// Terminal snapshot removes the projection.
	fake.snap = recordingwire.CaptureLiveSnapshot{Complete: true, EndedAt: ended}
	if _, err := cap.LiveSnapshot(ctx, "rec-snap"); err != nil {
		t.Fatal(err)
	}
	if _, ok := svc.CaptureOf("rec-snap"); ok {
		t.Fatal("terminal snapshot must remove the projection")
	}

	fake.snapErr = errors.New("read failed")
	if _, err := cap.LiveSnapshot(ctx, "rec-snap"); err == nil {
		t.Fatal("LiveSnapshot error must propagate")
	}
}

func TestProjectCapturePassesThroughOtherMethods(t *testing.T) {
	t.Parallel()
	fake := &fakeCapture{artifacts: []recordingwire.Artifact{{}}}
	cap, _ := newProjectorPair(t, fake)
	arts, err := cap.Artifacts(context.Background(), "rec-1")
	if err != nil || len(arts) != 1 {
		t.Fatalf("Artifacts passthrough = %d, %v", len(arts), err)
	}
}

func TestProjectCaptureSnapshotEndToEndWithRoom(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc := meetingsessionapp.NewService(nil)
	if err := svc.PutGuest(ctx, "room-e2e", meetingsessionwire.GuestRecord{
		MachineID: "m1",
		Kind:      meetingsessionwire.GuestKindMeeting,
		DomainID:  "rec-e2e",
	}); err != nil {
		t.Fatal(err)
	}
	fake := &fakeCapture{appendNext: 2}
	cap := ProjectCapture(fake, func() *meetingsessionapp.Service { return svc })

	u := recordingwire.RecordingUpload{
		Title: "End to end",
		Room:  &recordingwire.RoomUpload{Attendance: recordingwire.AttendanceParticipant},
		Capture: &recordingwire.MeetingCapture{
			Kind:      recordingwire.CaptureKindLark,
			MeetingID: recordingwire.CaptureMeetingID("meeting-e2e"),
		},
	}
	if _, err := cap.Put(ctx, "rec-e2e", u); err != nil {
		t.Fatal(err)
	}
	if _, err := cap.AppendLive(ctx, "rec-e2e", 0, []recordingwire.LiveSegment{{}, {}}); err != nil {
		t.Fatal(err)
	}

	snap, err := svc.Snapshot(ctx, "m1", "room-e2e")
	if err != nil {
		t.Fatal(err)
	}
	if snap.DomainID != "rec-e2e" || snap.Room == nil {
		t.Fatalf("room binding missing: %+v", snap)
	}
	if snap.Capture == nil {
		t.Fatal("Snapshot must aggregate the projected capture")
	}
	if snap.Attendance != meetingsessionwire.AttendanceParticipant {
		t.Fatalf("attendance = %q", snap.Attendance)
	}
	if snap.Capture.LiveLineCount != 2 || snap.Capture.ExternalID != "meeting-e2e" {
		t.Fatalf("capture = %+v", snap.Capture)
	}
	if snap.Revision != snap.Capture.Revision {
		t.Fatalf("revision %d must track capture %d", snap.Revision, snap.Capture.Revision)
	}
}

func TestProjectCaptureConcurrent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeCapture{appendNext: 1, active: []recordingwire.ActiveCapture{
		{ID: "rec-c", Capture: recordingwire.MeetingCapture{Kind: recordingwire.CaptureKindLark}},
	}}
	svc := meetingsessionapp.NewService(nil)
	cap := ProjectCapture(fake, func() *meetingsessionapp.Service { return svc })

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := "rec-c"
			_, _ = cap.Put(ctx, id, recordingwire.RecordingUpload{
				Title:   "t",
				Capture: &recordingwire.MeetingCapture{Kind: recordingwire.CaptureKindLark},
				Room:    &recordingwire.RoomUpload{Attendance: recordingwire.AttendanceListener},
			})
			_, _ = cap.Stop(ctx, id)
			_ = cap.SetAttendance(ctx, id, "participant")
			_, _ = cap.AppendLive(ctx, id, 0, nil)
			_, _, _ = cap.UpsertArtifact(ctx, id, recordingwire.ArtifactUpsert{})
			_, _ = cap.ActiveCaptures(ctx, recordingwire.CaptureKindLark)
			_, _ = cap.LiveSnapshot(ctx, id)
		}(i)
	}
	wg.Wait()
}
