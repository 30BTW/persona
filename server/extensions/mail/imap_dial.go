package mail

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"mime"
	"net"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-message/charset"
)

const (
	// defaultIMAPReadBudget caps the bytes one server response exchange may
	// deliver to the decoder. go-imap buffers quoted strings and other response
	// fields without a length limit, so a per-exchange read budget bounds memory
	// even when the server ignores requested section limits. 128 MiB covers the
	// 50 MiB single-message cap (MaxMessageBytes), large ENVELOPE recipient
	// header overhead, and streaming multi-attachment messages where a legitimate
	// 25 MiB attachment is read from a body larger than the old 64 MiB budget.
	// A response that still exceeds it aborts and discards the connection.
	defaultIMAPReadBudget = 128 << 20
	// responseBudgetMarker identifies a read budget abort after go-imap
	// flattens decoder errors into response text.
	responseBudgetMarker = "imap response exceeded byte budget"
)

// DialOption configures DialIMAP.
type DialOption func(*dialConfig)

type dialConfig struct {
	readBudget int64
}

// WithReadBudget sets the cumulative bytes one server response exchange may
// deliver before the connection is aborted. Non-positive values keep the default.
func WithReadBudget(limit int64) DialOption {
	return func(c *dialConfig) {
		if limit > 0 {
			c.readBudget = limit
		}
	}
}

// readBudgetConn counts bytes read from the server for one command exchange.
// The transport wrapper only accumulates reads and latches an over-budget
// abort; the upper-layer budgetResetConn resets the exchange when a real IMAP
// command is written, so TLS internal writes (handshake, alerts, close_notify)
// can never clear or restart the count.
type readBudgetConn struct {
	net.Conn
	limit int64
	used  atomic.Int64
	over  atomic.Bool
}

func newReadBudgetConn(conn net.Conn, limit int64) *readBudgetConn {
	if limit <= 0 {
		limit = defaultIMAPReadBudget
	}
	return &readBudgetConn{Conn: conn, limit: limit}
}

func (c *readBudgetConn) budgetError() error {
	return fmt.Errorf("%w: read %d bytes, limit %d", ErrResponseTooLarge, c.used.Load(), c.limit)
}

func (c *readBudgetConn) resetExchange() {
	if !c.over.Load() {
		c.used.Store(0)
	}
}

func (c *readBudgetConn) Read(p []byte) (int, error) {
	if c.over.Load() {
		return 0, c.budgetError()
	}
	n, err := c.Conn.Read(p)
	if n > 0 {
		if total := c.used.Add(int64(n)); total > c.limit {
			c.over.Store(true)
			return 0, c.budgetError()
		}
	}
	return n, err
}

func (c *readBudgetConn) Write(p []byte) (int, error) {
	if c.over.Load() {
		return 0, c.budgetError()
	}
	return c.Conn.Write(p)
}

// budgetResetConn sits above the transport (and above TLS for STARTTLS) so
// only an actual IMAP command write starts a new read-budget exchange.
type budgetResetConn struct {
	net.Conn
	budget *readBudgetConn
}

func newBudgetResetConn(conn net.Conn, budget *readBudgetConn) net.Conn {
	if budget == nil {
		return conn
	}
	return &budgetResetConn{Conn: conn, budget: budget}
}

func (c *budgetResetConn) Write(p []byte) (int, error) {
	c.budget.resetExchange()
	return c.Conn.Write(p)
}

func isResponseBudgetError(err error) bool {
	return err != nil && strings.Contains(err.Error(), responseBudgetMarker)
}

func isResponseBudgetFailure(err error) bool {
	var tooLarge *ResponseTooLargeError
	return errors.As(err, &tooLarge) || isResponseBudgetError(err)
}

func normalizeResponseBudgetError(err error) error {
	if isResponseBudgetFailure(err) {
		return &ResponseTooLargeError{}
	}
	return err
}

// DialIMAP authenticates after the greeting. dial opens the TCP stream
// directly or through the account's configured proxy. TLS stays end to end.
func DialIMAP(ctx context.Context, a *MailAccount, dial func(context.Context, string) (net.Conn, error), authorize func() (string, error), rejected func(*MailAccount, error) error, opts ...DialOption) (*imapclient.Client, error) {
	host := strings.TrimSuffix(strings.TrimPrefix(a.IMAPHost, "["), "]")
	return dialIMAP(ctx, a, dial, authorize, rejected, &tls.Config{ServerName: host}, opts...)
}

func dialIMAP(ctx context.Context, a *MailAccount, dial func(context.Context, string) (net.Conn, error), authorize func() (string, error), rejected func(*MailAccount, error) error, tlsConfig *tls.Config, dialOpts ...DialOption) (*imapclient.Client, error) {
	sec := IMAPSecurity(a)
	switch sec {
	case "tls", "starttls", "none":
	default:
		return nil, fmt.Errorf("mail: unknown imap security %q", sec)
	}
	host := strings.TrimSuffix(strings.TrimPrefix(a.IMAPHost, "["), "]")
	addr := net.JoinHostPort(host, strconv.Itoa(a.IMAPPort))
	opts := &imapclient.Options{TLSConfig: tlsConfig, WordDecoder: mailWordDecoder()}
	cfg := dialConfig{readBudget: defaultIMAPReadBudget}
	for _, opt := range dialOpts {
		if opt != nil {
			opt(&cfg)
		}
	}
	dialCtx, cancel := context.WithTimeout(ctx, NetworkTimeout)
	defer cancel()
	raw, err := dial(dialCtx, addr)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(dialCtx, func() { raw.Close() })
	obs := &searchResponseObserver{}
	var c *imapclient.Client
	var budgeted *readBudgetConn
	switch sec {
	case "tls":
		// Implicit TLS: count only decoded plaintext bytes above TLS. The raw
		// transport stays unwrapped so TLS handshake, record framing and
		// renegotiation bytes are not charged to the response budget.
		tc := tls.Client(raw, opts.TLSConfig)
		if err = tc.HandshakeContext(dialCtx); err == nil {
			budgeted = newReadBudgetConn(tc, cfg.readBudget)
			base := &fastCloseTLSConn{Conn: budgeted, raw: raw}
			c = imapclient.New(newBudgetResetConn(obs.wrap(base), budgeted), opts)
		}
	case "starttls":
		// STARTTLS keeps the budget on the transport below TLS so bytes read
		// before the upgrade (greeting, STARTTLS reply) and handshake traffic
		// share the same per-exchange read budget. The greeting and upgrade
		// reply are read here instead of imapclient.NewStartTLS, which can
		// block forever when the OK line ends at EOF or exceeds the budget
		// after completing its command.
		c, budgeted, err = startTLSClient(raw, opts, cfg.readBudget, dialCtx, obs)
	case "none":
		budgeted = newReadBudgetConn(raw, cfg.readBudget)
		c = imapclient.New(newBudgetResetConn(obs.wrap(budgeted), budgeted), opts)
	default:
		err = fmt.Errorf("mail: unknown imap security %q", sec)
	}
	if err != nil {
		raw.Close()
		if !stop() {
			return nil, dialCtx.Err()
		}
		return nil, normalizeResponseBudgetError(err)
	}
	// NetEase (163/126) rejects logins from clients that do not identify
	// themselves, so send ID before authenticating. Servers without the ID
	// extension answer BAD; that is harmless here.
	caps := c.Caps()
	if budgeted != nil && budgeted.over.Load() {
		stopped := stop()
		c.Close()
		if !stopped {
			return nil, dialCtx.Err()
		}
		return nil, &ResponseTooLargeError{}
	}
	if caps.Has(imap.CapID) {
		sendClientID(c)
	}
	// Resolve credentials after the greeting, immediately before LOGIN.
	token, err := authorize()
	if err == nil {
		err = loginIMAP(c, a, token, rejected)
	}
	if err != nil {
		stopped := stop()
		c.Close()
		if !stopped {
			return nil, dialCtx.Err()
		}
		if budgeted != nil && budgeted.over.Load() {
			return nil, &ResponseTooLargeError{}
		}
		return nil, normalizeResponseBudgetError(err)
	}
	if !stop() {
		c.Close()
		return nil, dialCtx.Err()
	}
	registerSearchObserver(c, obs)
	return c, nil
}

const (
	maxStartTLSLineBytes   = 64 << 10
	startTLSReplayGreeting = "* OK ready\r\n"
)

// startTLSRefusal marks a plaintext STARTTLS upgrade refusal so it is not
// mistaken for a rejected login credential by LoginRefused.
type startTLSRefusal struct{ error }

func (e startTLSRefusal) Unwrap() error { return e.error }

// startTLSClient performs the greeting, STARTTLS command, tagged reply check
// and TLS upgrade directly so a truncated or over-budget upgrade reply always
// returns an error instead of blocking the client on a lost upgrade signal.
// Only a minimal unauthenticated greeting is replayed after the upgrade so the
// client re-queries capabilities over TLS instead of trusting pre-TLS data.
func startTLSClient(raw net.Conn, opts *imapclient.Options, limit int64, ctx context.Context, obs *searchResponseObserver) (*imapclient.Client, *readBudgetConn, error) {
	budgeted := newReadBudgetConn(raw, limit)
	br := bufio.NewReader(budgeted)
	greeting, err := readStartTLSLine(br)
	if err != nil {
		return nil, budgeted, err
	}
	kind, status, text, ok := parseStartTLSPrefix(greeting)
	if !ok || kind != "*" {
		return nil, budgeted, fmt.Errorf("mail: unexpected IMAP greeting %q", strings.TrimSpace(greeting))
	}
	switch strings.ToUpper(status) {
	case "OK":
	case "PREAUTH":
		return nil, budgeted, fmt.Errorf("imapclient: server sent PREAUTH on unencrypted connection")
	case "NO", "BAD":
		code, msg := parseStartTLSResponseCode(text)
		return nil, budgeted, startTLSRefusal{&imap.Error{Type: imap.StatusResponseType(strings.ToUpper(status)), Code: code, Text: msg}}
	default:
		return nil, budgeted, fmt.Errorf("mail: unexpected IMAP greeting %q", strings.TrimSpace(greeting))
	}
	if br.Buffered() > 0 {
		return nil, budgeted, errors.New("mail: unexpected buffered data after greeting")
	}
	const tag = "A1"
	budgeted.resetExchange()
	if _, err := budgeted.Write([]byte(tag + " STARTTLS\r\n")); err != nil {
		return nil, budgeted, err
	}
	for {
		line, err := readStartTLSLine(br)
		if err != nil {
			return nil, budgeted, err
		}
		kind, status, text, ok := parseStartTLSPrefix(line)
		if !ok {
			return nil, budgeted, fmt.Errorf("mail: malformed STARTTLS response %q", strings.TrimSpace(line))
		}
		if kind == "*" {
			switch strings.ToUpper(status) {
			case "BYE":
				return nil, budgeted, startTLSRefusal{&imap.Error{Type: imap.StatusResponseTypeBye, Text: strings.TrimSpace(text)}}
			case "CAPABILITY", "OK":
				continue
			case "NO", "BAD":
				code, msg := parseStartTLSResponseCode(text)
				return nil, budgeted, startTLSRefusal{&imap.Error{Type: imap.StatusResponseType(strings.ToUpper(status)), Code: code, Text: msg}}
			default:
				return nil, budgeted, fmt.Errorf("mail: unexpected STARTTLS untagged response %q", status)
			}
		}
		if kind != tag {
			return nil, budgeted, fmt.Errorf("mail: unexpected STARTTLS response tag %q", kind)
		}
		switch strings.ToUpper(status) {
		case "OK":
			if br.Buffered() > 0 {
				return nil, budgeted, errors.New("mail: unexpected buffered data after STARTTLS")
			}
			goto upgraded
		case "NO", "BAD":
			code, msg := parseStartTLSResponseCode(text)
			return nil, budgeted, startTLSRefusal{&imap.Error{Type: imap.StatusResponseType(strings.ToUpper(status)), Code: code, Text: msg}}
		default:
			return nil, budgeted, fmt.Errorf("mail: unexpected STARTTLS status %q", status)
		}
	}
upgraded:
	tc := tls.Client(budgeted, opts.TLSConfig)
	if err := tc.HandshakeContext(ctx); err != nil {
		return nil, budgeted, err
	}
	var conn net.Conn = &fastCloseTLSConn{Conn: tc, raw: raw}
	if obs != nil {
		conn = obs.wrap(conn)
	}
	conn = newBudgetResetConn(conn, budgeted)
	return imapclient.New(&prefixConn{Conn: conn, prefix: []byte(startTLSReplayGreeting)}, opts), budgeted, nil
}

func parseStartTLSPrefix(line string) (kind, token, text string, ok bool) {
	body, ok := strings.CutSuffix(line, "\r\n")
	if !ok || body == "" {
		return "", "", "", false
	}
	if strings.HasPrefix(body, "* ") {
		token, text, ok = parseStartTLSAtomAndRest(body[2:])
		return "*", token, text, ok
	}
	if body == "+" || strings.HasPrefix(body, "+ ") {
		return "+", "", strings.TrimPrefix(body, "+"), true
	}
	i := strings.IndexByte(body, ' ')
	if i <= 0 {
		return "", "", "", false
	}
	token, text, ok = parseStartTLSAtomAndRest(body[i+1:])
	return body[:i], token, text, ok
}

func parseStartTLSAtomAndRest(s string) (token, text string, ok bool) {
	if s == "" {
		return "", "", false
	}
	i := 0
	for i < len(s) && isStartTLSAtomByte(s[i]) {
		i++
	}
	if i == 0 {
		return "", "", false
	}
	token = s[:i]
	if i == len(s) {
		return token, "", true
	}
	if s[i] != ' ' {
		return "", "", false
	}
	return token, s[i+1:], true
}

func isStartTLSAtomByte(b byte) bool {
	switch b {
	case '(', ')', '{', ' ', '%', '*', '"', '\\', ']', '\t':
		return false
	}
	return b >= 0x20 && b != 0x7f
}

func parseStartTLSResponseCode(text string) (imap.ResponseCode, string) {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "[") {
		return "", text
	}
	end := strings.IndexByte(text, ']')
	if end < 0 {
		return "", text
	}
	code := strings.TrimSpace(text[1:end])
	if sp := strings.IndexByte(code, ' '); sp >= 0 {
		code = code[:sp]
	}
	return imap.ResponseCode(code), strings.TrimSpace(text[end+1:])
}

func readStartTLSLine(br *bufio.Reader) (string, error) {
	var line []byte
	for {
		chunk, err := br.ReadSlice('\n')
		line = append(line, chunk...)
		if len(line) > maxStartTLSLineBytes {
			return "", fmt.Errorf("%w: STARTTLS reply line too long", ErrResponseTooLarge)
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil {
			return "", err
		}
		if len(line) < 2 || line[len(line)-2] != '\r' {
			return "", errors.New("mail: malformed STARTTLS line ending")
		}
		for _, b := range line[:len(line)-2] {
			if b == '\r' || b == '\n' || b == 0 || b == 0x7f || (b < 0x20 && b != '\t') {
				return "", errors.New("mail: malformed STARTTLS line")
			}
		}
		return string(line), nil
	}
}

// prefixConn replays the already-read plaintext greeting ahead of the TLS
// stream so the IMAP client sees a normal connection after the upgrade.
type prefixConn struct {
	net.Conn
	prefix []byte
}

func (c *prefixConn) Read(p []byte) (int, error) {
	if len(c.prefix) > 0 {
		n := copy(p, c.prefix)
		c.prefix = c.prefix[n:]
		return n, nil
	}
	return c.Conn.Read(p)
}

// fastCloseTLSConn closes the underlying transport immediately on Close so
// aborting a stalled or oversized TLS IMAP stream never blocks up to 5s in
// tls.Conn.closeNotify() or returns a closeNotify error that causes go-imap's
// Client.Close() to skip waiting for <-c.Closed().
type fastCloseTLSConn struct {
	net.Conn
	raw net.Conn
}

func (c *fastCloseTLSConn) Close() error {
	return c.raw.Close()
}

// sendClientID announces the client to the server (RFC 2971), best effort.
func sendClientID(c *imapclient.Client) {
	data := &imap.IDData{Name: "Persona", Version: "1.0", Vendor: "Persona"}
	cmd := c.ID(data)
	_, _ = cmd.Wait()
}

func IMAPSecurity(a *MailAccount) string {
	if a.IMAPSecurity != "" {
		return a.IMAPSecurity
	}
	switch a.IMAPPort {
	case 993:
		return "tls"
	case 143:
		return "starttls"
	default:
		return "none"
	}
}

// mailWordDecoder decodes RFC 2047 encoded words in IMAP envelope fields with
// the full charset set registered by go-message/charset.
func mailWordDecoder() *mime.WordDecoder {
	return &mime.WordDecoder{CharsetReader: charset.Reader}
}

// loginIMAP authenticates an IMAP client with the account's credentials (token for OAuth accounts).
func loginIMAP(c *imapclient.Client, a *MailAccount, token string, rejected func(*MailAccount, error) error) error {
	switch a.Auth {
	case AuthOAuth2:
		if err := c.Authenticate(NewXOAUTH2Client(a.Username, token)); err != nil {
			return fmt.Errorf("imap: XOAUTH2: %w", LoginError(a, token, err))
		}
		return nil
	case "", AuthPassword:
		if err := c.Login(a.Username, a.Password).Wait(); err != nil {
			err = LoginError(a, token, err)
			if rejected != nil {
				return rejected(a, err)
			}
			return fmt.Errorf("imap: login: %w", err)
		}
		return nil
	default:
		return fmt.Errorf("mail: unsupported auth %q", a.Auth)
	}
}
