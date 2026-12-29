package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/extensions/lark/botcodec"
	"github.com/nwverse/persona/server/extensions/lark/larkauth"
)

const (
	defaultPing             = 2 * time.Minute
	minPingSec              = 10
	maxPingSec              = 600
	minPing                 = minPingSec * time.Second
	maxPing                 = maxPingSec * time.Second
	pongGrace               = 5 * time.Second
	minBackoff              = 2 * time.Second
	maxBackoff              = time.Minute
	endpointWait            = 15 * time.Second
	handshakeWait           = 15 * time.Second
	maxHandshakeHeaderBytes = 120

	maxCombinedBytes     = 16 << 20
	maxParts             = 1024
	partialTTL           = 10 * time.Second
	partialMaxAge        = 2 * time.Minute
	maxPartialTotalBytes = 32 << 20
	maxPartialMessages   = 64
)

// PayloadHandler processes one assembled data-frame payload and returns the card data to acknowledge
// (nil for events). A non-nil error asks the platform to redeliver the frame.
type PayloadHandler func(ctx context.Context, payload []byte) ([]byte, error)

type wsDialer func(ctx context.Context, rawURL string) (wsTransport, func(), *http.Response, error)

type connection struct {
	cfg    config
	handle PayloadHandler

	quota      *botcodec.QuotaPause
	randInt64N func(int64) int64 // injectable jitter RNG (nil uses rand.Int64N)
	dial       wsDialer          // optional dial hook for tests (nil uses websocket.Dial)

	mu                sync.Mutex
	ping              time.Duration
	reconnectInterval time.Duration
	reconnectNonce    time.Duration
	parts             map[string]*partialFrame
	partBytes         int
}

type partialFrame struct {
	bufs      [][]byte
	bytes     int
	at        time.Time
	createdAt time.Time
}

func newConnection(cfg config, handle PayloadHandler) *connection {
	if cfg.now == nil {
		cfg.now = time.Now
	}
	ping := defaultPing
	if cfg.pingInterval > 0 {
		ping = cfg.pingInterval
	}
	return &connection{
		cfg:    cfg,
		handle: handle,
		quota:  botcodec.NewQuotaPause(cfg.now),
		ping:   ping,
		parts:  map[string]*partialFrame{},
	}
}

func (c *connection) clock() time.Time {
	if c.cfg.now != nil {
		return c.cfg.now()
	}
	return time.Now()
}

func (c *connection) logf(format string, args ...any) {
	if c.cfg.logf != nil {
		c.cfg.logf(format, args...)
	}
}

func (c *connection) waitDelay(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	if c.cfg.wait != nil {
		return c.cfg.wait(ctx, d)
	}
	return waitTimer(ctx, d)
}

func (c *connection) jitterRand() func(int64) int64 {
	if c.randInt64N != nil {
		return c.randInt64N
	}
	return rand.Int64N
}

// Run keeps the connection up until ctx ends. It returns nil on cancellation.
func (c *connection) Run(ctx context.Context) error {
	backoff := minBackoff
	for ctx.Err() == nil {
		if _, err := c.quota.Allow(); err != nil {
			if wait := c.quota.Remaining(); wait > 0 {
				c.logf("lark bot: connection paused: %v; reconnecting in %s", err, wait)
				if waitErr := c.waitDelay(ctx, wait); waitErr != nil {
					return nil
				}
				continue
			}
		}
		started := c.clock()
		retryAfter, err := c.runOnceWithWait(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if c.clock().Sub(started) > time.Minute {
			backoff = minBackoff
		}
		wait := c.reconnectWaitWithRetry(err, backoff, retryAfter)
		errMsg := ""
		if err != nil {
			errMsg = sanitizeURLsInText(err.Error())
		}
		c.logf("lark bot: connection ended: %s; reconnecting in %s", errMsg, wait)
		if waitErr := c.waitDelay(ctx, wait); waitErr != nil {
			return nil
		}
		backoff = min(backoff*2, maxBackoff)
	}
	return nil
}

func (c *connection) reconnectWait(err error, backoff time.Duration) time.Duration {
	return c.reconnectWaitWithRetry(err, backoff, 0)
}

func (c *connection) reconnectWaitWithRetry(err error, backoff, retryAfter time.Duration) time.Duration {
	if rem := c.quota.Remaining(); rem > 0 {
		return rem
	}
	c.mu.Lock()
	interval, nonce := c.reconnectInterval, c.reconnectNonce
	c.mu.Unlock()
	if errRetry := errorRetryAfter(err); errRetry > retryAfter {
		retryAfter = errRetry
	}
	return botcodec.WSReconnectDelay(backoff, interval, nonce, retryAfter, errorCode(err), c.jitterRand())
}

func (c *connection) runOnce(ctx context.Context) error {
	_, err := c.runOnceWithWait(ctx)
	return err
}

func (c *connection) runOnceWithWait(ctx context.Context) (time.Duration, error) {
	gen, err := c.quota.Allow()
	if err != nil {
		return 0, err
	}
	ectx, cancel := context.WithTimeout(ctx, endpointWait)
	endpoint, err := c.cfg.platform.Endpoint(ectx)
	cancel()
	if err != nil {
		if errorCode(err) == botcodec.CodeMonthlyQuotaExceeded {
			if resumeAt, opened := c.quota.RecordRefusal(); opened {
				c.logf("lark bot: monthly API quota exceeded (99991403); pausing reconnects until %s",
					resumeAt.UTC().Format(time.RFC3339))
			}
		}
		return 0, err
	}
	c.quota.RecordSuccess(gen)

	c.mu.Lock()
	c.applyReconnectPolicyLocked(endpoint.ClientConfig.ReconnectInterval, endpoint.ClientConfig.ReconnectNonce)
	c.mu.Unlock()

	u, err := validateEndpoint(c.cfg.domain, endpoint.URL)
	if err != nil {
		return 0, err
	}
	serviceID, _ := strconv.ParseInt(u.Query().Get("service_id"), 10, 32)

	dctx, dcancel := context.WithTimeout(ctx, handshakeWait)
	ws, closeWS, resp, err := c.dialWS(dctx, u.String())
	dcancel()
	if err != nil {
		var retryAfter time.Duration
		if resp != nil {
			retryAfter = botcodec.RetryWait(resp.Header, resp.StatusCode, 0, 0)
		}
		return retryAfter, sanitizeDialError(err, resp)
	}
	if closeWS != nil {
		defer closeWS()
	}

	return 0, c.serveConn(ctx, ws, int32(serviceID), endpoint.ClientConfig.PingInterval)
}

func (c *connection) dialWS(ctx context.Context, rawURL string) (wsTransport, func(), *http.Response, error) {
	if c.dial != nil {
		return c.dial(ctx, rawURL)
	}
	ws, resp, err := websocket.Dial(ctx, rawURL, &websocket.DialOptions{})
	if err != nil {
		return nil, nil, resp, err
	}
	ws.SetReadLimit(maxCombinedBytes)
	return ws, func() { _ = ws.CloseNow() }, resp, nil
}

type wsTransport interface {
	Read(context.Context) (websocket.MessageType, []byte, error)
	Write(context.Context, websocket.MessageType, []byte) error
}

func (c *connection) serveConn(ctx context.Context, ws wsTransport, serviceID int32, initialPing int) error {
	c.mu.Lock()
	clear(c.parts)
	c.partBytes = 0
	if c.cfg.pingInterval > 0 {
		c.ping = c.cfg.pingInterval
	} else {
		c.ping = defaultPing
	}
	c.setPingLocked(initialPing)
	c.mu.Unlock()

	cctx, stop := context.WithCancel(ctx)
	defer stop()

	pingChanged := make(chan struct{}, 1)
	notifyPingChanged := func() {
		select {
		case pingChanged <- struct{}{}:
		default:
		}
	}

	var writeMu sync.Mutex
	writeFrame := func(f *botcodec.Frame) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		wctx, wcancel := context.WithTimeout(cctx, 10*time.Second)
		defer wcancel()
		return ws.Write(wctx, websocket.MessageBinary, f.Marshal())
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			sentAt := time.Now()
			ping := &botcodec.Frame{
				Service: serviceID, Method: botcodec.FrameControl,
				Headers: []botcodec.Header{{Key: "type", Value: "ping"}},
			}
			if err := writeFrame(ping); err != nil {
				stop()
				return
			}
			c.sweep()
			if !waitNextPing(cctx, sentAt, time.Now, c.pingInterval, pingChanged) {
				return
			}
		}
	}()

	defer func() {
		stop()
		wg.Wait()
	}()

	for {
		pingEvery := c.pingInterval()
		rctx, rcancel := context.WithTimeout(cctx, 2*pingEvery+pongGrace)
		typ, data, err := ws.Read(rctx)
		rcancel()
		if err != nil {
			if cctx.Err() != nil && ctx.Err() == nil {
				return errors.New("pong timeout")
			}
			return err
		}
		if typ != websocket.MessageBinary {
			continue
		}
		f, err := botcodec.UnmarshalFrame(data)
		if err != nil {
			continue
		}
		switch f.Method {
		case botcodec.FrameControl:
			if f.Header("type") == "pong" && len(f.Payload) > 0 {
				var cfg struct {
					PingInterval      int `json:"PingInterval"`
					ReconnectInterval int `json:"ReconnectInterval"`
					ReconnectNonce    int `json:"ReconnectNonce"`
				}
				if json.Unmarshal(f.Payload, &cfg) == nil {
					c.mu.Lock()
					changed := c.setPingLocked(cfg.PingInterval)
					c.applyReconnectPolicyLocked(cfg.ReconnectInterval, cfg.ReconnectNonce)
					c.mu.Unlock()
					if changed {
						notifyPingChanged()
					}
				}
			}
		case botcodec.FrameData:
			if f.Header("type") != "event" && f.Header("type") != "card" {
				continue
			}
			payload := f.Payload
			if sum, ok := f.HeaderInt("sum"); ok && sum > 1 {
				seq, seqOK := f.HeaderInt("seq")
				if !seqOK {
					continue
				}
				assembled, complete := c.assemble(f.Header("message_id"), sum, seq, payload)
				if !complete {
					continue
				}
				payload = assembled
			}
			start := c.clock()
			data, handlerErr := c.handle(cctx, payload)
			c.answer(cctx, writeFrame, f, data, handlerErr, c.clock().Sub(start))
		}
	}
}

func (c *connection) pingInterval() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ping
}

func nextPingWait(sentAt, now time.Time, interval time.Duration) time.Duration {
	if interval <= 0 {
		return 0
	}
	elapsed := now.Sub(sentAt)
	if elapsed < 0 {
		return interval
	}
	if elapsed >= interval {
		return 0
	}
	return interval - elapsed
}

func waitNextPing(ctx context.Context, sentAt time.Time, now func() time.Time, interval func() time.Duration, changed <-chan struct{}) bool {
	if ctx.Err() != nil {
		return false
	}
	remain := nextPingWait(sentAt, now(), interval())
	if remain <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(remain)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			return ctx.Err() == nil
		case <-changed:
			remain = nextPingWait(sentAt, now(), interval())
			if remain <= 0 {
				return ctx.Err() == nil
			}
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(remain)
		}
	}
}

// answer writes the platform acknowledgement frame. A handler error is answered with code 500 so Feishu
// redelivers; only confirmed host handling gets code 200.
func (c *connection) answer(ctx context.Context, writeFrame func(*botcodec.Frame) error, f *botcodec.Frame, data []byte, handlerErr error, elapsed time.Duration) {
	code := 200
	if handlerErr != nil {
		code = 500
		c.logf("lark bot: event not confirmed: %v", handlerErr)
	}
	resp, _ := json.Marshal(struct {
		Code    int               `json:"code"`
		Headers map[string]string `json:"headers"`
		Data    []byte            `json:"data"`
	}{Code: code, Data: data})

	out := *f
	out.Headers = append(append([]botcodec.Header(nil), f.Headers...),
		botcodec.Header{Key: "biz_rt", Value: strconv.FormatInt(elapsed.Milliseconds(), 10)})
	out.Payload = resp
	if err := writeFrame(&out); err != nil && ctx.Err() == nil {
		c.logf("lark bot: write ack: %v", err)
	}
}

func (c *connection) setPingLocked(seconds int) bool {
	if c.cfg.pingInterval > 0 {
		changed := c.ping != c.cfg.pingInterval
		c.ping = c.cfg.pingInterval
		return changed
	}
	if seconds <= 0 {
		return false
	}
	if seconds < minPingSec {
		seconds = minPingSec
	} else if seconds > maxPingSec {
		seconds = maxPingSec
	}
	d := time.Duration(seconds) * time.Second
	if c.ping == d {
		return false
	}
	c.ping = d
	return true
}

func (c *connection) applyReconnectPolicyLocked(intervalSec, nonceSec int) {
	interval, nonce := botcodec.ClampWSReconnectPolicy(intervalSec, nonceSec)
	if interval > 0 {
		c.reconnectInterval = interval
		c.reconnectNonce = nonce
	} else if nonce > 0 {
		c.reconnectNonce = nonce
	}
}

func (c *connection) reconnectPolicy() (interval, nonce time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reconnectInterval, c.reconnectNonce
}

func errorCode(err error) int {
	var le *larkauth.Error
	if errors.As(err, &le) {
		return le.Code
	}
	var coded interface{ Code() int }
	if errors.As(err, &coded) {
		return coded.Code()
	}
	return 0
}

func errorRetryAfter(err error) time.Duration {
	var le *larkauth.Error
	if errors.As(err, &le) && le.RetryAfter > 0 {
		return le.RetryAfter
	}
	return 0
}

// sanitizeDialError strips credentials, query parameters and fragments from any frontier URL
// embedded in a WebSocket dial failure or handshake response headers while preserving scheme://host/path,
// HTTP status codes, underlying transport errors and errors.Is/errors.As semantics.
func sanitizeDialError(err error, resp *http.Response) error {
	if err == nil {
		return nil
	}
	cleaned := cleanErrorCause(err)
	if resp != nil {
		if status := sanitizeHandshakeHeader(resp.Header.Get("Handshake-Status")); status != "" {
			detail := status
			if msg := sanitizeHandshakeHeader(resp.Header.Get("Handshake-Msg")); msg != "" {
				detail = truncateUTF8Bytes(status+" "+msg, maxHandshakeHeaderBytes)
			}
			if errors.Is(cleaned, context.Canceled) || errors.Is(cleaned, context.DeadlineExceeded) {
				return fmt.Errorf("handshake: %s: %w", detail, cleaned)
			}
			return fmt.Errorf("handshake: %s", detail)
		}
	}
	if resp != nil && resp.StatusCode > 0 {
		code := strconv.Itoa(resp.StatusCode)
		msg := cleaned.Error()
		if !strings.Contains(msg, "HTTP "+code) && !strings.Contains(msg, "got "+code) {
			return fmt.Errorf("dial: HTTP %d: %w", resp.StatusCode, cleaned)
		}
	}
	return fmt.Errorf("dial: %w", cleaned)
}

func cleanErrorCause(err error) error {
	if err == nil {
		return nil
	}
	if ue, ok := err.(*url.Error); ok {
		return &url.Error{
			Op:  sanitizeURLsInText(ue.Op),
			URL: sanitizeURL(ue.URL),
			Err: cleanErrorCause(ue.Err),
		}
	}
	if u, ok := err.(interface{ Unwrap() error }); ok {
		origInner := u.Unwrap()
		cleanInner := cleanErrorCause(origInner)
		rawMsg := err.Error()
		cleanMsg := sanitizeURLsInText(rawMsg)
		if cleanInner == origInner && cleanMsg == rawMsg {
			return err
		}
		if origInner != nil {
			if origInnerMsg := origInner.Error(); origInnerMsg != "" {
				if idx := strings.Index(rawMsg, origInnerMsg); idx >= 0 {
					prefix := sanitizeURLsInText(rawMsg[:idx])
					suffix := sanitizeURLsInText(rawMsg[idx+len(origInnerMsg):])
					return fmt.Errorf("%s%w%s", prefix, cleanInner, suffix)
				}
			}
		}
		if cleanInner != nil {
			return fmt.Errorf("%s: %w", cleanMsg, cleanInner)
		}
		return errors.New(cleanMsg)
	}
	if u, ok := err.(interface{ Unwrap() []error }); ok {
		origCauses := u.Unwrap()
		changed := false
		cleanCauses := make([]error, len(origCauses))
		for i, c := range origCauses {
			cleanCauses[i] = cleanErrorCause(c)
			if cleanCauses[i] != c {
				changed = true
			}
		}
		rawMsg := err.Error()
		cleanMsg := sanitizeURLsInText(rawMsg)
		if !changed && cleanMsg == rawMsg {
			return err
		}
		return errors.Join(cleanCauses...)
	}
	rawMsg := err.Error()
	cleanMsg := sanitizeURLsInText(rawMsg)
	if cleanMsg == rawMsg {
		return err
	}
	return errors.New(cleanMsg)
}

func sanitizeURL(raw string) string {
	if raw == "" {
		return ""
	}
	if u, err := url.Parse(raw); err == nil && u.Opaque == "" {
		clean := url.URL{
			Scheme:  u.Scheme,
			Host:    u.Host,
			Path:    u.Path,
			RawPath: u.RawPath,
		}
		return clean.String()
	}
	s := raw
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	if u, err := url.Parse(s); err == nil && u.Opaque == "" {
		clean := url.URL{
			Scheme:  u.Scheme,
			Host:    u.Host,
			Path:    u.Path,
			RawPath: u.RawPath,
		}
		return clean.String()
	}
	if idx := strings.Index(s, "://"); idx >= 0 {
		prefix := s[:idx+3]
		rest := s[idx+3:]
		authority, path := rest, ""
		if slash := strings.IndexByte(rest, '/'); slash >= 0 {
			authority, path = rest[:slash], rest[slash:]
		}
		if at := strings.LastIndexByte(authority, '@'); at >= 0 {
			authority = authority[at+1:]
		}
		return prefix + authority + path
	}
	return s
}

func matchURLScheme(s string) int {
	for _, prefix := range [...]string{"https://", "http://", "wss://", "ws://"} {
		if len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix) {
			return len(prefix)
		}
	}
	return 0
}

func isASCIIAlphaNum(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}

func sanitizeURLsInText(s string) string {
	if !strings.Contains(s, "://") {
		return s
	}
	var b strings.Builder
	wrote := false
	last := 0
	for i := 0; i < len(s); {
		if i > 0 && isASCIIAlphaNum(s[i-1]) {
			i++
			continue
		}
		schemeLen := matchURLScheme(s[i:])
		if schemeLen == 0 {
			i++
			continue
		}
		end := i + schemeLen
		for end < len(s) {
			r, size := utf8.DecodeRuneInString(s[end:])
			if r <= ' ' || unicode.IsSpace(r) || unicode.IsControl(r) ||
				r == '"' || r == '\'' || r == '<' || r == '>' || r == '`' {
				break
			}
			end += size
		}
		quoted := i > 0 && end < len(s) &&
			((s[i-1] == '"' && s[end] == '"') ||
				(s[i-1] == '\'' && s[end] == '\'') ||
				(s[i-1] == '<' && s[end] == '>') ||
				(s[i-1] == '`' && s[end] == '`'))
		rawEnd := end
		if !quoted {
		trimLoop:
			for rawEnd > i+schemeLen {
				switch s[rawEnd-1] {
				case '.', ',', ';', ':':
					rawEnd--
				case ')':
					if strings.Count(s[i:rawEnd], ")") > strings.Count(s[i:rawEnd], "(") {
						rawEnd--
					} else {
						break trimLoop
					}
				case ']':
					if strings.Count(s[i:rawEnd], "]") > strings.Count(s[i:rawEnd], "[") {
						rawEnd--
					} else {
						break trimLoop
					}
				default:
					break trimLoop
				}
			}
		}
		raw := s[i:rawEnd]
		clean := sanitizeURL(raw)
		if clean != raw {
			if !wrote {
				b.Grow(len(s))
				wrote = true
			}
			b.WriteString(s[last:i])
			b.WriteString(clean)
			last = rawEnd
		}
		i = rawEnd
	}
	if !wrote {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

func sanitizeHandshakeHeader(v string) string {
	if v == "" {
		return ""
	}
	s := stripQueryTokens(sanitizeURLsInText(v))
	var b strings.Builder
	b.Grow(min(len(s), maxHandshakeHeaderBytes))
	pendingSpace := false
	for _, r := range s {
		if r == '\r' || r == '\n' || r == '\t' || unicode.IsSpace(r) {
			if b.Len() > 0 {
				pendingSpace = true
			}
			continue
		}
		if unicode.IsControl(r) {
			continue
		}
		if pendingSpace {
			b.WriteByte(' ')
			pendingSpace = false
		}
		b.WriteRune(r)
	}
	return truncateUTF8Bytes(b.String(), maxHandshakeHeaderBytes)
}

func stripQueryTokens(s string) string {
	if !strings.ContainsRune(s, '?') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == '?' && i+1 < len(s) {
			next, _ := utf8.DecodeRuneInString(s[i+1:])
			if next > ' ' && !unicode.IsSpace(next) && !unicode.IsControl(next) &&
				next != '"' && next != '\'' && next != '<' && next != '>' && next != '`' {
				i++
				for i < len(s) {
					r, size := utf8.DecodeRuneInString(s[i:])
					if r <= ' ' || unicode.IsSpace(r) || unicode.IsControl(r) ||
						r == '"' || r == '\'' || r == '<' || r == '>' || r == '`' {
						break
					}
					i += size
				}
				continue
			}
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		b.WriteRune(r)
		i += size
	}
	return b.String()
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// validateEndpoint ensures the WebSocket URL stays on the app's API origin: https requires wss and a host
// inside the platform's cloud suffix; http test origins require the same host.
func validateEndpoint(apiDomain, rawURL string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "wss" && u.Scheme != "ws") || u.Hostname() == "" {
		return nil, errors.New("invalid long-connection endpoint url")
	}
	api, err := url.Parse(strings.TrimSpace(apiDomain))
	if err != nil || api.Hostname() == "" {
		return nil, errors.New("invalid api domain")
	}
	wsHost := strings.ToLower(u.Hostname())
	apiHost := strings.ToLower(api.Hostname())
	if api.Scheme == "https" {
		if u.Scheme != "wss" {
			return nil, errors.New("refusing plaintext ws endpoint from https origin")
		}
		if !hostAllowed(wsHost, apiHost) {
			return nil, errors.New("endpoint host outside the api origin")
		}
		return u, nil
	}
	if wsHost != apiHost {
		return nil, errors.New("cross-host endpoint for an http origin")
	}
	return u, nil
}

func hostAllowed(wsHost, apiHost string) bool {
	if apiHost == "open.feishu.cn" || apiHost == "open.larksuite.com" {
		cloud := strings.TrimPrefix(apiHost, "open.")
		return wsHost == cloud || strings.HasSuffix(wsHost, "."+cloud)
	}
	return wsHost == apiHost || strings.HasSuffix(wsHost, "."+apiHost)
}

// assemble collects one split message and returns the payload once every part arrived.
func (c *connection) assemble(id string, sum, seq int, part []byte) ([]byte, bool) {
	if id == "" || sum < 2 || sum > maxParts || seq < 0 || seq >= sum {
		return nil, false
	}
	now := c.clock()
	c.mu.Lock()
	defer c.mu.Unlock()

	if p := c.parts[id]; p != nil && now.Sub(p.createdAt) > partialMaxAge {
		c.dropLocked(id)
	}
	for other, p := range c.parts {
		if other != id && (now.Sub(p.at) > partialTTL || now.Sub(p.createdAt) > partialMaxAge) {
			c.dropLocked(other)
		}
	}
	if part == nil {
		part = []byte{}
	}
	p := c.parts[id]
	messageBytes := len(part)
	if p != nil && len(p.bufs) == sum {
		messageBytes = p.bytes - len(p.bufs[seq]) + len(part)
	}
	total := c.partBytes + messageBytes
	if p == nil {
		total += len(id)
	} else {
		total -= p.bytes
	}
	if messageBytes > maxCombinedBytes || total > maxPartialTotalBytes {
		c.dropLocked(id)
		return nil, false
	}
	if p == nil {
		if len(c.parts) >= maxPartialMessages {
			return nil, false
		}
		p = &partialFrame{bufs: make([][]byte, sum), createdAt: now}
		c.parts[id] = p
	} else if len(p.bufs) != sum {
		p.bufs = make([][]byte, sum)
	}
	p.bufs[seq] = append([]byte{}, part...)
	p.bytes = messageBytes
	p.at = now
	c.partBytes = total

	for _, b := range p.bufs {
		if b == nil {
			return nil, false
		}
	}
	combined := make([]byte, 0, p.bytes)
	for _, b := range p.bufs {
		combined = append(combined, b...)
	}
	c.dropLocked(id)
	return combined, true
}

func (c *connection) dropLocked(id string) {
	if p := c.parts[id]; p != nil {
		c.partBytes -= p.bytes + len(id)
		delete(c.parts, id)
	}
}

func (c *connection) sweep() {
	now := c.clock()
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, p := range c.parts {
		if now.Sub(p.at) > partialTTL || now.Sub(p.createdAt) > partialMaxAge {
			c.dropLocked(id)
		}
	}
}
