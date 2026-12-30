package larkgate

import (
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/proto"
)

// inspectableJSONContentType reports whether request Content-Encoding and Content-Type headers permit
// unambiguous UTF-8 JSON body inspection, rejecting RFC 2231 '*' parameters and non-UTF-8 charsets.
func inspectableJSONContentType(encodings, contentTypes []string) bool {
	if secgate.HasNonIdentityContentEncoding(encodings) || len(contentTypes) != 1 || strings.Contains(contentTypes[0], "*") {
		return false
	}
	mt, params, err := mime.ParseMediaType(contentTypes[0])
	if err != nil || (mt != "application/json" && !strings.HasSuffix(mt, "+json")) {
		return false
	}
	cs, hasCS := params["charset"]
	return (!hasCS || strings.EqualFold(cs, "utf-8") || strings.EqualFold(cs, "utf8")) && (len(params) == 0 || (len(params) == 1 && hasCS))
}

type gateBody struct {
	r io.Reader
	c io.Closer
}

func (b gateBody) Read(p []byte) (int, error) { return b.r.Read(p) }
func (b gateBody) Close() error               { return b.c.Close() }

// newGateBody pairs a request body reader with its original closer.
func newGateBody(r io.Reader, c io.Closer) io.ReadCloser {
	return gateBody{r: r, c: c}
}

// gateRest returns the unread remainder of r.Body capped at Content-Length when known.
func gateRest(r *http.Request, got int) io.Reader {
	if r.ContentLength < 0 {
		return r.Body
	}
	return io.LimitReader(r.Body, max(r.ContentLength-int64(got), 0))
}

// gateReplyCopy captures up to limit bytes of a 2xx JSON response body.
type gateReplyCopy struct {
	limit    int
	on       bool
	encoding string
	buf      []byte
	over     bool
}

func (r *gateReplyCopy) add(b []byte) {
	if r == nil || !r.on || len(b) == 0 {
		return
	}
	room := r.limit - len(r.buf)
	if len(b) > room {
		b, r.over = b[:max(room, 0)], true
	}
	r.buf = append(r.buf, b...)
}

// take returns the captured (and gunzipped when gzip-encoded) response bytes, releasing the buffer.
func (r *gateReplyCopy) take() []byte {
	if r == nil {
		return nil
	}
	body := r.buf
	r.buf = nil
	if !r.on || r.over || len(body) == 0 {
		return nil
	}
	switch r.encoding {
	case "", "identity":
		return body
	case "gzip", "x-gzip":
		if body, ok := secgate.GunzipCapped(body, r.limit); ok {
			return body
		}
	}
	return nil
}

// gateStatusWriter records the HTTP status code and optionally copies a bounded 2xx JSON response body.
type gateStatusWriter struct {
	w      http.ResponseWriter
	status int
	reply  *gateReplyCopy
}

func (s *gateStatusWriter) Header() http.Header { return s.w.Header() }

func (s *gateStatusWriter) WriteHeader(code int) {
	if code >= 200 && s.status == 0 {
		s.answered(code)
	}
	s.w.WriteHeader(code)
}

func (s *gateStatusWriter) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.answered(http.StatusOK)
	}
	n, err := s.w.Write(b)
	s.reply.add(b[:n])
	return n, err
}

func (s *gateStatusWriter) Unwrap() http.ResponseWriter { return s.w }

func (s *gateStatusWriter) answered(code int) {
	s.status = code
	if s.reply != nil && code/100 == 2 && secgate.GateJSONContentType(s.Header().Get("Content-Type")) {
		s.reply.on = true
		s.reply.encoding = strings.ToLower(strings.TrimSpace(s.Header().Get("Content-Encoding")))
	}
}

// gateAgentRequestAccount is the account a request names, by its header or its query, as the request came in.
func gateAgentRequestAccount(g proto.CommandGate, r *http.Request) string {
	if _, ok := GateAgentToken(g); !ok {
		return ""
	}
	account := ""
	if header := GateAgentAccountHeader(g); header != "" {
		account = r.Header.Get(header)
	}
	if account == "" {
		account = GateAgentQueryAccount(r.URL.RawQuery)
	}
	return NormalizeAgentAccount(account)
}
