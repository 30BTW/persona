package mail

import (
	"context"
	"crypto/tls"
	"net"
	"net/url"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

// dialIMAP opens and authenticates a fresh IMAP connection.
func (s *Service) dialIMAP(ctx context.Context, a *MailAccount) (*imapclient.Client, error) {
	if s.imapDial != nil {
		return s.imapDial(a)
	}
	return dialAndLoginContext(ctx, a, func() (string, error) { return s.oauthToken(ctx, a) }, s.proxyFor(a))
}

func dialAndLogin(a *MailAccount, token string, proxy *url.URL) (*imapclient.Client, error) {
	return dialAndLoginContext(context.Background(), a, func() (string, error) { return token, nil }, proxy)
}

func dialAndLoginContext(ctx context.Context, a *MailAccount, authorize func() (string, error), proxy *url.URL) (*imapclient.Client, error) {
	addr := serverAddr(a.IMAPHost, a.IMAPPort)
	opts := &imapclient.Options{
		TLSConfig:   &tls.Config{ServerName: a.IMAPHost},
		WordDecoder: mailWordDecoder(),
	}
	dialCtx, cancel := context.WithTimeout(ctx, networkTimeout)
	defer cancel()
	var (
		c    *imapclient.Client
		conn net.Conn
		err  error
		stop func() bool
	)
	switch imapSecurity(a) {
	case "tls":
		conn, err = dialTLS(dialCtx, proxy, addr, a.IMAPHost)
		if err == nil {
			stop = context.AfterFunc(dialCtx, func() { conn.Close() })
			c = imapclient.New(conn, opts)
		}
	case "starttls":
		conn, err = dialTCP(dialCtx, proxy, addr)
		if err == nil {
			stop = context.AfterFunc(dialCtx, func() { conn.Close() })
			c, err = imapclient.NewStartTLS(conn, opts)
		}
	default:
		conn, err = dialTCP(dialCtx, proxy, addr)
		if err == nil {
			stop = context.AfterFunc(dialCtx, func() { conn.Close() })
			c = imapclient.New(conn, opts)
		}
	}
	if err != nil {
		if stop != nil && !stop() {
			return nil, dialCtx.Err()
		}
		return nil, err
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
		err = loginIMAP(c, a, token)
	}
	if err != nil {
		stopped := stop()
		c.Close()
		if !stopped {
			return nil, dialCtx.Err()
		}
		return nil, err
	}
	if !stop() {
		c.Close()
		return nil, dialCtx.Err()
	}
	return c, nil
}

// sendClientID announces the client to the server (RFC 2971), best effort.
func sendClientID(c *imapclient.Client) {
	data := &imap.IDData{Name: "Persona", Version: "1.0", Vendor: "Persona"}
	cmd := c.ID(data)
	_, _ = cmd.Wait()
}

func imapSecurity(a *MailAccount) string {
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

var netDialer = net.Dialer{Timeout: networkTimeout}
