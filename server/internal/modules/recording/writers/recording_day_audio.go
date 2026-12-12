package writers

import (
	"errors"
	"os"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

const dayAudioTTL = 36 * time.Hour

// Day audio is opt-in on the server. It never opens a transcription socket or
// changes the device transcript, meeting gaps, or recap state.
func (w *Writers) PutDayAudio(rawID string, from int64, pcm []byte) (held [][2]float64, err error) {
	if os.Getenv("PERSONA_DAY_AUDIO_STAGING") != "1" {
		return nil, ErrNotHub
	}
	if from < 0 || len(pcm) == 0 || len(pcm)%2 != 0 {
		return nil, ErrBadAudio
	}
	n := int64(len(pcm) / 2)
	if from >= audioMost || n > audioMost-from {
		return nil, ErrAudioFull
	}
	e := w.engine()
	id, rec, day, err := e.audioReader(rawID)
	if err != nil {
		return nil, err
	}
	if !day {
		return nil, ErrNotHub
	}
	st := e.Store
	if st.ReadOnly() {
		return nil, ErrReadOnly
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	st.recFilesMu.RLock()
	defer st.recFilesMu.RUnlock()
	if err := rec.gone(); err != nil {
		return nil, err
	}
	if !st.photosHereLocked(id) {
		return nil, ErrNotFound
	}
	if st.trimmedLocked(id) {
		return nil, ErrTranscriptExpired
	}
	due, err := st.core.DayAudioDeadlineLocked(recordingwire.ID(id))
	if err != nil {
		return nil, err
	}
	now := e.now()
	if due.IsZero() {
		if err := os.MkdirAll(st.audioPath(id), 0o700); err != nil {
			return nil, err
		}
		deadline := now.UTC().Add(dayAudioTTL).Format(time.RFC3339Nano)
		if err := st.writeRecordingFile(st.audioPath(id, recordingwire.DayAudioDeadlineFile), []byte(deadline)); err != nil {
			return nil, err
		}
	} else if !now.Before(due) {
		return nil, ErrTranscriptionFinal
	}
	if err := rec.loadLocked(st, id); err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rec.closeFileLocked()) }()
	for _, m := range rec.missingLocked(from, from+n) {
		if err := rec.putLocked(st, id, m[0], pcm[(m[0]-from)*2:(m[1]-from)*2]); err != nil {
			return nil, err
		}
	}
	if err := rec.syncLocked(st, id); err != nil {
		return nil, err
	}
	return rec.heldLocked(), nil
}

// Refuse reads at the deadline even between retention passes and after restart.
func (e *engine) dayAudioActiveLocked(id string) bool {
	due, err := e.Store.core.DayAudioDeadlineLocked(recordingwire.ID(id))
	return err == nil && e.now().Before(due)
}

// AckRecordingAudio consumes the complete staged snapshot. A concurrent upload
// changes held and must be read before the consumer can close the recording.
func (w *Writers) AckRecordingAudio(rawID string, held [][2]float64) error {
	e := w.engine()
	id, rec, day, err := e.audioReader(rawID)
	if err != nil {
		return err
	}
	if !day {
		return recordingwire.ErrNotDayAudio
	}
	st := e.Store
	if st.ReadOnly() {
		return ErrReadOnly
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	st.recFilesMu.Lock()
	defer st.recFilesMu.Unlock()
	due, err := st.core.DayAudioDeadlineLocked(recordingwire.ID(id))
	if err != nil {
		return err
	}
	if due.IsZero() {
		return recordingwire.ErrNoDayAudio
	}
	if e.now().Before(due) {
		if err := rec.loadLocked(st, id); err != nil {
			return err
		}
		if len(held) == 0 || !slices.Equal(held, rec.heldLocked()) {
			return recordingwire.ErrAudioChanged
		}
	}
	return st.core.CloseDayAudioLocked(recordingwire.ID(id))
}
