package api

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
)

// Media (pictures, files, videos) come as a URL valid for five minutes and a per-message AES key: the bytes are
// AES-256-CBC encrypted, the IV is the key's first 16 bytes, and the plaintext is PKCS#7 padded to a multiple of 32.

// DefaultMediaHosts are where WeCom keeps message media (its own and Tencent Cloud's hosts).
var DefaultMediaHosts = []string{"*.qq.com", "*.myqcloud.com", "*.qpic.cn"}

const downloadTimeout = 2 * time.Minute

// ErrTooLarge: what a download brings is larger than allowed.
var ErrTooLarge = errors.New("too large")

// Download fetches a message's media from rawURL and decrypts it with aesKey, refusing more than most bytes. name is
// the file's name as the download gives it (Content-Disposition): a file message carries none of its own.
func (c *Client) Download(ctx context.Context, rawURL, aesKey string, most int64) ([]byte, string, error) {
	if most < 0 {
		return nil, "", ErrTooLarge
	}
	u, err := url.Parse(rawURL)
	if err != nil || !validHostPort(u) || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, "", errors.New("WeCom gave no download address")
	}
	if !hostAllowed(u.Hostname(), c.opt.MediaHosts) {
		return nil, "", fmt.Errorf("WeCom's download address is on an unexpected host %q", u.Hostname())
	}
	u.Scheme = "https" // the bytes are someone's private message
	key, err := mediaKey(aesKey)
	if err != nil {
		return nil, "", err
	}
	ctx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, "", err
	}
	resp, err := c.mediaClient().Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("WeCom's media answered HTTP %d", resp.StatusCode)
	}
	limit := int64(math.MaxInt64 - 1)
	if most <= math.MaxInt64-33 {
		limit = most + 32 // the padding
	}
	if resp.ContentLength > limit {
		return nil, "", ErrTooLarge
	}
	data, err := ext.ReadBounded(resp.Body, limit)
	if err != nil {
		if errors.Is(err, ext.ErrResponseTooLarge) {
			return nil, "", ErrTooLarge
		}
		return nil, "", err
	}
	plain, err := Decrypt(data, key)
	if err != nil {
		return nil, "", err
	}
	if int64(len(plain)) > most {
		return nil, "", ErrTooLarge
	}
	return plain, fileName(resp.Header.Get("Content-Disposition")), nil
}

// fileName is the file name a Content-Disposition gives (filename* first), its directories taken off; "" for none.
func fileName(disposition string) string {
	_, params, err := mime.ParseMediaType(disposition)
	if err != nil {
		return ""
	}
	name := strings.TrimSpace(params["filename"]) // mime decodes filename* into filename
	// WeCom puts a non-ASCII name into the plain filename URL-encoded (spaces as "+"), seen 2026-11
	if strings.Contains(name, "%") {
		if d, err := url.QueryUnescape(name); err == nil && utf8.ValidString(d) {
			name = d
		}
	}
	return SanitizeFileName(name)
}

const maxFileNameRunes = 255

// SanitizeFileName strips directory components, control characters, and Unicode
// bidirectional formatting overrides from an attachment filename.
func SanitizeFileName(name string) string {
	name = strings.ToValidUTF8(name, "")
	name = strings.Map(func(r rune) rune {
		if isUnsafeFileNameRune(r) {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == "/" || name == ".." || strings.ContainsAny(name, `/\`) {
		return ""
	}
	if r := []rune(name); len(r) > maxFileNameRunes {
		name = strings.TrimSpace(string(r[:maxFileNameRunes]))
		if name == "" || name == "." || name == "/" || name == ".." {
			return ""
		}
	}
	return name
}

func isUnsafeFileNameRune(r rune) bool {
	if r < 0x20 || (r >= 0x7f && r <= 0x9f) {
		return true
	}
	switch r {
	case 0x061c, 0x200e, 0x200f,
		0x202a, 0x202b, 0x202c, 0x202d, 0x202e,
		0x2066, 0x2067, 0x2068, 0x2069:
		return true
	}
	return false
}

// validHostPort validates that u has no opaque body or userinfo, carries a non-empty
// hostname without whitespace or control characters, has no dangling port colon, and
// uses an optional numeric port in [1, 65535].
func validHostPort(u *url.URL) bool {
	if u == nil || u.Opaque != "" || u.User != nil || u.Host == "" {
		return false
	}
	if strings.HasSuffix(u.Host, ":") {
		return false
	}
	host := u.Hostname()
	if host == "" {
		return false
	}
	for _, r := range host {
		if r <= 0x20 || r == 0x7f {
			return false
		}
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return false
		}
	}
	return true
}

// mediaClient is the HTTP client for media: every redirect must stay on HTTPS and on the media
// hosts, and must not carry download credentials or the signed media URL to another origin.
func (c *Client) mediaClient() *http.Client {
	hc := *c.opt.HTTP
	check := ext.NewRedirectCheck(ext.RedirectPolicy{
		MaxRedirects:         10,
		AllowCrossOrigin:     true,
		AllowCrossOriginHead: true,
		// The shared primitive owns the fail-closed invariants: GET/HEAD only, no userinfo, no
		// HTTPS downgrade and stripping Authorization/Cookie/Proxy-Authorization/Referer when the
		// redirect leaves the first or previous origin. WeCom keeps its own HTTPS requirement and
		// media-host allowlist here, with the same wording as before.
		CheckTarget: func(req *http.Request, _ []*http.Request) error {
			if !strings.EqualFold(req.URL.Scheme, "https") || req.URL.User != nil ||
				!hostAllowed(req.URL.Hostname(), c.opt.MediaHosts) {
				return fmt.Errorf("WeCom's media redirected to an unexpected place %q", req.URL.Hostname())
			}
			return nil
		},
	})
	hc.CheckRedirect = check
	return &hc
}

// Redact is err for a log line without request URLs or embedded credentials:
// media addresses carry signed queries and proxies may include userinfo.
func Redact(err error) string {
	return redactDepth(err, 0)
}

func redactDepth(err error, depth int) string {
	if err == nil {
		return ""
	}
	if depth < 8 {
		var ue *url.Error
		if errors.As(err, &ue) {
			host := ""
			if u, perr := url.Parse(ue.URL); perr == nil {
				host = u.Hostname()
			}
			return sanitizeErrorText(fmt.Sprintf("%s %s: %s", ue.Op, host, redactDepth(ue.Err, depth+1)))
		}
	}
	return scrubURLs(err.Error())
}

// scrubURLs replaces any embedded URL (http/https/ws/wss/socks5/socks5h) in s with its
// scheme and hostname only, stripping userinfo, path, query, and fragment, and replaces
// ASCII control characters so logs and status messages cannot leak secrets or forge lines.
func scrubURLs(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	i := 0
	for i < len(s) {
		if idx, schemeLen := findURLScheme(s[i:]); idx >= 0 {
			b.WriteString(sanitizeErrorText(s[i : i+idx]))
			start := i + idx
			end := start + schemeLen
			for end < len(s) && !isURLStopByte(s[end]) {
				end++
			}
			tok := s[start:end]
			trailStart := len(tok)
			for trailStart > schemeLen && isTrailingURLPunct(tok[trailStart-1]) {
				trailStart--
			}
			rawURL, trail := tok[:trailStart], tok[trailStart:]
			if u, err := url.Parse(rawURL); err == nil && u.Hostname() != "" {
				b.WriteString(strings.ToLower(u.Scheme))
				b.WriteString("://")
				b.WriteString(sanitizeErrorText(u.Hostname()))
			} else {
				b.WriteString("[redacted-url]")
			}
			b.WriteString(sanitizeErrorText(trail))
			i = end
			continue
		}
		b.WriteString(sanitizeErrorText(s[i:]))
		break
	}
	return b.String()
}

var urlSchemePrefixes = []string{"https", "http", "wss", "ws", "socks5h", "socks5"}

// findURLScheme scans s by original byte offsets using ASCII-only case folding so
// Unicode characters whose lowercase form changes UTF-8 byte length (e.g. U+023A)
// can never shift slice indices out of bounds or into URL credentials.
func findURLScheme(s string) (idx, schemeLen int) {
	const sep = "://"
	for off := 0; off < len(s); {
		rel := strings.Index(s[off:], sep)
		if rel < 0 {
			return -1, 0
		}
		pos := off + rel
		bestStart := -1
		for _, p := range urlSchemePrefixes {
			if pos < len(p) {
				continue
			}
			start := pos - len(p)
			if equalASCIIFold(s[start:pos], p) && (bestStart < 0 || start < bestStart) {
				bestStart = start
			}
		}
		if bestStart >= 0 {
			return bestStart, pos + len(sep) - bestStart
		}
		off = pos + len(sep)
	}
	return -1, 0
}

func equalASCIIFold(s, lowerASCII string) bool {
	if len(s) != len(lowerASCII) {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lowerASCII[i] {
			return false
		}
	}
	return true
}

func isURLStopByte(c byte) bool {
	if c <= 0x20 || c == 0x7f {
		return true
	}
	switch c {
	case '"', '\'', '<', '>', '`':
		return true
	}
	return false
}

func isTrailingURLPunct(c byte) bool {
	switch c {
	case ')', ']', ',', ';':
		return true
	}
	return false
}

func sanitizeErrorText(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == '\t' {
			return ' '
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

// mediaKey is the 32-byte key an aeskey stands for: base64 (WeCom's keys are 43 characters without the padding).
func mediaKey(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if k, err := enc.DecodeString(s); err == nil && len(k) == 32 {
			return k, nil
		}
		if k, err := enc.DecodeString(s + "="); err == nil && len(k) == 32 {
			return k, nil
		}
	}
	if len(s) == 32 {
		return []byte(s), nil
	}
	return nil, errors.New("WeCom gave a media key that does not read")
}

// Decrypt undoes WeCom's media encryption (AES-256-CBC, IV the key's first 16 bytes, PKCS#7 to 32-byte blocks).
func Decrypt(data, key []byte) ([]byte, error) {
	if len(key) != 32 {
		return nil, errors.New("a media key must be 32 bytes")
	}
	if len(data) == 0 || len(data)%aes.BlockSize != 0 {
		return nil, errors.New("WeCom's media is not whole AES blocks")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	out := make([]byte, len(data))
	cipher.NewCBCDecrypter(block, key[:aes.BlockSize]).CryptBlocks(out, data)
	n := int(out[len(out)-1])
	if n < 1 || n > 32 || n > len(out) {
		return nil, errors.New("WeCom's media did not decrypt (bad padding)")
	}
	for _, b := range out[len(out)-n:] {
		if int(b) != n {
			return nil, errors.New("WeCom's media did not decrypt (bad padding)")
		}
	}
	return out[:len(out)-n], nil
}

// Encrypt is WeCom's media encryption, for tests.
func Encrypt(plain, key []byte) []byte {
	n := 32 - len(plain)%32
	padded := append(append([]byte(nil), plain...), bytesOf(byte(n), n)...)
	block, err := aes.NewCipher(key)
	if err != nil {
		panic(err)
	}
	out := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, key[:aes.BlockSize]).CryptBlocks(out, padded)
	return out
}

func bytesOf(b byte, n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = b
	}
	return out
}

// hostAllowed says host matches one of hosts ("example.com" exactly, "*.example.com" any
// non-empty subdomain). Both sides are canonicalized first: lower-cased, trimmed, IPv6
// brackets removed and any number of trailing dots stripped. Malformed hosts (empty, leading
// dot or an empty label such as "a..example.com") never match, and a wildcard with an empty
// suffix ("*.") is not a valid entry.
func hostAllowed(host string, hosts []string) bool {
	h := canonicalMediaHost(host)
	if h == "" || strings.HasPrefix(h, ".") || strings.Contains(h, "..") {
		return false
	}
	for _, pattern := range hosts {
		p := canonicalMediaHost(pattern)
		if p == "" {
			continue
		}
		if suffix, ok := strings.CutPrefix(p, "*."); ok {
			// Reject degenerate ("*.") or malformed ("*..example.com") wildcard suffixes.
			if suffix == "" || strings.HasPrefix(suffix, ".") || strings.Contains(suffix, "..") {
				continue
			}
			boundary := "." + suffix
			// Strictly longer than the suffix boundary so ".example.com" (an empty subdomain)
			// and "example.com" itself do not match "*.example.com".
			if len(h) > len(boundary) && strings.HasSuffix(h, boundary) {
				return true
			}
			continue
		}
		if h == p {
			return true
		}
	}
	return false
}

// canonicalMediaHost normalizes a host for allowlist comparison without validating it:
// surrounding whitespace and IPv6 brackets are removed, the name is lower-cased and every
// trailing dot (FQDN spelling, including repeated ones) is stripped.
func canonicalMediaHost(host string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	host = strings.TrimPrefix(host, "[")
	host = strings.TrimSuffix(host, "]")
	for strings.HasSuffix(host, ".") {
		host = strings.TrimSuffix(host, ".")
	}
	return host
}
