package app

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

type CardStore interface {
	AppendCardDelivery(context.Context, string, string, assistantwire.CardAttempt) error
	AddCardDeliveries(context.Context, string, []assistantwire.CardMetadata) error
}

// CardLog contains only an opaque occurrence and its manager. A copy may be
// passed to each transport without sharing mutable state or retaining payloads.
type CardLog struct {
	writer       *CardWriter
	manager, key string
}

func (w *CardWriter) Log(manager, key string) CardLog {
	return CardLog{writer: w, manager: manager, key: key}
}

func (l CardLog) Record(channel, status, code string) {
	if l.key == "" || l.manager == "" || l.writer == nil {
		return
	}
	a := assistantwire.CardAttempt{At: time.Now().UTC(), Channel: channel, Status: status, ErrorCode: code}
	l.writer.enqueue(cardWrite{manager: l.manager, key: l.key, attempt: a})
}

func (l CardLog) Response(channel string, status int) {
	switch {
	case status >= 200 && status < 300:
		l.Record(channel, "accepted", "")
	case status == 0:
		l.Record(channel, "unknown", "transport_error")
	case status < 100 || status > 599:
		l.Record(channel, "failed", "not_sent")
	default:
		l.Record(channel, "refused", "http_"+strconv.Itoa(status))
	}
}

// Retry preserves the original transport budget and checks registration again
// after every wait. The send callback observes each result before the next try.
func Retry(waits []time.Duration, budget time.Duration, started time.Time, now func() time.Time, wait func(time.Duration), current func() bool, send func() bool) (tries int, changed bool) {
	for {
		if tries > 0 && !current() {
			return tries, true
		}
		tries++
		if !send() || tries > len(waits) {
			return tries, false
		}
		pause := waits[tries-1]
		if budget > 0 {
			elapsed := now().Sub(started)
			if elapsed >= budget || elapsed+pause > budget {
				return tries, false
			}
		}
		wait(pause)
	}
}

// WriteCardMetadata re-encodes a closed schema even during a rolling upgrade.
// Never forward a manager's raw response body or error details on this route.
func WriteCardMetadata(ctx context.Context, w http.ResponseWriter, store CardStore, manager string, res assistantwire.HTTPResponse) {
	w.Header().Set("Cache-Control", "no-store")
	if res.Status != http.StatusOK {
		w.WriteHeader(res.Status)
		return
	}
	var page assistantwire.CardMetadataPage
	if json.Unmarshal(res.Body, &page) != nil || page.Interactions == nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	if store == nil || store.AddCardDeliveries(ctx, manager, page.Interactions) != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(page)
}

// SocketResults defers storage until the socket registry lock has been released.
type SocketResults struct {
	log                      CardLog
	queued, failed, buffered int
}

func (l CardLog) Sockets() *SocketResults { return &SocketResults{log: l} }

func (s *SocketResults) Queued(ok bool) bool {
	if ok {
		s.queued++
	} else {
		s.failed++
	}
	return ok
}

func (s *SocketResults) Buffered() { s.buffered++ }

func (s *SocketResults) Save() {
	for range s.queued {
		s.log.Record("websocket", "queued", "")
	}
	for range s.failed {
		s.log.Record("websocket", "failed", "queue_full")
	}
	for range s.buffered {
		s.log.Record("websocket", "buffered", "")
	}
}
