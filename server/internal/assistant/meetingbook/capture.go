package meetingbook

import (
	"context"

	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionapp"
	"github.com/nwverse/persona/server/internal/meetingsessionwire"
	"github.com/nwverse/persona/server/internal/recordinghost"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// ProjectCapture wraps a recordinghost.Capture with a one-way projection of its successful lifecycle events into the
// resident meetingsession read model. The embedded interface passes every other method through unchanged, so the
// capture call shape (including the Lark meeting bot and extmgr host) is untouched. Projection is best-effort and
// in-memory only: it runs after the underlying call succeeds, never blocks on IO and never changes the returned
// value or error.
func ProjectCapture(inner recordinghost.Capture, sessionFn func() *meetingsessionapp.Service) recordinghost.Capture {
	if inner == nil {
		// Keep the no-recording-module contract: a nil capture stays a nil interface.
		return nil
	}
	if sessionFn == nil {
		return inner
	}
	return &captureProjector{Capture: inner, sessions: sessionFn}
}

// captureProjector is the thin decorator. It embeds the capture port so methods not overridden here delegate
// directly.
type captureProjector struct {
	recordinghost.Capture
	sessions func() *meetingsessionapp.Service
}

// Put projects a stored upload. A terminal upload (complete or ended) leaves the active set; a capture-bearing or
// already-projected upload upserts its identity, title and attendance.
func (p *captureProjector) Put(ctx context.Context, id string, u recordingwire.RecordingUpload) (recordingwire.RecordingPut, error) {
	put, err := p.Capture.Put(ctx, id, u)
	if err != nil {
		return put, err
	}
	svc := p.sessions()
	if svc == nil {
		return put, nil
	}
	domainID := meetingsessionwire.DomainID(id)
	if u.Complete || u.EndedAt != nil {
		svc.ProjectCaptureEnd(domainID)
		return put, nil
	}
	if u.Capture != nil {
		svc.ProjectCaptureUpsert(captureProjectionFromUpload(id, u))
		return put, nil
	}
	if _, exists := svc.CaptureOf(domainID); exists {
		// A periodic upload may omit capture metadata while still carrying the title/attendance; merge it into the
		// projection the capture-bearing Put created.
		svc.ProjectCaptureUpsert(captureProjectionFromUpload(id, u))
	}
	return put, nil
}

// Stop ends the projection only when the stop state says the meeting is over. "stopping" means the recorder is
// still finishing and its terminal Put/snapshot removes the projection.
func (p *captureProjector) Stop(ctx context.Context, id string) (recordingwire.CaptureStopState, error) {
	state, err := p.Capture.Stop(ctx, id)
	if err != nil {
		return state, err
	}
	if state == recordingwire.CaptureStopEnded {
		if svc := p.sessions(); svc != nil {
			svc.ProjectCaptureEnd(meetingsessionwire.DomainID(id))
		}
	}
	return state, nil
}

// SetAttendance projects the new role after the store accepts it.
func (p *captureProjector) SetAttendance(ctx context.Context, id, attendance string) error {
	if err := p.Capture.SetAttendance(ctx, id, attendance); err != nil {
		return err
	}
	if role, ok := meetingsessionwire.ParseAttendanceRole(attendance); ok {
		if svc := p.sessions(); svc != nil {
			svc.ProjectCaptureAttendance(meetingsessionwire.DomainID(id), role)
		}
	}
	return nil
}

// AppendLive projects the returned next live-line position.
func (p *captureProjector) AppendLive(ctx context.Context, id string, from int, segs []recordingwire.LiveSegment) (int, error) {
	next, err := p.Capture.AppendLive(ctx, id, from, segs)
	if err != nil {
		return next, err
	}
	if svc := p.sessions(); svc != nil {
		svc.ProjectCaptureLive(meetingsessionwire.DomainID(id), next)
	}
	return next, nil
}

// UpsertArtifact increments the artifact count when the upsert reports a new or material artifact; the next
// LiveSnapshot reconciles the count to the authoritative list.
func (p *captureProjector) UpsertArtifact(ctx context.Context, id string, in recordingwire.ArtifactUpsert) (recordingwire.Artifact, bool, error) {
	art, added, err := p.Capture.UpsertArtifact(ctx, id, in)
	if err != nil {
		return art, added, err
	}
	if added {
		if svc := p.sessions(); svc != nil {
			svc.ProjectCaptureArtifactAdded(meetingsessionwire.DomainID(id))
		}
	}
	return art, added, nil
}

// ActiveCaptures aligns the projection set with the authoritative active list for the requested source scope.
func (p *captureProjector) ActiveCaptures(ctx context.Context, kind recordingwire.CaptureKind) ([]recordingwire.ActiveCapture, error) {
	active, err := p.Capture.ActiveCaptures(ctx, kind)
	if err != nil {
		return active, err
	}
	if svc := p.sessions(); svc != nil {
		projections := make([]meetingsessionwire.CaptureProjection, 0, len(active))
		for _, ac := range active {
			projections = append(projections, captureProjectionFromActive(ac))
		}
		svc.SyncActiveCaptures(meetingsessionwire.CaptureSource(kind), projections)
	}
	return active, nil
}

// LiveSnapshot refreshes the counted collections and removes the projection when the snapshot is terminal.
func (p *captureProjector) LiveSnapshot(ctx context.Context, id string) (recordingwire.CaptureLiveSnapshot, error) {
	snap, err := p.Capture.LiveSnapshot(ctx, id)
	if err != nil {
		return snap, err
	}
	if svc := p.sessions(); svc != nil {
		ended := snap.Complete || snap.Stopped || !snap.EndedAt.IsZero()
		svc.ProjectCaptureSnapshot(
			meetingsessionwire.DomainID(id),
			len(snap.Topics),
			len(snap.Highlights),
			len(snap.Artifacts),
			ended,
		)
	}
	return snap, nil
}

// captureProjectionFromUpload maps a successful Put upload to the neutral projection. The attendance role is read
// from the upload's real fields: the top-level Attendance (HTTP path) and the room role (in-process capture path).
func captureProjectionFromUpload(id string, u recordingwire.RecordingUpload) meetingsessionwire.CaptureProjection {
	proj := meetingsessionwire.CaptureProjection{
		DomainID: meetingsessionwire.DomainID(id),
		Title:    u.Title,
		State:    meetingsessionwire.CaptureStateActive,
	}
	if u.Capture != nil {
		proj.Source = meetingsessionwire.CaptureSource(u.Capture.Kind)
		proj.ExternalID = meetingsessionwire.CaptureExternalID(u.Capture.MeetingID)
	}
	if role, ok := meetingsessionwire.ParseAttendanceRole(uploadAttendance(u)); ok {
		proj.Attendance = role
	}
	return proj
}

// captureProjectionFromActive maps one authoritative ActiveCapture row to the neutral projection.
func captureProjectionFromActive(ac recordingwire.ActiveCapture) meetingsessionwire.CaptureProjection {
	proj := meetingsessionwire.CaptureProjection{
		DomainID:   meetingsessionwire.DomainID(string(ac.ID)),
		Title:      ac.Title,
		Source:     meetingsessionwire.CaptureSource(ac.Capture.Kind),
		ExternalID: meetingsessionwire.CaptureExternalID(ac.Capture.MeetingID),
		State:      meetingsessionwire.CaptureStateActive,
	}
	if role, ok := meetingsessionwire.ParseAttendanceRole(ac.Attendance); ok {
		proj.Attendance = role
	}
	return proj
}

// uploadAttendance returns the role the upload carries: the top-level field first, then the room upload's role.
func uploadAttendance(u recordingwire.RecordingUpload) string {
	if u.Attendance != "" {
		return u.Attendance
	}
	if u.Room != nil {
		return u.Room.Attendance
	}
	return ""
}
