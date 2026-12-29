package mail

import (
	"context"
	"crypto/tls"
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
	// even when the server ignores requested section limits. It is above
	// MaxMessageBytes so every legitimate single response fits.
	defaultIMAPReadBudget = 64 << 20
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

// readBudgetConn counts bytes read from the server between client writes. A
// client write starts a new command exchange and resets the count; reads in one
// exchange stop once the budget is exhausted.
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
	c.used.Store(0)
	c.over.Store(false)
	return c.Conn.Write(p)
}

func isResponseBudgetError(err error) bool {
	return err != nil && strings.Contains(err.Error(), responseBudgetMarker)
}

func normalizeResponseBudgetError(err error) error {
	if isResponseBudgetError(err) {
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
	raw = newReadBudgetConn(raw, cfg.readBudget)
	stop := context.AfterFunc(dialCtx, func() { raw.Close() })
	var c *imapclient.Client
	switch sec {
	case "tls":
		tc := tls.Client(raw, opts.TLSConfig)
		if err = tc.HandshakeContext(dialCtx); err == nil {
			// Count decoded bytes above TLS so TLS record overhead and any
			// renegotiation traffic do not shift the response budget.
			c = imapclient.New(&fastCloseTLSConn{Conn: newReadBudgetConn(tc, cfg.readBudget), raw: raw}, opts)
		}
	case "starttls":
		c, err = imapclient.NewStartTLS(raw, opts)
	case "none":
		c = imapclient.New(raw, opts)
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
	if c.Caps().Has(imap.CapID) {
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
		return nil, normalizeResponseBudgetError(err)
	}
	if !stop() {
		c.Close()
		return nil, dialCtx.Err()
	}
	return c, nil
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
