package recording

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
	rw "github.com/nwverse/persona/server/internal/recordingwire"
)

// memoryData survives a read-only switch. Core reads use snapshots of immutable
// bytes. The real writers also open their own files (live log, meeting, audio,
// attachments and upload files) by path, so those get a scratch copy.
type memoryData struct {
	recordings, meeting, meta sync.Mutex
	files                     sync.RWMutex
	mu                        sync.Mutex
	bytes                     map[string][]byte
	ids                       map[rw.ID]bool // false after deletion
}

type memoryKB struct {
	rw.Core // Speaker rules and other unused operations are exercised in modules/all.
	s       *Service
	ro      bool
	hooks   rw.Hooks
}

func (e *memoryKB) RecordingCore() rw.Core         { return e }
func (e *memoryKB) RecordingProvider() rw.Provider { return e.hooks.Provider }
func (e *memoryKB) Provider() rw.Provider          { return e.hooks.Provider }
func (e *memoryKB) ReadOnly() bool                 { return e.ro }
func (e *memoryKB) Locks() rw.Locks {
	d := &e.s.data
	return rw.Locks{Recordings: &d.recordings, Meeting: &d.meeting, Files: &d.files, FilesRead: d.files.RLocker(), Meta: &d.meta}
}

func (e *memoryKB) Path(id rw.ID, f rw.File) string {
	return filepath.Join(e.s.kbDir, rw.KindRecording, string(id), string(f))
}

func (e *memoryKB) WriteFile(path string, data []byte) error {
	if e.ro {
		return kbwire.ErrReadOnly
	}
	d := &e.s.data
	d.mu.Lock()
	defer d.mu.Unlock()
	// The writers read these files directly. Publish complete files to their readers.
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(path+".tmp", data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		return err
	}
	d.bytes[path] = slices.Clone(data)
	return nil
}

func (e *memoryKB) WriteDurable(path string, data []byte) error { return e.WriteFile(path, data) }
func (e *memoryKB) put(id rw.ID, f rw.File, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return e.WriteFile(e.Path(id, f), raw)
}

func (e *memoryKB) RecordingFile(id rw.ID, f rw.File) ([]byte, error) {
	d := &e.s.data
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.bytes[e.Path(id, f)], nil
}

func (e *memoryKB) read(id rw.ID, f rw.File, v any) error {
	raw, _ := e.RecordingFile(id, f)
	if raw == nil {
		return nil
	}
	return json.Unmarshal(raw, v)
}

func (e *memoryKB) PutMeta(r *rw.Recording) error {
	if e.Tombstoned(r.ID) {
		return rw.ErrRecordingDeleted
	}
	if err := e.put(r.ID, rw.FileMeta, r); err != nil {
		return err
	}
	d := &e.s.data
	d.mu.Lock()
	defer d.mu.Unlock()
	d.ids[r.ID] = true
	return nil
}

func (e *memoryKB) CommitRecording(r *rw.Recording, segs []kbwire.RecordingSegment) error {
	d := &e.s.data
	d.files.Lock()
	defer d.files.Unlock()
	if err := e.put(r.ID, rw.FileSegments, segs); err != nil {
		return err
	}
	return e.PutMeta(r)
}

func (e *memoryKB) Recording(id rw.ID) (*rw.Recording, bool) {
	var r *rw.Recording
	if err := e.read(id, rw.FileMeta, &r); err != nil {
		e.s.t.Error(err)
	}
	if r == nil || e.Tombstoned(id) {
		return nil, false
	}
	r.Persisted = true
	if err := e.read(id, rw.FileMeeting, &r.Conv); err != nil {
		e.s.t.Error(err)
		return nil, false
	}
	return r, true
}

func (e *memoryKB) Recordings() []*rw.Recording {
	d := &e.s.data
	d.mu.Lock()
	ids := slices.Sorted(maps.Keys(d.ids))
	d.mu.Unlock()
	var out []*rw.Recording
	for _, id := range ids {
		if r, ok := e.Recording(id); ok {
			out = append(out, r)
		}
	}
	return out
}

func (e *memoryKB) RecordingSnapshot(id rw.ID) (rw.Files, error) {
	out := rw.Files{}
	for _, f := range []rw.File{rw.FileMeta, rw.FileSegments, rw.FileMinutes, rw.FileSummary} {
		if raw, _ := e.RecordingFile(id, f); raw != nil {
			out[f] = raw
		}
	}
	return out, nil
}

func (e *memoryKB) RecordSnapshot(id rw.ID) (rw.Files, *rw.Meeting, rw.HubTranscript, error) {
	e.s.data.files.RLock()
	defer e.s.data.files.RUnlock()
	files, _ := e.RecordingSnapshot(id)
	var m *rw.Meeting
	if err := e.read(id, rw.FileMeeting, &m); err != nil {
		return nil, nil, rw.HubTranscript{}, err
	}
	h, err := e.HubTranscriptLocked(id)
	return files, m, h, err
}

func (e *memoryKB) HubTranscriptLocked(id rw.ID) (h rw.HubTranscript, err error) {
	err = e.read(id, rw.FileHubSegments, &h)
	return
}

func (e *memoryKB) HubTranscript(id string) (rw.HubTranscript, error) {
	return e.HubTranscriptLocked(rw.ID(id))
}

func (e *memoryKB) RecordingSegments(id rw.ID) []kbwire.RecordingSegment {
	segs, err := writersOf(e).RecordOf(string(id))
	if err != nil {
		e.s.t.Errorf("RecordOf: %v", err)
	}
	return segs
}

func (e *memoryKB) UpdateMeetingLocked(id rw.ID, fn func(*rw.Meeting, rw.Recording) error) (rw.Meeting, []rw.MeetingPart, error) {
	if e.Tombstoned(id) {
		return rw.Meeting{}, nil, rw.ErrRecordingDeleted
	}
	r, ok := e.Recording(id)
	if !ok {
		return rw.Meeting{}, nil, kbwire.ErrNotFound
	}
	if e.ro {
		return rw.Meeting{}, nil, kbwire.ErrReadOnly
	}
	var before rw.Meeting
	if r.Conv != nil {
		before = *r.Conv
	}
	m := before.Clone()
	if err := fn(&m, *r); err != nil {
		return rw.Meeting{}, nil, err
	}
	if rw.MeetingSame(before, m) {
		return m, nil, nil
	}
	names := rw.MeetingParts(before, m)
	rw.BumpRevs(&m, names)
	var parts []rw.MeetingPart
	for _, p := range names {
		parts = append(parts, rw.MeetingPart(p))
	}
	return m, parts, e.put(id, rw.FileMeeting, &m)
}

func (e *memoryKB) MeetingChanged(id rw.ID, parts []rw.MeetingPart) {
	if len(parts) == 0 {
		return
	}
	names := make([]string, len(parts))
	for i, p := range parts {
		names[i] = string(p)
	}
	e.hooks.MeetingChanged(string(id), names)
}

func (e *memoryKB) Tombstoned(id rw.ID) bool {
	d := &e.s.data
	d.mu.Lock()
	defer d.mu.Unlock()
	present, known := d.ids[id]
	return known && !present
}

func (e *memoryKB) Deleted() []rw.ID {
	d := &e.s.data
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []rw.ID
	for id, present := range d.ids {
		if !present {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

func (e *memoryKB) DeleteRecording(raw string, _ time.Time) (bool, error) {
	id, ok := rw.ParseID(raw)
	if !ok {
		return false, kbwire.ErrNotFound
	}
	if e.ro {
		return false, kbwire.ErrReadOnly
	}
	d := &e.s.data
	d.recordings.Lock()
	defer d.recordings.Unlock()
	d.files.Lock()
	defer d.files.Unlock()
	d.mu.Lock()
	existed := d.ids[id]
	d.ids[id] = false
	d.mu.Unlock()
	e.Provider().AudioDropped(id, rw.ErrRecordingDeleted)
	return existed, nil
}

// Stage the states produced by retention. The host suite exercises pruning itself.
func (e *memoryKB) trim(id rw.ID) {
	r, _ := e.Recording(id)
	now := time.Now()
	r.TrimmedAt = &now
	if err := e.PutMeta(r); err != nil {
		e.s.t.Fatal(err)
	}
}

func (e *memoryKB) expire(id rw.ID) {
	d := &e.s.data
	d.recordings.Lock()
	defer d.recordings.Unlock()
	d.files.Lock()
	defer d.files.Unlock()
	d.mu.Lock()
	delete(d.ids, id)
	delete(d.bytes, e.Path(id, rw.FileMeta))
	d.mu.Unlock()
	e.Provider().AudioDropped(id, kbwire.ErrNotFound)
}

func (e *memoryKB) ReadMinutes(id rw.ID) (*rw.Minutes, error) {
	var m *rw.Minutes
	err := e.read(id, rw.FileMinutes, &m)
	if err == nil && m == nil {
		return nil, kbwire.ErrNotFound
	}
	return m, err
}

func (e *memoryKB) PutSummary(id rw.ID, text string) error {
	return e.WriteFile(e.Path(id, rw.FileSummary), []byte(text))
}

func (e *memoryKB) PhotoBook(id rw.ID) (rw.PhotoBook, error) {
	b := rw.PhotoBook{Next: 1}
	err := e.read(id, "photos.json", &b)
	return b, err
}

func (e *memoryKB) PutPhotoBook(id rw.ID, b *rw.PhotoBook, _ time.Time, _ *time.Location) error {
	return e.put(id, "photos.json", b)
}

// Only the real store maintains a search index.
func (e *memoryKB) PutPhotoText(rw.ID, *rw.PhotoBook, time.Time, *time.Location) (bool, error) {
	return false, nil
}

func (e *memoryKB) BumpPhotosRev(id rw.ID, _ time.Time) error {
	b, err := e.PhotoBook(id)
	if err != nil {
		return err
	}
	b.Rev++
	return e.put(id, "photos.json", b)
}

func (e *memoryKB) PhotoTexts(raw string) []rw.PhotoText {
	b, _ := e.PhotoBook(rw.ID(raw))
	var out []rw.PhotoText
	for _, p := range b.Photos {
		out = append(out, p.Words())
	}
	return out
}

func (e *memoryKB) PhotoWords(p rw.PhotoText, _ bool) string {
	return strings.Join(slices.DeleteFunc([]string{p.Caption, p.Text, p.Note}, func(s string) bool { return s == "" }), " · ")
}

func (e *memoryKB) PhotoImage(raw string, n int) (string, []byte, error) {
	id := rw.ID(raw)
	b, _ := e.PhotoBook(id)
	i := b.Index(n)
	if i < 0 {
		return "", nil, rw.ErrPhotoNotFound
	}
	p := b.Photos[i]
	data, err := os.ReadFile(filepath.Join(e.Path(id, rw.DirAttachments), p.FileName()))
	return p.Mime, data, err
}

func (e *memoryKB) ArtifactBook(id rw.ID) (rw.ArtifactBook, error) {
	b := rw.ArtifactBook{Next: 1}
	err := e.read(id, "artifacts.json", &b)
	return b, err
}

func (e *memoryKB) PutArtifactBook(id rw.ID, b *rw.ArtifactBook, _ time.Time, _ *time.Location) error {
	return e.put(id, "artifacts.json", b)
}

func (e *memoryKB) ArtifactImage(raw string, n int) (string, []byte, error) {
	id := rw.ID(raw)
	b, _ := e.ArtifactBook(id)
	i := b.Index(n)
	if i < 0 {
		return "", nil, kbwire.ErrNotFound
	}
	a := b.Artifacts[i]
	data, err := os.ReadFile(filepath.Join(e.Path(id, rw.DirAttachments), a.FileName()))
	return a.Mime, data, err
}

func (e *memoryKB) FilterMeetingDocument(content string, _ ...string) (string, bool) {
	return content, false
}

func (e *memoryKB) SpeakerDetail(string) (*rw.DetailSpeakers, error) { return nil, nil }
func (e *memoryKB) Model(rw.Purpose) rw.Model {
	e.s.mu.Lock()
	defer e.s.mu.Unlock()
	if e.s.minutesModel != nil {
		return e.s.minutesModel
	}
	return e.s.meetingModel
}

func (e *memoryKB) TranscriptionReady() bool                  { return e.s.transcriptionReady() }
func (e *memoryKB) RecordingName(r *rw.Recording) string      { return r.Title }
func (e *memoryKB) ReadDayRecap(string) (*rw.DayRecap, error) { return nil, kbwire.ErrNotFound }
func (e *memoryKB) HasModel() bool                            { return true }
func (e *memoryKB) EarlierMeetings() bool                     { return false }
func (e *memoryKB) AudioDays() int                            { return 14 }
func (e *memoryKB) RecordingDays() int                        { return 14 }
func (e *memoryKB) Zone() *time.Location                      { return time.Local }
func (e *memoryKB) Now() time.Time                            { return time.Now() }
func (e *memoryKB) DayRecapClock() (rw.Clock, bool)           { return rw.Clock{}, false }
func (e *memoryKB) OutputLang(*rw.Recording) rw.Language      { return "en" }
func (e *memoryKB) WritingOwner(rw.Language) rw.Owner         { return rw.Owner{} }
func (e *memoryKB) DayAudioDeadlineLocked(id rw.ID) (time.Time, error) {
	raw, err := os.ReadFile(filepath.Join(e.s.kbDir, rw.KindRecording, string(id),
		string(rw.DirAttachments), rw.DirAudio, rw.DayAudioDeadlineFile))
	if os.IsNotExist(err) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	due, err := time.Parse(time.RFC3339Nano, string(raw))
	if err != nil || due.IsZero() {
		return time.Unix(0, 0), nil // closed or damaged: already expired
	}
	return due, nil
}
func (e *memoryKB) dayAudioIndexPath(id rw.ID) string {
	return filepath.Join(e.s.kbDir, rw.KindRecording, string(id), string(rw.DirAttachments), rw.DirAudio, "index.json")
}

func (e *memoryKB) ReadDayAudioState(id rw.ID, now time.Time) (rw.AudioStagingMeta, error) {
	due, err := e.DayAudioDeadlineLocked(id)
	if err != nil || due.IsZero() || !now.Before(due) {
		return rw.AudioStagingMeta{}, err
	}
	meta := rw.AudioStagingMeta{Until: due}
	if raw, err := os.ReadFile(e.dayAudioIndexPath(id)); err == nil {
		var index struct {
			UploadComplete bool      `json:"upload_complete"`
			SealedAt       time.Time `json:"sealed_at"`
		}
		if json.Unmarshal(raw, &index) == nil {
			meta.UploadComplete, meta.SealedAt = index.UploadComplete, index.SealedAt
		}
	}
	return meta, nil
}

func (e *memoryKB) SealDayAudioState(id rw.ID, now time.Time) ([][2]float64, rw.AudioStagingMeta, bool, error) {
	due, err := e.DayAudioDeadlineLocked(id)
	if err != nil {
		return nil, rw.AudioStagingMeta{}, false, err
	}
	if due.IsZero() {
		return nil, rw.AudioStagingMeta{}, false, rw.ErrNoDayAudio
	}
	if !now.Before(due) {
		return nil, rw.AudioStagingMeta{}, false, rw.ErrTranscriptionFinal
	}
	path := e.dayAudioIndexPath(id)
	var index struct {
		Spans          [][2]float64 `json:"spans"`
		UploadComplete bool         `json:"upload_complete"`
		SealedAt       time.Time    `json:"sealed_at"`
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, rw.AudioStagingMeta{}, false, rw.ErrNoDayAudio
	}
	if err := json.Unmarshal(raw, &index); err != nil || len(index.Spans) == 0 {
		return nil, rw.AudioStagingMeta{}, false, rw.ErrNoDayAudio
	}
	changed := !index.UploadComplete
	if changed || index.SealedAt.IsZero() {
		index.SealedAt = now.UTC()
	}
	index.UploadComplete = true
	raw, _ = json.MarshalIndent(index, "", "  ")
	if err := os.WriteFile(path, append(raw, '\n'), 0o600); err != nil {
		return nil, rw.AudioStagingMeta{}, false, err
	}
	return index.Spans, rw.AudioStagingMeta{UploadComplete: true, SealedAt: index.SealedAt, Until: due}, changed, nil
}

func (e *memoryKB) Logf(f string, a ...any)                                          { e.s.Logf(f, a...) }
func (e *memoryKB) Index(rw.IndexEntry)                                              {}
func (e *memoryKB) Notify(rw.ID, rw.Change)                                          {}
func (e *memoryKB) PurgeSearch()                                                     {}
func (e *memoryKB) RecoverRecording(rw.ID) error                                     { return nil }
func (e *memoryKB) Deferred(ctx context.Context, _ error) bool                       { return ctx.Err() != nil }
func (e *memoryKB) RenderTranscript(*rw.Recording, []kbwire.RecordingSegment) string { return "" }
func (e *memoryKB) CalendarItems(rw.CalendarKind) []rw.CalendarItem                  { return nil }
func (e *memoryKB) SpeakerTurnsLocked(rw.ID) (*rw.SpeakerTurnsFile, error)           { return nil, nil }
