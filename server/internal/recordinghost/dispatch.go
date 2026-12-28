package recordinghost

import (
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
)

// audioDispatcher resolves the current PCM store for each operation instead of
// retaining the engine open when the service started.
type audioDispatcher struct {
	provider interface {
		HostAudioStore() (any, error)
	}
}

func (d *audioDispatcher) backend() (audioRangeBackend, error) {
	raw, err := d.provider.HostAudioStore()
	if err != nil {
		return nil, err
	}
	backend, ok := raw.(audioRangeBackend)
	if !ok || backend == nil {
		return nil, errors.New("current knowledge base does not provide the audio range backend")
	}
	return backend, nil
}

func (d *audioDispatcher) AudioAppend(id string, from int64, pcm []byte) (kb.AudioRangeState, error) {
	backend, err := d.backend()
	if err != nil {
		return kb.AudioRangeState{}, err
	}
	return backend.AudioAppend(id, from, pcm)
}

func (d *audioDispatcher) AudioAppendDayFirstChunk(id string, from int64, pcm []byte, now time.Time) (kb.AudioRangeState, error) {
	backend, err := d.backend()
	if err != nil {
		return kb.AudioRangeState{}, err
	}
	return backend.AudioAppendDayFirstChunk(id, from, pcm, now)
}

func (d *audioDispatcher) AudioSync(id string) (kb.AudioRangeState, error) {
	backend, err := d.backend()
	if err != nil {
		return kb.AudioRangeState{}, err
	}
	return backend.AudioSync(id)
}

func (d *audioDispatcher) AudioPutRange(id string, from int64, pcm []byte) (kb.AudioRangeState, error) {
	backend, err := d.backend()
	if err != nil {
		return kb.AudioRangeState{}, err
	}
	return backend.AudioPutRange(id, from, pcm)
}

func (d *audioDispatcher) AudioPutRangeDayFirstChunk(id string, from int64, pcm []byte, now time.Time) (kb.AudioRangeState, error) {
	backend, err := d.backend()
	if err != nil {
		return kb.AudioRangeState{}, err
	}
	return backend.AudioPutRangeDayFirstChunk(id, from, pcm, now)
}

func (d *audioDispatcher) AudioReadRange(id string, from, maxBytes int64) (kb.AudioRangeRead, error) {
	backend, err := d.backend()
	if err != nil {
		return kb.AudioRangeRead{}, err
	}
	return backend.AudioReadRange(id, from, maxBytes)
}

func (d *audioDispatcher) AudioState(id string) (kb.AudioRangeState, error) {
	backend, err := d.backend()
	if err != nil {
		return kb.AudioRangeState{}, err
	}
	return backend.AudioState(id)
}

func (d *audioDispatcher) AudioMarkFinal(id string) error {
	backend, err := d.backend()
	if err != nil {
		return err
	}
	return backend.AudioMarkFinal(id)
}

func (d *audioDispatcher) AudioDelete(id string) error {
	backend, err := d.backend()
	if err != nil {
		return err
	}
	return backend.AudioDelete(id)
}

// mountAuthenticated adds a private handler to the session listener. Every
// request must present the per-run bearer grant before reaching it.
func (b *sessionBridge) mountAuthenticated(prefix string, handler http.Handler) {
	if b == nil || b.mux == nil || prefix == "" || handler == nil {
		return
	}
	b.mux.Handle(prefix, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := b.authorize(w, r); !ok {
			return
		}
		handler.ServeHTTP(w, r)
	}))
}
