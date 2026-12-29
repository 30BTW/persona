package telegram

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	gotddcs "github.com/gotd/td/telegram/dcs"
)

const maxProxyHeaderBytes = 64 << 10

var errProxyResponseTooLarge = errors.New("CONNECT response headers too large")

// resolver is how the client reaches Telegram's data centers. gotd dials them with a bare net.Dialer, which never
// reads HTTPS_PROXY / ALL_PROXY: on a hub that only gets out through a proxy every login timed out. When the
// environment names a proxy for https://<data center>, the connection goes through an HTTP CONNECT tunnel to it;
// otherwise it is dialed directly, as before. failed hears a dial the proxy failed: gotd retries it until its
// context ends without saying why, so the caller says it instead (#283).
func resolver(failed func(error)) gotddcs.Resolver {
	dial := proxyDial(proxyFromEnvironment)
	return gotddcs.Plain(gotddcs.PlainOptions{Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := dial(ctx, network, addr)
		var pe proxyError
		if errors.As(err, &pe) && ctx.Err() == nil {
			failed(err)
		}
		return c, err
	}})
}

// proxyFromEnvironment is the proxy for a request as the environment says (a variable: tests set it, since
// http.ProxyFromEnvironment reads the environment once per process).
var proxyFromEnvironment = http.ProxyFromEnvironment

// proxyDial dials addr through the proxy proxyOf names for https://addr (nil: directly).
func proxyDial(proxyOf func(*http.Request) (*url.URL, error)) gotddcs.DialFunc {
	d := net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		p, err := proxyOf(&http.Request{URL: &url.URL{Scheme: "https", Host: addr}})
		if err != nil {
			// proxyOf errors (such as http.ProxyFromEnvironment) may echo the raw
			// proxy URL including credentials, so never forward the raw message.
			return nil, proxyError{errors.New("invalid proxy configuration")}
		}
		if p == nil {
			return d.DialContext(ctx, network, addr)
		}
		if p.Scheme != "http" && p.Scheme != "" {
			target := sanitizeInline(p.Host)
			if target == "" {
				target = "<empty>"
			}
			return nil, proxyError{fmt.Errorf("proxy %s://%s: only http:// proxies are supported", sanitizeInline(p.Scheme), target)}
		}
		if strings.TrimSpace(p.Hostname()) == "" {
			return nil, proxyError{errors.New("proxy host is empty")}
		}
		c, err := connectTunnel(ctx, &d, p, addr)
		if err != nil {
			return nil, proxyError{err}
		}
		return c, nil
	}
}

// proxyError is a dial that failed because of the proxy (its setting, or the proxy itself), not the data center.
type proxyError struct{ error }

func (e proxyError) Unwrap() error { return e.error }

// cappedReader limits reads during the HTTP CONNECT response header phase so a
// broken or hostile proxy cannot trigger unbounded header allocation.
type cappedReader struct {
	r    io.Reader
	left int
}

func (c *cappedReader) Read(p []byte) (int, error) {
	if c.left <= 0 {
		return 0, errProxyResponseTooLarge
	}
	if len(p) > c.left {
		p = p[:c.left]
	}
	n, err := c.r.Read(p)
	c.left -= n
	return n, err
}

// connectTunnel opens a CONNECT tunnel to addr through the HTTP proxy p.
func connectTunnel(ctx context.Context, d *net.Dialer, p *url.URL, addr string) (net.Conn, error) {
	if addr == "" || strings.ContainsFunc(addr, func(r rune) bool { return r <= 0x20 || r >= 0x7f }) {
		return nil, fmt.Errorf("invalid CONNECT target %q", sanitizeInline(addr))
	}
	if p == nil || strings.TrimSpace(p.Hostname()) == "" {
		return nil, errors.New("proxy host is empty")
	}
	host := p.Host
	if p.Port() == "" {
		host = net.JoinHostPort(p.Hostname(), "80")
	}
	dialer := net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	if d != nil {
		dialer = *d
		if dialer.Timeout == 0 {
			dialer.Timeout = 30 * time.Second
		}
	}
	c, err := dialer.DialContext(ctx, "tcp", host)
	if err != nil {
		return nil, fmt.Errorf("proxy %s: %w", sanitizeInline(host), err)
	}
	return connectTunnelOnConn(ctx, c, host, p, addr, dialer.Timeout)
}

func connectTunnelOnConn(ctx context.Context, c net.Conn, host string, p *url.URL, addr string, timeout time.Duration) (net.Conn, error) {
	safeHost := sanitizeInline(host)
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	deadline := time.Now().Add(timeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	// Set the handshake deadline before registering AfterFunc so an immediate
	// or concurrent cancellation deadline cannot be overwritten by a future
	// handshake deadline.
	_ = c.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = c.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	if err := ctx.Err(); err != nil {
		c.Close()
		return nil, fmt.Errorf("proxy %s: %w", safeHost, err)
	}
	req := "CONNECT " + addr + " HTTP/1.1\r\nHost: " + addr + "\r\n"
	if u := p.User; u != nil {
		pw, _ := u.Password()
		req += "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(u.Username()+":"+pw)) + "\r\n"
	}
	if _, err := c.Write([]byte(req + "\r\n")); err != nil {
		c.Close()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("proxy %s: %w", safeHost, ctxErr)
		}
		return nil, fmt.Errorf("proxy %s: %w", safeHost, err)
	}
	br := bufio.NewReader(&cappedReader{r: c, left: maxProxyHeaderBytes})
	res, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		c.Close()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("proxy %s: %w", safeHost, ctxErr)
		}
		return nil, fmt.Errorf("proxy %s: %w", safeHost, err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		c.Close()
		return nil, fmt.Errorf("proxy %s: CONNECT %s: %s", safeHost, addr, clip(sanitizeInline(res.Status), 120))
	}
	if !stop() {
		c.Close()
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("proxy %s: %w", safeHost, err)
		}
		return nil, fmt.Errorf("proxy %s: canceled", safeHost)
	}
	_ = c.SetDeadline(time.Time{})
	if n := br.Buffered(); n > 0 { // the proxy sent bytes past its answer: keep them without carrying the header cap
		extra := make([]byte, n)
		if _, err := io.ReadFull(br, extra); err != nil {
			c.Close()
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, fmt.Errorf("proxy %s: %w", safeHost, ctxErr)
			}
			return nil, fmt.Errorf("proxy %s: %w", safeHost, err)
		}
		return &bufferedConn{Conn: c, r: io.MultiReader(bytes.NewReader(extra), c)}, nil
	}
	return c, nil
}

type bufferedConn struct {
	net.Conn
	r io.Reader
}

func (b *bufferedConn) Read(p []byte) (int, error) { return b.r.Read(p) }
