package mail

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/emersion/go-imap/v2"
)

// GmailSearch runs "UID SEARCH X-GM-RAW <query>" on a short-lived raw IMAP
// connection, because go-imap's typed client cannot express vendor extensions.
// Gmail's query language ("from:foo has:attachment", ...) is far more useful
// than SEARCH TEXT, so it is worth the extra connection.
func (s *IMAP) GmailSearch(ctx context.Context, a *MailAccount, mailbox, query string, beforeUID uint32) ([]imap.UID, error) {
	if beforeUID == 1 {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, NetworkTimeout)
	defer cancel()

	raw, err := s.rawDial(ctx, a)
	if err != nil {
		return nil, err
	}
	defer raw.conn.Close()
	stop := context.AfterFunc(ctx, func() { raw.conn.Close() })
	defer stop()

	token, err := s.host.Authorize(ctx, a)
	if err != nil {
		return nil, ctxConnError(ctx, err)
	}
	if err := raw.login(ctx, a, token); err != nil {
		return nil, err
	}
	if _, err := raw.command(ctx, "SELECT "+quoteIMAP(encodeIMAPUTF7(mailbox))); err != nil {
		return nil, err
	}
	var lines []string
	if needsIMAPUTF8Literal(query) {
		lit := strings.ReplaceAll(query, "\x00", "")
		head := "UID SEARCH CHARSET UTF-8"
		if beforeUID > 1 {
			head += fmt.Sprintf(" UID 1:%d", beforeUID-1)
		}
		head += fmt.Sprintf(" X-GM-RAW {%d}", len(lit))
		lines, err = raw.commandWithLiteral(ctx, head, lit)
	} else {
		criteria := "X-GM-RAW " + quoteIMAP(query)
		if beforeUID > 1 {
			criteria += fmt.Sprintf(" UID 1:%d", beforeUID-1)
		}
		lines, err = raw.command(ctx, "UID SEARCH "+criteria)
	}
	if err != nil {
		return nil, err
	}
	var uids []imap.UID
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "*" || !strings.EqualFold(fields[1], "SEARCH") {
			continue
		}
		for _, tok := range fields[2:] {
			n, err := strconv.ParseUint(tok, 10, 32)
			if err != nil || n == 0 {
				continue
			}
			uids = append(uids, imap.UID(n))
		}
	}
	slices.Sort(uids)
	uids = slices.Compact(uids)
	return uids, nil
}

// rawConn is a minimal line-oriented IMAP connection.
type rawConn struct {
	conn net.Conn
	r    *bufio.Reader
	tag  int
}

const (
	maxRawIMAPLineBytes     = 1 << 20
	maxRawIMAPResponseBytes = 4 << 20
	maxRawIMAPResponseLines = 16384
	maxRawIMAPContinuations = 4
)

func (s *IMAP) rawDial(ctx context.Context, a *MailAccount) (*rawConn, error) {
	sec := IMAPSecurity(a)
	switch sec {
	case "tls", "starttls", "none":
	default:
		return nil, fmt.Errorf("mail: unknown imap security %q", sec)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if d, ok := ctx.Deadline(); ok && !time.Now().Before(d) {
		return nil, context.DeadlineExceeded
	}
	host := strings.TrimSuffix(strings.TrimPrefix(a.IMAPHost, "["), "]")
	c, err := s.host.DialTCP(ctx, a, net.JoinHostPort(host, strconv.Itoa(a.IMAPPort)))
	if err != nil {
		return nil, ctxConnError(ctx, err)
	}
	stop := context.AfterFunc(ctx, func() { c.Close() })
	raw := &rawConn{conn: c, r: bufio.NewReader(c)}
	switch sec {
	case "starttls":
		if _, err := raw.command(ctx, "STARTTLS"); err != nil {
			stopped := stop()
			c.Close()
			if !stopped {
				return nil, ctx.Err()
			}
			return nil, ctxConnError(ctx, err)
		}
		if raw.r.Buffered() > 0 {
			stop()
			c.Close()
			return nil, errors.New("imap: unexpected buffered data before STARTTLS")
		}
		fallthrough
	case "tls":
		tc := tls.Client(c, &tls.Config{ServerName: host})
		if err := tc.HandshakeContext(ctx); err != nil {
			stopped := stop()
			c.Close()
			if !stopped {
				return nil, ctx.Err()
			}
			return nil, ctxConnError(ctx, err)
		}
		raw = &rawConn{conn: tc, r: bufio.NewReader(tc)}
	case "none":
	}
	if !stop() {
		raw.conn.Close()
		return nil, ctx.Err()
	}
	return raw, nil
}

// isTimeoutError reports whether err is a deadline or network timeout error.
func isTimeoutError(err error) bool {
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// ctxConnError normalizes a connection error to ctx's error once ctx has ended,
// or to context.DeadlineExceeded when a connection timeout fires at or after
// ctx's deadline before ctx's timer has updated ctx.Err().
func ctxConnError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if isTimeoutError(err) {
		if d, ok := ctx.Deadline(); ok && !time.Now().Before(d) {
			return context.DeadlineExceeded
		}
	}
	return err
}

// readLine reads one bounded CRLF-terminated line.
func (rc *rawConn) readLine(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if d, ok := ctx.Deadline(); ok {
		if !time.Now().Before(d) {
			return "", context.DeadlineExceeded
		}
		rc.conn.SetReadDeadline(d)
	}
	var buf []byte
	for {
		frag, err := rc.r.ReadSlice('\n')
		if len(buf)+len(frag) > maxRawIMAPLineBytes {
			return "", errors.New("imap: response line too long")
		}
		buf = append(buf, frag...)
		if err == nil {
			return strings.TrimRight(string(buf), "\r\n"), nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return "", ctxConnError(ctx, err)
		}
	}
}

func (rc *rawConn) writeString(ctx context.Context, s string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d, ok := ctx.Deadline(); ok {
		if !time.Now().Before(d) {
			return context.DeadlineExceeded
		}
		rc.conn.SetWriteDeadline(d)
	}
	if _, err := io.WriteString(rc.conn, s); err != nil {
		return ctxConnError(ctx, err)
	}
	return nil
}

// command sends one command and returns its untagged response lines, or an
// error built from the tagged NO/BAD response.
func (rc *rawConn) command(ctx context.Context, cmd string) ([]string, error) {
	return rc.execCommand(ctx, cmd, nil)
}

// commandWithLiteral sends a command ending in a synchronizing literal ({<n>}),
// writes literal bytes after the server's '+' continuation response, and returns
// the untagged response lines.
func (rc *rawConn) commandWithLiteral(ctx context.Context, head, literal string) ([]string, error) {
	return rc.execCommand(ctx, head, &literal)
}

func (rc *rawConn) execCommand(ctx context.Context, cmd string, literal *string) ([]string, error) {
	rc.tag++
	tag := fmt.Sprintf("J%d", rc.tag)
	if err := rc.writeString(ctx, tag+" "+cmd+"\r\n"); err != nil {
		return nil, err
	}
	var (
		lines           []string
		totalBytes      int
		unexpectedConts int
	)
	literalSent := false
	for {
		line, err := rc.readLine(ctx)
		if err != nil {
			return nil, err
		}
		if strings.HasPrefix(line, tag+" ") {
			rest := strings.TrimPrefix(line, tag+" ")
			upper := strings.ToUpper(rest)
			if upper == "OK" || strings.HasPrefix(upper, "OK ") {
				return lines, nil
			}
			return lines, errors.New("imap: " + rest)
		}
		if strings.HasPrefix(line, "+") {
			if literal != nil && !literalSent {
				if err := rc.writeString(ctx, *literal+"\r\n"); err != nil {
					return nil, err
				}
				literalSent = true
				continue
			}
			unexpectedConts++
			if unexpectedConts > maxRawIMAPContinuations {
				return nil, errors.New("imap: too many unexpected continuation responses")
			}
			// Unexpected continuation: abort it so the session can continue.
			if err := rc.writeString(ctx, "\r\n"); err != nil {
				return nil, err
			}
			continue
		}
		totalBytes += len(line) + 2
		if totalBytes > maxRawIMAPResponseBytes || len(lines) >= maxRawIMAPResponseLines {
			return nil, errors.New("imap: response too large")
		}
		lines = append(lines, line)
	}
}

var imapUTF7Base64 = base64.NewEncoding("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+,").WithPadding(base64.NoPadding)

// encodeIMAPUTF7 encodes a mailbox name using RFC 3501 section 5.1.3 modified UTF-7.
func encodeIMAPUTF7(src string) string {
	var sb strings.Builder
	sb.Grow(len(src))
	for i := 0; i < len(src); {
		ch := src[i]
		if ch >= 0x20 && ch <= 0x7e {
			sb.WriteByte(ch)
			if ch == '&' {
				sb.WriteByte('-')
			}
			i++
			continue
		}
		start := i
		i++
		for i < len(src) && (src[i] < 0x20 || src[i] > 0x7e) {
			i++
		}
		seg := src[start:i]
		buf := make([]byte, 0, len(seg)*2)
		for len(seg) > 0 {
			r, size := utf8.DecodeRuneInString(seg)
			seg = seg[size:]
			if r1, r2 := utf16.EncodeRune(r); r1 != utf8.RuneError {
				buf = append(buf, byte(r1>>8), byte(r1), byte(r2>>8), byte(r2))
			} else {
				buf = append(buf, byte(r>>8), byte(r))
			}
		}
		sb.WriteByte('&')
		sb.WriteString(imapUTF7Base64.EncodeToString(buf))
		sb.WriteByte('-')
	}
	return sb.String()
}

func needsIMAPUTF8Literal(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 || s[i] == '\r' || s[i] == '\n' || s[i] == 0 {
			return true
		}
	}
	return false
}

func (rc *rawConn) login(ctx context.Context, a *MailAccount, token string) error {
	var err error
	if a.Auth == AuthOAuth2 {
		_, err = rc.command(ctx, "AUTHENTICATE XOAUTH2 "+base64.StdEncoding.EncodeToString(XOAUTH2Payload(a.Username, token)))
	} else {
		_, err = rc.command(ctx, "LOGIN "+quoteIMAP(a.Username)+" "+quoteIMAP(a.Password))
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return LoginError(a, token, err)
}

// quoteIMAP renders s as an IMAP quoted string.
func quoteIMAP(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\n", "")
	return `"` + s + `"`
}
