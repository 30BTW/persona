package clientop

import (
	"bytes"
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// WriteSendInDoubt gives a lost relay and a caller timeout the same delivery
// contract. Neither is evidence that the input can be sent again.
func WriteSendInDoubt(w http.ResponseWriter, lang i18n.Lang) {
	body := apierr.LocalizedBody(http.StatusBadGateway, assistantwire.CodeAssistantInDoubt, i18n.Err("hub-bus_forward.send_in_doubt"), lang)
	body["delivered"], body["retryable"] = "unknown", false
	apierr.WriteBody(w, http.StatusBadGateway, body)
}

type startReply struct {
	header http.Header
	status int
	lang   i18n.Lang
	body   bytes.Buffer
}

func (s *startReply) Header() http.Header { return s.header }
func (s *startReply) Lang() i18n.Lang     { return s.lang }
func (s *startReply) WriteHeader(status int) {
	if s.status == 0 {
		s.status = status
	}
}
func (s *startReply) Write(p []byte) (int, error) {
	s.WriteHeader(http.StatusOK)
	return s.body.Write(p)
}

// ServeStart bounds the first caller's wait without closing the receipt. The
// hub has already claimed the operation and replaced the body with owned bytes.
// Only the request goroutine can write to w. Only the worker finishes the
// original fenced receipt, even if the caller already received an answer.
func ServeStart(w http.ResponseWriter, r *http.Request, lang i18n.Lang, worker http.Handler) {
	owned := r.Clone(assistantwire.WithStartReceiptWait(context.WithoutCancel(r.Context())))
	reply := &startReply{header: make(http.Header), lang: i18n.OfWriter(w)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		worker.ServeHTTP(reply, owned)
	}()
	select {
	case <-done:
		for key, values := range reply.header {
			w.Header()[key] = values
		}
		reply.WriteHeader(http.StatusOK)
		w.WriteHeader(reply.status)
		_, _ = w.Write(reply.body.Bytes())
	case <-time.After(assistantwire.ConversationStartTimeout):
		WriteSendInDoubt(w, lang)
	}
}
